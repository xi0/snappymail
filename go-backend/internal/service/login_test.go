package service

// Tests of the R1 login surface (service/login.go): the flow runs on the
// request's own authenticator, the IMAP credential check is wired (which also
// repairs ?/Sso), and DoLogout clears the session.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/appctx"
	"github.com/xi0/snappymail/go-backend/internal/auth"
	"github.com/xi0/snappymail/go-backend/internal/config"
	"github.com/xi0/snappymail/go-backend/internal/web"
)

// imapLoginSpy is the Account::ImapConnectAndLogin() callback of the tests: it
// counts the checks and reports a canned failure.
type imapLoginSpy struct {
	calls int
	err   error
}

// check is the callback handed to service.Options.IMAPLogin.
func (s *imapLoginSpy) check(*account.Account) error {
	s.calls++
	return s.err
}

// useIMAPLogin replaces the IMAP credential check of the fixture.
func useIMAPLogin(fixture *miscFixture, err error) *imapLoginSpy {
	spy := &imapLoginSpy{err: err}
	fixture.appData.options.IMAPLogin = spy.check
	return spy
}

// jsonSession builds the request session of the login actions the way main
// wires handler.Options.Session: a POST ?/Json request with the install tree's
// cookies.
func (f *miscFixture) jsonSession(recorder *httptest.ResponseRecorder) *Session {
	request := httptest.NewRequest(http.MethodPost, "/?/Json/0/", nil)
	request.Host = miscTestHost
	return f.appData.NewSession(recorder, request)
}

// clientCodeOf returns the notification code of a client error, or 0.
func clientCodeOf(err error) int {
	var clientErr *appctx.ClientError
	if nil != err && errors.As(err, &clientErr) && nil != clientErr {
		return clientErr.Code
	}
	return 0
}

// disableFaultDelay sets login.fault_delay to 0: a failed login sleeps for it.
func disableFaultDelay(fixture *miscFixture) {
	if application, ok := fixture.appData.options.Config.(*config.Application); ok {
		application.Set("login", "fault_delay", 0)
	}
}

// TestDoLoginValidatesThePasswordOverIMAP checks the R1 wiring of
// auth.Login.IMAPLogin: a login that fails the IMAP check reports AuthError
// (102) instead of logging in without validating anything.
func TestDoLoginValidatesThePasswordOverIMAP(t *testing.T) {
	fixture := newMiscFixture(t)
	spy := useIMAPLogin(fixture, &auth.MailError{Kind: auth.MailErrorBadCredentials})

	// login.fault_delay keeps a failed login busy (Actions::loginErrorDelay());
	// the delay itself is covered by internal/auth, so it is switched off here.
	disableFaultDelay(fixture)

	recorder := httptest.NewRecorder()
	session := fixture.jsonSession(recorder)
	if nil == session || nil == session.Authenticator {
		t.Fatal("the fixture has no session")
	}

	login := fixture.appData.NewLogin(session.Authenticator)
	if nil == login {
		t.Fatal("NewLogin returned nil")
	}

	err := login.DoLogin(testEmail, "wrong", false, "")
	if code := clientCodeOf(err); appctx.AuthError != code {
		t.Fatalf("code = %d, want %d (AuthError)", code, appctx.AuthError)
	}
	if 1 != spy.calls {
		t.Errorf("the IMAP check ran %d times, want 1", spy.calls)
	}

	// A refused login seals no account cookie.
	if value, ok := cookieValue(t, recorder, auth.AuthSpecTokenKey); ok && "" != value {
		t.Errorf("%s = %q, want the cookie to be absent", auth.AuthSpecTokenKey, value)
	}
}

// TestDoLoginWritesTheSessionAndAppData checks the successful path: the login
// cookies are sealed through the request's jar and AppData built from the same
// authenticator reports the account (Result.Auth === true).
func TestDoLoginWritesTheSessionAndAppData(t *testing.T) {
	fixture := newMiscFixture(t)
	spy := useIMAPLogin(fixture, nil)

	recorder := httptest.NewRecorder()
	session := fixture.jsonSession(recorder)

	login := fixture.appData.NewLogin(session.Authenticator)
	if err := login.DoLogin(testEmail, "secret", true, ""); nil != err {
		t.Fatalf("DoLogin: %v", err)
	}
	if 1 != spy.calls {
		t.Errorf("the IMAP check ran %d times, want 1", spy.calls)
	}

	// Actions::SetAuthToken() + SetAdditionalAuthToken() + SetSignMeToken().
	for _, name := range []string{auth.AuthSpecTokenKey, auth.SessionTokenName, auth.AuthSignMeTokenKey} {
		if value, ok := cookieValue(t, recorder, name); !ok || "" == value {
			t.Errorf("the login did not set the %s cookie", name)
		}
	}

	// The *same* session (not one rebuilt from the request cookies) renders the
	// user document; the sign-me cookie written during this request counts for
	// accountSignMe, like PHP's updated $_COOKIE.
	document := fixture.appData.Build(false, session)
	if true != document["Auth"] {
		t.Fatalf("Auth = %v, want true", document["Auth"])
	}
	if testEmail != document["Email"] {
		t.Errorf("Email = %v, want %s", document["Email"], testEmail)
	}
	if true != document["accountSignMe"] {
		t.Errorf("accountSignMe = %v, want true after SetSignMeToken()", document["accountSignMe"])
	}
	system, _ := document["System"].(map[string]any)
	if nil == system || "" == system["token"] {
		t.Errorf("System.token = %v, want a non-empty connection token", system["token"])
	}
}

