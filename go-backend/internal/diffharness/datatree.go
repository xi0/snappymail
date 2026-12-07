package diffharness

// A deterministic data folder for the harness.
//
// Revision R4 requires both backends to replay against the *prepared* install
// tree, never the developer's checkout: a recording made against a different
// data folder is not comparable. This file writes that tree — the salt, the
// installed marker, configs/application.ini, the domain configuration and the
// plugin folders — so the Go binary (`-data`) and the PHP backend
// (APP_DATA_FOLDER_PATH) read exactly the same files.
//
// The values that end up in a response are fixed:
//
//   - SALT.php is a constant, so APP_SALT (and with it every RawKey's
//     accountHash) is identical on both backends;
//   - login.fault_delay is 0, because a refused login would otherwise sleep for
//     the PHP default of five seconds per authenticated case;
//   - the test domain points at the endpoints the caller passes in (the mock
//     IMAP/SMTP/Sieve servers); without them it points at a closed port, so an
//     unauthenticated recording stays a guest refusal instead of talking to a
//     real server.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// HarnessVersion is the APP_VERSION the harness exercises (SNAPPYMAIL_DEV),
// see install.go.
const HarnessVersion = "0.0.0"

// The login of the prepared test domain. A recording made with another account
// is not comparable, so the case list of cases.go uses these constants.
const (
	HarnessDomain        = "example.com"
	HarnessEmail         = "user@example.com"
	HarnessPassword      = "secret"
	HarnessAdminPassword = "secret"
	// HarnessClosedPort is where the test domain points when the caller supplies
	// no mock endpoints: connecting to it fails immediately.
	HarnessClosedPort = 1
	// HarnessPlugin is the build-time plugin both backends load.
	HarnessPlugin = "caldav"
)

// harnessSalt is the content of data/SALT.php. PHP stores the raw file content
// and derives APP_SALT = md5(salt . privateName . salt), so a fixed value keeps
// the derived keys — and therefore the RawKeys of a response — stable.
const harnessSalt = "<?php //snappymail-diffharness"

// Endpoints are the mock mail services the test domain points at.
type Endpoints struct {
	// IMAP is "host:port" of the IMAP server.
	IMAP string
	// SMTP is "host:port" of the SMTP server.
	SMTP string
	// Sieve is "host:port" of the ManageSieve server.
	Sieve string
	// CalDAV is the base URL of the CalDAV server.
	CalDAV string
}

// Empty reports whether no endpoint is configured.
func (e Endpoints) Empty() bool {
	return "" == e.IMAP && "" == e.SMTP && "" == e.Sieve && "" == e.CalDAV
}

// DataOptions is the installation state written by WriteDataTree.
type DataOptions struct {
	// RepoRoot is the repository checkout the default domain (and the plugins)
	// are copied from.
	RepoRoot string
	// Endpoints are the mock mail services of the test domain.
	Endpoints Endpoints
	// Plugin is the enabled plugin id (default HarnessPlugin); an empty string
	// disables plugins altogether.
	Plugin string
}

// WriteDataTree creates a data folder for the harness at dir.
//
// The result is the APP_DATA_FOLDER_PATH both backends have to be pointed at.
func WriteDataTree(dir string, options DataOptions) error {
	private := filepath.Join(dir, "_data_", "_default_")

	for _, name := range []string{"configs", "domains", "plugins", "storage", "cache", "logs"} {
		if err := os.MkdirAll(filepath.Join(private, name), 0o700); nil != err {
			return fmt.Errorf("create %s: %w", name, err)
		}
	}

	files := map[string]string{
		"INSTALLED":  HarnessVersion,
		"SALT.php":   harnessSalt,
		"index.html": "Forbidden",
		"index.php":  "Forbidden",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); nil != err {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}

	plugin := options.Plugin
	if "" == plugin {
		plugin = HarnessPlugin
	}

	if err := os.WriteFile(
		filepath.Join(private, "configs", "application.ini"),
		[]byte(harnessApplicationINI(plugin)),
		0o600,
	); nil != err {
		return fmt.Errorf("write application.ini: %w", err)
	}

	// An empty "disabled" file stops setup.php from copying the host specific
	// domain files, which would make the tree depend on the machine.
	if err := os.WriteFile(filepath.Join(private, "domains", "disabled"), nil, 0o600); nil != err {
		return fmt.Errorf("write domains/disabled: %w", err)
	}

	defaultDomain := filepath.Join(options.RepoRoot,
		filepath.FromSlash("snappymail/v/"+HarnessVersion+"/app/domains/default.json"))
	if content, err := os.ReadFile(defaultDomain); nil == err {
		if err := os.WriteFile(filepath.Join(private, "domains", "default.json"), content, 0o600); nil != err {
			return fmt.Errorf("write domains/default.json: %w", err)
		}
	}

	domain, err := harnessDomainJSON(options.Endpoints)
	if nil != err {
		return err
	}
	if err := os.WriteFile(
		filepath.Join(private, "domains", HarnessDomain+".json"),
		domain,
		0o600,
	); nil != err {
		return fmt.Errorf("write domains/%s.json: %w", HarnessDomain, err)
	}

	// The plugin folders both backends read: PHP's plugins/<id> sources and the
	// Go manager's asset/template/language files.
	if "" != plugin {
		if err := copyTree(
			filepath.Join(options.RepoRoot, "plugins", plugin),
			filepath.Join(private, "plugins", plugin),
		); nil != err {
			return fmt.Errorf("copy plugin %s: %w", plugin, err)
		}
	}

	return nil
}

