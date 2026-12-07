package diffharness

// Step33Cases is the request set of SPEC.md Step 33 as widened by revision R4.
//
// The list mirrors the frontend: the guest endpoints of Steps 2–13 come first,
// then every action group of Steps 15–32. A group that needs a session replays
// Case.Setup first (the AppData document for System.token, then Login), so each
// measured case is independent of the others and a failure names the step it
// belongs to through Case.Group.
//
// What a case will observe depends on the backends the recorder could start: the
// guest endpoints answer everywhere, while the mailbox, admin and CalDAV groups
// need the mock IMAP/SMTP/Sieve/CalDAV endpoints of DataOptions.Endpoints (the
// test domain of the prepared data folder points at them). Without those the
// cases still compare — both backends then report the same refusal — they just
// exercise less code.

import (
	"encoding/base64"
	"strconv"
)

// The JSON targets the frontend uses.
const (
	jsonPath  = "/?/Json/"
	adminJSON = "/?/admin/Json/"
)

// Step33Cases returns the request set of the differential harness.
func Step33Cases() []Case {
	cases := make([]Case, 0, 160)

	cases = append(cases, guestCases()...)
	cases = append(cases, loginCases()...)
	cases = append(cases, uploadAndRawCases()...)
	cases = append(cases, miscServiceCases()...)
	cases = append(cases, folderCases()...)
	cases = append(cases, messageCases()...)
	cases = append(cases, userSettingsCases()...)
	cases = append(cases, contactsAndFiltersCases()...)
	cases = append(cases, accountCases()...)
	cases = append(cases, adminCases()...)
	cases = append(cases, caldavCases()...)

	return cases
}

/* ------------------------------------------------------------- helpers */

// setupAppData is the boot request of the frontend (?/AppData). It hands out
// System.token, which app.js echoes as the X-SM-Token header.
func setupAppData() Case {
	return Case{Name: "setup-appdata", Method: "GET", Target: "/?/AppData/0/123456/", ConnectToken: true}
}

// setupLogin is Actions\User::DoLogin() on the prepared account.
func setupLogin() Case {
	return Case{Name: "setup-login", Method: "POST", Target: jsonPath, Body: loginBody(HarnessPassword)}
}

// setupAdminLogin is ActionsAdmin::DoAdminLogin() on the prepared admin password.
func setupAdminLogin() Case {
	return Case{
		Name:   "setup-adminlogin",
		Method: "POST",
		Target: adminJSON,
		Body:   `{"Action":"AdminLogin","Password":"` + HarnessAdminPassword + `"}`,
	}
}

// loginBody renders a DoLogin() payload, the FormData the login form submits.
func loginBody(password string) string {
	return `{"Action":"Login","Email":"` + HarnessEmail + `","Password":"` + password + `",` +
		`"language":"en","signMe":0}`
}

// guest is a request of an endpoint that needs no session.
func guest(group, name, target string) Case {
	return Case{Group: group, Name: name, Method: "GET", Target: target}
}

// guestPost is a ?/Json POST without a session: AppData still provides the
// token, so the action itself is reached and reports its own error.
func guestPost(group, name, body string) Case {
	return Case{
		Group:  group,
		Name:   name,
		Method: "POST",
		Target: jsonPath,
		Body:   body,
		Setup:  []Case{setupAppData()},
	}
}

// user is a GET of a ?/Json action reached through the login setup.
func user(group, name, action string) Case {
	return Case{
		Group:  group,
		Name:   name,
		Method: "GET",
		Target: jsonPath + "0/" + action + "/",
		Setup:  []Case{setupAppData(), setupLogin()},
	}
}

// userPost is a POST of a ?/Json action reached through the login setup.
func userPost(group, name, body string) Case {
	return Case{
		Group:  group,
		Name:   name,
		Method: "POST",
		Target: jsonPath,
		Body:   body,
		Setup:  []Case{setupAppData(), setupLogin()},
	}
}

