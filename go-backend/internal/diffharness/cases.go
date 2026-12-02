package diffharness

// Step33Cases is the request set of SPEC.md Step 33: the endpoints exercised by
// Steps 9–13 and 27 that do not need a live IMAP/SMTP/Sieve/CalDAV server. The
// mailbox-backed actions of Steps 14–32 need those servers and are covered by
// their own package tests instead.
func Step33Cases() []Case {
	return []Case{
		// Step 2/9: the trivial endpoints.
		{Name: "ping", Method: "GET", Target: "/?/Ping/0/"},
		{Name: "json-version", Method: "GET", Target: "/?/Json/0/Version/"},

		// Step 10: the AppData documents.
		{Name: "appdata-guest", Method: "GET", Target: "/?/AppData/0/123456/"},
		{Name: "admin-appdata-guest", Method: "GET", Target: "/?/AdminAppData/0/123456/"},

		// Step 11: the app shell resources.
		{Name: "lang-en", Method: "GET", Target: "/?/Lang/0/App/en/0.0.0/"},
		{Name: "css-json", Method: "GET",
			Target: "/?/Css/0/User/-/Gazellemail/-/0/Hash/-/Json/"},
		{Name: "plugins-user", Method: "GET", Target: "/?/Plugins/0/User/abc/"},

		// Step 13a: the CSP report endpoint (replies 204).
		{Name: "csp-report", Method: "POST", Target: "/?/CspReport/",
			Headers: map[string]string{"Content-Type": "application/csp-report"},
			Body:    `{"csp-report":{"source-file":"https://example.com/app.js","violated-directive":"script-src"}}`},

		// Step 2/11: the index page and one static asset. Both bodies depend on
		// the built frontend bundles, so the PHP side is not recorded for them.
		{Name: "index", Method: "GET", Target: "/", AssetDependent: true},
		{Name: "static-app-js", Method: "GET",
			Target: "/snappymail/v/0.0.0/static/js/min/app.min.js", AssetDependent: true},
	}
}
