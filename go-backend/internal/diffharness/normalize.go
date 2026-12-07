// Package diffharness is the differential test harness of SPEC.md Step 33:
// it replays a fixed request set against the Go backend (and, when one is
// reachable, the PHP backend) and compares the normalised responses.
//
// Normalisation removes exactly the values SPEC.md declares non-deterministic:
// the JSON "epoch", the CSRF/connection tokens, the index page nonce, the
// "?v=<mtime>" cache busters, the Date/Expires/Last-Modified headers and the
// Set-Cookie headers. JSON bodies are re-encoded with sorted keys, so the map
// ordering of the two backends does not matter. Bodies larger than
// maxInlineBody are stored as a sha256 digest, which keeps testdata/ small
// while still detecting any change.
package diffharness

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// maxInlineBody is the largest body a fixture stores verbatim.
const maxInlineBody = 8 << 10

// keptHeaders are the response headers the fixtures compare. Everything else
// (Date, Set-Cookie, Content-Length, Transfer-Encoding, …) is either volatile
// or a transport detail.
var keptHeaders = map[string]bool{
	"cache-control":                       true,
	"content-encoding":                    true,
	"content-security-policy":             true,
	"content-security-policy-report-only": true,
	"content-type":                        true,
	"etag":                                true,
	"expires":                             true,
	"location":                            true,
	"pragma":                              true,
	"referrer-policy":                     true,
	"retry-after":                         true,
	"server":                              true,
	"service-worker-allowed":              true,
	"strict-transport-security":           true,
	"vary":                                true,
	"x-content-error":                     true,
	"x-content-location":                  true,
	"x-content-redirect-location":         true,
	"x-content-type-options":              true,
	"x-frame-options":                     true,
	"x-raw-action":                        true,
	"x-xss-protection":                    true,
}

// volatileHeaderValues are the headers whose value is replaced by a marker.
var volatileHeaderValues = map[string]string{
	"expires": "DATE",
}

var (
	// connectionToken is Utils::GetConnectionToken() ("0-"/"1-"/"2-" + sha1).
	connectionTokenPattern = regexp.MustCompile(`[012]-[0-9a-f]{40}`)
	// nonce is SnappyMail\UUID::generate() in the index page.
	noncePattern = regexp.MustCompile(`nonce="[^"]*"`)
	// cspNonce is the "'nonce-<uuid>'" script-src source of the header.
	cspNoncePattern = regexp.MustCompile(`'nonce-[^']*'`)
	// cacheBuster is the "?v=<mtime>" suffix of Utils::WebStaticPath().
	cacheBusterPattern = regexp.MustCompile(`\?v=\d+`)
	// jsonToken is the "token" field of the AppData document.
	jsonTokenPattern = regexp.MustCompile(`"token":"[^"]*"`)
	// pluginHash is Plugins\Manager::Hash() in the PluginsLink/Plugins URLs.
	// The hash covers each asset's absolute path and mtime, so it is specific to
	// one installation and can never be equal between the two backends.
	pluginHashPattern = regexp.MustCompile(`(Plugins/0/(?:User|Admin)/)[0-9a-f]{32}/`)
	// dataURLID is the id HtmlUtils::BuildHtml() gives a data: URL image
	// ("cid:<md5(src)>@<microtime>", revision R3).
	dataURLIDPattern = regexp.MustCompile(`cid:[0-9a-f]{32}@[\d.]+`)
	// eventUID is CaldavPlugin::DoCreateCalendarEvent()'s
	// uniqid('event-') . '@' . <caldav user>.
	eventUIDPattern = regexp.MustCompile(`event-[0-9a-f]{13,}@`)
	// httpDate is an RFC 7231 timestamp, which a report body can embed (the
	// ?/Test integrity report prints the response headers).
	httpDatePattern = regexp.MustCompile(
		`\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d{1,2} ` +
			`(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{4} \d{2}:\d{2}:\d{2} (?:GMT|UTC)\b`)
	// loopbackEndpoint is the host:port of the backend under test, which the
	// ?/Test report and any absolute URL in a body carry.
	loopbackEndpointPattern = regexp.MustCompile(`\b(?:127\.0\.0\.1|localhost|\[::1\]):\d+`)
	// embeddedHeaderPattern is a "name: value" header line inside a text body
	// (the diagnostic report), whose value is volatile transport metadata.
	embeddedHeaderPattern = regexp.MustCompile(`(?m)^(etag|last-modified|date|expires): .*$`)
	// socketErrorPattern is the Go wording of a failed connection
	// ("dial tcp 127.0.0.1:143: connect: connection refused"). PHP reports the
	// same failure through the exception message of its socket layer, so only
	// the notification code is comparable — the text is masked.
	socketErrorPattern = regexp.MustCompile(`dial (?:tcp|udp) [^"]*`)
	// socketConnectPattern is that PHP wording
	// (`Can't connect to host "tcp://127.0.0.1:143"`), which the MailSo socket
	// layer raises as the previous exception of a ConnectionError.
	socketConnectPattern = regexp.MustCompile(`Can't connect to host "?tcp://[^"]*"?`)
)

