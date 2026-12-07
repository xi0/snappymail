package diffharness

// The `make diff-test` half of SPEC.md Step 33: replay the recorded request set
// against the current Go binary and compare the normalised responses.
//
// Revision R4 turns this from a regression check into a differential one:
//
//   - the request set is Step33Cases(), not the request documents of the
//     fixture, so a newly added case is visible instead of silently ignored;
//   - every measured case is replayed on its own cookie jar after its Setup
//     sequence (AppData → Login), so the authenticated groups really run;
//   - when the fixture carries a PHP response, the Go answer is compared with
//     it as well;
//   - CoverageProblems() fails the run for a missing row, a stale row or (in
//     the CI strict mode) a row without a PHP response.
//
// The first offline run records the missing Go rows; `make diff-record` records
// them deliberately and `make diff-record-php` adds the PHP column.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const step33Fixture = "testdata/step33/fixtures.json"

// fixturePathFor is the recording a run compares against: the committed fixture,
// or SNAPPYMAIL_DIFF_FIXTURE when `make test` compares against the PHP column it
// just recorded (make diff-test-php). The committed fixture stays the Go
// regression baseline, so re-recording the PHP side never invalidates it.
func fixturePathFor(moduleRoot string) string {
	if override := strings.TrimSpace(os.Getenv(FixtureEnv)); "" != override {
		if filepath.IsAbs(override) {
			return override
		}
		return filepath.Join(moduleRoot, filepath.FromSlash(override))
	}
	return filepath.Join(moduleRoot, filepath.FromSlash(step33Fixture))
}

func TestStep33Fixtures(t *testing.T) {
	moduleRoot, err := ModuleRoot()
	if nil != err {
		t.Fatalf("resolve module root: %v", err)
	}

	repoRoot := filepath.Dir(moduleRoot)
	fixturePath := fixturePathFor(moduleRoot)

	// A deterministic install tree: the built frontend bundles are not part of
	// the repository (see install.go).
	treeRoot, cleanupTree, err := PrepareInstallTree(repoRoot)
	if nil != err {
		t.Fatalf("prepare install tree: %v", err)
	}
	defer cleanupTree()

	// The prepared data folder both backends use (datatree.go).
	dataRoot := t.TempDir()
	if err := WriteDataTree(dataRoot, DataOptions{RepoRoot: repoRoot}); nil != err {
		t.Fatalf("prepare data folder: %v", err)
	}

	fixture, err := LoadFixture(fixturePath)
	if nil != err {
		if !os.IsNotExist(err) {
			t.Fatalf("load %s: %v", fixturePath, err)
		}
		fixture = &Fixture{
			GeneratedBy: "go test (bootstrap; run `make diff-record-php` to add the PHP side)",
		}
	}

	cases := Step33Cases()

	backend, err := StartGo(moduleRoot, treeRoot, dataRoot)
	if nil != err {
		t.Fatalf("start go-backend: %v", err)
	}
	defer backend.Stop()

	got, err := Replay(backend.URL, cases)
	if nil != err {
		t.Fatalf("replay: %v", err)
	}

	// The fixture is indexed by case name: the request set of the code decides
	// which rows exist, the recording only supplies the expectations.
	recorded := make(map[string]Record, len(fixture.Cases))
	for _, record := range fixture.Cases {
		recorded[record.Case.Name] = record
	}

	records := make([]Record, 0, len(cases))
	extended := false

	for index, test := range cases {
		current := got[index]

		record, ok := recorded[test.Name]
		if !ok {
			if Strict() {
				t.Errorf("%s: not recorded; run `make diff-record-php`", caseLabel(test))
			}
			extended = true
		}
		if nil == record.Go {
			extended = true
		}

		// The request document is refreshed from the code, so a changed body or
		// setup of a case is recorded with its response.
		record.Case = test

		if nil != record.Go {
			if problems := Compare(*record.Go, current); 0 < len(problems) {
				t.Errorf("%s: the Go response changed:", caseLabel(test))
				for _, problem := range problems {
					t.Errorf("  %s", problem)
				}
			}
		} else if !Strict() {
			response := current
			record.Go = &response
		}

		// When the fixture carries a PHP response (recorded by
		// `make diff-record-php` against a real PHP backend), the Go backend
		// must match it as well.
		if nil != record.PHP && !test.AssetDependent {
			if problems := Compare(*record.PHP, current); 0 < len(problems) {
				t.Errorf("%s: the Go response differs from PHP:", caseLabel(test))
				for _, problem := range problems {
					t.Errorf("  %s", problem)
				}
			}
		}

		records = append(records, record)
	}

	// The rebuilt document is the source of truth: a case the code no longer
	// has, or one that has no Go response, is a coverage problem.
	fixture.Cases = records

	for _, problem := range CoverageProblems(fixture, cases, Strict()) {
		t.Error(problem)
	}

	if extended && !Strict() {
		if err := SaveFixture(fixturePath, fixture); nil != err {
			t.Fatalf("save %s: %v", fixturePath, err)
		}
		t.Logf("recorded the Go responses in %s", fixturePath)
	}
}