// TestDoLogoutClearsTheSession checks Actions\User::DoLogout(): the account
// cookies and the sign-me data are cleared.
func TestDoLogoutClearsTheSession(t *testing.T) {
	fixture := newMiscFixture(t)
	useIMAPLogin(fixture, nil)

	session := fixture.jsonSession(httptest.NewRecorder())
	login := fixture.appData.NewLogin(session.Authenticator)
	if err := login.DoLogin(testEmail, "secret", true, ""); nil != err {
		t.Fatalf("DoLogin: %v", err)
	}

	// The logout of the same request: the jar knows the cookies it wrote, and
	// the authenticator holds the writer the cookies are cleared on.
	recorder := httptest.NewRecorder()
	session.Response = recorder
	session.Authenticator.Response = recorder
	if err := login.DoLogout(); nil != err {
		t.Fatalf("DoLogout: %v", err)
	}

	for _, name := range []string{auth.AuthSpecTokenKey, auth.AuthSignMeTokenKey} {
		value, ok := cookieValue(t, recorder, name)
		if !ok {
			t.Errorf("the logout did not clear the %s cookie", name)
			continue
		}
		if "" != value {
			t.Errorf("%s = %q, want it deleted", name, value)
		}
	}

	// DoLogout() keeps the smsession cookie and the session storage entry, like
	// the PHP comment in Logout() notes.
	if _, ok := cookieValue(t, recorder, auth.SessionTokenName); ok {
		t.Error("Logout() must not clear the smsession cookie")
	}
}

// TestSsoRejectsAStalePassword checks that the ?/Sso hash now validates the
// stored password over IMAP, which it silently skipped before R1.
func TestSsoRejectsAStalePassword(t *testing.T) {
	fixture := newMiscFixture(t)
	spy := useIMAPLogin(fixture, &auth.MailError{Kind: auth.MailErrorBadCredentials})

	const hash = "sso-stale"
	storeSsoHash(t, fixture, hash, map[string]any{
		"Email":    testEmail,
		"Password": "outdated",
		"Time":     0,
	})

	recorder := httptest.NewRecorder()
	if !fixture.appData.Sso(recorder, ssoRequest(hash), &web.Route{Paths: []string{"Sso", "0"}}) {
		t.Fatal("Sso must report the request as handled")
	}

	if http.StatusFound != recorder.Code || "./" != recorder.Header().Get("Location") {
		t.Fatalf("status = %d, Location = %q", recorder.Code, recorder.Header().Get("Location"))
	}
	if value, ok := cookieValue(t, recorder, auth.AuthSpecTokenKey); ok && "" != value {
		t.Error("a stale stored password must not log in")
	}
	if 1 != spy.calls {
		t.Errorf("the IMAP check ran %d times, want 1", spy.calls)
	}
}

// TestSsoStillLogsInWithAValidPassword checks that the added IMAP check does not
// break the SSO path itself.
func TestSsoStillLogsInWithAValidPassword(t *testing.T) {
	fixture := newMiscFixture(t)
	spy := useIMAPLogin(fixture, nil)

	const hash = "sso-valid"
	storeSsoHash(t, fixture, hash, map[string]any{
		"Email":    testEmail,
		"Password": "secret",
		"Time":     0,
	})

	recorder := httptest.NewRecorder()
	fixture.appData.Sso(recorder, ssoRequest(hash), &web.Route{Paths: []string{"Sso", "0"}})

	if value, ok := cookieValue(t, recorder, auth.AuthSpecTokenKey); !ok || "" == value {
		t.Error("a valid SSO hash must still log in")
	}
	if 1 != spy.calls {
		t.Errorf("the IMAP check ran %d times, want 1", spy.calls)
	}
}

// TestNewLoginWithoutAuthenticator checks the nil guards: a request without a
// session cannot log in.
func TestNewLoginWithoutAuthenticator(t *testing.T) {
	fixture := newMiscFixture(t)

	if nil != fixture.appData.NewLogin(nil) {
		t.Error("NewLogin(nil) must be nil")
	}

	// The methods on a nil value report UnknownError / a no-op instead of
	// panicking.
	var login *Login
	if code := clientCodeOf(login.DoLogin("a@b.example", "x", false, "")); appctx.UnknownError != code {
		t.Errorf("code = %d, want %d", code, appctx.UnknownError)
	}
	if err := login.DoLogout(); nil != err {
		t.Errorf("DoLogout on a nil flow = %v", err)
	}
}