// volatileJSONKeys are the JSON object keys whose value is replaced by a marker
// regardless of what the two backends answered.
//
// "tempName" is the random "upload-post-<md5(name + random_bytes)>" name of
// Actions::Upload (and of DoMessageUploadAttachments), "hash" is the
// Utils::Sha1Rand() of the user background and "etag" is the CalDAV resource
// validator, which a freshly created resource derives from the random
// "event-…" uid.
var volatileJSONKeys = map[string]string{
	"tempname": "TEMPNAME",
	"hash":     "HASH",
	"etag":     "ETAG",
}

// volatileRawKeyFields are the Actions::encodeRawKey() fields that make a
// RawKey volatile: the zip action stores its archive under a Sha1Rand() hash
// and names it with a timestamp.
var volatileRawKeyFields = []string{"fileHash"}

// Case is one request of the fixture.
type Case struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	Target  string            `json:"target"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`

	// Group is the SPEC.md step the case covers ("Step 15"), so a failure names
	// the step a semantic difference belongs to.
	Group string `json:"group,omitempty"`

	// Setup is a request sequence replayed on the same cookie jar before the
	// measured case (AppData → Login → Folders). Every case replays its own
	// setup, so the measured cases stay independent of each other.
	Setup []Case `json:"setup,omitempty"`

	// ConnectToken makes Replay remember the connection token of the response
	// (System.token, or Result.System.token for a ?/Json envelope) and send it
	// as the X-SM-Token header on the requests that follow, exactly like
	// app.js does with AppData's System.token.
	ConnectToken bool `json:"connectToken,omitempty"`

	// Capture is a dotted JSON path whose string value is remembered for the
	// rest of the session (`{{Result.fileHash}}` in a later Target/Body/Header
	// expands to it), which chains e.g. an upload into a ?/Raw download.
	Capture string `json:"capture,omitempty"`

	// Multipart is sent as a multipart/form-data body (field name → content) —
	// the "uploader" field of ?/Upload and friends.
	Multipart map[string]string `json:"multipart,omitempty"`

	// AssetDependent marks a case whose body depends on the built frontend
	// bundles (gulp). The PHP side is not recorded for it, because the
	// development server only serves them when the checkout was built.
	AssetDependent bool `json:"-"`

	// PHPExempt marks a case the PHP column cannot be compared for yet: it needs
	// a logged-in account that reaches a live IMAP/SMTP/Sieve/CalDAV server,
	// which the harness does not start (see the group notes in cases.go), or the
	// reference PHP answers it in an environment specific way. The recorder skips
	// it for the PHP column and CoverageProblems() does not demand a PHP response
	// for it, so `make test` stays a real differential check for every other case.
	PHPExempt bool `json:"-"`
}

// Response is the normalised response of one backend.
type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// Record pairs a Case with the PHP (optional) and Go responses.
type Record struct {
	Case Case      `json:"request"`
	PHP  *Response `json:"php,omitempty"`
	Go   *Response `json:"go"`
}

// Fixture is the content of testdata/<step>/fixtures.json.
type Fixture struct {
	GeneratedBy string   `json:"generatedBy"`
	PHPBaseURL  string   `json:"phpBaseURL,omitempty"`
	Cases       []Record `json:"cases"`
}