func TestCoverageProblems(t *testing.T) {
	cases := []Case{
		{Group: "Step 9", Name: "ping"},
		{Group: "Step 9", Name: "missing"},
		{Group: "Step 11", Name: "asset", AssetDependent: true},
		{Group: "Step 15", Name: "folders", PHPExempt: true},
	}

	fixture := &Fixture{Cases: []Record{
		{Case: cases[0], Go: &Response{Status: 200}},
		{Case: cases[2], Go: &Response{Status: 200}},
		{Case: cases[3], Go: &Response{Status: 200}},
		{Case: Case{Name: "stale"}},
	}}

	// Offline: only a missing row is reported, and the PHP column is optional.
	problems := strings.Join(CoverageProblems(fixture, cases, false), "\n")
	if !strings.Contains(problems, "Step 9: missing: not recorded") {
		t.Errorf("problems = %q, want the missing case", problems)
	}
	if !strings.Contains(problems, "stale: recorded but no longer in Step33Cases()") {
		t.Errorf("problems = %q, want the stale case", problems)
	}
	if strings.Contains(problems, "PHP") {
		t.Errorf("problems = %q, the PHP column must be optional offline", problems)
	}

	// CI: the missing PHP responses and the empty base URL are failures.
	problems = strings.Join(CoverageProblems(fixture, cases, true), "\n")
	if !strings.Contains(problems, "Step 9: ping: no PHP response recorded") {
		t.Errorf("problems = %q, want the missing PHP response", problems)
	}
	if !strings.Contains(problems, "recorded without a PHP backend") {
		t.Errorf("problems = %q, want the empty phpBaseURL", problems)
	}
	// An AssetDependent case the PHP server cannot serve is exempt, and so is a
	// PHPExempt case (a live mailbox the harness does not start).
	if strings.Contains(problems, "Step 11: asset") {
		t.Errorf("problems = %q, an asset dependent case must be exempt", problems)
	}
	if strings.Contains(problems, "Step 15: folders") {
		t.Errorf("problems = %q, a PHPExempt case must be exempt", problems)
	}

	// A complete fixture has no problems at all: the exempt cases need a Go
	// response only.
	response := &Response{Status: 200}
	complete := &Fixture{PHPBaseURL: "http://127.0.0.1:1", Cases: []Record{
		{Case: cases[0], Go: response, PHP: response},
		{Case: cases[1], Go: response, PHP: response},
		{Case: cases[2], Go: response},
		{Case: cases[3], Go: response},
	}}
	if problems := CoverageProblems(complete, cases, true); 0 != len(problems) {
		t.Errorf("problems = %q, want none", problems)
	}
}

// TestStep33FixtureKeepsThePHPColumn applies the strict coverage rules to the
// committed recording: a fixture recorded with PHP must carry the PHP block of
// every case (deleting one makes `make diff-test-ci` fail), and an offline
// recording must be rejected as such instead of passing silently.
func TestStep33FixtureKeepsThePHPColumn(t *testing.T) {
	moduleRoot, err := ModuleRoot()
	if nil != err {
		t.Fatalf("resolve module root: %v", err)
	}

	fixture, err := LoadFixture(filepath.Join(moduleRoot, filepath.FromSlash(step33Fixture)))
	if nil != err {
		t.Fatalf("load %s: %v", step33Fixture, err)
	}

	problems := CoverageProblems(fixture, Step33Cases(), true)

	if "" == fixture.PHPBaseURL {
		if 0 == len(problems) {
			t.Fatal("the strict check accepted a fixture without a PHP backend")
		}
		if !strings.Contains(strings.Join(problems, "\n"), "without a PHP backend") {
			t.Errorf("problems = %q, want the missing PHP backend", problems)
		}
		return
	}

	if 0 != len(problems) {
		t.Errorf("the committed recording does not cover the request set: %q", problems)
	}
}

