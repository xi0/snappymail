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
	// deterministicETag is a quoted md5, the Actions::etag() value that both
	// backends compute from the same input. Other ETags (the file mtime/size
	// validator of a static asset) are volatile.
	deterministicETag = regexp.MustCompile(`^"[0-9a-f]{32}"$`)
)

// Case is one request of the fixture.
type Case struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	Target  string            `json:"target"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`

	// AssetDependent marks a case whose body depends on the built frontend
	// bundles (gulp). The PHP side is not recorded for it, because the
	// development server only serves them when the checkout was built.
	AssetDependent bool `json:"-"`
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

// Cases returns the requests of the fixture.
func (f *Fixture) Requests() []Case {
	result := make([]Case, 0, len(f.Cases))
	for _, record := range f.Cases {
		result = append(result, record.Case)
	}
	return result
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
		} else if "etag" == key && !deterministicETag.MatchString(value) {
			value = "ETAG"
		} else {
			value = maskString(value)
		}
		response.Headers[key] = value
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

	text := maskString(string(body))
	if maxInlineBody < len(text) {
		return "sha256:" + digest(text)
	}
	return text
}

// maskString replaces the volatile string values of a body or header.
func maskString(value string) string {
	value = noncePattern.ReplaceAllString(value, `nonce="NONCE"`)
	value = cspNoncePattern.ReplaceAllString(value, "'nonce-NONCE'")
	value = cacheBusterPattern.ReplaceAllString(value, "?v=0")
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