// Lookup returns the record of a case name.
func (f *Fixture) Lookup(name string) (Record, bool) {
	for _, record := range f.Cases {
		if record.Case.Name == name {
			return record, true
		}
	}
	return Record{}, false
}

// Normalize turns a raw HTTP response into its comparison form.
func Normalize(status int, header http.Header, body []byte) Response {
	response := Response{
		Status:  status,
		Headers: map[string]string{},
		Body:    normalizeBody(header.Get("Content-Type"), body),
	}

	for name, values := range header {
		key := strings.ToLower(name)
		if !keptHeaders[key] || 0 == len(values) {
			continue
		}

		value := values[len(values)-1]
		if marker, ok := volatileHeaderValues[key]; ok {
			value = marker
		} else if "etag" == key {
			// Every ETag of both backends is either the mtime/size validator of
			// a static asset or an Actions::etag() over the cache key (which
			// holds Plugins\Manager::Hash()), so neither is comparable.
			value = "ETAG"
		} else {
			value = maskString(value)
		}
		response.Headers[key] = value
	}

	// A bodiless answer has no representation to type: PHP stamps its
	// default_mimetype ("text/html; charset=UTF-8") on the 302 of ServiceMailto,
	// the 404 of ServiceProxyExternal and the 204 of ServiceCspReport, while Go
	// sends no Content-Type at all. Same semantics, so the header is dropped.
	if "" == response.Body {
		delete(response.Headers, "content-type")
	}

	return response
}

// normalizeBody masks the volatile parts of a body and hashes large ones.
func normalizeBody(contentType string, body []byte) string {
	if isJSON(contentType) {
		if normalized, ok := normalizeJSON(body); ok {
			return normalized
		}
	}

	text := string(body)
	// The ?/Lang endpoint answers a JavaScript document, whose rl.I18N object is
	// emitted in insertion order by both backends (PHP: LANGS_NAMES first, Go:
	// sorted). The body is hashed when it is large, so the order would read as a
	// content difference; canonicalising the JSON block makes it comparable.
	if canonical, ok := normalizeLang(text); ok {
		text = canonical
	}

	text = maskString(text)
	if maxInlineBody < len(text) {
		return "sha256:" + digest(text)
	}
	return text
}

// normalizeLang canonicalises the rl.I18N JSON block of a ?/Lang body: the block
// is re-encoded with sorted keys, the rest of the document is kept verbatim.
func normalizeLang(text string) (string, bool) {
	const marker = "rl.I18N="

	start := strings.Index(text, marker)
	if 0 > start {
		return "", false
	}
	start += len(marker)

	end := strings.IndexByte(text[start:], '\n')
	if 0 > end {
		end = len(text) - start
	}

	payload := strings.TrimSuffix(strings.TrimSpace(text[start:start+end]), ";")

	var document any
	if err := json.Unmarshal([]byte(payload), &document); nil != err {
		return "", false
	}

	encoded, err := marshalSorted(document)
	if nil != err {
		return "", false
	}

	return text[:start] + string(encoded) + text[start+end:], true
}

// maskString replaces the volatile string values of a body or header.
func maskString(value string) string {
	value = noncePattern.ReplaceAllString(value, `nonce="NONCE"`)
	value = cspNoncePattern.ReplaceAllString(value, "'nonce-NONCE'")
	value = cacheBusterPattern.ReplaceAllString(value, "?v=0")
	value = pluginHashPattern.ReplaceAllString(value, "${1}PLUGINHASH/")
	value = dataURLIDPattern.ReplaceAllString(value, "cid:CID")
	value = eventUIDPattern.ReplaceAllString(value, "event-UID@")
	value = loopbackEndpointPattern.ReplaceAllString(value, "127.0.0.1:PORT")
	value = httpDatePattern.ReplaceAllString(value, "HTTPDATE")
	value = embeddedHeaderPattern.ReplaceAllString(value, "${1}: DATE")
	value = socketErrorPattern.ReplaceAllString(value, "SOCKET ERROR")
	value = socketConnectPattern.ReplaceAllString(value, "SOCKET ERROR")
	value = connectionTokenPattern.ReplaceAllString(value, "TOKEN")
	value = jsonTokenPattern.ReplaceAllString(value, `"token":"TOKEN"`)
	return value
}

