package httpx

// The browser level cache helpers of \MailSo\Base\Http: the ETag check/set,
// the Last-Modified check/set and ServerUseCache().
//
// PHP answers a conditional request by writing the status and calling exit();
// the Go port reports "the request was already answered" instead, so the
// caller can stop before writing a body. The observable response (status and
// headers) is the same.

import (
	"net/http"
	"strings"
	"time"
)

// ExpiresUTC is the "Expires" layout of ServerUseCache() and the image proxy:
// gmdate('D, j M Y H:i:s', $time) . ' UTC' (day of month without a leading
// zero, which is why the http.TimeFormat layout cannot be reused).
const expiresUTCFormat = "Mon, 2 Jan 2006 15:04:05"

// ExpiresUTC renders t with the " UTC" suffix PHP appends to gmdate().
func ExpiresUTC(t time.Time) string {
	return t.UTC().Format(expiresUTCFormat) + " UTC"
}

// CheckETag is \MailSo\Base\Http::checkETag().
//
// A matching If-None-Match answers 304, an If-Match without the ETag answers
// 412 (PHP compares substrings, so a weak validator "W/\"<etag>\"" matches as
// well). It reports whether the request was answered and the caller has to
// stop.
func CheckETag(w http.ResponseWriter, r *http.Request, etag string) bool {
	if "" == etag || nil == r {
		return false
	}

	if ifNoneMatch := GetHeader(r, "If-None-Match"); "" != ifNoneMatch &&
		strings.Contains(ifNoneMatch, etag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}

	if ifMatch := GetHeader(r, "If-Match"); "" != ifMatch && !strings.Contains(ifMatch, etag) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return true
	}

	return false
}

// SetETag is \MailSo\Base\Http::setETag(): check first (a matching
// If-None-Match still answers 304), then send the quoted ETag.
func SetETag(w http.ResponseWriter, r *http.Request, etag string) bool {
	if CheckETag(w, r, etag) {
		return true
	}

	w.Header().Set("ETag", `"`+etag+`"`)
	return false
}

// CheckLastModified is \MailSo\Base\Http::checkLastModified().
func CheckLastModified(w http.ResponseWriter, r *http.Request, mtime int64) bool {
	if nil == r {
		return false
	}

	if since := GetHeader(r, "If-Modified-Since"); "" != since {
		if modified, err := http.ParseTime(since); nil == err &&
			mtime <= modified.Unix() {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	}

	if since := GetHeader(r, "If-Unmodified-Since"); "" != since {
		if modified, err := http.ParseTime(since); nil == err &&
			mtime > modified.Unix() {
			w.WriteHeader(http.StatusPreconditionFailed)
			return true
		}
	}

	return false
}

// SetLastModified is \MailSo\Base\Http::setLastModified().
func SetLastModified(w http.ResponseWriter, r *http.Request, mtime int64) bool {
	if CheckLastModified(w, r, mtime) {
		return true
	}

	w.Header().Set("Last-Modified",
		time.Unix(mtime, 0).UTC().Format(http.TimeFormat))
	return false
}

// UseCache is \MailSo\Base\Http::ServerUseCache().
//
// It sets the browser cache headers and validates the validators in the same
// order PHP does (Cache-Control first, so a 304 still carries it), and reports
// whether the request was answered with 304/412.
func UseCache(w http.ResponseWriter, r *http.Request, etag string, lastModified int64, expiresSeconds int) bool {
	w.Header().Set("Cache-Control", "private")

	if 0 != expiresSeconds {
		w.Header().Set("Expires", ExpiresUTC(time.Now().Add(time.Duration(expiresSeconds)*time.Second)))
	}

	if "" != etag && SetETag(w, r, etag) {
		return true
	}

	if 0 != lastModified && SetLastModified(w, r, lastModified) {
		return true
	}

	return false
}