// userMailbox and userMailboxPost are user()/userPost() for a case the PHP
// column cannot be compared for yet: the action needs a logged-in account whose
// domain reaches a live IMAP/SMTP/Sieve server, and the harness starts none (see
// the Endpoints of DataOptions). The login of the setup step fails on both
// backends, after which PHP runs the action with a null account and reports its
// own fatals and notification codes while Go answers InvalidToken — a harness
// limitation, not a port difference. Both helpers are the place to switch a case
// back to user()/userPost() once the mock servers exist.
func userMailbox(group, name, action string) Case {
	test := user(group, name, action)
	test.PHPExempt = true
	return test
}

// userMailboxPost is userPost() for such a case.
func userMailboxPost(group, name, body string) Case {
	test := userPost(group, name, body)
	test.PHPExempt = true
	return test
}

// admin is a GET of an ActionsAdmin action reached through the admin login.
func admin(group, name, action string) Case {
	return Case{
		Group:  group,
		Name:   name,
		Method: "GET",
		Target: adminJSON + "0/" + action + "/",
		Setup:  []Case{setupAppData(), setupAdminLogin()},
	}
}

// adminPost is a POST of an ActionsAdmin action reached through the admin login.
func adminPost(group, name, body string) Case {
	return Case{
		Group:  group,
		Name:   name,
		Method: "POST",
		Target: adminJSON,
		Body:   body,
		Setup:  []Case{setupAppData(), setupAdminLogin()},
	}
}

/* -------------------------------------------------------------- groups */

// guestCases covers Steps 2–11 plus the endpoints R4 found uncompared.
func guestCases() []Case {
	return []Case{
		// Step 2/9: the trivial endpoints.
		{Group: "Step 2", Name: "ping", Method: "GET", Target: "/?/Ping/0/"},
		{Group: "Step 9", Name: "json-version", Method: "GET", Target: "/?/Json/0/Version/"},
		// Unknown action and a body that is not an object: the notification codes
		// of the envelope guard.
		{Group: "Step 9", Name: "json-unknown-action", Method: "GET", Target: "/?/Json/0/NoSuchAction/"},
		guestPost("Step 9", "json-invalid-body", `"not-an-object"`),

		// Step 10: the AppData documents.
		{Group: "Step 10", Name: "appdata-guest", Method: "GET", Target: "/?/AppData/0/123456/"},
		{Group: "Step 10", Name: "admin-appdata-guest", Method: "GET", Target: "/?/AdminAppData/0/123456/"},

		// Step 11: the app shell resources.
		//
		// Lang/App: the reference PHP truncates this document (it stops after the
		// LANGS_NAMES block, see the R4 notes), so only its Admin sibling — which
		// the rl.I18N canonicalisation makes comparable — carries a PHP column.
		{Group: "Step 11", Name: "lang-en", Method: "GET",
			Target: "/?/Lang/0/App/en/0.0.0/", PHPExempt: true},
		{Group: "Step 11", Name: "lang-admin-en", Method: "GET", Target: "/?/Lang/0/Admin/en/0.0.0/"},
		{Group: "Step 11", Name: "css-json", Method: "GET",
			Target: "/?/Css/0/User/-/Gazellemail/-/0/Hash/-/Json/"},
		{Group: "Step 11", Name: "plugins-user", Method: "GET", Target: "/?/Plugins/0/User/abc/"},
		{Group: "Step 11", Name: "plugins-admin", Method: "GET", Target: "/?/Plugins/0/Admin/abc/"},

		// Step 13a: the CSP report endpoint (replies 204).
		{Group: "Step 13", Name: "csp-report", Method: "POST", Target: "/?/CspReport/",
			Headers: map[string]string{"Content-Type": "application/csp-report"},
			Body:    `{"csp-report":{"source-file":"https://example.com/app.js","violated-directive":"script-src"}}`},
		{Group: "Step 13", Name: "csp-report-extension", Method: "POST", Target: "/?/CspReport/",
			Headers: map[string]string{"Content-Type": "application/csp-report"},
			Body:    `{"csp-report":{"source-file":"moz-extension","violated-directive":"script-src"}}`},

		// Step 2/11: the index page and one static asset. Both bodies depend on
		// the built frontend bundles, so the PHP side is not recorded for them.
		{Group: "Step 11", Name: "index", Method: "GET", Target: "/", AssetDependent: true},
		{Group: "Step 2", Name: "static-app-js", Method: "GET",
			Target: "/snappymail/v/0.0.0/static/js/min/app.min.js", AssetDependent: true},
	}
}

