package service

// Tests of the per-request mail layer (revision R2):
//
//   - service.NewMail() hands the plugin manager to the IMAP connect/login, so
//     the four imap.* hooks fire in production instead of only in the
//     internal/imapclient tests;
//   - AppData memoises the streamer per request, so ?/Raw serves every part of
//     one request over a single IMAP connection (Actions::$oMailClient).

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/auth"
	"github.com/xi0/snappymail/go-backend/internal/cryptox"
	"github.com/xi0/snappymail/go-backend/internal/domain"
	"github.com/xi0/snappymail/go-backend/internal/imapclient"
	"github.com/xi0/snappymail/go-backend/internal/web"
)

// mockMailbox is a tiny in-process IMAP server: greeting, CAPABILITY,
// AUTHENTICATE/LOGIN, and a failing EXAMINE (so a part lookup stops before the
// FETCH and the test only has to count connections). It counts the accepted
// connections, which is what "one IMAP connection per request" is about.
type mockMailbox struct {
	listener net.Listener
	port     int

	mu       sync.Mutex
	accepted int
	lines    []string
}

// newMockMailbox starts the server on a random port.
func newMockMailbox(t *testing.T) *mockMailbox {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if nil != err {
		t.Fatalf("listen: %v", err)
	}

	server := &mockMailbox{listener: listener, port: listener.Addr().(*net.TCPAddr).Port}
	go server.accept()
	t.Cleanup(func() { _ = listener.Close() })

	return server
}

// connections is the number of accepted TCP connections.
func (m *mockMailbox) connections() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.accepted
}

// commands returns the client lines the server received.
func (m *mockMailbox) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.lines...)
}

// accept runs the accept loop.
func (m *mockMailbox) accept() {
	for {
		connection, err := m.listener.Accept()
		if nil != err {
			return
		}

		m.mu.Lock()
		m.accepted++
		m.mu.Unlock()

		go m.handle(connection)
	}
}

// handle speaks just enough IMAP for Connect()/Login() to succeed.
func (m *mockMailbox) handle(connection net.Conn) {
	defer func() { _ = connection.Close() }()

	reader := bufio.NewReader(connection)
	write := func(line string) { _, _ = io.WriteString(connection, line+"\r\n") }

	write("* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN SASL-IR] mock ready")

	for {
		line, err := reader.ReadString('\n')
		if nil != err {
			return
		}
		line = strings.TrimRight(line, "\r\n")

		m.mu.Lock()
		m.lines = append(m.lines, line)
		m.mu.Unlock()

		tag, rest := splitMailCommand(line, " ")
		command, _ := splitMailCommand(rest, " ")

		switch strings.ToUpper(command) {
		case "CAPABILITY":
			write("* CAPABILITY IMAP4rev1 AUTH=PLAIN SASL-IR")
			write(tag + " OK CAPABILITY completed")
		case "AUTHENTICATE", "LOGIN":
			write(tag + " OK logged in")
		case "EXAMINE", "SELECT":
			// The part lookup stops here: no FETCH mock is needed to count the
			// connection.
			write(tag + " NO no such mailbox")
		case "LOGOUT":
			write("* BYE logging out")
			write(tag + " OK LOGOUT completed")
			return
		default:
			write(tag + " OK done")
		}
	}
}

// splitMailCommand splits value on the first occurrence of separator.
func splitMailCommand(value, separator string) (string, string) {
	if index := strings.Index(value, separator); 0 <= index {
		return value[:index], value[index+len(separator):]
	}
	return value, ""
}

// hookCall is one plugin hook invocation.
type hookCall struct {
	name string
	args []any
}

// hookSpy is an account.Hooks that records the calls (Plugins\Manager::RunHook).
type hookSpy struct {
	mu    sync.Mutex
	calls []hookCall
}

// RunHook is account.Hooks::RunHook().
func (s *hookSpy) RunHook(name string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, hookCall{name: name, args: args})
}

// find returns the first call of name.
func (s *hookSpy) find(name string) (hookCall, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, call := range s.calls {
		if name == call.name {
			return call, true
		}
	}
	return hookCall{}, false
}

// names lists the recorded hook names in call order.
func (s *hookSpy) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make([]string, 0, len(s.calls))
	for _, call := range s.calls {
		result = append(result, call.name)
	}
	return result
}

// newMailFixture builds the mail layer of one request against the mock mailbox,
// on the authenticator of that request (like main.go does).
func newMailFixture(
	t *testing.T,
	mailbox *mockMailbox,
	hooks account.Hooks,
) (*Mail, *Session, *httptest.ResponseRecorder) {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/?/Raw/", nil)

	jar := cryptox.NewJar(request, cryptox.CookieOptions{})
	context := &account.Context{
		Salt:  testSalt,
		Crypt: cryptox.New(testSalt, testVersion, "aes-256-cbc"),
	}
	authenticator := auth.New(context, jar, recorder, nil)

	// Account::ImapConnectAndLogin() reads the domain config of the account.
	domainConfig := domain.New("example.com", domain.Defaults{})
	domainConfig.IMAP.Host = "127.0.0.1"
	domainConfig.IMAP.Port = mailbox.port
	domainConfig.IMAP.Type = domain.SecurityNone
	domainConfig.IMAP.Timeout = 5
	domainConfig.IMAP.SSL.VerifyPeer = false

	resolved := account.NewAccount()
	resolved.SetCredentials(domainConfig, testEmail, testEmail, "secret", "", "")

	main := account.NewMainAccount()
	main.SetCredentials(domainConfig, testEmail, testEmail, "secret", "", "")
	authenticator.SetMainAuthAccount(main)

	session := &Session{Request: request, Response: recorder, Authenticator: authenticator, Jar: jar}

	layer := NewMail(recorder, request,
		func(http.ResponseWriter, *http.Request) *Session { return session },
		newConfig(t), hooks, nil)

	return layer, session, recorder
}

