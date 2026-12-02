package service

// Actions::etag(), Actions::cacheByKey() and Actions::verifyCacheByKey(): the
// browser level cache handling of the endpoints that stream a stable body
// (?/Css, ?/Lang, ?/Plugins, ?/Raw and ?/ProxyExternal).
//
// The key is the same string PHP hashes: the cache file name (Lang/Plugins),
// the CSS cache name plus the Json flag, the RawKey, or the encoded proxy URL.
// The ETag is therefore identical to the PHP backend's for the same input.

import (
	"net/http"

	"github.com/xi0/snappymail/go-backend/internal/httpx"
)

// httpCacheEnabled is the "$sKey && cache.enable && cache.http" gate of
// Actions::verifyCacheByKey()/cacheByKey(). An empty key, or either switch
// turned off, disables the browser cache (cacheByKey() then sends no-store,
// exactly like Http::ServerNoCache()).
func (a *AppData) httpCacheEnabled(key string) bool {
	if "" == key {
		return false
	}

	config := a.config()
	return config.GetBool("cache", "enable", true) && config.GetBool("cache", "http", true)
}

// verifyCacheByKey is Actions::verifyCacheByKey(): answer a conditional request
// with 304/412 and report whether the caller has to stop.
func (a *AppData) verifyCacheByKey(w http.ResponseWriter, r *http.Request, key string) bool {
	if !a.httpCacheEnabled(key) {
		return false
	}

	return httpx.CheckETag(w, r, a.etag(key))
}

// cacheByKey is Actions::cacheByKey(): announce the browser cache headers
// (Cache-Control/Expires/ETag) or send no-store when the cache is disabled. It
// reports whether the request was answered with 304/412.
func (a *AppData) cacheByKey(w http.ResponseWriter, r *http.Request, key string) bool {
	if !a.httpCacheEnabled(key) {
		httpx.NoStore(w)
		return false
	}

	return httpx.UseCache(w, r, a.etag(key), 0,
		a.config().GetInt("cache", "http_expires", 3600))
}

// cacheKeyMD5 is PHP's \md5($sCacheFileName) of the Lang/Plugins/Css endpoints.
func cacheKeyMD5(key string) string { return md5Hex(key) }

// jsonFlag is the "($bJson ? 1 : 0)" suffix ServiceCss() appends to its cache
// key, so the CSS and the Json response of the same theme get distinct ETags.
func jsonFlag(asJSON bool) string {
	if asJSON {
		return "1"
	}
	return "0"
}