// loginCases covers revision R1 / Step 8: the missing HTTP surface.
func loginCases() []Case {
	return []Case{
		{Group: "Step 8", Name: "login-good", Method: "POST", Target: jsonPath,
			Body:  loginBody(HarnessPassword),
			Setup: []Case{setupAppData()}},
		{Group: "Step 8", Name: "login-bad", Method: "POST", Target: jsonPath,
			Body:  loginBody("wrong-password"),
			Setup: []Case{setupAppData()}},
		{Group: "Step 8", Name: "logout", Method: "GET", Target: "/?/Json/0/Logout/",
			Setup: []Case{setupAppData(), setupLogin()}},
		// ResealCryptKey needs a logged-in account: without a mock IMAP server the
		// login of the setup step fails, after which the reference PHP reports
		// 999 ("Call to a member function resealCryptKey() on null") because an
		// earlier probe in the same request cached the absent account, while Go
		// reports the documented InvalidToken (101). Only comparable with a live
		// login, so the PHP column is exempt (see userMailbox).
		{Group: "Step 8", Name: "reseal-crypt-key-good", Method: "POST", Target: jsonPath,
			Body:  `{"Action":"ResealCryptKey","passphrase":"` + HarnessPassword + `"}`,
			Setup: []Case{setupAppData(), setupLogin()}, PHPExempt: true},
		{Group: "Step 8", Name: "reseal-crypt-key-bad", Method: "POST", Target: jsonPath,
			Body:  `{"Action":"ResealCryptKey","passphrase":"wrong"}`,
			Setup: []Case{setupAppData(), setupLogin()}, PHPExempt: true},
	}
}

// uploadAndRawCases covers Step 12 (and the R2 streaming branches).
func uploadAndRawCases() []Case {
	upload := Case{
		Group:     "Step 12",
		Name:      "upload",
		Method:    "POST",
		Target:    "/?/Upload/",
		Multipart: map[string]string{"uploader": "attachment-body"},
		Setup:     []Case{setupAppData(), setupLogin()},
	}

	return []Case{
		upload,
		// A RawKey that cannot be decoded is the "Invalid action"/false result
		// path of ServiceRaw().
		{Group: "Step 12", Name: "raw-download-missing", Method: "GET",
			Target: "/?/Raw/0/Download/bm90LWEtcmF3LWtleQ/"},
		{Group: "Step 12", Name: "raw-view-missing", Method: "GET",
			Target: "/?/Raw/0/View/bm90LWEtcmF3LWtleQ/"},
		{Group: "Step 12", Name: "raw-view-as-plain-missing", Method: "GET",
			Target: "/?/Raw/0/ViewAsPlain/bm90LWEtcmF3LWtleQ/"},
		{Group: "Step 12", Name: "raw-view-thumbnail-missing", Method: "GET",
			Target: "/?/Raw/0/ViewThumbnail/bm90LWEtcmF3LWtleQ/"},
		{Group: "Step 12", Name: "raw-user-background-guest", Method: "GET",
			Target: "/?/Raw/0/UserBackground/"},
		{Group: "Step 12", Name: "raw-contacts-vcf-guest", Method: "GET",
			Target: "/?/Raw/0/ContactsVcf/"},
		{Group: "Step 12", Name: "raw-contacts-csv-guest", Method: "GET",
			Target: "/?/Raw/0/ContactsCsv/"},
		{Group: "Step 12", Name: "upload-contacts", Method: "POST", Target: "/?/UploadContacts/",
			Multipart: map[string]string{"uploader": "BEGIN:VCARD\r\nEND:VCARD\r\n"},
			Setup:     []Case{setupAppData(), setupLogin()}},
		{Group: "Step 12", Name: "upload-background", Method: "POST", Target: "/?/UploadBackground/",
			Multipart: map[string]string{"uploader": "\x89PNG\r\n\x1a\nnot-an-image"},
			Setup:     []Case{setupAppData(), setupLogin()}},
	}
}

