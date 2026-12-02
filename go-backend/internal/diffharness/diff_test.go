package diffharness

// The `make diff-test` half of SPEC.md Step 33: replay the recorded request set
// against the current Go binary and compare the normalised responses.
//
// The first run bootstraps testdata/step33/fixtures.json with the Go
// responses; `make diff-record` re-records it and adds the PHP side when a PHP
// backend is reachable.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const step33Fixture = "testdata/step33/fixtures.json"

func TestStep33Fixtures(t *testing.T) {
	moduleRoot, err := ModuleRoot()
	if nil != err {
		t.Fatalf("resolve module root: %v", err)
	}

	repoRoot := filepath.Dir(moduleRoot)
	fixturePath := filepath.Join(moduleRoot, filepath.FromSlash(step33Fixture))

	// A deterministic install tree: the built frontend bundles are not part of
	// the repository (see install.go).
	treeRoot, cleanupTree, err := PrepareInstallTree(repoRoot)
	if nil != err {
		t.Fatalf("prepare install tree: %v", err)
	}
	defer cleanupTree()

	fixture, err := LoadFixture(fixturePath)
	bootstrap := false
	if nil != err {
		if !os.IsNotExist(err) {
			t.Fatalf("load %s: %v", fixturePath, err)
		}
		bootstrap = true
		fixture = &Fixture{
			GeneratedBy: "go test (bootstrap; run `make diff-record` to add the PHP side)",
			Cases:       make([]Record, 0, len(Step33Cases())),
		}
		for _, test := range Step33Cases() {
			fixture.Cases = append(fixture.Cases, Record{Case: test})
		}
	}

	backend, err := StartGo(moduleRoot, treeRoot, t.TempDir())
	if nil != err {
		t.Fatalf("start go-backend: %v", err)
	}
	defer backend.Stop()

	got, err := Replay(backend.URL, fixture.Requests())
	if nil != err {
		t.Fatalf("replay: %v", err)
	}

	for index := range fixture.Cases {
		record := &fixture.Cases[index]
		current := got[index]

		if nil == record.Go {
			record.Go = &current
			continue
		}

		if problems := Compare(*record.Go, current); 0 < len(problems) {
			t.Errorf("%s: the Go response changed:", record.Case.Name)
			for _, problem := range problems {
				t.Errorf("  %s", problem)
			}
		}

		// When the fixture carries a PHP response (recorded by
		// `make diff-record` against a real PHP backend), the Go backend must
		// match it as well.
		if nil != record.PHP {
			if problems := Compare(*record.PHP, current); 0 < len(problems) {
				t.Errorf("%s: the Go response differs from PHP:", record.Case.Name)
				for _, problem := range problems {
					t.Errorf("  %s", problem)
				}
			}
		}
	}

	if bootstrap {
		if err := SaveFixture(fixturePath, fixture); nil != err {
			t.Fatalf("save %s: %v", fixturePath, err)
		}
		t.Logf("recorded the Go golden responses in %s", fixturePath)
	}
}

func TestNormalizeMasksVolatileValues(t *testing.T) {
	body := []byte(`{"Action":"Version","Result":true,"epoch":1699999999,` +
		`"System":{"token":"0-0123456789abcdef0123456789abcdef01234567"}}`)

	md5Etag := `"` + "0123456789abcdef0123456789abcdef" + `"`

	response := Normalize(200, map[string][]string{
		"Content-Type": {"application/json; charset=utf-8"},
		"Expires":      {"Mon, 1 Jan 2024 00:00:00 UTC"},
		"Set-Cookie":   {"smsession=secret"},
		"ETag":         {md5Etag},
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
	if md5Etag != response.Headers["etag"] {
		t.Errorf("etag = %q, want the deterministic md5 value", response.Headers["etag"])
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