// TestNewMailRunsTheIMAPPluginHooks checks revision R2: the plugin manager given
// to NewMail() observes all four imap.* hooks of the connection, with the
// documented argument order.
func TestNewMailRunsTheIMAPPluginHooks(t *testing.T) {
	mailbox := newMockMailbox(t)
	spy := &hookSpy{}

	layer, _, _ := newMailFixture(t, mailbox, spy)

	resolved, client, err := layer.Connect()
	if nil != err {
		t.Fatalf("Connect: %v", err)
	}
	if nil == resolved || nil == client {
		t.Fatal("Connect returned no account/client")
	}
	if imap := client.ImapClient(); nil != imap {
		defer func() { _ = imap.Close() }()
	}

	want := []string{
		"imap.before-connect",
		"imap.after-connect",
		"imap.before-login",
		"imap.after-login",
	}
	if got := strings.Join(spy.names(), ","); strings.Join(want, ",") != got {
		t.Fatalf("hooks = %q, want %q", got, strings.Join(want, ","))
	}

	// (account, client, *settings) for the connect/login hooks.
	for _, name := range want[:3] {
		call, ok := spy.find(name)
		if !ok {
			t.Fatalf("%s did not fire", name)
		}
		if 3 != len(call.args) {
			t.Fatalf("%s got %d arguments, want 3", name, len(call.args))
		}
		if _, ok := call.args[0].(*account.Account); !ok {
			t.Errorf("%s argument 0 = %T, want *account.Account", name, call.args[0])
		}
		if _, ok := call.args[1].(*imapclient.Client); !ok {
			t.Errorf("%s argument 1 = %T, want *imapclient.Client", name, call.args[1])
		}
		settings, ok := call.args[2].(*domain.IMAPSettings)
		if !ok {
			t.Fatalf("%s argument 2 = %T, want *domain.IMAPSettings", name, call.args[2])
		}
		// The settings are the live copy of the account helper, so a plugin can
		// still change host/port/type before the connection is made.
		if mailbox.port != settings.Port {
			t.Errorf("%s settings.Port = %d, want %d", name, settings.Port, mailbox.port)
		}
	}

	// (account, client, result, *settings) for imap.after-login.
	call, ok := spy.find("imap.after-login")
	if !ok {
		t.Fatal("imap.after-login did not fire")
	}
	if 4 != len(call.args) {
		t.Fatalf("imap.after-login got %d arguments, want 4", len(call.args))
	}
	if result, isBool := call.args[2].(bool); !isBool || !result {
		t.Errorf("imap.after-login argument 2 = %#v, want true", call.args[2])
	}
	if _, isSettings := call.args[3].(*domain.IMAPSettings); !isSettings {
		t.Errorf("imap.after-login argument 3 = %T, want *domain.IMAPSettings", call.args[3])
	}
}

// TestNewMailWithoutPluginsRunsNoHooks checks that a nil manager (plugins.enable
// = Off) leaves the connection untouched.
func TestNewMailWithoutPluginsRunsNoHooks(t *testing.T) {
	mailbox := newMockMailbox(t)

	layer, _, _ := newMailFixture(t, mailbox, nil)

	_, client, err := layer.Connect()
	if nil != err {
		t.Fatalf("Connect: %v", err)
	}
	if imap := client.ImapClient(); nil != imap {
		defer func() { _ = imap.Close() }()
	}

	if 1 != mailbox.connections() {
		t.Errorf("connections = %d, want 1", mailbox.connections())
	}
}

// TestMessageStreamerServesOneRequestOverOneConnection checks the reuse
// requirement of revision R2: rendering a message with several inline images
// looks the parts up on the mail layer of the request, which connects once.
func TestMessageStreamerServesOneRequestOverOneConnection(t *testing.T) {
	mailbox := newMockMailbox(t)

	fixture := newTransferFixture(t)
	layer, _, _ := newMailFixture(t, mailbox, nil)
	fixture.appData.options.NewMessageStreamer = func(http.ResponseWriter, *http.Request) MessageStreamer {
		return layer
	}

	request := httptest.NewRequest(http.MethodGet, "/?/Raw/", nil)
	recorder := httptest.NewRecorder()

	for _, mimeIndex := range []string{"2", "3", "4"} {
		rawKey := fixture.appData.encodeRawKey(fixture.account, map[string]any{
			"folder": "INBOX", "uid": 7, "mimeIndex": mimeIndex,
		})

		fixture.appData.Raw(recorder, request, &web.Route{Paths: []string{"Raw", "0", "View", rawKey}})
	}

	if got := mailbox.connections(); 1 != got {
		t.Errorf("three part lookups opened %d IMAP connections, want 1", got)
	}
	if 0 == len(mailbox.commands()) {
		t.Error("the mock mailbox saw no command, the connection was not used")
	}
	if "" != recorder.Body.String() {
		t.Errorf("body = %q, want nothing (the mock refuses EXAMINE)", recorder.Body.String())
	}
}