// harnessApplicationINI renders configs/application.ini.
//
// Only the keys the harness needs are written; both backends merge the rest
// from their defaults, and the defaults are a compatibility contract of their
// own (internal/config/defaults.go and RainLoop\Config\Application).
func harnessApplicationINI(plugin string) string {
	enable := "Off"
	enabledList := ""
	if "" != plugin {
		enable = "On"
		enabledList = plugin
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(HarnessAdminPassword), bcrypt.DefaultCost)
	if nil != err {
		// An unusable hash only makes AdminLogin fail, which the admin cases then
		// record as AuthError; the file stays valid.
		hash = []byte("$2a$10$invalidinvalidinvalidinvalidinvalidinvalidinvalidinvalidinva")
	}

	return "; SnappyMail diffharness configuration\n" +
		"\n" +
		"[login]\n" +
		"fault_delay = 0\n" +
		"\n" +
		"[plugins]\n" +
		"enable = " + enable + "\n" +
		"enabled_list = \"" + enabledList + "\"\n" +
		"\n" +
		"[security]\n" +
		"admin_password = \"" + string(hash) + "\"\n"
}

// harnessSSLSettings is the "ssl" block of a domain configuration.
type harnessSSLSettings struct {
	VerifyPeer      bool `json:"verify_peer"`
	VerifyPeerName  bool `json:"verify_peer_name"`
	AllowSelfSigned bool `json:"allow_self_signed"`
}

// harnessConnection is the IMAP/SMTP part of a domain configuration.
type harnessConnection struct {
	Host       string             `json:"host"`
	Port       int                `json:"port"`
	Type       int                `json:"type"`
	Timeout    int                `json:"timeout"`
	ShortLogin bool               `json:"shortLogin"`
	LowerLogin bool               `json:"lowerLogin"`
	Sasl       []string           `json:"sasl"`
	SSL        harnessSSLSettings `json:"ssl"`
}

// harnessIMAP is the "IMAP" section: a connection plus the mail client tuning.
type harnessIMAP struct {
	harnessConnection
	DisabledCapabilities  []string `json:"disabled_capabilities"`
	UseExpungeAllOnDelete bool     `json:"use_expunge_all_on_delete"`
	FastSimpleSearch      bool     `json:"fast_simple_search"`
	ForceSelect           bool     `json:"force_select"`
	MessageAllHeaders     bool     `json:"message_all_headers"`
	MessageListLimit      int      `json:"message_list_limit"`
	SearchFilter          string   `json:"search_filter"`
}

// harnessSMTP is the "SMTP" section.
type harnessSMTP struct {
	harnessConnection
	UseAuth    bool `json:"useAuth"`
	SetSender  bool `json:"setSender"`
	UsePhpMail bool `json:"usePhpMail"`
}

// harnessSieve is the "Sieve" section.
type harnessSieve struct {
	harnessConnection
	Enabled bool `json:"enabled"`
}

// harnessDomain is the domain configuration document.
type harnessDomain struct {
	IMAP      harnessIMAP `json:"IMAP"`
	SMTP      harnessSMTP `json:"SMTP"`
	Sieve     harnessSieve `json:"Sieve"`
	WhiteList string      `json:"whiteList"`
}

// harnessDomainJSON renders domains/example.com.json: the app default domain
// with the mail endpoints of the mock servers.
func harnessDomainJSON(endpoints Endpoints) ([]byte, error) {
	newConnection := func(endpoint string) harnessConnection {
		host, port := splitEndpoint(endpoint)
		return harnessConnection{
			Host:       host,
			Port:       port,
			Type:       0,
			Timeout:    5,
			ShortLogin: false,
			LowerLogin: true,
			Sasl:       []string{"PLAIN", "LOGIN"},
			SSL:        harnessSSLSettings{},
		}
	}

	document := harnessDomain{
		IMAP: harnessIMAP{
			harnessConnection:    newConnection(endpoints.IMAP),
			DisabledCapabilities: []string{},
			FastSimpleSearch:     true,
			MessageListLimit:     10000,
		},
		SMTP: harnessSMTP{
			harnessConnection: newConnection(endpoints.SMTP),
			UseAuth:           true,
			SetSender:         true,
		},
		Sieve: harnessSieve{
			harnessConnection: newConnection(endpoints.Sieve),
			Enabled:           "" != endpoints.Sieve,
		},
	}

	encoded, err := json.MarshalIndent(document, "", "    ")
	if nil != err {
		return nil, fmt.Errorf("encode the test domain: %w", err)
	}

	return append(encoded, '\n'), nil
}

// splitEndpoint turns "host:port" into its parts, falling back to a closed port
// on the loopback interface.
func splitEndpoint(endpoint string) (string, int) {
	host, port := endpoint, HarnessClosedPort

	if index := strings.LastIndex(endpoint, ":"); 0 < index {
		if parsed, err := strconv.Atoi(endpoint[index+1:]); nil == err {
			host, port = endpoint[:index], parsed
		}
	}

	if "" == host {
		host = "127.0.0.1"
	}

	return strings.TrimSpace(host), port
}
