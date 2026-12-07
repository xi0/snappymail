# Go backend

This is the Go backend intende to replace the PHP backend.

## Goal

The Go backend should serve the same endpoints with identical responses as the traditional PHP backend.
It should also serve static assets, so that the entire application is available through this backend.
Responses do not need to be byte-identical if the semantics of the responses are identical.
Files not consumed by the frontend should not be available. External dependencies should be pulled in as
needed. Plugins are enabled at build time and for now, only the "caldav" plugin should be available and
enabled for the Go backend.

### Operating mode: drop-in replacement

The Go binary runs against an **existing SnappyMail installation tree** and is meant to be able to run
side by side with the PHP backend (different port) against the *same* files:

* configuration, domain configs, storage, cache and plugins are read/written in the **existing data folder
  layout** (`data/_data_/_default_/…`, see [Data compatibility](#data-compatibility)), so an operator can
  point either backend at the same folder and see the same accounts, settings and mail;
* static assets, themes, localization and view templates are served **from the on-disk tree**
  (`snappymail/v/<APP_VERSION>/…`), so the existing JS/CSS build pipeline (`gulp`/`rollup`) stays the single
  source of truth for frontend assets;
* encrypted blobs (cookies, stored passwords, SSO hashes) stay interchangeable with PHP (same
  `SnappyMail\Crypt` format), because both backends may serve the same browser session during a migration.

Consequences: no asset embedding, no database of our own, and every format PHP reads or writes is a
compatibility contract that must be implemented (and tested) rather than redesigned.

## Code organization

### Layout

```
go-backend/
├── main.go                     # flags, wiring, http.Server lifecycle, graceful shutdown
├── go.mod / go.sum
├── Makefile                    # build / build-release / test / diff-test (see Implementation steps)
├── SPEC.md
└── internal/
    ├── appctx/                 # App + per-request Action context (mirrors RainLoop\Api + RainLoop\Actions)
    ├── logx/                   # Logger with logs.* config (levels, filename patterns, auth log, syslog)
    ├── config/                 # application.ini: typed defaults, load/save, env replacement, migrations
    ├── domain/                 # domain model + provider (.json/.ini/.alias/disabled/_wildcard_)
    ├── account/                # Account/MainAccount/AdditionalAccount + token (de)serialization
    ├── auth/                   # login flow, SSO, sign-me, session/connection/CSRF tokens
    ├── cryptox/                # Crypt-compatible ciphertext, cookies, URL-safe base64, HMAC, TOTP
    ├── storage/                # file storage layout, settings provider, files provider, cache + GC
    ├── imapclient/             # IMAP transport, settings, SASL, capability negotiation
    ├── smtpclient/             # SMTP transport, settings, login, DATA
    ├── sieveclient/            # ManageSieve transport + script CRUD
    ├── mail/                   # MailClient: folders, list, message, flags, move/copy, save/send, quota
    ├── mime/                   # MIME parse/build, header codec, attachments, encodings, TNEF hook
    ├── message/                # Folder/Message/Identity JSON models with MailSo-identical field names
    ├── pgp/                    # OpenPGP (go-crypto) + GnuPG binary shim
    ├── smime/                  # S/MIME via PKCS#7
    ├── contacts/               # sqlite address book (contacts, groups, sync data), vCard/CSV
    ├── suggestions/            # address-book recipient suggestions (+ plugin drivers)
    ├── l10n/                   # langs.json + {user,admin,static}.json merge, plugin langs
    ├── themes/                 # theme discovery + CSS assembly (styles.css/less, @custom/@nextcloud)
    ├── plugin/                 # plugin API surface (hooks, assets, templates, langs, JSON actions) + registry
    ├── plugins/caldav/         # port of plugins/caldav (the only build-time plugin)
    ├── handler/                # Do* JSON actions, one file per PHP Actions trait
    ├── service/                # non-JSON endpoints (AppData, Lang, Css, Plugins, Raw, Upload*, Ping, …)
    ├── pages/                  # Index.html / Error.html rendering (templates + boot CSS/JS + language)
    ├── web/                    # router, middleware, static whitelist, response helpers
    └── httpx/                  # query-path parsing, client IP, content-disposition, ETag/expiry helpers
```

Rationale: one Go package per PHP namespace *file group*, so each implementation step has an obvious
"port this PHP file into that package" mapping and no package grows into a second monolith.

### Mapping from PHP

| PHP | Go package | Notes |
| --- | --- | --- |
| `RainLoop\Api` (`app/libraries/RainLoop/Api.php`) | `appctx` | singleton config/actions/logger/CSP |
| `RainLoop\Actions` + `RainLoop\Actions\*` traits | `handler`, `appctx` | one Go file per trait (`handler/folders.go`, `handler/messages.go`, …) |
| `RainLoop\Service` + `RainLoop\ServiceActions` | `web`, `service`, `pages` | routing, endpoints, index page |
| `RainLoop\Config\*` | `config` | `application.ini` only (plugin config → `plugin`) |
| `RainLoop\Model\*` | `account`, `domain`, `message` | JSON field names are part of the contract |
| `RainLoop\Providers\*` | `storage`, `contacts`, `suggestions`, `domain` | file/sqlite storage, identity-of-format |
| `RainLoop\Plugins\*` | `plugin` | `AbstractPlugin` → `plugin.Plugin` interface |
| `RainLoop\Utils`, `RainLoop\Notifications`, `RainLoop\Enumerations\*` | `httpx`, `appctx` | tokens, JSON envelope, notification codes, Capa/Layout/SignMeType constants |
| `MailSo\Base`, `MailSo\Net` | `httpx`, `cryptox`, `imapclient`, `smtpclient` | HTTP helpers, network login, SASL |
| `MailSo\Imap`, `MailSo\Mail`, `MailSo\Mime` | `imapclient`, `mail`, `mime`, `message` | command layer, mail client, MIME |
| `MailSo\Sieve` | `sieveclient` | |
| `SnappyMail\*` (`crypt`, `cookies`, `l10n`, `repo`, `image`, `mimetype`, `totp`, `qrcode`, `dns`, `idn`, `hibp`, `uuid`, `sasl`, `pgp`, `smime`, `dav` (CalDAV client), `http`, `file`) | `cryptox`, `l10n`, `mail`, `pgp`, `smime`, `plugins/caldav` | only what the enabled feature set needs |
| `Sabre\*`, `OAuth2\*`, `TNEFDecoder`, `lessphp` | — | see [External dependencies](#external-dependencies) for replacements |
| `plugins/caldav/index.php` (~3.0k lines) | `plugins/caldav` | split over four implementation steps |

### Routing and URL compatibility

The PHP router does **not** use real paths: everything is derived from the query string. `Service::RunResult()`
takes `QUERY_STRING` up to the first `&`, trims ` /`, then appends each element of `$_GET['q'][]` joined with
`/`, and splits the result on `/` into a path vector. A segment may carry an `@` suffix
(`Service<Name>@<extra>`), the first element selects the handler, and `index`/empty means "serve the app".

Go must reproduce that exactly (plus `PATH_INFO`-style `/index.php/...` requests, which Apache currently
rewrites into the query string):

| Request | PHP handler | Go package |
| --- | --- | --- |
| `GET /` or `GET /?/` or `GET /?/index/…` | index page | `pages` |
| `GET /?/AppData/0/<rand>/` | `ServiceAppData` | `service` |
| `GET /?/AdminAppData/0/<rand>/` | `ServiceAdminAppData` | `service` |
| `POST /?/Json/&q[]=/0/` (`Action` in the JSON body) or `GET /?/Json/&q[]=/0/<Action>/&q[]=/<RawKey>/` | `ServiceJson` | `handler` |
| `GET /?/Lang/0/{App,Admin}/<lang>/<ver>/` | `ServiceLang` | `service` |
| `GET /?/Css/0/{User,Admin}/-/<theme>/-/<ts>/Hash/-/Json/` | `ServiceCss` | `service` |
| `GET /?/Plugins/0/{User,Admin}/<etag>/` | `ServicePlugins` | `service` |
| `POST /?/Upload/&q[]=/0/` | `ServiceUpload` | `service` |
| `POST /?/UploadContacts/&q[]=/0/` | `ServiceUploadContacts` (5 MB cap) | `service` |
| `POST /?/UploadBackground/&q[]=/0/` | `ServiceUploadBackground` (1 MB cap) | `service` |
| `GET /?/Raw/&q[]=/0/<Action>/<RawKey>/` | `ServiceRaw` (`RawView`, `RawDownload`, `RawViewThumbnail`, `RawViewAsPlain`, `RawUserBackground`, `RawContactsVcf`, `RawContactsCsv`) | `service` |
| `GET /?/ProxyExternal/<urlsafe-b64>` | `ServiceProxyExternal` | `service` |
| `GET /?/Mailto?to=mailto:…` | `ServiceMailto` | `service` |
| `GET /?/Ping/…` | `ServicePing` (`text/plain` `Pong`) | `service` |
| `GET /?/Test/…` | `ServiceTest` | `service` |
| `GET /?/Sso?hash=…` | `ServiceSso` | `service` |
| `POST /?/CspReport/…` | `ServiceCspReport` | `service` |
| `GET /snappymail/v/<ver>/static/…`, `/themes/<theme>/…` | webserver static | `web` (whitelist) |

Admin area detection (mirrors `Service::RunResult`): if `admin_panel.host` is set, the request `Host` decides;
otherwise the first path segment must equal `admin_panel.key` (default `admin`) and is shifted off the vector.

### Request pipeline

Order matters and is part of the observable behaviour:

1. `Server` header (`security.custom_server_signature`), `Referrer-Policy: no-referrer`,
   `X-Content-Type-Options: nosniff`, CSP, `X-XSS-Protection`.
2. `security.force_https` redirect (301/302 to `https://` + host + URL).
3. Output compression (`webmail.compress_output`, `br` preferred, else gzip) unless disabled.
4. Path vector parsing (above) → plugin hook `filter.http-paths`.
5. `POST` ⇒ `no-store` cache headers.
6. Admin area + `security.allow_admin_panel` gate (403 + error template).
7. Sec-Fetch gate (`security.secfetch_allow`) for non-`mailto` paths (403 + error template).
8. Dispatch to `Service*` method, else plugin "additional part", else index page.
9. `BootEnd` (currently a no-op) and flushing.

### JSON response envelope

Every `Do*` action returns `map[string]any` that is at least:

```json
{ "Action": "<ActionName>", "Result": <json encode of the handler result>, "epoch": 1699999999 }
```

Failure additions: `code` (`RainLoop\Notifications` value), `message`, `messageAdditional`, `ExceptionCode`.
Guests/unknown actions must produce the same codes as PHP (`InvalidInputArgument` 903, `InvalidToken` 101,
`UnknownError` 999, …). `DefaultResponse`, `FalseResponse`, `TrueResponse`, `ExceptionResponse` and
`responseObject` (JSON-serializable model → `map`, plus the `checkable` flag added to folders) are ported
one-to-one. The notification code table lives in `appctx` and must never be renumbered.

Request parameter handling must also match: `Action` may come from the JSON body or from path segment 3 (GET),
`X-SM-Token` header or `XToken` body field must equal the connection token (skipped for `Logout`), admin
actions require an admin session (`AdminLogin`/`AdminLogout` exempt), JSON bodies that are not objects/arrays
are rejected, and parameters are normalised (depth ≤ 16, no objects/resources, type-mismatch falls back to the
declared default).

### Data compatibility

* **Install tree** — `APP_INDEX_ROOT_PATH` is the parent of the binary (overridable), `APP_VERSION_ROOT_PATH`
  is `APP_INDEX_ROOT_PATH/snappymail/v/<APP_VERSION>/` with `APP_VERSION` = `0.0.0` unless given by flag.
* **Private data** — `APP_DATA_FOLDER_PATH` defaults to `APP_INDEX_ROOT_PATH/data/`; the private folder is
  `data/_data_/<name>/` where `<name>` is `_default_` or (with `MULTIDOMAIN`) the sanitised request host.
  Subfolders: `configs/`, `domains/`, `plugins/`, `storage/`, `cache/`, `logs/`. `INSTALLED` holds the version
  and `SALT.php` holds the salt; `APP_SALT = md5(salt + privateDataName + salt)`.
* **Config** — `configs/application.ini` with PHP `parse_ini_file` semantics (`On`/`Off` for booleans, quoted
  strings, `;` comments) and the exact default section/key/type table from
  `RainLoop\Config\Application::defaultValues()`. Legacy key rewrites in `Application::Set()`
  (`webmail.language_admin` → `admin_panel.language`, `labs.imap_*`, `labs.cache_system_data`, …) must be
  honoured on load. `Save()` keeps the header comment and `version.current`/`version.saved`.
* **Domains** — `domains/<punycode-lowercase>.json` (canonical), `.ini` (legacy read), `.alias` (redirect),
  `disabled` (newline/comma separated) and `_wildcard_` file names. `default.json` and `<hostname>.json` are
  created on first install exactly as `setup.php` does.
* **Storage** — `storage/<domain>/<localpart>[/<subfolder>]/<securekey>`; subfolders `.sign_me/`, `.sessions/`,
  `.pgp/`; `__nobody__/<sha1>` for global keys; files `0600`, dirs `0700`. Settings are the JSON files
  `settings` and `settings_local`. Keys are sanitised with `MailSo\Base\Utils::SecureFileName` semantics.
* **Cookies** — `smaccount`, `smadditional`, `smremember` (sign-me), `smsession`, `smctoken`,
  `smmailtoauth`. Values are `urlsafe-base64(Crypt::EncryptToJSON(...))`; cookies are split into
  `name~1`, `name~2`, … when they exceed the 4 KB budget and reassembled by prefix on read.
* **Static assets** — served from disk with an explicit whitelist (`web/static.go`), because "files not
  consumed by the frontend should not be available":
  `static/js/{boot,libs,app,admin,sieve,openpgp,serviceworker}.js` and `static/js/min/*.js`,
  `static/css/{boot,app,admin}{,.min}.css`, `static/css/fonts/*`, `static/images/*`,
  `static/sounds/*`, `static/favicon.png`, `static/manifest.json`, `themes/<theme>/styles.css|less`,
  `themes/<theme>/images/*`. Everything else (`app/`, `app/localization/`, `plugins/`, `data/`, `tests`,
  `*.php`, `.htaccess`, `include.php`) must 404. Cache-busting `?v=<mtime>` is appended by
  `WebStaticPath`, so the same helper exists in Go.

### Plugin model

PHP plugins are pulled from a remote repository and stored in `data/_data_/<name>/plugins/<id>/`. The Go
backend instead registers plugins **at build time**:

* `plugin.Plugin` interface mirrors `RainLoop\Plugins\AbstractPlugin`: `Name`, `Version`, `Description`,
  `UseLangs`, `Init`, `ConfigMap`, `FilterAppDataPluginSection`, plus registration helpers `AddHook`,
  `AddJS`, `AddCSS`, `AddTemplate`, `AddJSONAction`, `AddPartHook`.
* A registry (`plugin.Registry`) is populated with explicit imports in `internal/plugins/registry.go`.
  Only `caldav` is registered; adding another plugin is a code change plus a build.
* The manager provides the parity surface used by the frontend: `Hash()` (plugin version + asset mtimes, feeds
  the `Plugins/<etag>/` URL and the index/`Lang`/`Css` cache keys), `CompileJS`, `CompileCSS`,
  `CompileTemplate`, `ReadLang`, `InitAppData` (plugin settings exposed through `AppData.Plugins[<name>]`),
  `RunHook`, `RunAdditionalPart`, `RunAdditionalJSON`.
* Hook names and signatures are the contract documented in `plugins/README.md`; only the hooks the ported
  feature set actually fires need to exist, but their names/argument order must match.
* Plugin settings live in `configs/plugin-<name>.ini`; per-user settings live under the `Plugins` key of
  `settings`/`settings_local` (same as `Manager::GetUserPluginSettings`).

## External dependencies

Dependency policy: pull in a module only where a PHP extension/library does real work that cannot be
reasonably hand-rolled, prefer pure Go (no cgo) so the binary stays portable, and keep the module set small
enough that a single `go.mod` review covers it. Anything that is a compatibility contract (INI, crypt,
storage, JSON shapes) is implemented in-repo rather than delegated to a library that might drift.

| Module | Replaces | Used by | Notes |
| --- | --- | --- | --- |
| `github.com/emersion/go-imap/v2` | `MailSo\Imap`, `MailSo\Net` | `imapclient`, `mail` | IMAP4rev1 client with SASL, IDLE, LIST-STATUS, MOVE, SORT/THREAD, ESEARCH/QRESYNC, METADATA. Check per-domain `disabled_capabilities` before use; fall back to client-side sorting when the server lacks SORT. |
| `github.com/emersion/go-sasl` | `MailSo\Net\*Sasl*` | `imapclient`, `smtpclient`, `sieveclient` | PLAIN, LOGIN, CRAM-MD5, ANONYMOUS. SCRAM-SHA-1/256/512 comes from `github.com/xdg-go/scram`. |
| `github.com/xdg-go/scram` | `SnappyMail\SASL\Scram*` | `imapclient`, `smtpclient` | Server list in domain config advertises SCRAM first. |
| `github.com/emersion/go-smtp` | `MailSo\Smtp` | `smtpclient`, `mail` | STARTTLS/implicit TLS, AUTH, ENVID/DSN via extension helpers as needed. |
| `github.com/emersion/go-message` | `MailSo\Mime\*Parser*` | `mime`, `mail` | Streaming MIME parser (header fold/unfold, charsets, multipart). Message *building* is in-repo so output matches PHP's byte layout. |
| `modernc.org/sqlite` | PDO SQLite (`Providers\AddressBook\PdoAddressBook`) | `contacts` | Pure Go, no cgo. Must open the existing `AddressBook.sqlite` schema unchanged. |
| `github.com/ProtonMail/go-crypto/openpgp` | `SnappyMail\PGP\OpenPGP` | `pgp` | Key parsing, sign/verify, encrypt/decrypt, armored output. |
| `github.com/smallstep/pkcs7` | `SnappyMail\SMIME` | `smime` | Sign/verify/encrypt/decrypt S/MIME and certificate parsing. |
| `github.com/pquerna/otp` | `SnappyMail\TOTP` | `auth` (admin 2FA) | TOTP/HOTP validation. |
| `github.com/skip2/go-qrcode` | `SnappyMail\QRCode` | `handler/admin.go` | `DoAdminQRCode` data URIs. |
| `golang.org/x/net` | `idn_to_ascii`/`idn_to_utf8`, DOM/`libxml` HTML handling | `domain`, `auth`, `account`, `mime` | Domains are stored lowercase punycode (`idna`). `mime/html.go` uses the `html` *tokenizer* only (no tree builder) to walk a composed message body, see [R3](#r3--htmlutilsbuildhtml-and-htmlutilsconverthtmltoplain). |
| `golang.org/x/text` | PHP `mbstring`/`iconv` usage | `mime`, `l10n`, `mail` | Charset conversion, `encoding` for RFC 2047/2231. |
| `golang.org/x/image` | GD/Imagick for thumbnails | `service` (`Raw*` thumbnails, background) | Resize/thumbnail; EXIF auto-rotate only if `labs.image_exif_auto_rotate` is on. |
| `golang.org/x/crypto` | `sodium_*`/OpenSSL usage | `cryptox` | `chacha20poly1305` (XChaCha20, the modern PHP path), `pbkdf2`, `bcrypt`/`argon2` for the admin password hash, `sha3` if needed. |
| `github.com/andybalholm/brotli` | `php-ext-brotli`/`ob_gzhandler` | `web` | `webmail.compress_output`; `compress/gzip` from stdlib for the gzip path. |
| `gopkg.in/ini.v1` | `parse_ini_file`/INI writer | `config`, `plugin` | Only used as a low-level reader; the typed default table, legacy rewrites and the writer stay in-repo to keep byte layout stable. |
| `github.com/microcosm-cc/bluemonday` **(not used)** | `MailSo\Base\HtmlUtils::ClearHtml` sanitising | *nothing* | **Unused.** R3 hand-rolled the `HtmlUtils::BuildHtml()` rewrite list on top of the `golang.org/x/net/html` tokenizer, because a policy based rebuild normalises tags/attributes the PHP DOM round-trip does not (it would widen the golden diff). The module stays in `go.mod` as an unused indirect until a pruning pass drops it together with its `douceur`/`gorilla/css` dependencies. |
| `golang.org/x/oauth2` | `OAuth2\Client` | *not used yet* | Reserved: the `login-oauth2` plugin is not enabled for Go, so this stays out of `go.mod` until then. |

Standard library only, deliberately: `net/http` (+ `http.ServeContent` for range requests), `encoding/json`
(HTML-safe encoding off, `SetEscapeHTML(false)` to match `JSON_UNESCAPED_UNICODE|JSON_UNESCAPED_SLASHES`),
`encoding/xml` (CalDAV multistatus instead of DOMDocument/XPath), `archive/zip` (attachment zip actions),
`crypto/*`, `text/template` for view template assembly, `html` for escaping.

Deliberately **not** ported as dependencies:

* ManageSieve (RFC 5804) — there is no maintained Go ManageSieve client module (`go-managesieve` and `go-sieve`
  are not real modules; emersion's mail stack has no ManageSieve client), and the
  protocol is a small line-based text protocol with literals and quoted strings, so `internal/sieveclient`
  hand-rolls the transport: `CAPABILITY` (incl. `SASL`/`IMPLEMENTATION`/`VERSION`/`SIEVE` decoding), optional
  `STARTTLS`, SASL `PLAIN`/`LOGIN` via `github.com/emersion/go-sasl`, then
  `LISTSCRIPTS`/`GETSCRIPT`/`PUTSCRIPT`/`SETACTIVE`/`DELETESCRIPT`/`RENAMESCRIPT`/`CHECKSCRIPT` with the same
  literals/quoted-string rules `MailSo\Sieve` uses, plus the `NO`/`BYE` response mapping onto the client's error
  classes.
* `lessphp` — the shipped theme (`Gazellemail/styles.css`) and the only enabled plugin (`caldav/calendar.css`)
  are plain CSS. `themes` supports `.less` only by returning an error until a LESS compiler is actually
  needed (documented limitation; `@nextcloud`/`@custom` directory scanning stays).
* `Sabre\*` — only used by the CardDAV/DAV plugins, which are not enabled.
* `TNEFDecoder` — `winmail.dat` extraction is an edge case; `mime` exposes a hook so it can be added later
  without changing call sites.
* `OAuth2\Client` — see above.

Toolchain: the module declares `go 1.27`; CI must build with that toolchain and `CGO_ENABLED=0` for the
release binary. `go.mod` is tidied per implementation step (`go mod tidy` in the same commit that adds the
first import), not upfront.

## Implementation steps

Rules that keep every step inside one LLM context window:

* **One step = one package (or one handler file group) + its tests.** Do not start a step that needs two PHP
  files larger than ~1.5k lines combined; split it first (the split points are pre-declared below).
* **Read budget**: the PHP references listed for a step, plus library docs for at most one dependency.
* **Write budget**: ≲800 lines of Go per step; if the ported function set is bigger, extract a smaller slice
  and leave the remainder to the following step (mark it "partial" in the step notes).
* **Every step ends with the same verification shape**: `go build ./... && go vet ./... && go test ./...` plus
  the step's own acceptance check. Where a JSON/HTML shape is the contract, the check is a golden diff against
  the PHP backend (`testdata/<step>/…`), produced by `make diff-record` (see Step 33) and asserted by
  `make diff-test`.
* **Never "fix" a PHP quirk while porting.** Odd defaults, `On`/`Off` booleans, `Action`/`Result` casing,
  `epoch`, 4 KB cookie splitting, `.sign_me` paths — all ported as-is; deviations go into the step notes.

Each step below lists: **goal**, **references to read**, **deliverables**, **actions/endpoints**, **done when**.

---

### Phase 0 — Foundations

#### Step 1 — Module skeleton, flags, logging
* Goal: a binary that starts, logs like PHP and shuts down cleanly.
* Read: `go-backend/main.go`, `go-backend/Makefile`, `go-backend/go.mod`,
  `snappymail/v/0.0.0/app/libraries/RainLoop/Api.php` (`Config`, `Logger`, `Version`),
  `Actions.php` constructor + `compileLogParams`/`compileLogFileName`, `include.php` (constants).
* Deliver: `internal/logx` (levels 0–7, file driver, `stderr`/`syslog` targets, time zone, filename patterns
  `{date:…}`, `{user:…}`, `{request:ip}`, `{imap:…}`, `{smtp:…}`), flags
  `-port` (default 8080), `-root`, `-data`, `-version`, `-log-level`.
* Done when: `make` builds; `log-YYYY-MM-DD.txt` lines have the PHP prefix shape; `SIGINT` drains requests.

#### Step 2 — Router, middleware, static whitelist
* Goal: identical URL parsing, security headers and static asset exposure.
* Read: `RainLoop/Service.php` (`RunResult` first half), `MailSo/Base/Http.php`
  (`GetHost`/`GetUrl`/`IsSecure`/`IsPost`/`GetHeader`/`setContentDisposition`/`GetClientIp`),
  `RainLoop/Utils.php` (`WebPath`, `WebVersionPath`, `WebStaticPath`), `snappymail/v/0.0.0/static/apache.htaccess`,
  root `.htaccess`.
* Deliver: `internal/web/router.go` (query-string path vector incl. `q[]`, `@extra`, `PATH_INFO`), `middleware.go`
  (headers, HSTS, force_https, compression, POST no-cache), `static.go` (whitelist from
  [Data compatibility](#data-compatibility), `?v=mtime` handling, `Content-Type`, `Accept-Ranges`),
  `httpx.QueryPath`, `httpx.ClientIP`.
* Done when: `GET /snappymail/v/0.0.0/static/js/min/app.min.js` is 200 with `application/javascript`;
  `GET /snappymail/v/0.0.0/app/libraries/RainLoop/Api.php`, `/include.php`, `/data/…`, `/plugins/caldav/index.php`
  are 404; `GET /?/Ping/0/` reaches a stub and returns `Pong`; `GET /whatever` serves the index stub.

#### Step 3 — `application.ini`
* Goal: read and write the existing configuration with PHP typing semantics.
* Read: `RainLoop/Config/Application.php` (defaults + `Set` rewrites + `Load` extras), `Config/AbstractConfig.php`
  (`Load`/`Save`/`Get`/`Set`/`getDecrypted`), `include.php` (data paths, `APP_SALT`), `setup.php` (first-run).
* Deliver: `internal/config` with the typed default table (every section/key/type), a parser for the INI subset,
  a writer reproducing the header + `[section]` + `key = "value"` layout, `On`/`Off` booleans, the legacy key
  rewrites, `labs.replace_env_in_configuration` (`$NAME` substitution), `version.current/saved`, the
  `security.max_sys_getloadavg` 503 guard, and `security.encrypt_cipher` validation with fallback.
* Done when: loading the checked-in `data/_data_/_default_/configs/application.ini` yields the same dumped
  `map[section]map[key]value` as PHP (golden); a `Save()` round-trip produces an identical file.

#### Step 4 — Domain provider
* Goal: load/save/disable/alias/list domain configs, including wildcards.
* Read: `Providers/Domain/DefaultDomain.php`, `Model/Domain.php`, `Providers/Domain/DomainInterface.php`,
  `plugins/Helper.php` (`ValidateWildcardValues`), `app/domains/default.json`.
* Deliver: `internal/domain` (model + provider): `.json` canonical, `.ini` legacy, `.alias`, `disabled`,
  `default`/`_wildcard_` filenames, punycode lowercase names, `GetList`, and the IMAP/SMTP/Sieve settings
  structs with `fixUsername(shortLogin, lowerLogin)` behaviour, plus `SieveSettings.Enabled`.
* Done when: `default.json` loads with identical nesting; `_wildcard_*.json` matches PHP's matcher; `disabled`
  entries are refused; a written domain file is byte-identical to PHP's `JSON_PRETTY_PRINT` output.

#### Step 5 — Storage, settings and files providers
* Goal: the on-disk state layer everything else depends on.
* Read: `Providers/Storage/FileStorage.php`, `Providers/Storage.php`, `Providers/Settings/DefaultSettings.php`,
  `Providers/Files/FileStorage.php`, `Providers/Storage/Enumerations/StorageType.php`,
  `snappymail/upgrade.php` (`Upgrade::FileStorage`), `Utils::saveFile`.
* Deliver: `internal/storage`: config/session/sign-me/pgp/nobody paths, `SecureFileName`, atomic writes with
  `0600`/`0700`, `settings`+`settings_local` JSON load/save/delete, files provider (move-upload, get, clear, GC),
  cache client (get/set/delete/timer with account prefix and `cache.fast_cache_index`), and `GC()`.
* Done when: writes land at the same paths/perms as PHP; a PHP-written `settings` file loads and re-saves
  unchanged; cache keys match `KeyPathHelper` values for the same inputs.

#### Step 6 — Crypto and cookie compatibility
* Goal: encrypted blobs and cookies are interchangeable with PHP.
* Read: `snappymail/crypt.php`, `snappymail/cookies.php`, `RainLoop/Utils.php`
  (`GetSessionToken`, `GetConnectionToken`, `GetCsrfToken`, `EncodeKeyValuesQ`), `MailSo/Base/Xxtea.php`.
* Deliver: `internal/cryptox`: `Encrypt/Decrypt` with `sodium` (XChaCha20-Poly1305, AD = `APP_SALT`,
  key = `sha1(passphrase + APP_SALT)` zero-padded), `openssl` (`aes-256-cbc*`, key = first 32 bytes of the same
  digest, 16-byte IV) and `xxtea` **decrypt-only** fallback; `EncryptToJSON`/`DecryptFromJSON`,
  `EncryptUrlSafe`/`DecryptUrlSafe`; `internal/cryptox/cookies.go` with 4 KB splitting (`name~n`), `SameSite`,
  `Secure`, `HttpOnly`, configurable path.
* Done when: round-trip passes in both directions against PHP-produced fixtures for all three ciphers; a
  >4 KB cookie is split/reassembled exactly like PHP.

---

### Phase 1 — Session and service surface

#### Step 7 — Account model and tokens
* Goal: authenticate a request from cookies and expose the account to handlers.
* Read: `Model/Account.php`, `Model/MainAccount.php`, `Model/AdditionalAccount.php`,
  `Actions/UserAuth.php` (`getMainAccountFromToken`, `getAccountFromToken`, `SetAuthToken`,
  `SetAdditionalAuthToken`, `switchAccount`).
* Deliver: `internal/account` (models, `Hash()`, `CryptKey()`, token array (de)serialization incl. legacy numeric
  arrays) and `internal/auth` (`SessionToken`, `ConnectionToken`, `CSRFToken`, session-token existence check in
  `storage[SESSION]`, cookie clearing, `InvalidToken` (101) exceptions).
* Done when: a signature valid in PHP authenticates in Go; a stale `smsession` yields 101 and logs
  `SESSION_TOKEN value invalid`; `AdditionalAccount` selection mirrors PHP.

#### Step 8 — Login, logout, SSO, sign-me
* Goal: the full credential path.
* Read: `Actions/UserAuth.php` (`resolveLoginCredentials`, `LoginProcess`, `imapConnect`, sign-me helpers,
  `Logout`), `Actions/User.php` (`DoLogin`, `DoLogout`), `ServiceActions::ServiceSso`.
* Deliver: `auth.LoginProcess` with hooks `login.credentials.step-1`, `login.credentials.step-2`,
  `login.credentials`, `filter.account`, `login.success`; `default_domain`/`determine_user_domain` resolution;
  `login.fault_delay` sleep; `sign_me_auto`; language persisting on login; `DoLogin`/`DoLogout`/`DoSso`.
* Done when: `DoLogin` returns the same AppData payload as PHP for a valid account and 102 for a bad password
  (after the configured delay); sign-me cookie survives a restart and is refreshed.
* Status: the flow itself is ported and tested (`internal/auth`); the `?/Json` entry point is provided by
  [R1](#r1--login-logout-and-resealcryptkey-on-the-json-service) (`internal/handler/login.go`).

#### Step 9 — JSON service dispatch
* Goal: the generic `?/Json` entry point with plugins and hooks.
* Read: `ServiceActions.php` (`ServiceJson`, `privateUpload`), `Actions.php`
  (`SetActionParams`, `normalizeActionParams`, `GetActionParam`, `HasActionParam`),
  `Actions/Response.php`, `Notifications.php`, `Exceptions/ClientException.php`.
* Deliver: `internal/handler` registry (`Register("Folders", …)`), `handler.Dispatcher` implementing the
  envelope, token/admin checks, `json.before-*`/`json.after-*` hooks, `DoPlugin*` lookup, `DefaultResponse`/
  `FalseResponse`/`TrueResponse`/`ExceptionResponse`, `responseObject`; plus the trivial `DoPing`, `DoVersion`.
* Done when: unknown action, bad body, missing token and `DoVersion` produce payloads identical to PHP;
  admin-only actions are refused without an admin session.

#### Step 10 — `AppData` (guest, user, admin)
* Goal: the single biggest contract for the frontend.
* Read: `Actions.php::AppData` (+ `Capa`, `etag`), `ActionsAdmin.php::AdminAppData`,
  `Enumerations/Capa.php`, `Enumerations/Layout.php`, `Enumerations/SignMeType.php`.
* Deliver: `service/appdata.go` building the exact key set for the three states (including `System.version`,
  `System.token`, `System.languages`, `webPath`, `webVersionPath`, `System.themes`,
  `StaticLibsJs`, `PluginsLink`, `Capa`, `attachmentLimit`, `phpUploadSizes`, `newMailSounds`, `signMe`,
  `DevEmail`/`DevPassword`, `clientLanguage`, `Theme`, `language`, `ContactsSync`, `mailToEmail`) and the user
  settings overlay read from `settings`/`settings_local`.
* Done when: sorted-key JSON diff against PHP is empty for all three states (with a fixed clock for `epoch`).

#### Step 11 — `Lang`, `Css`, `Plugins`, index page
* Goal: everything needed to render the app shell.
* Read: `ServiceActions.php` (`ServiceLang`, `ServiceCss`, `ServicePlugins`, `compileTemplates`),
  `Actions/Localization.php`, `Actions/Themes.php`, `Plugins/Manager.php`
  (`ReadLang`, `CompileCss`, `CompileJs`, `CompileTemplate`, `Hash`), `Utils::ClearHtmlOutput`,
  `Service.php` (index page half), `app/templates/Index.html`, `app/templates/Error.html`,
  `app/localization/langs.json`.
* Deliver: `internal/l10n` (language list, `validLanguage`, merge en→base→exact, plugin langs),
  `internal/themes` (discovery incl. `@custom`/`@nextcloud`, CSS assembly, `@{base}`/`url()` rewriting),
  `internal/pages` (Index/Error rendering with all `{{…}}` placeholders, CSP nonce injection, `sameSite`/`secure`
  substitution, template caching by the `TMPL:` key), and the three service endpoints
  (`?/Lang/0/{App,Admin}/<lang>/<ver>/`, `?/Css/…/Json/` → `[theme, css]`, `?/Plugins/0/{User,Admin}/<etag>/`).
* Done when: index HTML matches PHP apart from nonce and `?v=` mtimes; `Lang` JS text equals PHP's for `en` and
  `da`; `Css` JSON equals PHP's for `Gazellemail`.

#### Step 12 — Uploads and raw streaming
* Goal: file upload/download plumbing used by compose, contacts, background and message viewing.
* Read: `ServiceActions.php` (`privateUpload`, `ServiceUpload*`), `Actions.php::Upload`,
  `Actions/Themes.php::UploadBackground`, `Actions/Contacts.php::UploadContacts`,
  `Actions/Raw.php` (whole file), `snappymail/file/mimetype.php`.
* Deliver: `service/upload.go` (multipart `uploader` field, per-endpoint size limits from
  `webmail.attachment_size_limit`, `UploadError` codes, `filter.upload-response` hook), `service/raw.go`
  (`RawKey` encode/decode with account-hash validation, `RawView`, `RawDownload`, `RawViewThumbnail`,
  `RawViewAsPlain`, `RawUserBackground`, range requests, `Content-Disposition`, PDF MIME override,
  filename sanitising).
* Done when: an upload round-trips into the files provider with PHP-identical metadata; `RawDownload` returns
  206 for `Range: bytes=10-20` and identical headers.
* Status: the uploaded-file, `UserBackground` and `Contacts{Vcf,Csv}` branches are wired; the message-part
  branches (`View`, `Download`, `ViewThumbnail`, `ViewAsPlain`) stream through
  `service.Options.NewMessageStreamer`, which `main.go` wires to the request's mail layer — see
  [R2](#r2--messagestreamer-and-the-imap-plugin-hooks-in-maingo).

#### Step 13a — Mailto, SSO, CSP report
* Goal: the small endpoints that need no new infrastructure.
* Read: `ServiceActions.php` (`ServiceMailto`, `ServiceSso`, `ServiceCspReport`), `Actions::AUTH_MAILTO_TOKEN_KEY`,
  `SnappyMail\HTTP\CSP::logReport()`, `Utils::EncodeKeyValuesQ`.
* Deliver: `service/misc.go` with `ServiceMailto` (when `to` matches `^mailto:` set the `smmailtoauth` cookie via
  `auth.EncodeKeyValuesQ({Time, MailTo, To})` and redirect `./`), `ServiceSso` (a thin wrapper over the existing
  `auth.DoSso`, which already reads the `Sso/Data/<hash>/Login/` cache entry, drops it, decrypts, logs in and
  applies `AdditionalOptions.language`; redirect `./`), and `ServiceCspReport` (read the body, skip
  `moz-extension` sources, log via `logx`, reply `204`); register the three on the router and wire them in
  `main.go`. `ServicePing` already exists (`service/ping.go`, Step 2) and needs no change.
* Done when: `?/Sso?hash=…` logs in and the hash is single-use (a second use is a no-op redirect);
  `?/Mailto?to=mailto:…` sets `smmailtoauth` and redirects `./`; a `CspReport` POST yields `204` and logs the
  report (and does not log `moz-extension`).

#### Step 13b — Outbound HTTP client and the test report
* Goal: the shared `SnappyMail\HTTP\Request`/`Response` port plus `?/Test`, which both this and Step 13c need.
* Read: `snappymail/http/request.php`, `snappymail/http/request/socket.php`, `snappymail/http/response.php`,
  `snappymail/integrity.php` (`Integrity::test`).
* Deliver: `internal/httpclient` (http/https scheme allowlist, timeout, `MaxRedirects` following only
  GET/HEAD on 301/302/303/307, `StreamBodyTo`, `FinalURI`, `Status`/`Headers`/`GetHeader`), and
  `service/misc.go` `ServiceTest` (the `Integrity::test` report: the PHP version/extension checks are trivially
  green in Go, then `HEAD` each served static asset and compare `content-length`, `gzip` and `br`
  `content-encoding`).
* Done when: the client refuses a non-http(s) scheme and stops after `MaxRedirects`; `?/Test` renders its report
  against the running server and flags a content-length mismatch.

#### Step 13c — External image proxy
* Goal: `ServiceProxyExternal`, on top of the Step 13b client.
* Read: `ServiceActions.php::ServiceProxyExternal`, `SnappyMail\File\MimeType::fromStream`,
  `Actions::verifyCacheByKey`/`cacheByKey`.
* Deliver: `service/misc.go` `ServiceProxyExternal`: config + logged-in-account gate
  (`labs.use_local_proxy_for_external_images`), `verifyCacheByKey`, url-safe-base64 decode, `X-Content-Location`,
  a `GET` with `MaxRedirects=2` streamed to a temp file, MIME sniff (`mime.FromContent`), `image/*` only,
  `cacheByKey`, `Content-Type`/`Cache-Control`/`Expires`/`X-Content-Redirect-Location` and the streamed body, with
  `404` plus `X-Content-Error` fallbacks. `cacheByKey` stays a no-op stub (like the existing `verifyCacheByKey`)
  until Step 33.
* Done when: the proxy 404s when disabled, when no account is logged in, or when the upstream is not an image;
  an image streams with the correct headers.

---

### Phase 2 — Mail core

#### Step 14 — IMAP client
* Goal: connect, negotiate and authenticate like `MailSo\Imap`.
* Read: `MailSo/Imap/ImapClient.php` (connect/login/capability parts), `MailSo/Imap/Settings.php`,
  `MailSo/Net/NetClient.php`, `MailSo/Net/LoginProcess.php`, `snappymail/sasl*`,
  `Account::ImapConnectAndLogin`.
* Deliver: `internal/imapclient`: settings (host/port/type/timeout/ssl/sasl list/shortLogin/lowerLogin/
  `disabled_capabilities`), TLS and STARTTLS with `ssl.*` config, capability filtering, SASL selection order,
  hooks `imap.before-connect`/`after-connect`/`before-login`/`after-login`, connection reuse per request.
* Done when: against the test server the negotiated capability set and the login result match PHP; a wrong
  password returns the same error class (`AuthError` 102).
* Status: implemented and tested, and the `imap.*` hooks fire in production because `main.go` passes the
  plugin manager as `account.Hooks` — see [R2](#r2--messagestreamer-and-the-imap-plugin-hooks-in-maingo).

#### Step 15 — Folders
* Goal: the whole folder surface.
* Read: `Actions/Folders.php`, `MailSo/Imap/Commands/Folders.php`, `MailSo/Imap/Folder.php`,
  `MailSo/Imap/Enumerations/MetadataKeys.php`, `Providers/Storage` (`CheckableFolder` setting).
* Deliver: `handler/folders.go` and `mail/folders.go` for `DoFolders`, `DoFolderCreate`, `DoFolderRename`,
  `DoFolderDelete`, `DoFolderClear`, `DoFolderInformation`, `DoFolderInformationMultiply`,
  `DoFolderSubscribe`, `DoFolderSetMetadata`, `DoFolderSettings`, `DoFolderCheckable`, `DoFolderACL`,
  `DoFolderDeleteACL`, `DoFolderSetACL`, `DoSystemFoldersUpdate`, `DoFolderAppend`.
* Done when: `DoFolders` JSON matches PHP for the test account (including `checkable`, special-use flags,
  unread/total counts) and renamed/deleted folders behave identically.

#### Step 16 — Message list
* Goal: paging, searching, sorting, threading, unread counts.
* Read: `Actions/Messages.php::DoMessageList`, `MailSo/Mail/MailClient.php` (list/search/sort parts),
  `MailSo/Imap/Commands/*` used for FETCH/SEARCH/SORT/THREAD, `MailSo/Base/Enumerations` (sort/search enums),
  `cache.server_uids` handling.
* Deliver: `mail/list.go` + `handler/messages_list.go` with `messages_per_page`, page/offset, search filters,
  `UseThreads`/`threadAlgorithm`, `listGrouped`, permanent filter, `folderSpecLimit`, UID cache.
* Done when: page 1 of INBOX, a paged request, and one search produce golden-equal JSON.

#### Step 17 — Message view and MIME
* Goal: one message, all parts, HTML/plain rendering.
* Read: `Actions/Messages.php::DoMessage`, `MailSo/Mail/Message.php`, `MailSo/Mime/*` (Message, Part, Header,
  Email, Parameter), `MailSo/Base/HtmlUtils.php`, `Actions/Response.php` (`responseObject` read-receipt branch).
* Deliver: `mail/message.go`, `handler/messages_view.go`, `mime/*` parser wrappers and plain/HTML conversion,
  inline-image resolution, `readReceipt` suppression via the receipt cache key, hooks `filter.result-message`,
  `filter.message-html`, `filter.message-plain`.
* Done when: JSON for a multipart HTML message with inline images and attachments is golden-equal, including
  `parts`, `attachments`, `flags`, `hasHtml`-style fields and the sanitised HTML body.
* Status: implemented. Note that `DoMessage()` returns the raw `html`/`plain` of the MIME parts — the
  sanitising, the `cid:` → attachment mapping and the `plain` fallback happen in the frontend
  (`rl.Utils.cleanHtml`/`htmlToPlain` in `app.js`), exactly like PHP, so no server-side `HtmlUtils` call is
  expected in this path. Nothing here is repaired by R3.

#### Step 18 — Flags, seen, delete, move, copy
* Goal: all message state mutations.
* Read: `Actions/Messages.php::DoMessageSetSeen`, `DoMessageSetSeenToAll`, `DoMessageSetFlagged`,
  `DoMessageSetDeleted`, `DoMessageSetKeyword`, `DoMessageDelete`, `DoMessageMove`, `DoMessageCopy`.
* Deliver: `handler/messages_actions.go` + `mail/flags.go`, honouring `capa.dangerous_actions`,
  `imap.use_expunge_all_on_delete`, COPYUID/MOVE presence and `use_force_selection`.
* Done when: sequences of (seen → flagged → move → delete) leave PHP-identical JSON and identical server state.

#### Step 19 — Save and send
* Goal: drafts and outgoing mail.
* Read: `Actions/Messages.php::DoSaveMessage`, `DoSendMessage`, `DoSendReadReceiptMessage`,
  `Actions/Accounts.php` (identity selection), `MailSo/Mime/Message.php` builder side, `smtpclient` contract,
  hooks `filter.build-message`, `filter.save-message`, `filter.send-message`, `filter.send-message-stream`,
  `filter.smtp-from`, `filter.smtp-hidden-rcpt`, `filter.message-rcpt`, `filter.build-read-receipt-message`.
* Deliver: `mime/build.go` (byte-compatible header order/folding, boundary prefix from `labs.boundary_prefix`,
  `X-Mailer` hiding via `security.hide_x_mailer_header`), `mail/send.go`, `handler/messages_send.go`
  (recipients validation → 303, save-to-Sent, draft deletion, MDN, DSN).
* Done when: the raw stream handed to SMTP is byte-identical to PHP's for the same compose payload, and
  `DoSendMessage` returns the same JSON.
* Status: implemented. The builder (`internal/mime`), the SMTP hand-off and all `filter.*` hooks are ported,
  and `HtmlUtils::BuildHtml()`/`ConvertHtmlToPlain()` are ported by
  [R3](#r3--htmlutilsbuildhtml-and-htmlutilsconverthtmltoplain) into `internal/mime/html.go` (sanitising,
  the `data:`-URL → `cid:` extraction, the generated plain alternative and the `multipart/related`
  assembly).

#### Step 20 — Attachments and attachment actions
* Goal: compose attachments and the attachment toolbar.
* Read: `Actions/Messages.php::DoMessageUploadAttachments`, `Actions/Attachments.php`,
  `snappymail/attachmentsaction.php`, `capa.attachments_actions`.
* Deliver: `handler/attachments.go` (`DoAttachmentsActions` incl. `zip`), attachment upload into the files
  provider, `RawDownload` integration for uploaded file hashes.
* Done when: a zip of two attachments is byte-comparable-ish (entry names + contents) and the JSON matches.

#### Step 21 — Settings update, quota, suggestions, housekeeping
* Goal: the remaining session-scoped actions.
* Read: `Actions/User.php` (`DoSettingsUpdate`, `DoQuota`, `DoSuggestions`, `DoClearUserBackground`,
  `DoAppDelayStart`, `setSettingsFromParams`), `Providers/Suggestions.php`,
  `Providers/Suggestions/ISuggestions.php` (address-book hits; plugins may add drivers).
* Deliver: `handler/user.go` with the exact `setSettingsFromParams` type coercions/clamps (MessagesPerPage
  10..100, Layout 0..2, …), quota passthrough, suggestions (address book, deduplicated by lowercase e-mail,
  `min 5`/`max contacts.suggestions_limit`), background clearing, and the
  23h/25h GC timers using `NOBODY` storage key `Cache/Timers`.
* Done when: `DoSettingsUpdate` on a full parameter set writes the same `settings`/`settings_local` JSON as PHP;
  `DoQuota` returns `[used, total, …]` shape or `[0,0,0,0]`.

---

### Phase 3 — Features

#### Step 22 — Contacts
* Read: `Actions/Contacts.php`, `Providers/AddressBook/PdoAddressBook.php`, `Providers/AddressBook.php`,
  `contacts.*` config keys, `RawContactsVcf`/`RawContactsCsv`, `DoContactsSync`, `DoSaveContactsSyncData`,
  `DoTestContactsSyncData`.
* Deliver: `internal/contacts` (sqlite schema identical to the PHP one, CRUD, groups, search, sync data) and
  `handler/contacts.go` (`DoContacts`, `DoContactSave`, `DoContactsDelete`, `DoContactsSync`,
  `DoSaveContactsSyncData`, `DoTestContactsSyncData`), plus the two raw exports.
* Done when: pointing Go at a PHP-created `AddressBook.sqlite` lists/saves/deletes identically; CSV export
  matches PHP's column order.

#### Step 23 — Filters (Sieve)
* Read: `Actions/Filters.php`, `Providers/Filters/SieveStorage.php`, `MailSo/Sieve/*`,
  `Capabilities` (Sieve requires `SieveSettings.enabled`), RFC 5804 (ManageSieve protocol).
* Note: no external ManageSieve module is used — see [External dependencies](#external-dependencies);
  `sieveclient` implements the protocol itself and takes SASL `PLAIN`/`LOGIN` from `github.com/emersion/go-sasl`.
* Deliver: `internal/sieveclient` (connection + TLS/STARTTLS, capability negotiation, literal/quoted-string
  codec, SASL login, script CRUD) + `handler/filters.go` (`DoFilters`, `DoFiltersScriptSave`,
  `DoFiltersScriptActivate`, `DoFiltersScriptDelete`) and `Capa.Sieve` gating.
* Done when: script list/save/activate/delete against the test Sieve server matches PHP, and Sieve is reported
  unavailable when disabled in the domain config.

#### Step 24 — Identities and additional accounts
* Read: `Actions/Accounts.php` (whole file), `Providers/Identities/FileIdentities.php`,
  `Model/AdditionalAccount.php`, `Capa.ADDITIONAL_ACCOUNTS`/`IDENTITIES`.
* Deliver: `handler/accounts.go` (`DoAccountSetup`, `DoAccountUnread`, `DoAccountImport`, `DoAccountDelete`,
  `DoAccountSwitch`, `DoIdentityUpdate`, `DoIdentityDelete`, `DoAccountsAndIdentitiesSortOrder`,
  `DoAccountsAndIdentities`), identity JSON storage under `CONFIG` key `identities`, additional-account
  encryption using the main account's crypt key.
* Done when: two accounts + two identities survive a restart and `DoAccountSwitch` reproduces PHP's JSON
  (including the caldav plugin's `additionalaccounts` storage key write/read).

#### Step 25 — PGP
* Read: `Actions/Pgp.php`, `snappymail/pgp/*`, `cryptox` (key escrow), `security.gnupg`/`security.openpgp`.
* Deliver: `internal/pgp` + `handler/pgp.go` (`DoGetPGPKeys`, `DoPgpSearchKey`, `DoGnupg*`, `DoPgpImportKey`,
  `DoGetStoredPGPKeys`, `DoPgpStoreKeyPair`, `DoStorePGPKey`, `DoPgpVerifyMessage`), capabilities `GnuPG`/
  `OpenPGP`, and the compose-time hooks used by `DoSendMessage`.
* Done when: stored key pairs decrypt after a restart; sign+encrypt round-trip succeeds and `DoGetPGPKeys`
  matches PHP's shape.

#### Step 26 — S/MIME
* Read: `Actions/SMime.php`, `snappymail/smime/*`.
* Deliver: `internal/smime` + `handler/smime.go` (`DoGetSMimeCertificate`, `DoSMimeGetCertificates`,
  `DoSMimeCreateCertificate`, `DoSMimeExportPrivateKey`, `DoSMimeDecryptMessage`, `DoSMimeVerifyMessage`,
  `DoSMimeImportCertificate`, `DoSMimeImportCertificatesFromMessage`).
* Done when: certificate listing/import/export round-trips and decrypt/verify of a PHP-produced message works.

---

### Phase 4 — Admin panel

#### Step 27 — Admin core and domains
* Read: `ActionsAdmin.php` (whole file), `Actions/AdminDomains.php`, `Actions/AdminExtensions.php`,
  `snappymail/repository.php` (only the parts the admin UI needs; the remote repository can be stubbed),
  `Providers/Domain` (save/delete/disable).
* Deliver: `handler/admin.go` (`AdminAppData`, `DoAdminLogin`, `DoAdminLogout`, `DoAdminSettingsGet`,
  `DoAdminSettingsSet`, `DoAdminSettingsUpdate`, `DoAdminContactsTest`, `DoAdminPasswordUpdate`,
  `DoAdminClearCache`, `DoAdminInfo`, `DoAdminQRCode`), `handler/admin_domains.go` (domain CRUD,
  `DoAdminDomainTest`, `DoAdminDomainAutoconfig`, `DoAdminDomainMatch`), `handler/admin_extensions.go`
  (list installed plugins; enable/disable/install rejected as "build-time only" with a clear message),
  plus the admin session/token handling (`IsAdminLoggined`, TOTP).
* Done when: admin login/settings round-trip, a domain can be created/edited/deleted with PHP-identical files,
  and `AdminAppData` matches PHP with a sorted-key diff.

---

### Phase 5 — Plugin, hardening, verification

#### Step 28 — Plugin manager API
* Read: `Plugins/Manager.php`, `Plugins/AbstractPlugin.php`, `Plugins/Property.php`, `Config/Plugin.php`,
  `plugins/README.md` (hooks), `Actions.php::AppData` (`InitAppData`, `PluginsLink`).
* Deliver: `internal/plugin` (interface, registry, hook runner, asset/template/lang collectors, JSON-action
  registry, `Hash()`, per-plugin `configs/plugin-<name>.ini`, per-user `Plugins` settings),
  `internal/plugins/registry.go` importing `plugins/caldav` in the same way a build tag would.
* Done when: a no-op test plugin can add a JS/CSS/template/lang/JSON action and it appears in `PluginsLink`,
  `?/Plugins/…`, `?/Css/…`, the compiled templates and `AppData.Plugins`; `Hash()` changes when an asset mtime
  changes.

#### Step 29 — CalDAV plugin (part 1): configuration, discovery, HTTP client
* Read: `plugins/caldav/index.php` lines 1–545 (class header, `Init`, `configMapping`, `AutoConfigureCalDAV`,
  `getAdditionalAccounts`, `getCalendarConfig`/`readCalendarConfig`/`getDecryptedPassword`, `calendarUrl`,
  `resolveEventUrl`, `DoGetCalendars`, `parseCalendarsResponse`) plus lines 740–930 (`resolveCollectionUrl`,
  `isSameDavHost`, `normalizeCalendarColor`, `xmlText`, `slugifyCalendarName`, `uniqueCalendarId`,
  `calDAVMultistatusHasErrors`, `makeCalDAVRequest`), and `plugins/caldav/langs/*.json`.
* Deliver: `plugins/caldav/plugin.go` (name `Mailbux CalDAV Auto`, version 1.19, `UseLangs`, hooks
  `login.success`/`json.after-AccountSwitch`, the four `addJs` (`meeting.js`, `openstreetmap.js`,
  `calendar-dialog.js`, `message.js`) + `addCss('calendar.css')`, `configMapping` with `caldav_server`,
  `jmap_server`, `default_protocol`, `auto_sync`, `sync_interval`, `allow_invites`),
  `plugins/caldav/config.go` (the plugin's own `calendar_sync` storage blob, main-account crypt key,
  additional-account password conversion), `plugins/caldav/client.go` (Basic-auth HTTP client, explicit header
  list so non-PROPFIND requests do not inherit `Depth: 1`), `plugins/caldav/calendars.go` (discovery + URL
  helpers + `DoPluginGetCalendars` incl. the read-only `default` fallback).
* Done when: after login the `calendar_sync` blob exists with PHP-identical JSON; `GetCalendars` returns the
  same list against the mock CalDAV server; the fallback calendar appears on discovery failure.

#### Step 30 — CalDAV plugin (part 2): collections and event read/create
* Read: `plugins/caldav/index.php` lines 545–740 (`DoCreateCalendar`, `DoUpdateCalendar`, `DoDeleteCalendar`)
  and 930–1330 (`parseICalendar`, `parseICalDate`, `tzidToUtcBasic`, `DoGetCalendarEvents`,
  `parseCalDAVResponse` at 1974–2010, `DoCreateCalendarEvent`).
* Deliver: `plugins/caldav/ical.go` (unfold, TEXT escape/unescape, `parseICalDate` + TZID→UTC, ATTENDEE and
  ORGANIZER parsing), `plugins/caldav/events.go` (`REPORT` calendar-query, multistatus parsing, the event JSON
  shape consumed by `calendar-dialog.js`: `uid summary dtstart dtend description location allDay href etag rrule
  rdate exdate recurrenceId sequence status organizer organizerName attendees`), `plugins/caldav/calendars.go`
  additions for MKCALENDAR (`CreateCalendar`) / PROPPATCH (`UpdateCalendar`) / DELETE (`DeleteCalendar`).
* Done when: a fixture VCALENDAR set lists identically to PHP; creating an all-day and a timed event yields the
  same ICS bytes; a PROPPATCH multistatus containing a 4xx is reported as failure; a calendar can be created
  with a unique slug, renamed/recoloured and deleted.

#### Step 31 — CalDAV plugin (part 3): event update/delete and recurrence
* Read: `plugins/caldav/index.php` lines 1330–1974 (`DoUpdateCalendarEvent`, `DoDeleteCalendarEvent`,
  `escapeICS`, `buildNewEventIcs`, `buildVEventDetailLines`, `buildDatePropertyLines*`, `formatIcsDateValue`,
  `updateSeriesIcs`, `buildOccurrenceOverrideIcs`, `addExdateToSeries`, `getVEventBlocks`, `veventBlockKey`,
  `mergeRecurrenceOverride`).
* Deliver: `plugins/caldav/recurrence.go` (series rewrite that keeps `RRULE`/`EXDATE`/overrides, `RECURRENCE-ID`
  override upsert, `EXDATE` insertion, VEVENT block indexing/merging), `plugins/caldav/events.go` additions
  (`UpdateCalendarEvent` with `Mode=series|occurrence`, `DeleteCalendarEvent`, fetching the current resource
  first so unknown properties survive).
* Done when: editing a whole series preserves existing exclusions and overrides; editing/removing one
  occurrence writes a `RECURRENCE-ID` override / adds an `EXDATE`; the resulting resources round-trip through
  the mock server unchanged.

#### Step 32 — CalDAV plugin (part 4): invites, attendees, iTIP mail
* Read: `plugins/caldav/index.php` lines 2010–2500 (iCalendar import helpers: `unfoldIcs`, `parseInvite`,
  `inviteProp`, `inviteMailAddress`, `escapeICSText`/`unescapeICSText`, `convertTzidLine`, `prepareImportIcs`,
  `removeVtimezoneBlocks`, `parseAttendeeLines`, `parseOrganizerLine`, `parseAttendeeInput`,
  `escapeICSParamValue`, `buildAttendeeLines`, `readAttendeesParam`, `inviteAttendees`, `buildMethodIcs`) and
  2500–3050 (`DoGetContacts`, `DoSendInvitations`, `DoProcessEventReply`, `buildReplyIcs`,
  `DoImportCalendarEvent`, `DoRespondToEvent`, `DoRemoveCalendarEvent`, `sendInviteReply`, `sendCalendarMail`,
  `updateEventPartstat`), plus `plugins/caldav/message.js` for the expected JSON.
  (Tight on context: split at line 2500 into "import helpers" + "actions" if needed.)
* Deliver: `plugins/caldav/invites.go` (`GetContacts` via the address-book provider, `ImportCalendarEvent` with
  `METHOD` stripping + UTC conversion + override merge, `RespondToEvent` building `METHOD:REPLY`,
  `ProcessEventReply`, `RemoveCalendarEvent` series vs occurrence, PARTSTAT rewrite) and
  `plugins/caldav/mail.go` (multipart e-mail with a `text/calendar; method=…` attachment sent through
  `smtpclient`; `SMTP.usePhpMail` is reported as unsupported since PHP `mail()` has no Go equivalent).
* Done when: `SendInvitations` mails every non-organizer attendee with the server's current ICS copy;
  `RespondToEvent` sends a valid `METHOD:REPLY` and updates the stored PARTSTAT; a `METHOD:CANCEL` invite
  removes the event or the single occurrence; the invite box JSON matches what `message.js` expects.

#### Step 33 — Hardening, CSP, caching and the differential harness
* Read: `Service.php` (headers, CSP/`SnappyMail\HTTP\CSP`, `SecFetch`), `Actions::cacheByKey`/`verifyCacheByKey`/
  `etag`, `MailSo/Base/Http::ServerUseCache`/`ServerNoCache`/`checkETag`, `snappymail/http/*`.
* Deliver: full CSP builder with plugin hook `main.content-security-policy` and nonce injection, Sec-Fetch rule
  matcher (`security.secfetch_allow` default `site=same-origin;site=none`), HSTS, ETag/`Expires`/
  `Cache-Control` helpers used by `Css`/`Lang`/`Plugins`/`Raw`/`ProxyExternal`, HTTP→HTTPS redirect,
  graceful `503` for `max_sys_getloadavg`. `Actions::cacheByKey`/`verifyCacheByKey` are introduced as no-op stubs
  in Steps 12–13c; this step replaces them with the real ETag/`304` handling.
* Also deliver the harness: `make diff-record` (runs the PHP backend via `php -S` and the Go binary against
  copies of the same data folder, stores normalised responses under `go-backend/testdata/<step>/`),
  `make diff-test` (Go test that diffs normalised output: `epoch`, nonces, `Date`, mtimes and random ids
  masked), and CI wiring so both commands run on PRs.
* Done when: `make diff-test` is green for every endpoint exercised by Steps 9–13 and 27–32; a CSP report POST
  is logged; a second request with `If-None-Match` yields `304` on `Css`/`Lang`/`Plugins`.
* Status: the CSP hook, the ETag/`304` helpers, the `max_sys_getloadavg` guard and `make diff-record`/
  `make diff-test` exist. Revision R4 widened the committed recording to the twenty-two request groups of
  [R4](#r4--php-golden-recording-and-wider-step-33-coverage) and turned the check into a name-indexed coverage
  test; the committed fixture still holds **Go recordings only** (there is no PHP binary in this tree), so the
  PHP column is recorded by `make diff-test-ci` in CI — see [R4](#r4--php-golden-recording-and-wider-step-33-coverage).
* Status (PHP column in `make test`): `make test` now runs the PHP comparison itself. `diff-test-php` records
  both backends into `.diff/php-column.json` — never into the committed fixture, which stays the Go regression
  baseline — and then asserts with `SNAPPYMAIL_DIFF_STRICT=1` that the current Go answers equal the PHP ones.
  A machine without a usable PHP backend cannot run that step: `make test SKIP_PHP=1` skips it with a printed
  warning, everything else fails the run. Of the 111 cases 62 are compared against PHP, 2 are `AssetDependent`
  (the built bundles) and 47 are `Case.PHPExempt`, each with its reason in `cases.go`: the mailbox-bound groups
  of Steps 8/15–24 (the harness starts no mock IMAP/SMTP/Sieve/CalDAV server, so the login of their setup step
  fails and PHP then reports its own null-account fatals and notification codes where Go answers
  `InvalidToken`), plus five cases the reference backend answers in an environment specific way
  (`?/Lang/0/App` is truncated, `?/Test` prints nothing, `?/ProxyExternal` answers an empty `200`, and
  `AdminLogin` dies on the host's missing `filter` extension). Those need the mock servers of R4's remaining
  work — no response, code or format the Go backend produces was relaxed to make the comparison pass.
  Supporting normalisation was added instead, each rule semantically sound on its own: a bodiless answer
  carries no `Content-Type` (PHP stamps its `default_mimetype`, Go omits it), both wordings of a failed
  connection mask to `SOCKET ERROR`, and the `rl.I18N` block of a `?/Lang` body is canonicalised because PHP
  emits it in insertion order and Go sorted. One real incompatibility the comparison found was fixed rather
  than exempted: `?/Upload`, `?/UploadContacts` and `?/UploadBackground` reported `AuthError` (102) where PHP's
  `getAccountFromToken()` throws `InvalidToken` (101, "Account undefined").

---

### Open revisions (R1–R4)

These four items are the result of a full audit of this tree against every "Done when" clause above.
`go build ./... && go vet ./... && go test ./...` is green and all 30 packages pass, so none of them is a test
failure: each one is either *missing wiring* or a *missing port*. The Go code exists, is unit-tested in its own
package, and is simply never reached by a production binary.

They are independent of each other and may land in any order. They change no compatibility contract defined
above (INI layout, crypt format, storage paths, JSON shapes, notification codes, hook names). Like the numbered
steps, each ends with the same verification shape — `go build ./... && go vet ./... && go test ./...` plus its
own acceptance check — and none of them may "fix" a PHP quirk.

| Revision | Repairs the "Done when" of | Kind |
| --- | --- | --- |
| R1 — `Login`/`Logout`/`ResealCryptKey` | Step 8 | missing HTTP surface |
| R2 — `MessageStreamer` and IMAP hooks | Steps 12, 14 | missing wiring |
| R3 — `BuildHtml`/`ConvertHtmlToPlain` | Step 19 | missing port |
| R4 — PHP golden and Step 33 coverage | Step 33 | missing harness coverage |

#### R1 — Login, Logout and ResealCryptKey on the JSON service

* **Symptom:** the webmail cannot be entered. All three actions answer
  `{"Action":"Login","Result":false,"code":999,…}` (`UnknownError`), so the login form never leaves the loading
  screen and logout never clears the session.
* **Frontend call sites** (all `POST ?/Json`):
  * `LoginUserView.submitCommand()` → `Remote.request("Login", …)` with a `FormData` carrying `Email`,
    `Password`, `language` and `signMe` (`snappymail/v/0.0.0/static/js/app.js`). It maps a returned
    `InvalidInputArgument` (903) to `AuthError` *client side*, so the server must not remap it.
  * `AppUser.logout()` → `Hs.request("Logout", …)`.
  * `AskPopupView.cryptkey()` → `Hs.post("ResealCryptKey", null, {passphrase})`, and it **retries** while the
    answer is `code === 111`, which is why the crypt-key failures must keep their notification code.
* **Root cause:** Step 8 delivered the flow — `auth.Login.DoLogin()`/`DoLogout()` with sign-me,
  `login.fault_delay`, language persisting, the `login.credentials*`/`filter.account`/`login.success` hooks and
  `AuthLog` — and Step 27 delivered `account.MainAccount.ResealCryptKey()`, both with package tests. But the
  package comment of `internal/auth/login.go` says "The HTTP surface is not part of this step", and neither
  Step 9 (the dispatcher) nor Step 10 (AppData) lists the three actions, so nobody registered them:
  `handler.NewDispatcher()` registers 15 action groups and none of them is login. The only production caller of
  the flow today is `?/Sso` (Step 13a), through `service.AppData.newLogin()`.
* **Change:**
  * New `internal/handler/login.go` with `RegisterLogin(d *Dispatcher)` and three handlers, plus a
    `LoginFactory func(session Session) LoginFlow` entry on `handler.Options` so the package stays off the
    cookie/crypt stack — the same shape as `AccountsFactory`/`AdminPanelFactory`:
    - `doLogin` — build the flow and call
      `DoLogin(auth.LoginParams{Email, Password, SignMe: !phpEmpty(GetParam("signMe", 0)), Language: stringParam("language", "")})`;
      return the error unchanged (the dispatcher renders 102/104/903/111), else
      `ctx.DefaultResponse(ctx.buildAppData(false), nil)` — the same helper `doAdminLogin` already uses.
    - `doLogout` — `DoLogout()`, then `ctx.TrueResponse(nil)`. The dispatcher already skips the `XToken` check
      for this action (`logoutAction`); do **not** add a second exemption. `Login` stays token checked like
      every other action (PHP's `if ('Logout' !== $sAction)`), which works because the client always fetches
      `?/AppData` first and echoes `System.token` back in `XToken`/`X-SMTP-Token`.
    - `doResealCryptKey` — `ctx.MainAccount(true)` (the *main* account, never the selected additional one) and
      `main.ResealCryptKey(ctx.AccountContext(), ctx.stringParam("passphrase", ""))` →
      `ctx.DefaultResponse(ok, nil)`, letting a `CryptKeyError` (111) propagate as a `ClientError`.
  * `internal/service` implements the factory by exporting the existing `AppData.newLogin(w, r)` as
    `AppData.NewLogin` (keeping the unexported name as a thin alias for `Sso`), so `?/Sso` and `DoLogin` share
    exactly one construction path.
  * **Fix the `IMAPLogin` gap in that factory as part of R1.** `service.AppData.newLogin()` currently leaves
    `auth.Login.IMAPLogin` nil, and `auth.Login.imapConnect()` treats a nil callback as "skip the check" — so
    today `?/Sso` logs a user in **without validating the password against IMAP**. The factory must set
    `IMAPLogin` exactly like `service.Accounts.newLogin()` does
    (`imapclient.ConnectAndLogin(target, cfg, hooks, logger)` followed by `Close()`), after which SSO reports
    102 for a stale stored password like PHP.
  * Register `RegisterLogin(dispatcher)` in `NewDispatcher()` and wire `options.Login` in `main.go` next to
    `options.AdminPanel`.
* **Compatibility notes:** `auth.LoginProcess()` already writes the SESSION storage entry *before* the cookies
  (so a login that cannot seal the account cookie still leaves a usable session) and fires `login.success`
  before `SetAuthToken()` ("Must be here due to bug #1241"). The handler must therefore build AppData from the
  *same* `*service.Session`/`*auth.Authenticator` instance — which `AppData.Build()` does, because it resolves
  the account through the request authenticator and `SetMainAuthAccount()` updated that instance in place. No
  new cookie names and no new storage keys.
* **Done when:** `POST ?/Json` with `Action=Login` and valid credentials returns `Result.Auth === true` with a
  non-empty `Result.System.token` and sets `smaccount`/`smsession` (plus `smremember` when `signMe=1`) identical
  to the PHP backend; a wrong password returns 102 after `login.fault_delay`; `Action=Logout` returns
  `Result=true` and clears `smaccount`, `smsession` and the sign-me data; `Action=ResealCryptKey` returns true
  for the correct passphrase and 111 for a wrong one; `?/Sso` with a valid hash still logs in and with an
  invalid stored password now answers 102 instead of silently succeeding. All of these are added to the
  differential harness by R4.
* **Status: implemented** (`internal/handler/login.go`, `internal/service/login.go`, wiring in `main.go`).
  Two implementation notes, both forced by the "same authenticator" requirement above:
  * `LoginFactory` is `func(w http.ResponseWriter, r *http.Request, session Session) LoginFlow`. The flow writes
    its cookies to the response and needs the request host for `login.determine_user_domain`/`AuthLog`, exactly
    like `ServiceSso` — so `service.AppData.NewLogin()` builds it on the action's `*auth.Authenticator` (writer
    from the authenticator, request from its `cryptox.Jar`, see `Jar.Request()`), not on a session rebuilt from
    the request cookies.
  * `handler.Options.AppData` is now `AppDataFactory func(w, r, session Session, admin bool) map[string]any`, so
    `DoLogin`/`DoAdminLogin` render the document from that same session. Nothing else changed: no new cookie
    names, storage keys or notification codes, and `?/Sso` shares the one construction path
    (`AppData.loginFlow()`).

#### R2 — MessageStreamer and the IMAP plugin hooks in main.go

* **Symptom** — two failures of the same kind (state built by `main.go` never reaches the ported code):
  1. `?/Raw/View`, `?/Raw/Download`, `?/Raw/ViewThumbnail` and `?/Raw/ViewAsPlain` of a message part always log
     "False result" and answer an empty `200`. Inline attachment preview, `.eml` download, text/plain preview and
     "view as plain" are dead. The `fileHash` branch (uploaded attachments and the `AttachmentsActions` zip),
     `?/Raw/UserBackground` and `?/Raw/Contacts{Vcf,Csv}` *do* work, which makes the failure look selective.
  2. `imap.before-connect`, `imap.after-connect`, `imap.before-login` and `imap.after-login` never fire outside
     `internal/imapclient`'s own tests, and neither do the `login.*` hooks of `DoAccountSetup`/`DoAccountSwitch`.
* **Root cause:**
  1. Step 12 could not import Step 14's client yet, so `service/raw.go` reaches the MIME parts through the
     `service.MessageStreamer` interface. `service.Options.MessageStreamer` is only ever assigned by
     `internal/service/raw_test.go` (`fakeStreamer`); `newAppData()` in `main.go` leaves it nil, so `rawSmart()`
     returns false before touching IMAP. The real implementation, `*mail.Client.MessageMimeStream()` (written in
     Step 20), satisfies the interface and is unused in production.
  2. `service.Mail` has a `Plugins account.Hooks` field that `service.NewMail()` never assigns, so `Connect()`
     calls `imapclient.ConnectAndLogin(resolved, cfg, nil, logger)`. `main.go` does the same with a literal `nil`
     in the `imapLogin`/`unread` closures it hands to `service.NewAccounts`, and
     `service.AccountsOptions.Plugins` is likewise never set. The hook plumbing in `imapclient`,
     `sieveclient` and `smtpclient` therefore only runs in tests.
* **Change:**
  1. Because the streamer needs the IMAP login of the request, replace the field with a factory mirroring
     `handler.Options.Mail`:
     `service.Options.NewMessageStreamer func(w http.ResponseWriter, r *http.Request) MessageStreamer`.
     `rawSmart()`/`rawViewAsPlain()` resolve it once per request and keep reporting "False result" when it is
     nil, so the existing package tests stay valid. `main.go` wires it to the same
     `service.NewMail(w, r, newSession, cfg, logger)` the `?/Json` dispatcher uses, then `Connect()`.
     **Reuse matters:** `service.AppData` must memoise the per-request `Mail`/`*mail.Client` (PHP's
     `Actions::$oMailClient` does the same), so rendering a message with three inline images opens *one* IMAP
     connection, not four. A failed connect yields a streamer that reports false, which is the `False result` a
     guest gets in PHP.
  2. Add the hooks to the mail layer: give `service.NewMail()` a `Plugins account.Hooks` argument (the field
     already exists), pass `pluginManager` from `main.go`, set `Plugins: pluginManager` in
     `service.AccountsOptions`, and pass `pluginManager` as the third argument of the two
     `imapclient.ConnectAndLogin(...)` closures.
  3. While in `service/raw.go`: `rawLog()` is a documented no-op, so a 404 for a deleted message or a broken
     RawKey is undiagnosable. Write the "Empty action"/"Unknown action"/"False result" lines through
     `service.Options.Logger` in the `SERVICE` category, like `ServiceRaw()` does.
* **Compatibility notes:** hook names and argument order are the contract —
  `(account, client, *settings)` for `imap.before-connect`/`after-connect`/`before-login` and
  `(account, client, result, *settings)` for `imap.after-login`; `imapclient.ConnectAndLogin()` already emits
  exactly that, so wiring is enough. Nothing here changes what `?/Raw` answers once a part is found: the
  headers (`Content-Type`, `Content-Disposition`, `Accept-Ranges: bytes`, `Content-Transfer-Encoding: binary`),
  the `.pdf` MIME override, the 250 character `clearFileName()` limit, the 48 px thumbnail and the
  `206`/`Content-Range` behaviour of `Range: bytes=10-20` are implemented and tested already.
* **Done when:** against a test mailbox, `View`/`Download` of an inline PNG and of a PDF part return the same
  status, headers and body as the PHP backend; `Range: bytes=10-20` on `Download` answers `206` with
  `Content-Range`; `ViewThumbnail` answers a 48×48 PNG; `ViewAsPlain` answers `text/plain`; a message with three
  inline images is served over exactly one IMAP connection; a spy plugin registered through `plugin.Manager`
  observes all four `imap.*` hooks for a `DoFolders` request and the `login.*` hooks for `DoAccountSetup`; with
  `plugins.enable = Off` nothing changes.
* **Status: implemented** (`internal/service/appdata.go`, `internal/service/mail.go`, `internal/service/raw.go`,
  wiring in `main.go`). Three implementation notes:
  * `service.Options.NewMessageStreamer` is threaded to `service.NewMail(w, r, newSession, cfg, plugins, logger)`,
    the very same constructor the `?/Json` dispatcher's `handler.Options.Mail` uses, so `?/Raw` and the Do*
    actions share one mail layer per request. `*service.Mail` implements `MessageStreamer` itself
    (`Connect()` memoises the connection, a failed connect reports false), which is the "streamer that reports
    false" of a guest. `AppData.MessageStreamer()` memoises it per `*http.Request` (the Go form of
    `Actions::$oMailClient`), sweeping the entries of finished requests; without the factory the branches keep
    answering `False result`, so the package tests of Step 12 stay valid.
  * The reuse is *per request*, exactly like PHP: one HTTP request serves one `?/Raw` part, and the browser asks
    each inline image with its own request. What the memo removes is a second `Connect()` inside one request
    (a thumbnail falling back to the original, a request that touches two parts), which used to open a second
    connection whenever the factory was called twice.
  * `rawLog()` writes through `service.Options.Logger` at `logx.Error` in the `SERVICE` category, which is where
    `ServiceRaw()`'s category-less `logWrite($sRawError, LOG_ERR)` lands. The `PATHS` dump line PHP adds is not
    ported (the path vector of the failed request is already logged by the router's debug line).

#### R3 — HtmlUtils::BuildHtml and HtmlUtils::ConvertHtmlToPlain

* **Symptom:** composing HTML mail loses three features the PHP backend has, and the plain alternative of a
  composed message is whatever the client sent (often nothing):
  * the HTML body reaches the recipient unsanitised, so `<script>`, `<iframe>`, `<object>`, `<svg>`, `<style>`,
    `<link>`, `<meta>`, `<title>`, `<video>`/`<audio>`, `<map>`/`<area>`, `<base>`, `<embed>` and every `data-*`
    attribute survive — the PHP builder removes them and rebuilds the document;
  * inline images referenced as `data:` URLs are not extracted into `cid:` parts, so pasted images break;
  * the `attachments[<tempName>]` loop passes `Linked: false` unconditionally
    (`handler/messages_send.go`), so the `multipart/related` structure PHP produces is not reproduced.
* **Root cause:** `MailSo\Base\HtmlUtils` is the only PHP file in the compose path with no Go counterpart.
  Step 19 recorded it as a step-split partial (`messages_send.go` header: "HtmlUtils::BuildHtml() (inline image
  extraction) and HtmlUtils::ConvertHtmlToPlain() are not ported"), and the dependency table above reserves
  `github.com/microcosm-cc/bluemonday` for "`MailSo\Base\HtmlUtils::ClearHtml` sanitising" — that module sits in
  `go.mod` as an unused indirect, so neither the port nor the intended library path exists.
* **Change:** add `internal/mime/html.go`:
  * `BuildHTML(html string) (string, FoundParts)` — the exact rewrite order of `HtmlUtils::BuildHtml()`:
    `<o:p></o:p>` dropped, `<o:p>`/`</o:p>` → `<span>`/`</span>`, empty `<p>`/doctype/`<?xml …?>` removed, the
    `<html>`/`<body>` attribute sets captured and stripped of `xmlns`, the `aRemoveTags` list deleted
    (`svg link base meta title script bgsound keygen source object embed applet mocha iframe frame frameset
    video audio area map head style`), then the attribute rewrites: `data-x-src-broken`/`data-x-src-hidden`
    elements removed, `data-x-src-cid` → `src="cid:…"` (collecting the cid), `data-x-src` → `src`,
    `data-x-style-url` → `style` `background-image`/`list-style-image`/`content` `url(cid:…)`, all remaining
    `data-*` attributes dropped, and `src="data:image/…"` replaced by `cid:<md5(src)>@<microtime>` with the
    original data URL collected for the attachment loop. Emit the
    `<!DOCTYPE html><html><head><meta http-equiv="Content-Type" …></head>…</html>` wrapper PHP produces.
  * `ConvertHTMLToPlain(text string) string` — the `StripSpaces()` prefix plus the heading
    (`\n\n#…`), `\r`/`[\n\t]+`/script/style/title removal, `</hN>`, `<p>`, `<br>`, `<b>`, `<i>`, list,
    `<a href>`, `<hr>`, table/row/cell replacements and the
    `html_entity_decode(ENT_QUOTES|ENT_SUBSTITUTE|ENT_HTML401, 'UTF-8')` tail.
  * Wire it in `handler/messages_send.go::buildMessage()`: the `html` branch calls `BuildHTML()`, injects
    `linkedData` as `<script type="application/ld+json">` before `</head>`, and falls back to
    `ConvertHTMLToPlain()` when the client sent no `plain`; the collected `data:` URLs become
    `BuildAttachment` entries with `Inline: true, Linked: true, ContentID: "<cid>"`, and the `attachments` loop
    sets `Linked: in_array(trim(trim(cid), "<>"), foundCids)` instead of `false`.
  * Sanitising policy: either hand-roll the allow-list to match the PHP output or use the already-declared
    `bluemonday` policy, whichever keeps the golden diff smaller. If `bluemonday` stays unused, delete it from
    the dependency table rather than leaving a phantom row (see the smaller follow-ups below).
* **Compatibility notes:** PHP rebuilds the document (`DOMDocument::saveHTML($body)`), which normalises quoting
  and void elements, so the contract is the raw stream handed to SMTP, not the input HTML.
  `BuildHtml()` mutates `$aFoundCids`/`$aFoundDataURL` by reference — keep that as an explicit result value. The
  `md5(microtime())` id is randomised, so the diff harness masks it (see R4). Step 17 is deliberately *not*
  touched: `DoMessage()` returns the raw `html`/`plain` of the MIME parts and the frontend sanitises
  (`rl.Utils.cleanHtml`), exactly like PHP.
* **Done when:** `DoSendMessage` for (a) an HTML body with a pasted `data:` image, (b) an HTML body containing a
  `<script>` and a `data-x-src-cid` image, and (c) an HTML body without a `plain` alternative produces a raw
  SMTP stream byte-identical to the PHP backend apart from the boundary and the message id; `DoSaveMessage`
  produces the same draft; the inline image is a `multipart/related` part with the same `Content-ID` and
  `Content-Disposition: inline`.
* **Status: implemented** (`internal/mime/html.go`, `internal/mime/html_test.go`, wiring in
  `internal/handler/messages_send.go`). Implementation notes:
  * `BuildHTML()` walks the flattened body with `golang.org/x/net/html`'s **tokenizer**, never its tree
    builder: the HTML5 tree builder inserts an implied `<tbody>`, re-parents misnested nodes and closes `<p>`
    on block content, none of which libxml2's HTML4 parser does, so a tree walk would widen the diff. The
    serialiser reproduces `htmlNodeDumpOutput()` (lowercased names, double-quoted attributes, `&`/`<`/`>`/`"`
    escaped, `htmlIsBooleanAttr` names bare, void elements without an end tag) and drops whitespace-only text
    nodes like `DOMDocument::$preserveWhiteSpace = false` does.
  * `FoundParts` replaces the three by-reference PHP arrays (`Cids`, `DataURLs`, and `ContentLocationURLs`,
    which `BuildHtml()` never fills). `dataURLID` is a package variable so the tests — and R4's masking rules —
    can pin or neutralise `md5(microtime())`.
  * `linkedData` is injected with `SetEscapeHTML(false)` plus a literal `/` → `\/` rewrite, matching PHP's
    `json_encode()` *without* `JSON_UNESCAPED_SLASHES` (the main JSON envelope deliberately uses the unescaped
    form; this call does not). Non-ASCII stays raw UTF-8 instead of PHP's `\uXXXX`, which is semantically the
    same JSON.
  * The plain alternative is derived from the **already hooked** HTML (`filter.message-html` runs before
    `ConvertHtmlToPlain()`), and PHP's `$plain ?: …` is kept, so a client `plain` of `"0"` is also replaced.
  * Deviation, noted rather than fixed: PHP iterates the *live* `DOMNodeList` of `getElementsByTagName()` while
    removing nodes, so it drops only every other same-name sibling; this port removes all occurrences (identical
    for the single `<script>`/`<iframe>` cases above). `ConvertHTMLToPlain()` keeps the `[\n\t]+` → `" "`
    replacement that runs *after* the heading callback, so the `\n\n` a heading inserts is collapsed again —
    exactly like PHP.

#### R4 — PHP golden recording and wider Step 33 coverage

* **Symptom:** `make diff-test` passes, but it is a *regression* check, not a differential one.
  `testdata/step33/fixtures.json` holds a `go` response for every case and **no** `php` response at all
  (`phpBaseURL` is empty), and `Step33Cases()` lists only ten requests: `Ping`, `Json/Version`, both AppData
  documents, `Lang`, `Css`, `Plugins`, `CspReport`, the index page and one static bundle. Everything Steps 12,
  13a/b/c, 15–27 and 29–32 define — where a semantic difference between the backends is most likely — is
  uncompared.
* **Root cause:** the harness was written to be runnable offline, so `make diff-record` passes `-no-php` and
  `diffharness.Replay()` was kept deliberately minimal: one shared `http.Client` with no cookie jar, no setup
  request, no way to send a body *and* keep the resulting session, and no fixture IMAP/SMTP/Sieve/CalDAV
  server. The PHP side additionally needs `php -S` plus an `.htaccess`-equivalent rewrite, and the recorder
  refuses a PHP recording that does not answer every case with a non-5xx status (`usablePHPRecording()`), so an
  unconfigured PHP backend silently degrades to a Go-only fixture.
* **Change:**
  * `cmd/diffrecord`: record the PHP side in CI — start `php -S 127.0.0.1:<port> -t ../public_html` (or honour
    `PHP_URL` for an already running server) against a *copy* of the same data folder as the Go backend. Keep
    the `-php`/`-no-php` semantics, add `-require-php`, and make `-php` fail the run (not warn) when the
    recording is unusable, so a Go-only fixture can never be committed by accident. Add a `diff-test-ci`
    Makefile target that runs `diff-record-php` followed by `diff-test`.
  * `internal/diffharness`: a per-backend cookie jar plus an optional `Setup []Case` sequence replayed before
    the measured case (so `AppData` → `Login` → `Folders` works and `System.token` is echoed back as
    `X-SMTP-Token`, the way `app.js` does); `Case.Headers` already exists, but the token has to be extracted from
    the setup response. `Replay()` optionally receives the same mock IMAP/SMTP/Sieve/CalDAV endpoints the package
    tests use (`imapclient/mock_test.go`, `smtpclient`, `sieveclient`, `plugins/caldav`), with both backends
    pointed at them through a generated `domains/<host>.json` in the prepared tree.
  * `Step33Cases()` additions, grouped so a failure names the step:
    - Step 8: `AppData` → `Login` (good and bad password) → `Logout`, `ResealCryptKey` (true/111).
    - Step 12: `Upload` then `Raw/Download` of the returned hash; `Raw/View|ViewThumbnail|ViewAsPlain` of a
      fixture message part; `Raw/UserBackground`; `Raw/Contacts{Vcf,Csv}`.
    - Step 13: `Mailto?to=mailto:…`, `Sso?hash=…` (twice, for single use), `Test`,
      `ProxyExternal/<urlsafe-b64>` (enabled, disabled, not-an-image).
    - Steps 15–21: `Folders`, `FolderCreate/Rename/Delete/Settings/Checkable/Information`,
      `MessageList` (page 1, page 2, one search, one thread), `Message`, `MessageSetSeen`, `MessageSetFlagged`,
      `MessageMove`, `MessageCopy`, `MessageDelete`, `SaveMessage`, `SendMessage`, `MessageUploadAttachments`,
      `AttachmentsActions{zip}`, `SettingsUpdate` (full parameter set), `Quota`, `Suggestions`, `AppDelayStart`.
    - Steps 22–24: `Contacts`, `ContactSave`, `ContactsDelete`, `Filters`,
      `FiltersScriptSave/Activate/Delete`, `AccountsAndIdentities`, `IdentityUpdate`, `AccountSwitch`.
    - Step 27: `AdminLogin`, `AdminSettingsGet/Set/Update`,
      `AdminDomainList/Load/Save/Delete/Disable/Match`, `AdminPackagesList`, `AdminInfo`, `AdminQRCode`.
    - Steps 29–32: every CalDAV `Plugin*` action against the mock CalDAV server (`GetCalendars`,
      `CreateCalendar`, `UpdateCalendar`, `DeleteCalendar`, `GetCalendarEvents`, `CreateCalendarEvent`,
      `UpdateCalendarEvent`, `DeleteCalendarEvent`, `ImportCalendarEvent`, `RespondToEvent`,
      `RemoveCalendarEvent`, `SendInvitations`, `ProcessEventReply`, `GetContacts`).
  * Normalisation additions discovered on the way: CalDAV `uid`/`etag` values, the `zip` entry list and the
    `md5(microtime())` `cid` ids need masking rules; `Set-Cookie` stays excluded (it is), but the *jar* has to be
    replayed — a harness change, not a fixture change.
* **Compatibility notes:** a fixture recorded against a different PHP version or a different `data` fixture
  tree is not comparable — the recorder already writes `phpBaseURL`, and the data folder must be the *prepared*
  one (`diffharness.PrepareInstallTree()`), never the developer's checkout. The three explicitly deferred items
  below (remote plugin installation, `DoAdminUpgradeCore`/`DoAdminBackup`, LESS compilation) stay out of the
  fixture and are asserted as "rejected with the documented message" instead.
* **Done when:** `make diff-record-php && make diff-test` is green with a populated `php` column for every group
  above; deleting the `php` block of one case makes `diff-test` fail; CI runs both commands on every PR.
* **Status: implemented** (`internal/diffharness/{cases,replay,coverage,datatree,install,normalize}.go`,
  `cmd/diffrecord/main.go`, `Makefile`, `.github/workflows/go-backend.yml`). Implementation notes:
  * `Step33Cases()` now lists 111 requests in twenty-two groups (Steps 2/8/9/10/11/12/13/15/16/17/18/19/20/21/22/23/24/27/29/30/31/32),
    each with a `group` so a failure names the step, and with a `setup` sequence where a session is needed. The
    fixture is indexed **by name** against that list, so a case the code adds is visible instead of silently
    ignored, stale recordings are reported, and `CoverageProblems()` is what turns a Go-only fixture into a
    failure. `make diff-test-ci` sets `SNAPPYMAIL_DIFF_STRICT=1`, which also refuses to write a recording.
  * `Replay()` gives every measured case its own cookie jar and replays its `setup` first, so `AppData` → `Login`
    → `Folders` works and an authenticated group no longer leaks into the guest cases that follow it. The
    connection token of `AppData` is captured from the JSON body and echoed as **`X-SM-Token`** — the header
    `static/js/boot.js` actually sets and `ServiceJson()` validates; the `X-SMTP-Token` spelling in the change
    list above is a typo in this document and was *not* ported. `capture`/`{{name}}` placeholders chain a
    response value into a later target or body (an upload into a `?/Raw` download), and `multipart` covers
    `?/Upload`, `?/UploadContacts` and `?/UploadBackground`.
  * Both backends replay against a **prepared** data folder (`WriteDataTree`: constant `SALT.php`, `INSTALLED`,
    `configs/application.ini` with `login.fault_delay = 0` and a bcrypt admin password, the app default domain,
    `domains/disabled`, the test domain and the `plugins/caldav` copy). The PHP side gets its own
    `php -S`-servable tree (`PreparePHPInstallTree`) because this checkout's root `include.php` hardcodes
    `APP_DATA_FOLDER_PATH`; `public_html/` only holds `translate.php`, so the SPEC's `-t ../public_html` is not
    usable. The recorder starts `php -S`, or uses `PHP_URL`, and `-php`/`-require-php` now fail the run when the
    recording is unusable (`-no-php` remains the explicit offline opt-in).
  * Because the PHP column requires a PHP binary plus a mail server, the *mock* endpoints stay outside the
    harness: they are passed in as `-imap/-smtp/-sieve/-caldav` (or `SNAPPYMAIL_DIFF_{IMAP,SMTP,SIEVE,CALDAV}`)
    and written into the test domain of the prepared data folder. Without them the mailbox-bound cases cannot
    be compared at all: the login of their setup step fails on both backends, after which PHP runs the action
    with a null account and answers its own fatals and notification codes (`999`, `400`–`404`, `901`, …) where
    Go answers `InvalidToken` — measurably *not* "the same refusal", which is why those cases are `PHPExempt`
    (see the Step 33 status note) and the admin/CalDAV groups, which do agree, stay compared.
  * Normalisation gained the rules the new rows need: CalDAV `uid`/`etag` (the generated `event-…` uid), the
    upload `tempName`/background `hash`, the R3 `cid:<md5>@<microtime>` ids, the zip RawKey (a `fileHash`
    payload), `Plugins/0/…` plugin hashes, embedded `date`/`etag`/`last-modified` report lines, HTTP timestamps,
    loopback `host:port` values and the Go wording of a socket error. Every **ETag** header is masked: both
    variants (file validator, `Actions::etag()` over a cache key holding `Plugins\Manager::Hash()`) embed an
    absolute install path, so they can never be equal across two installations.
  * Deviations, noted rather than fixed: the committed fixture is a **Go recording only** (`phpBaseURL` empty),
    so `diff-test` stays the Go regression baseline while the PHP column is proven by `make test`
    (`diff-test-php`, which records into `.diff/`) and by `make diff-test-ci` in CI; and the `?/Test` row's body is a digest of a report that embeds the headers of
    the backend it probes, hence the date/etag masking above.

#### Smaller follow-ups (not part of R1–R4)

The same audit found these. None blocks a release; all are one-liners, deletions or documentation corrections:

* `service.Options.PdoDrivers` is never set by `main.go`, so `AdminAppData.supportedPdoDrivers` is `[]` and the
  admin panel hides the "database type" select although `modernc.org/sqlite` is linked in. Set
  `PdoDrivers: []string{"sqlite"}` (a static set, not a runtime probe) and keep `handler.goCapabilities()` and
  `validPdoType()` in sync with it.
* `DoMessage` does not run the `security.auto_verify_signatures` branch of the PHP method (the S/MIME and
  PGP verification of a signed message) and the `DoMessage`/`DoMessageList` `verifyCacheByKey()`/`cacheByKey()`
  ETag handling is a no-op because the JSON envelope is written after the handler returns. Both are documented
  in `messages_view.go`/`messages_list.go`; either port them (the streaming endpoints already solve the ETag
  part in `service/cache.go`) or keep them in the deferred list below.
* `MULTIDOMAIN` is not ported: `main.resolveInstallTree()` hardcodes `privateName = "_default_"` and
  `data/INSTALLED` is never read, so a multi-domain installation cannot be served at all. The data
  compatibility section above currently reads as if it could; say so explicitly or port the switch.
* `go.mod` still lists `emersion/go-imap`, `go-smtp`, `go-message`, `go-sasl`, `xdg-go/scram`,
  `microcosm-cc/bluemonday`, `gopkg.in/ini.v1` and `golang.org/x/oauth2` as `// indirect` although every one of
  them is re-implemented in-repo. Either use them or drop them together with the matching rows of the dependency
  table. R3 already decided this for `bluemonday`: it is unused (see the dependency table), so the module and its
  `douceur`/`gorilla/css` dependencies can go in the same pruning pass.
* `internal/brotliprobe/` and `internal/domainprobe/` are empty directories left over from Steps 1 and 4 and
  should be deleted.
* The Layout section above promises an `internal/message/` package ("Folder/Message/Identity JSON models with
  MailSo-identical field names"); the models live in `mail`, `imapclient` and `account` instead. Either create
  the package or correct the Layout.
* This document says plugin settings live in `configs/plugin-<name>.ini`; both backends actually use
  `configs/plugin-<name>.json` (`RainLoop\Config\Plugin::__construct`, `internal/plugin/config.go`). The `.ini`
  is only the legacy file that `Load()` migrates away.

---

### Deferred / explicitly out of scope

* Remote plugin installation and the SnappyMail repository client (`DoAdminPackageInstall`,
  `DoAdminPackageDelete`) — plugins are build-time only; the admin UI must report that clearly.
* `DoAdminUpgradeCore` and `DoAdminBackup` — core upgrades and backups stay a PHP/ops task.
* LESS compilation (`.less` themes/plugins) — plain CSS only for `Gazellemail` + `caldav`.
* CardDAV/DAV, OAuth2/SSO-provider and the remaining bundled plugins — not enabled for the Go backend.
* Byte-identical output is not required; where PHP output is non-deterministic (ordering of map keys, random
  ids, timestamps) the diff harness normalises it.
