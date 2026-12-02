package service

// Tests of step 33: the Actions::etag()/cacheByKey()/verifyCacheByKey() browser
// cache of the Css/Lang/Plugins endpoints.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xi0/snappymail/go-backend/internal/storage"
	"github.com/xi0/snappymail/go-backend/internal/web"
)

// conditional replays a request with the ETag of the first response and reports
// the status and the ETag.
func conditional(t *testing.T, call func(http.ResponseWriter, *http.Request) bool, target string) (string, int) {
	t.Helper()

	first := httptest.NewRecorder()
	if !call(first, httptest.NewRequest(http.MethodGet, target, nil)) {
		t.Fatalf("%s: first request must be handled", target)
	}
	etag := first.Header().Get("ETag")
	if "" == etag {
		t.Fatalf("%s: no ETag on the first response", target)
	}
	if got := first.Header().Get("Cache-Control"); "private" != got {
		t.Errorf("%s: Cache-Control = %q, want private", target, got)
	}

	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("If-None-Match", etag)
	second := httptest.NewRecorder()
	call(second, request)

	return etag, second.Code
}

func TestLangConditionalRequest(t *testing.T) {
	fixture := newFixture(t)
	route := &web.Route{Paths: []string{"Lang", "0", "App", "en", "0.0.0"}}

	etag, status := conditional(t, func(w http.ResponseWriter, r *http.Request) bool {
		return fixture.appData.Lang(w, r, route)
	}, "/?/Lang/0/App/en/0.0.0/")

	if http.StatusNotModified != status {
		t.Errorf("If-None-Match status = %d, want 304", status)
	}

	// The ETag is md5(md5(LangCache) + cache.index + APP_VERSION), the PHP
	// Actions::etag($key) value of ServiceLang().
	cacheFile := storage.LangCacheKey("en", false, "", testVersion)
	want := `"` + md5Hex(md5Hex(cacheFile)+"v1"+testVersion) + `"`
	if want != etag {
		t.Errorf("ETag = %s, want %s", etag, want)
	}
}

func TestPluginsConditionalRequest(t *testing.T) {
	fixture := newFixture(t)
	route := &web.Route{Paths: []string{"Plugins", "0", "User", "abc"}}

	_, status := conditional(t, func(w http.ResponseWriter, r *http.Request) bool {
		return fixture.appData.Plugins(w, r, route)
	}, "/?/Plugins/0/User/abc/")

	if http.StatusNotModified != status {
		t.Errorf("If-None-Match status = %d, want 304", status)
	}
}

func TestCssConditionalRequest(t *testing.T) {
	fixture := newFixture(t)
	route := &web.Route{Paths: []string{
		"Css", "0", "User", "-", "Gazellemail", "-", "0", "Hash", "-", "Json",
	}}

	_, status := conditional(t, func(w http.ResponseWriter, r *http.Request) bool {
		return fixture.appData.Css(w, r, route)
	}, "/?/Css/0/User/-/Gazellemail/-/0/Hash/-/Json/")

	if http.StatusNotModified != status {
		t.Errorf("If-None-Match status = %d, want 304", status)
	}
}

func TestConditionalRequestIfMatchMismatch(t *testing.T) {
	fixture := newFixture(t)
	route := &web.Route{Paths: []string{"Lang", "0", "App", "en", "0.0.0"}}

	request := httptest.NewRequest(http.MethodGet, "/?/Lang/0/App/en/0.0.0/", nil)
	request.Header.Set("If-Match", `"other"`)

	recorder := httptest.NewRecorder()
	fixture.appData.Lang(recorder, request, route)

	if http.StatusPreconditionFailed != recorder.Code {
		t.Errorf("If-Match mismatch = %d, want 412", recorder.Code)
	}
}

func TestHttpCacheDisabledSendsNoStore(t *testing.T) {
	fixture := newFixture(t)
	fixture.config.Set("cache", "http", false)

	route := &web.Route{Paths: []string{"Lang", "0", "App", "en", "0.0.0"}}
	recorder := httptest.NewRecorder()
	fixture.appData.Lang(recorder, httptest.NewRequest(http.MethodGet, "/?/Lang/0/App/en/", nil), route)

	if got := recorder.Header().Get("Cache-Control"); "no-store" != got {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := recorder.Header().Get("ETag"); "" != got {
		t.Errorf("ETag = %q, want nothing when the browser cache is off", got)
	}
	if "" == recorder.Body.String() {
		t.Error("the body must still be served")
	}
}

func TestRawUserBackgroundConditionalRequest(t *testing.T) {
	fixture := newTransferFixture(t)
	fixture.config.Set("webmail", "allow_user_background", true)
	recorder := httptest.NewRecorder()
	fixture.appData.UploadBackground(recorder, uploadRequest(t, "bg.png",
		[]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x01, 0x02}),
		&web.Route{Paths: []string{"UploadBackground", "0"}})

	const rawKey = "background"
	etag := `"` + fixture.appData.etag(rawKey) + `"`

	request := httptest.NewRequest(http.MethodGet, "/?/Raw/0/UserBackground/"+rawKey+"/", nil)
	request.Header.Set("If-None-Match", etag)

	recorder = httptest.NewRecorder()
	if !fixture.appData.Raw(recorder, request, &web.Route{
		Paths: []string{"Raw", "0", "UserBackground", rawKey},
	}) {
		t.Fatal("Raw must report the request as handled")
	}

	if http.StatusNotModified != recorder.Code {
		t.Errorf("status = %d, want 304", recorder.Code)
	}
	if 0 != recorder.Body.Len() {
		t.Errorf("body = %q, want nothing on a 304", recorder.Body.String())
	}
}