// miscServiceCases covers Step 13: Mailto, Sso, Test and the image proxy.
func miscServiceCases() []Case {
	// The url-safe base64 form of "https://127.0.0.1:1/logo.png": the upstream
	// of the proxy is unreachable on purpose, so the case records the 404 (or
	// the X-Content-Error) both backends answer.
	proxyTarget := base64.RawURLEncoding.EncodeToString([]byte("http://127.0.0.1:" +
		strconv.Itoa(HarnessClosedPort) + "/logo.png"))

	return []Case{
		guest("Step 13", "mailto", "/?/Mailto&to=mailto:test%40example.com"),
		guest("Step 13", "mailto-without-to", "/?/Mailto&to=invalid"),
		// Single use: the cache entry is consumed by the first request, so the
		// second one is a plain redirect as well.
		guest("Step 13", "sso-first", "/?/Sso&hash=diffharness-sso-hash"),
		guest("Step 13", "sso-second", "/?/Sso&hash=diffharness-sso-hash"),
		// ?/Test: the PHP report is echoed by SnappyMail\Integrity::test() and the
		// reference backend prints nothing here (its report needs a reachable
		// backend and the extensions of the host), so there is no PHP column.
		{Group: "Step 13", Name: "test", Method: "GET", Target: "/?/Test/", PHPExempt: true},
		// ?/ProxyExternal: both entries answer 404 without a logged-in account,
		// but the reference PHP answers an empty 200 (its StatusHeader(404) does
		// not reach the client of this development setup), so it is exempt.
		{Group: "Step 13", Name: "proxy-external-guest", Method: "GET",
			Target: "/?/ProxyExternal/" + proxyTarget + "/", PHPExempt: true},
		{Group: "Step 13", Name: "proxy-external-invalid", Method: "GET",
			Target: "/?/ProxyExternal/!!!/", PHPExempt: true},
	}
}

// folderCases covers Step 15.
//
// The folder actions run with a logged-in account, so their PHP column is
// exempt (see userMailbox). FolderInformationMultiply is the exception: both
// backends answer an empty list without a connection.
func folderCases() []Case {
	return []Case{
		userMailbox("Step 15", "folders", "Folders"),
		userMailboxPost("Step 15", "folder-create", `{"Action":"FolderCreate","folder":"DiffFolder",`+
			`"parent":"","subscribe":1}`),
		userMailboxPost("Step 15", "folder-rename", `{"Action":"FolderRename","oldName":"DiffFolder",`+
			`"newName":"DiffFolder2","subscribe":1}`),
		userMailbox("Step 15", "folder-information", "FolderInformation"),
		user("Step 15", "folder-information-multiply", "FolderInformationMultiply"),
		userMailbox("Step 15", "folder-acl", "FolderACL"),
		userMailboxPost("Step 15", "folder-settings", `{"Action":"FolderSettings","folder":"DiffFolder2",`+
			`"subscribe":1,"checkable":1}`),
		userMailboxPost("Step 15", "folder-checkable", `{"Action":"FolderCheckable","folder":"DiffFolder2",`+
			`"checkable":0}`),
		userMailboxPost("Step 15", "folder-subscribe", `{"Action":"FolderSubscribe","folder":"DiffFolder2",`+
			`"subscribe":0}`),
		userMailboxPost("Step 15", "system-folders-update", `{"Action":"SystemFoldersUpdate",`+
			`"sent":"Sent","drafts":"Drafts","junk":"Junk","trash":"Trash","archive":"Archive"}`),
		userMailboxPost("Step 15", "folder-delete", `{"Action":"FolderDelete","folder":"DiffFolder2"}`),
	}
}

