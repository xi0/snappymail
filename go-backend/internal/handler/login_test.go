package handler

// Tests of the R1 login actions: DoLogin, DoLogout and DoResealCryptKey.
//
// The login flow itself (credentials, IMAP validation, sign-me, language) is
// covered by internal/auth and internal/service; here the HTTP surface is
// pinned down — the parameters handed to the flow, the notification codes the
// dispatcher renders and the AppData envelope of a successful login.

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/appctx"
	"github.com/xi0/snappymail/go-backend/internal/cryptox"
	"github.com/xi0/snappymail/go-backend/internal/storage"
)

// loginTestSalt is APP_SALT of the login tests (the account hash and the crypt
// key derivation use it).
const loginTestSalt = "logintestsalt"

// loginFlowFake is a handler.LoginFlow with canned results.
type loginFlowFake struct {
	err       error
	logoutErr error

	loginCalls  int
	logoutCalls int

	email    string
	password string
	signMe   bool
	language string
}

// DoLogin records the action parameters and returns the canned error.
func (f *loginFlowFake) DoLogin(email, password string, signMe bool, language string) error {
	f.loginCalls++
	f.email, f.password, f.signMe, f.language = email, password, signMe, language
	return f.err
}

// DoLogout records the call.
func (f *loginFlowFake) DoLogout() error {
	f.logoutCalls++
	return f.logoutErr
}

// loginSession is the request session of the login tests: the token/account
// surface plus the main-account and account-context extensions
// (Actions::getMainAccountFromToken() and the account environment of DoResealCryptKey).
type loginSession struct {
	account *account.Account
	main    *account.MainAccount
	context *account.Context
}

// ConnectionToken is the connection token of the fake session.
func (s *loginSession) ConnectionToken() string { return "tok" }

// GetAccountFromToken returns the account, or the InvalidToken failure.
func (s *loginSession) GetAccountFromToken(throw bool) (*account.Account, error) {
	if nil == s.account {
		if throw {
			return nil, appctx.NewClientError(appctx.InvalidToken, nil, "")
		}
		return nil, nil
	}
	return s.account, nil
}

// GetMainAccountFromToken is Actions::getMainAccountFromToken() for the
// concrete *account.MainAccount the crypt key handling needs.
func (s *loginSession) GetMainAccountFromToken(throw bool) (*account.MainAccount, error) {
	if nil == s.main {
		if throw {
			return nil, appctx.NewClientError(appctx.InvalidToken, nil, "Account undefined")
		}
		return nil, nil
	}
	return s.main, nil
}

// AccountContext is the storage/crypt environment of the request.
func (s *loginSession) AccountContext() *account.Context { return s.context }

// loginDispatcher builds a dispatcher with the given login flow and AppData
// document.
func loginDispatcher(flow LoginFlow, appData map[string]any) *Dispatcher {
	options := Options{Version: "0.0.0"}
	if nil != flow {
		options.Login = func(Session) LoginFlow { return flow }
	}
	if nil != appData {
		options.AppData = func(http.ResponseWriter, *http.Request, Session, bool) map[string]any {
			return appData
		}
	}
	return NewDispatcher(options)
}

// loginContext builds the per-request context of one login action.
func loginContext(dispatcher *Dispatcher, session Session, params map[string]any) *Context {
	return &Context{dispatcher: dispatcher, session: session, params: params}
}

// TestLoginRegistersTheThreeActions checks that NewDispatcher knows them, so
// ?/Json no longer answers UnknownError for the login form.
func TestLoginRegistersTheThreeActions(t *testing.T) {
	dispatcher := NewDispatcher(Options{Version: "0.0.0"})

	for _, action := range []string{"Login", "Logout", "ResealCryptKey"} {
		if _, ok := dispatcher.registry.Lookup(action); !ok {
			t.Errorf("%s is not registered", action)
		}
	}
}

