package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckETag(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		status     int
		handled    bool
		wantHeader string
	}{
		{name: "no condition", status: 200, handled: false},
		{name: "if-none-match hit", headers: map[string]string{"If-None-Match": `"abc"`},
			status: http.StatusNotModified, handled: true},
		{name: "weak if-none-match hit", headers: map[string]string{"If-None-Match": `W/"abc"`},
			status: http.StatusNotModified, handled: true},
		{name: "if-none-match list hit", headers: map[string]string{"If-None-Match": `"x", "abc"`},
			status: http.StatusNotModified, handled: true},
		{name: "if-none-match miss", headers: map[string]string{"If-None-Match": `"x"`},
			status: 200, handled: false},
		{name: "if-match hit", headers: map[string]string{"If-Match": `"abc"`},
			status: 200, handled: false},
		{name: "if-match miss", headers: map[string]string{"If-Match": `"x"`},
			status: http.StatusPreconditionFailed, handled: true},
	}

	for _, test := range tests {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		for name, value := range test.headers {
			request.Header.Set(name, value)
		}

		recorder := httptest.NewRecorder()
		handled := CheckETag(recorder, request, "abc")
		if handled != test.handled {
			t.Errorf("%s: handled = %v, want %v", test.name, handled, test.handled)
		}
		if recorder.Code != test.status {
			t.Errorf("%s: status = %d, want %d", test.name, recorder.Code, test.status)
		}
	}
}

func TestCheckETagEmptyIsANoOp(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-None-Match", `"abc"`)

	recorder := httptest.NewRecorder()
	if CheckETag(recorder, request, "") {
		t.Error("an empty ETag must not answer the request")
	}
}

func TestSetETagQuotesTheValue(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)

	if SetETag(recorder, request, "abc") {
		t.Fatal("a request without conditions must not be answered")
	}
	if got := recorder.Header().Get("ETag"); `"abc"` != got {
		t.Errorf("ETag = %q, want %q", got, `"abc"`)
	}
}

func TestSetETagStillValidates(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-None-Match", `"abc"`)

	if !SetETag(recorder, request, "abc") {
		t.Fatal("setETag must check the validators first")
	}
	if http.StatusNotModified != recorder.Code {
		t.Errorf("status = %d, want 304", recorder.Code)
	}
}

func TestUseCacheHeaders(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)

	if UseCache(recorder, request, "abc", 0, 3600) {
		t.Fatal("a request without conditions must not be answered")
	}

	header := recorder.Header()
	if got := header.Get("Cache-Control"); "private" != got {
		t.Errorf("Cache-Control = %q, want private", got)
	}
	if got := header.Get("ETag"); `"abc"` != got {
		t.Errorf("ETag = %q", got)
	}
	expires := header.Get("Expires")
	if !strings.HasSuffix(expires, " UTC") {
		t.Errorf("Expires = %q, want a … UTC date", expires)
	}
	if _, err := time.Parse(expiresUTCFormat+" UTC", expires); nil != err {
		t.Errorf("Expires = %q is not the PHP gmdate shape: %v", expires, err)
	}
}

func TestUseCacheAnswers304WithCacheControl(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-None-Match", `"abc"`)

	if !UseCache(recorder, request, "abc", 0, 3600) {
		t.Fatal("a matching If-None-Match must answer 304")
	}
	if http.StatusNotModified != recorder.Code {
		t.Errorf("status = %d, want 304", recorder.Code)
	}
	// PHP sets Cache-Control before it validates the ETag, so it is present
	// on the 304 as well.
	if got := recorder.Header().Get("Cache-Control"); "private" != got {
		t.Errorf("Cache-Control = %q, want private on the 304", got)
	}
}

func TestUseCacheWithoutExpires(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)

	UseCache(recorder, request, "", 0, 0)

	if got := recorder.Header().Get("Expires"); "" != got {
		t.Errorf("Expires = %q, want nothing", got)
	}
	if got := recorder.Header().Get("ETag"); "" != got {
		t.Errorf("ETag = %q, want nothing", got)
	}
}

func TestLastModified(t *testing.T) {
	mtime := time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC).Unix()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if SetLastModified(recorder, request, mtime) {
		t.Fatal("a request without conditions must not be answered")
	}
	if got, want := recorder.Header().Get("Last-Modified"), "Tue, 02 Jan 2024 03:04:05 GMT"; got != want {
		t.Errorf("Last-Modified = %q, want %q", got, want)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-Modified-Since", "Tue, 02 Jan 2024 03:04:05 GMT")
	if !CheckLastModified(httptest.NewRecorder(), request, mtime) {
		t.Error("If-Modified-Since must answer 304")
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("If-Unmodified-Since", "Mon, 01 Jan 2024 00:00:00 GMT")
	recorder = httptest.NewRecorder()
	if !CheckLastModified(recorder, request, mtime) {
		t.Error("If-Unmodified-Since must answer 412")
	}
	if http.StatusPreconditionFailed != recorder.Code {
		t.Errorf("status = %d, want 412", recorder.Code)
	}
}