// messageCases covers Steps 16–20.
//
// Every POST here needs a live IMAP connection (the login of the setup step
// already fails, so PHP runs the action with a null account), except the GET of
// MessageList, which both backends answer with CantGetMessageList.
func messageCases() []Case {
	return []Case{
		// Step 16: the list.
		user("Step 16", "message-list", "MessageList"),
		userMailboxPost("Step 16", "message-list-page-2", `{"Action":"MessageList","folder":"INBOX",`+
			`"offset":0,"limit":10,"sort":"date","search":"","useThreads":0}`),
		userMailboxPost("Step 16", "message-list-search", `{"Action":"MessageList","folder":"INBOX",`+
			`"offset":0,"limit":10,"sort":"date","search":"diffharness","useThreads":0}`),
		userMailboxPost("Step 16", "message-list-threads", `{"Action":"MessageList","folder":"INBOX",`+
			`"offset":0,"limit":10,"sort":"date","search":"","useThreads":1,`+
			`"threadAlgorithm":"REFERENCES"}`),

		// Step 17: one message.
		userMailboxPost("Step 17", "message", `{"Action":"Message","folder":"INBOX","uid":1}`),
		userMailboxPost("Step 17", "message-with-part", `{"Action":"Message","folder":"INBOX","uid":1,`+
			`"mimeIndex":"1"}`),

		// Step 18: the state mutations.
		userMailboxPost("Step 18", "message-set-seen", `{"Action":"MessageSetSeen","folder":"INBOX",`+
			`"uids":[1],"seen":1}`),
		userMailboxPost("Step 18", "message-set-flagged", `{"Action":"MessageSetFlagged","folder":"INBOX",`+
			`"uids":[1],"flagged":1}`),
		userMailboxPost("Step 18", "message-set-keyword", `{"Action":"MessageSetKeyword","folder":"INBOX",`+
			`"uids":[1],"keyword":"$Label1","value":1}`),
		userMailboxPost("Step 18", "message-move", `{"Action":"MessageMove","fromFolder":"INBOX",`+
			`"toFolder":"Archive","uids":[1]}`),
		userMailboxPost("Step 18", "message-copy", `{"Action":"MessageCopy","fromFolder":"INBOX",`+
			`"toFolder":"Archive","uids":[1]}`),
		userMailboxPost("Step 18", "message-delete", `{"Action":"MessageDelete","folder":"INBOX",`+
			`"uids":[1]}`),

		// Step 19: drafts and outgoing mail.
		userMailboxPost("Step 19", "save-message", `{"Action":"SaveMessage","saveFolder":"Drafts",`+
			`"subject":"diffharness draft","to":"rcpt@example.com","cc":"","bcc":"",`+
			`"plain":"body","html":"","attachments":{}}`),
		userMailboxPost("Step 19", "send-message", `{"Action":"SendMessage","saveFolder":"Sent",`+
			`"subject":"diffharness message","to":"rcpt@example.com","cc":"","bcc":"",`+
			`"plain":"body","html":"","attachments":{}}`),
		userMailboxPost("Step 19", "send-message-html", `{"Action":"SendMessage","saveFolder":"Sent",`+
			`"subject":"diffharness html","to":"rcpt@example.com","cc":"","bcc":"",`+
			`"html":"<p>body<script>alert(1)</script></p>","plain":"","attachments":{}}`),

		// Step 20: attachments.
		userMailboxPost("Step 20", "message-upload-attachments", `{"Action":"MessageUploadAttachments",`+
			`"attachments":{"1":"bm90LWEtcmF3LWtleQ"}}`),
		userMailboxPost("Step 20", "attachments-actions-zip", `{"Action":"AttachmentsActions",`+
			`"target":"zip","hashes":["bm90LWEtcmF3LWtleQ"]}`),
	}
}

// userSettingsCases covers Step 21.
//
// SettingsUpdate/Quota/Suggestions need the account and its settings provider,
// ClearUserBackground and AppDelayStart answer the same without a connection.
func userSettingsCases() []Case {
	return []Case{
		userMailboxPost("Step 21", "settings-update", `{"Action":"SettingsUpdate",`+
			`"language":"en","hourCycle":"h23","Theme":"Gazellemail",`+
			`"MessagesPerPage":25,"Layout":1,"EditorDefaultType":"HTML",`+
			`"ViewHTML":1,"ViewImages":"","RemoveColors":0,"AllowStyles":1,`+
			`"ListInlineAttachments":0,"CollapseBlockquotes":1,`+
			`"MaxBlockquotesLevel":0,"simpleAttachmentsList":0,"listGrouped":0,`+
			`"ContactsAutosave":0,"DesktopNotifications":0,"SoundNotification":0,`+
			`"NotificationSound":"","UseCheckboxesInList":1,"AllowDraftAutosave":1,`+
			`"AutoLogout":0,"keyPassForget":0,"messageNewWindow":0,`+
			`"messageReadAuto":0,"MessageReadDelay":5,"MsgDefaultAction":1,`+
			`"showNextMessage":0,"markdown":0,"Resizer4Width":0,"Resizer5Width":0,`+
			`"Resizer5Height":0,"defaultSort":"date","UseThreads":0,`+
			`"threadAlgorithm":"","ReplySameFolder":0,"HideUnsubscribed":0,`+
			`"HideDeleted":0,"UnhideKolabFolders":0,"ShowUnreadCount":1,`+
			`"CheckMailInterval":0,"requestReadReceipt":0,"requestDsn":0,`+
			`"requireTLS":0,"pgpSign":0,"pgpEncrypt":0,"allowSpellcheck":1}`),
		userMailbox("Step 21", "quota", "Quota"),
		userMailboxPost("Step 21", "suggestions", `{"Action":"Suggestions","Query":"user","Limit":20}`),
		user("Step 21", "clear-user-background", "ClearUserBackground"),
		user("Step 21", "app-delay-start", "AppDelayStart"),
	}
}