// TestDoLoginForwardsTheParameters checks DoLogin's parameter handling: the
// signMe truthiness (empty(GetActionParam('signMe', 0))) and the language.
func TestDoLoginForwardsTheParameters(t *testing.T) {
	flow := &loginFlowFake{}
	appData := map[string]any{"Auth": true}
	ctx := loginContext(loginDispatcher(flow, appData), nil, map[string]any{
		"Email":    "user@example.com",
		"Password": "secret",
		"signMe":   1,
		"language": "da",
	})

	response := mustResponse(doLogin(ctx))
	if nil == response {
		t.Fatal("doLogin failed")
	}

	if 1 != flow.loginCalls {
		t.Fatalf("DoLogin ran %d times, want 1", flow.loginCalls)
	}
	if "user@example.com" != flow.email || "secret" != flow.password {
		t.Errorf("credentials = %q/%q", flow.email, flow.password)
	}
	if !flow.signMe {
		t.Error("signMe = 1 must ask for the sign-me token")
	}
	if "da" != flow.language {
		t.Errorf("language = %q, want da", flow.language)
	}

	// PHP: return $this->DefaultResponse($this->AppData(false)).
	result, ok := response["Result"].(map[string]any)
	if !ok || true != result["Auth"] {
		t.Fatalf("Result = %#v, want the AppData document", response["Result"])
	}

	// An absent/false signMe is empty() and must not set the token.
	flow.signMe = true
	ctx = loginContext(loginDispatcher(flow, appData), nil, map[string]any{
		"Email": "user@example.com", "Password": "secret", "signMe": false,
	})
	if _, err := doLogin(ctx); nil != err {
		t.Fatalf("doLogin: %v", err)
	}
	if flow.signMe {
		t.Error("signMe = false must not set the sign-me token")
	}
}

// TestDoLoginPropagatesTheNotificationCode checks that the flow error reaches
// the dispatcher unchanged (the client relies on 111 and 903).
func TestDoLoginPropagatesTheNotificationCode(t *testing.T) {
	for _, code := range []int{appctx.AuthError, appctx.InvalidInputArgument, appctx.CryptKeyError} {
		flow := &loginFlowFake{err: appctx.NewClientError(code, nil, "")}
		ctx := loginContext(loginDispatcher(flow, nil), nil, map[string]any{
			"Email": "user@example.com", "Password": "wrong",
		})

		if _, err := doLogin(ctx); code != clientCodeOf(err) {
			t.Errorf("code = %d, want %d", clientCodeOf(err), code)
		}
	}
}

// TestDoLoginWithoutFlowIsUnknownError checks the unwired dispatcher: the same
// payload the backend answered before R1.
func TestDoLoginWithoutFlowIsUnknownError(t *testing.T) {
	ctx := loginContext(loginDispatcher(nil, nil), nil, map[string]any{
		"Email": "user@example.com", "Password": "secret",
	})

	if _, err := doLogin(ctx); appctx.UnknownError != clientCodeOf(err) {
		t.Errorf("code = %d, want %d", clientCodeOf(err), appctx.UnknownError)
	}
}

// TestDoLogoutCallsTheFlow checks DoLogout: it clears the session through the
// flow and always answers TrueResponse.
func TestDoLogoutCallsTheFlow(t *testing.T) {
	flow := &loginFlowFake{}
	response := mustResponse(doLogout(loginContext(loginDispatcher(flow, nil), nil, map[string]any{})))

	if nil == response || true != response["Result"] {
		t.Fatalf("Result = %v", response["Result"])
	}
	if 1 != flow.logoutCalls {
		t.Errorf("DoLogout ran %d times, want 1", flow.logoutCalls)
	}

	// An unwired flow has nothing to clear and still reports success.
	response = mustResponse(doLogout(loginContext(loginDispatcher(nil, nil), nil, map[string]any{})))
	if nil == response || true != response["Result"] {
		t.Errorf("Result without a flow = %v", response["Result"])
	}
}

// resealSession builds the session of a DoResealCryptKey test: a main account
// whose crypt key is sealed with "old-password" in a real file storage.
func resealSession(t *testing.T) *loginSession {
	t.Helper()

	provider := storage.NewProvider(storage.NewFileStorage(t.TempDir(), false))
	context := &account.Context{
		Salt:    loginTestSalt,
		Storage: provider,
		Crypt:   cryptox.New(loginTestSalt, "0.0.0", "aes-256-cbc"),
	}

	main := account.NewMainAccount()
	main.SetCredentials(nil, testEmail, testEmail, "old-password", "", "")

	// MainAccount::CryptKey() writes storage[ROOT]/.cryptkey on the first call.
	if _, err := main.CryptKey(context); nil != err {
		t.Fatalf("CryptKey: %v", err)
	}

	// The user changed the mailbox password.
	main.SetImapPass("new-password")

	return &loginSession{account: &main.Account, main: main, context: context}
}