// TestReplayIsolatesCasesPerJar checks that the login of one case does not turn
// the next case into a logged-in request.
func TestReplayIsolatesCasesPerJar(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "secret", Path: "/"})
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/probe":
			authenticated := false
			if cookie, err := r.Cookie("sid"); nil == err && "secret" == cookie.Value {
				authenticated = true
			}
			if authenticated {
				_, _ = w.Write([]byte(`{"auth":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"auth":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	login := Case{Name: "login", Method: "POST", Target: "/login", Body: "{}"}
	cases := []Case{
		{Name: "with-setup", Method: "GET", Target: "/probe", Setup: []Case{login}},
		{Name: "without-setup", Method: "GET", Target: "/probe"},
	}

	responses, err := Replay(server.URL, cases)
	if nil != err {
		t.Fatalf("replay: %v", err)
	}

	if got, want := responses[0].Body, `{"auth":true}`; got != want {
		t.Errorf("body with setup = %q, want %q", got, want)
	}
	if got, want := responses[1].Body, `{"auth":false}`; got != want {
		t.Errorf("body without setup = %q, want the guest answer, got %q", want, got)
	}
}

// TestReplayEchoesConnectionTokenAndCaptures checks the app.js behaviour: the
// token of AppData is echoed as the X-SM-Token header and a captured value can
// be used in a later target.
func TestReplayEchoesConnectionTokenAndCaptures(t *testing.T) {
	var sawToken string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		switch r.URL.Path {
		case "/appdata":
			_, _ = w.Write([]byte(`{"System":{"token":"0-abc"}}`))
		case "/json":
			sawToken = r.Header.Get(connectionTokenHeader)
			if !strings.Contains(string(body), `"Action":"Folders"`) {
				_, _ = w.Write([]byte(`{"Result":"bm90LWEtaGFzaA"}`))
				return
			}
			_, _ = w.Write([]byte(`{"Result":true}`))
		case "/raw/bm90LWEtaGFzaA":
			_, _ = w.Write([]byte("raw-body"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	appData := Case{Name: "appdata", Method: "GET", Target: "/appdata", ConnectToken: true}
	first := Case{
		Name:    "json",
		Method:  "POST",
		Target:  "/json",
		Body:    `{"Action":"Version"}`,
		Setup:   []Case{appData},
		Capture: "Result",
	}
	second := Case{
		Name:   "raw",
		Method: "GET",
		Target: "/raw/{{Result}}",
		Setup:  []Case{appData, first},
	}

	responses, err := Replay(server.URL, []Case{
		{Name: "folders", Method: "POST", Target: "/json", Body: `{"Action":"Folders"}`,
			Setup: []Case{appData}},
		second,
	})
	if nil != err {
		t.Fatalf("replay: %v", err)
	}

	if "0-abc" != sawToken {
		t.Errorf("%s = %q, want the AppData token", connectionTokenHeader, sawToken)
	}
	if "raw-body" != responses[1].Body {
		t.Errorf("captured target = %q, want the captured RawKey", responses[1].Body)
	}
}

// TestReplaySendsMultipart checks the upload body construction.
func TestReplaySendsMultipart(t *testing.T) {
	received := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); nil == err {
			if values := r.MultipartForm.Value["field"]; 0 < len(values) {
				received = values[0]
			}
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	if _, err := Replay(server.URL, []Case{{
		Name:      "multipart",
		Method:    "POST",
		Target:    "/",
		Multipart: map[string]string{"field": "value"},
	}}); nil != err {
		t.Fatalf("replay: %v", err)
	}

	if "value" != received {
		t.Errorf("multipart field = %q, want value", received)
	}
}

func TestNormalizeMasksVolatileValues(t *testing.T) {
	body := []byte(`{"Action":"Version","Result":true,"epoch":1699999999,` +
		`"System":{"token":"0-0123456789abcdef0123456789abcdef01234567"}}`)

	response := Normalize(200, map[string][]string{
		"Content-Type": {"application/json; charset=utf-8"},
		"Expires":      {"Mon, 1 Jan 2024 00:00:00 UTC"},
		"Set-Cookie":   {"smsession=secret"},
		"ETag":         {`"0123456789abcdef0123456789abcdef"`},
	}, body)

	if !strings.Contains(response.Body, `"epoch":0`) {
		t.Errorf("body = %q, want the epoch masked", response.Body)
	}
	if !strings.Contains(response.Body, `"token":"TOKEN"`) {
		t.Errorf("body = %q, want the token masked", response.Body)
	}
	if "DATE" != response.Headers["expires"] {
		t.Errorf("expires = %q, want DATE", response.Headers["expires"])
	}
	if _, ok := response.Headers["set-cookie"]; ok {
		t.Error("Set-Cookie must not be part of a fixture")
	}
	// Every ETag is install specific (file validator or plugin hash), so it is
	// replaced by the marker.
	if "ETAG" != response.Headers["etag"] {
		t.Errorf("etag = %q, want ETAG", response.Headers["etag"])
	}

	// A file validator (mtime/size) is volatile.
	volatile := Normalize(200, map[string][]string{"ETag": {`"18ed64aab524c634-325ec"`}}, nil)
	if "ETAG" != volatile.Headers["etag"] {
		t.Errorf("etag = %q, want ETAG for a mtime validator", volatile.Headers["etag"])
	}
}

func TestNormalizeMasksHTMLNonceAndCacheBuster(t *testing.T) {
	body := []byte(`<script nonce="4f9d4a2e-1b2c-3d4e-5f60-718293a4b5c6">` +
		`</script><link href="/snappymail/v/0.0.0/static/css/app.min.css?v=1699999999">`)

	response := Normalize(200, map[string][]string{"Content-Type": {"text/html"}}, body)

	if !strings.Contains(response.Body, `nonce="NONCE"`) {
		t.Errorf("body = %q, want the nonce masked", response.Body)
	}
	if !strings.Contains(response.Body, `app.min.css?v=0`) {
		t.Errorf("body = %q, want the cache buster masked", response.Body)
	}
}

// TestNormalizeMasksCalDAVAndRawKeys checks the R4 masking rules: the plugin
// hash of PluginsLink, the generated event uid, the data: URL cid, the random
// upload temp names and the zip RawKey.
func TestNormalizeMasksCalDAVAndRawKeys(t *testing.T) {
	body := []byte(`{"PluginsLink":"Plugins/0/User/0123456789abcdef0123456789abcdef/",` +
		`"uid":"event-66f1a2b3c4d5e@user@example.com",` +
		`"etag":"\"abc\"","tempName":"upload-post-deadbeef.png","hash":"0123",` +
		`"cid":"cid:0123456789abcdef0123456789abcdef@1699999999.5",` +
		`"zip":"` + base64URL(`{"fileName":"attachments-20250101120000.zip","mimeType":"application/zip","fileHash":"abc","accountHash":"def"}`) + `",` +
		`"part":"` + base64URL(`{"folder":"INBOX","uid":1,"mimeIndex":"1","accountHash":"def"}`) + `"}`)

	response := Normalize(200, map[string][]string{
		"Content-Type": {"application/json"},
	}, body)

	for _, want := range []string{
		`Plugins/0/User/PLUGINHASH/`,
		`"uid":"event-UID@user@example.com"`,
		`"etag":"ETAG"`,
		`"tempName":"TEMPNAME"`,
		`"hash":"HASH"`,
		`"cid":"cid:CID"`,
		`"zip":"RAWKEY"`,
	} {
		if !strings.Contains(response.Body, want) {
			t.Errorf("body = %q, want %q", response.Body, want)
		}
	}

	// A RawKey of a message part is deterministic and stays comparable.
	if strings.Contains(response.Body, `"part":"RAWKEY"`) {
		t.Errorf("body = %q, a message part RawKey must not be masked", response.Body)
	}
}

// TestNormalizeMasksDiagnosticReportDates checks the ?/Test report body, which
// embeds the response headers of the backend it probes.
func TestNormalizeMasksDiagnosticReportDates(t *testing.T) {
	body := []byte("Assets are served from <code>http://127.0.0.1:34567/snappymail/v/0.0.0/</code>" +
		"<pre>content-type: text/css\ndate: Mon, 1 Jan 2024 00:00:00 GMT\n" +
		"etag: \"18ed64aab524c634-325ec\"\nlast-modified: Mon, 1 Jan 2024 00:00:00 GMT</pre>")

	response := Normalize(200, map[string][]string{"Content-Type": {"text/html"}}, body)

	for _, want := range []string{
		"127.0.0.1:PORT",
		"date: DATE",
		"etag: DATE",
		"last-modified: DATE",
	} {
		if !strings.Contains(response.Body, want) {
			t.Errorf("body = %q, want %q", response.Body, want)
		}
	}
}

// base64URL encodes a RawKey the way cryptox.URLSafeBase64Encode does.
func base64URL(value string) string {
	encoded := []byte{}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

	data := []byte(value)
	for index := 0; index < len(data); index += 3 {
		var chunk [3]byte
		remaining := len(data) - index
		copy(chunk[:], data[index:])
		encoded = append(encoded, alphabet[chunk[0]>>2])
		encoded = append(encoded, alphabet[((chunk[0]&0x03)<<4)|(chunk[1]>>4)])
		if 2 <= remaining {
			encoded = append(encoded, alphabet[((chunk[1]&0x0f)<<2)|(chunk[2]>>6)])
		}
		if 3 <= remaining {
			encoded = append(encoded, alphabet[chunk[2]&0x3f])
		}
	}

	result := strings.ReplaceAll(string(encoded), "+", "-")
	result = strings.ReplaceAll(result, "/", "_")
	return strings.TrimRight(result, "=")
}

func TestNormalizeHashesLargeBodies(t *testing.T) {
	body := make([]byte, maxInlineBody+1)
	for index := range body {
		body[index] = 'a'
	}

	response := Normalize(200, map[string][]string{"Content-Type": {"application/javascript"}}, body)
	if !strings.Contains(response.Body, "sha256:") {
		t.Errorf("body = %q, want a digest", response.Body)
	}

	// The digest is stable, so a comparison still detects a change.
	again := Normalize(200, map[string][]string{"Content-Type": {"application/javascript"}}, body)
	if response.Body != again.Body {
		t.Error("a large body must normalise deterministically")
	}
}

// TestNormalizeDropsContentTypeOfEmptyBodies checks the bodiless-answer rule:
// PHP stamps its default_mimetype on a 302/404/204 that returns nothing, Go does
// not, and the bytes are equivalent either way.
func TestNormalizeDropsContentTypeOfEmptyBodies(t *testing.T) {
	response := Normalize(302, map[string][]string{
		"Content-Type": {"text/html; charset=UTF-8"},
		"Location":     {"./"},
	}, nil)

	if _, ok := response.Headers["content-type"]; ok {
		t.Error("an empty body must not carry a content-type into the comparison")
	}
	if "./" != response.Headers["location"] {
		t.Errorf("location = %q, want the redirect target", response.Headers["location"])
	}

	// A body keeps its content type.
	withBody := Normalize(200, map[string][]string{"Content-Type": {"text/plain; charset=utf-8"}}, []byte("Pong"))
	if "text/plain; charset=utf-8" != withBody.Headers["content-type"] {
		t.Errorf("content-type = %q, want it kept for a body", withBody.Headers["content-type"])
	}
}

// TestNormalizeMasksPHPAndGoSocketErrors checks that both wordings of a failed
// connection normalise to the same marker; only the notification code is
// comparable.
func TestNormalizeMasksPHPAndGoSocketErrors(t *testing.T) {
	php := Normalize(200, map[string][]string{"Content-Type": {"application/json"}}, []byte(
		`{"Action":"Login","code":104,"messageAdditional":"Can't connect to host \"tcp://127.0.0.1:1\""}`))
	gateway := Normalize(200, map[string][]string{"Content-Type": {"application/json"}}, []byte(
		`{"Action":"Login","code":104,"messageAdditional":"dial tcp 127.0.0.1:1: connect: connection refused"}`))

	if problems := Compare(php, gateway); 0 < len(problems) {
		t.Errorf("the socket wordings must normalise to the same body: %q", problems)
	}
	if !strings.Contains(php.Body, "SOCKET ERROR") {
		t.Errorf("body = %q, want the socket error masked", php.Body)
	}
}

// TestNormalizeCanonicalisesLang checks that the rl.I18N key order of the Lang
// document does not read as a content difference, and that a real content
// difference is still detected.
func TestNormalizeCanonicalisesLang(t *testing.T) {
	php := []byte("!function(){\"use strict\";\n" +
		`rl.I18N={"LANGS_NAMES":{"en":"English"},"CALDAV":{"ACCEPT":"Accept"}};` + "\n" +
		"rl.relativeTime = {};\n}")
	goBody := []byte("!function(){\"use strict\";\n" +
		`rl.I18N={"CALDAV":{"ACCEPT":"Accept"},"LANGS_NAMES":{"en":"English"}};` + "\n" +
		"rl.relativeTime = {};\n}")

	left := Normalize(200, map[string][]string{"Content-Type": {"application/javascript"}}, php)
	right := Normalize(200, map[string][]string{"Content-Type": {"application/javascript"}}, goBody)

	if problems := Compare(left, right); 0 < len(problems) {
		t.Errorf("the key order must not matter: %q", problems)
	}

	changed := []byte("!function(){\"use strict\";\n" +
		`rl.I18N={"CALDAV":{"ACCEPT":"Accepteren"},"LANGS_NAMES":{"en":"English"}};` + "\n" +
		"rl.relativeTime = {};\n}")
	other := Normalize(200, map[string][]string{"Content-Type": {"application/javascript"}}, changed)
	if problems := Compare(left, other); 0 == len(problems) {
		t.Error("a changed translation must still be detected")
	}
}

// TestFixturePathForHonoursTheOverride checks the SNAPPYMAIL_DIFF_FIXTURE escape
// hatch `make test` uses to compare against a freshly recorded PHP column.
func TestFixturePathForHonoursTheOverride(t *testing.T) {
	moduleRoot := filepath.Join("/", "module")

	if got, want := fixturePathFor(moduleRoot), filepath.Join(moduleRoot, filepath.FromSlash(step33Fixture)); got != want {
		t.Errorf("fixturePathFor() = %q, want %q", got, want)
	}

	t.Setenv(FixtureEnv, ".diff/php-column.json")
	if got, want := fixturePathFor(moduleRoot), filepath.Join(moduleRoot, ".diff", "php-column.json"); got != want {
		t.Errorf("fixturePathFor() = %q, want %q", got, want)
	}

	t.Setenv(FixtureEnv, filepath.Join("/", "tmp", "php.json"))
	if got, want := fixturePathFor(moduleRoot), filepath.Join("/", "tmp", "php.json"); got != want {
		t.Errorf("fixturePathFor() = %q, want the absolute %q", got, want)
	}
}

func TestCompareReportsDifferences(t *testing.T) {
	want := Response{Status: 200, Headers: map[string]string{"cache-control": "private"}, Body: "a"}
	got := Response{Status: 304, Headers: map[string]string{"cache-control": "no-store"}, Body: "b"}

	problems := Compare(want, got)
	if 3 > len(problems) {
		t.Errorf("problems = %q, want status, header and body differences", problems)
	}
	if 0 != len(Compare(want, want)) {
		t.Error("identical responses must not differ")
	}
}

// TestWriteDataTree checks the prepared data folder: a fixed salt, the installed
// marker, the test domain and the plugin folder.
func TestWriteDataTree(t *testing.T) {
	moduleRoot, err := ModuleRoot()
	if nil != err {
		t.Fatalf("resolve module root: %v", err)
	}
	repoRoot := filepath.Dir(moduleRoot)

	dir := t.TempDir()
	options := DataOptions{
		RepoRoot:  repoRoot,
		Endpoints: Endpoints{IMAP: "127.0.0.1:1143", SMTP: "127.0.0.1:1025", Sieve: "127.0.0.1:4190"},
	}
	if err := WriteDataTree(dir, options); nil != err {
		t.Fatalf("WriteDataTree: %v", err)
	}

	for _, name := range []string{
		"INSTALLED",
		"SALT.php",
		filepath.Join("_data_", "_default_", "configs", "application.ini"),
		filepath.Join("_data_", "_default_", "domains", "disabled"),
		filepath.Join("_data_", "_default_", "domains", HarnessDomain+".json"),
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); nil != err {
			t.Errorf("%s is missing: %v", name, err)
		}
	}

	domain, err := os.ReadFile(filepath.Join(dir, "_data_", "_default_", "domains", HarnessDomain+".json"))
	if nil != err {
		t.Fatalf("read the test domain: %v", err)
	}
	for _, want := range []string{`"host": "127.0.0.1"`, `"port": 1143`, `"port": 1025`, `"port": 4190`} {
		if !strings.Contains(string(domain), want) {
			t.Errorf("domain = %s, want %s", domain, want)
		}
	}

	// The plugin folder the PHP backend loads is part of the tree.
	if _, err := os.Stat(filepath.Join(dir, "_data_", "_default_", "plugins",
		HarnessPlugin, "index.php")); nil != err {
		t.Errorf("the plugin sources are missing: %v", err)
	}

	// Two preparations produce the same salt and the same domain configuration.
	again := t.TempDir()
	if err := WriteDataTree(again, options); nil != err {
		t.Fatalf("WriteDataTree: %v", err)
	}
	first, _ := os.ReadFile(filepath.Join(dir, "SALT.php"))
	second, _ := os.ReadFile(filepath.Join(again, "SALT.php"))
	if string(first) != string(second) {
		t.Errorf("SALT.php differs between preparations: %q != %q", first, second)
	}
}