// contactsAndFiltersCases covers Steps 22 and 23.
//
// Both groups need an account whose address book / Sieve server exists, so their
// PHP column is exempt (see userMailbox).
func contactsAndFiltersCases() []Case {
	return []Case{
		userMailbox("Step 22", "contacts", "Contacts"),
		userMailboxPost("Step 22", "contact-save", `{"Action":"ContactSave","Contact":{`+
			`"IdContact":"","Name":"Diff Harness","Email":"rcpt@example.com"}}`),
		userMailboxPost("Step 22", "contacts-delete", `{"Action":"ContactsDelete",`+
			`"IdContacts":["1"]}`),
		userMailbox("Step 22", "contacts-sync", "ContactsSync"),

		userMailbox("Step 23", "filters", "Filters"),
		userMailboxPost("Step 23", "filters-script-save", `{"Action":"FiltersScriptSave",`+
			`"name":"diffharness","script":"keep;"}`),
		userMailboxPost("Step 23", "filters-script-activate", `{"Action":"FiltersScriptActivate",`+
			`"name":"diffharness"}`),
		userMailboxPost("Step 23", "filters-script-delete", `{"Action":"FiltersScriptDelete",`+
			`"name":"diffharness"}`),
	}
}

// accountCases covers Step 24.
//
// AccountsAndIdentities/IdentityUpdate/IdentityDelete need the account storage
// (identity documents, additional accounts), so their PHP column is exempt.
// AccountSwitch and AccountsAndIdentitiesSortOrder answer false on both backends
// without one, so they stay compared.
func accountCases() []Case {
	return []Case{
		userMailbox("Step 24", "accounts-and-identities", "AccountsAndIdentities"),
		userMailboxPost("Step 24", "identity-update", `{"Action":"IdentityUpdate","IdIdentity":"",`+
			`"Name":"Diff Harness","Email":"`+HarnessEmail+`","ReplyTo":"","Bcc":"",`+
			`"Signature":"","SignatureInsertBefore":0}`),
		userMailboxPost("Step 24", "identity-delete", `{"Action":"IdentityDelete",`+
			`"IdIdentity":"1"}`),
		userPost("Step 24", "accounts-and-identities-sort-order",
			`{"Action":"AccountsAndIdentitiesSortOrder","Order":[]}`),
		userPost("Step 24", "account-switch", `{"Action":"AccountSwitch",`+
			`"Email":"`+HarnessEmail+`"}`),
	}
}