// TestDoResealCryptKey checks Actions\UserAuth::DoResealCryptKey(): true for the
// passphrase the key was sealed with and CryptKeyError (111) for a wrong one
// (AskPopupView.cryptkey() retries while the answer is 111).
func TestDoResealCryptKey(t *testing.T) {
	session := resealSession(t)
	dispatcher := loginDispatcher(nil, nil)

	response := mustResponse(doResealCryptKey(loginContext(dispatcher, session, map[string]any{
		"passphrase": "old-password",
	})))
	if nil == response || true != response["Result"] {
		t.Fatalf("Result = %v", response["Result"])
	}

	// The key opened with the new password now (the reseal wrote it back).
	if _, err := session.main.CryptKey(session.context); nil != err {
		t.Errorf("the resealed key does not open: %v", err)
	}

	fresh := resealSession(t)
	_, err := doResealCryptKey(loginContext(dispatcher, fresh, map[string]any{
		"passphrase": "wrong-password",
	}))
	if appctx.CryptKeyError != clientCodeOf(err) {
		t.Errorf("code = %d, want %d", clientCodeOf(err), appctx.CryptKeyError)
	}
	if "CryptKeyError[111]" != errorMessage(err) {
		t.Errorf("message = %q, want the notification name", errorMessage(err))
	}
}

// TestDoResealCryptKeyNeedsAMainAccount checks the InvalidToken failure of
// getMainAccountFromToken() (a guest, or a session without that extension).
func TestDoResealCryptKeyNeedsAMainAccount(t *testing.T) {
	dispatcher := loginDispatcher(nil, nil)

	_, err := doResealCryptKey(loginContext(dispatcher, &loginSession{}, map[string]any{}))
	if appctx.InvalidToken != clientCodeOf(err) {
		t.Errorf("code = %d, want %d", clientCodeOf(err), appctx.InvalidToken)
	}

	// A session that is not wired at all reports the same code.
	_, err = doResealCryptKey(loginContext(dispatcher, nil, map[string]any{}))
	if appctx.InvalidToken != clientCodeOf(err) {
		t.Errorf("code without a session = %d, want %d", clientCodeOf(err), appctx.InvalidToken)
	}
}

// TestLoginEnvelopeThroughTheDispatcher checks the whole ?/Json path: the
// envelope carries the AppData document, and the AppData factory receives the
// session the login ran on (without it the document would be the guest state,
// because the login cookies are not in the request yet).
func TestLoginEnvelopeThroughTheDispatcher(t *testing.T) {
	flow := &loginFlowFake{}
	session := &loginSession{}

	var appDataSource Session
	dispatcher := NewDispatcher(Options{
		Version: "0.0.0",
		Session: func(http.ResponseWriter, *http.Request) Session { return session },
		Login:   func(Session) LoginFlow { return flow },
		AppData: func(_ http.ResponseWriter, _ *http.Request, source Session, admin bool) map[string]any {
			if admin {
				return nil
			}
			appDataSource = source
			return map[string]any{
				"Auth":   true,
				"Email":  testEmail,
				"System": map[string]any{"token": "1-token"},
			}
		},
		Now: func() time.Time { return testEpoch },
	})

	response := serve(t, dispatcher, postJSON("/?/Json/0/",
		`{"Action":"Login","Email":"user@example.com","Password":"secret","XToken":"tok","signMe":1}`),
		nonAdminRoute("0"))

	if "Login" != response["Action"] {
		t.Errorf("Action = %v", response["Action"])
	}
	result, ok := response["Result"].(map[string]any)
	if !ok {
		t.Fatalf("Result = %#v, want the AppData document", response["Result"])
	}
	if true != result["Auth"] {
		t.Errorf("Result.Auth = %v, want true", result["Auth"])
	}
	if system, _ := result["System"].(map[string]any); nil == system || "" == system["token"] {
		t.Errorf("Result.System.token = %v, want a token", result["System"])
	}
	if appDataSource != session {
		t.Error("AppData must be built from the session the login ran on")
	}
	if 1 != flow.loginCalls || !flow.signMe {
		t.Errorf("login = %d calls, signMe = %v", flow.loginCalls, flow.signMe)
	}
}

// errorMessage is appctx.ClientError.Message of a handler error.
func errorMessage(err error) string {
	var clientErr *appctx.ClientError
	if nil != err && errors.As(err, &clientErr) && nil != clientErr {
		return clientErr.Message
	}
	return ""
}