// normalizeJSON decodes a JSON body, masks the token/epoch values and re-encodes
// it with sorted keys (the map ordering of the two backends differs).
func normalizeJSON(body []byte) (string, bool) {
	var document any
	if err := json.Unmarshal(body, &document); nil != err {
		return "", false
	}

	encoded, err := marshalSorted(maskJSON(document))
	if nil != err {
		return "", false
	}

	result := string(encoded)
	if maxInlineBody < len(result) {
		return "sha256:" + digest(result), true
	}
	return result, true
}

// maskJSON replaces the non-deterministic JSON values.
func maskJSON(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			if marker, ok := volatileJSONKeys[strings.ToLower(key)]; ok {
				typed[key] = marker
				continue
			}
			switch {
			case "epoch" == key:
				typed[key] = 0
			case "token" == key:
				typed[key] = "TOKEN"
			default:
				typed[key] = maskJSON(item)
			}
		}
		return typed
	case string:
		if marker, ok := volatileRawKey(typed); ok {
			return marker
		}
		return maskString(typed)
	case []any:
		for index, item := range typed {
			typed[index] = maskJSON(item)
		}
		return typed
	default:
		return value
	}
}

// volatileRawKey reports whether value is an Actions::encodeRawKey() blob whose
// content is random (the zip archive hash and its timestamped file name). A
// RawKey that only points at a message part stays comparable, because its
// accountHash/folder/uid/mimeIndex are deterministic.
func volatileRawKey(value string) (string, bool) {
	if 32 > len(value) {
		return "", false
	}

	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
	if nil != err {
		return "", false
	}

	var document map[string]any
	if err := json.Unmarshal(decoded, &document); nil != err {
		return "", false
	}

	for _, field := range volatileRawKeyFields {
		if _, ok := document[field]; ok {
			return "RAWKEY", true
		}
	}

	return "", false
}

// marshalSorted re-encodes a JSON value with sorted object keys (Go already
// sorts map keys; this keeps the intent explicit and stable).
func marshalSorted(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); nil != err {
		return nil, err
	}
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}

// isJSON reports whether content type is JSON.
func isJSON(contentType string) bool {
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if semicolon := strings.Index(mediaType, ";"); 0 <= semicolon {
		mediaType = strings.TrimSpace(mediaType[:semicolon])
	}
	return "application/json" == mediaType ||
		strings.HasSuffix(mediaType, "+json") ||
		"application/csp-report" == mediaType
}

// digest is the sha256 hex digest of value.
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Compare returns the differences between two normalised responses.
func Compare(want, got Response) []string {
	var problems []string

	if want.Status != got.Status {
		problems = append(problems, "status: want "+strconv.Itoa(want.Status)+", got "+strconv.Itoa(got.Status))
	}

	for _, name := range unionKeys(want.Headers, got.Headers) {
		wantValue, wantOK := want.Headers[name]
		gotValue, gotOK := got.Headers[name]
		switch {
		case wantOK && !gotOK:
			problems = append(problems, "header "+name+": want "+quote(wantValue)+", missing")
		case !wantOK && gotOK:
			problems = append(problems, "header "+name+": unexpected "+quote(gotValue))
		case wantValue != gotValue:
			problems = append(problems,
				"header "+name+": want "+quote(wantValue)+", got "+quote(gotValue))
		}
	}

	if want.Body != got.Body {
		problems = append(problems, "body: want "+excerpt(want.Body)+", got "+excerpt(got.Body))
	}

	return problems
}

// unionKeys returns the sorted union of two header maps.
func unionKeys(left, right map[string]string) []string {
	seen := map[string]bool{}
	for name := range left {
		seen[name] = true
	}
	for name := range right {
		seen[name] = true
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// excerpt shortens a body for an error message.
func excerpt(value string) string {
	const limit = 200
	if limit < len(value) {
		return quote(value[:limit] + "…")
	}
	return quote(value)
}

// quote renders a value as a Go quoted string.
func quote(value string) string {
	encoded, err := json.Marshal(value)
	if nil != err {
		return value
	}
	return string(encoded)
}