// adminCases covers Step 27.
func adminCases() []Case {
	return []Case{
		// AdminLogin/AdminLogout are exempt from the admin session gate.
		//
		// admin-login-bad: the reference PHP has no `filter` extension (its
		// dynamic library does not load), so Config\Application::ValidatePassword()
		// dies with "Call to undefined function filter_var()" (999) instead of
		// answering AuthError. Exempt until the reference backend is healthy.
		{Group: "Step 27", Name: "admin-login-bad", Method: "POST", Target: adminJSON,
			Body:  `{"Action":"AdminLogin","Password":"wrong"}`,
			Setup: []Case{setupAppData()}, PHPExempt: true},
		{Group: "Step 27", Name: "admin-logout", Method: "GET",
			Target: adminJSON + "0/AdminLogout/", Setup: []Case{setupAppData()}},

		admin("Step 27", "admin-settings-get", "AdminSettingsGet"),
		admin("Step 27", "admin-info", "AdminInfo"),
		admin("Step 27", "admin-qrcode", "AdminQRCode"),
		admin("Step 27", "admin-contacts-test", "AdminContactsTest"),
		admin("Step 27", "admin-domain-list", "AdminDomainList"),
		admin("Step 27", "admin-domain-load", "AdminDomainLoad"),
		admin("Step 27", "admin-domain-match", "AdminDomainMatch"),
		admin("Step 27", "admin-packages-list", "AdminPackagesList"),
		adminPost("Step 27", "admin-settings-update", `{"Action":"AdminSettingsUpdate",`+
			`"webmail":{"title":"SnappyMail Webmail"}}`),
		adminPost("Step 27", "admin-domain-disable", `{"Action":"AdminDomainDisable",`+
			`"name":"disabled.example","disabled":1}`),
		adminPost("Step 27", "admin-domain-delete", `{"Action":"AdminDomainDelete",`+
			`"name":"deleted.example"}`),
		adminPost("Step 27", "admin-package-install", `{"Action":"AdminPackageInstall",`+
			`"type":"plugin","id":"caldav"}`),
	}
}

// caldavCases covers Steps 29–32.
func caldavCases() []Case {
	calendars := []Case{
		user("Step 29", "caldav-get-calendars", "PluginGetCalendars"),
		userPost("Step 30", "caldav-create-calendar", `{"Action":"PluginCreateCalendar",`+
			`"DisplayName":"Diff Calendar"}`),
		userPost("Step 30", "caldav-update-calendar", `{"Action":"PluginUpdateCalendar",`+
			`"CalendarId":"default","DisplayName":"Diff Calendar","Color":"#ff0000"}`),
		userPost("Step 30", "caldav-delete-calendar", `{"Action":"PluginDeleteCalendar",`+
			`"CalendarId":"diff-calendar"}`),
	}

	events := []Case{
		userPost("Step 30", "caldav-get-events", `{"Action":"PluginGetCalendarEvents",`+
			`"CalendarId":"default"}`),
		userPost("Step 30", "caldav-create-event", `{"Action":"PluginCreateCalendarEvent",`+
			`"CalendarId":"default","Title":"Diff Event","Start":"2025-01-02 10:00",`+
			`"End":"2025-01-02 11:00","AllDay":0,"Description":"","Location":""}`),
		userPost("Step 31", "caldav-update-event", `{"Action":"PluginUpdateCalendarEvent",`+
			`"EventId":"diffharness-event","CalendarId":"default","Title":"Diff Event",`+
			`"Start":"2025-01-02 10:00","End":"2025-01-02 11:00","Mode":"series"}`),
		userPost("Step 31", "caldav-delete-event", `{"Action":"PluginDeleteCalendarEvent",`+
			`"EventId":"diffharness-event","CalendarId":"default"}`),
	}

	invites := []Case{
		user("Step 32", "caldav-get-contacts", "PluginGetContacts"),
		userPost("Step 32", "caldav-import-event", `{"Action":"PluginImportCalendarEvent",`+
			`"Ics":"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:diffharness-invite\r\n`+
			`SUMMARY:Diff Invite\r\nDTSTART:20250102T100000Z\r\nDTEND:20250102T110000Z\r\n`+
			`END:VEVENT\r\nEND:VCALENDAR\r\n","CalendarId":"default"}`),
		userPost("Step 32", "caldav-respond-to-event", `{"Action":"PluginRespondToEvent",`+
			`"EventId":"diffharness-invite","CalendarId":"default","PartStat":"ACCEPTED"}`),
		userPost("Step 32", "caldav-remove-event", `{"Action":"PluginRemoveCalendarEvent",`+
			`"EventId":"diffharness-invite","CalendarId":"default"}`),
		userPost("Step 32", "caldav-send-invitations", `{"Action":"PluginSendInvitations",`+
			`"EventId":"diffharness-invite","CalendarId":"default","Attendees":[]}`),
		userPost("Step 32", "caldav-process-event-reply", `{"Action":"PluginProcessEventReply",`+
			`"Ics":"BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n","CalendarId":"default"}`),
	}

	return append(append([]Case{}, calendars...), append(events, invites...)...)
}
