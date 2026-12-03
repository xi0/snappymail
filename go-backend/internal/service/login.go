package service

// The login surface of the ?/Json service (revision R1): DoLogin and DoLogout of
// Actions\User, on top of the step 8 flow in internal/auth.
//
// The flow has to run on the *request's own* auth.Authenticator rather than on a
// second one built from the request cookies:
//
//   - DoLogin() writes smaccount/smsession/smremember through the cookie jar and
//     PHP's Cookies::set() updates $_COOKIE, so a rebuilt jar would not see them
//     (cryptox.Jar keeps the writes of the request, a new Jar does not);
//   - SetMainAuthAccount() updates the authenticator in place, and AppData() has
//     to report that account in the same request ("Result.Auth": true).
//
// NewLogin() therefore takes the authenticator the dispatcher resolved; the
// writer and the request come from it, so no new cookie names, storage keys or
// session objects are introduced.

import (
	"net/http"
	"time"

	"github.com/xi0/snappymail/go-backend/internal/account"
	"github.com/xi0/snappymail/go-backend/internal/appctx"
	"github.com/xi0/snappymail/go-backend/internal/auth"
	"github.com/xi0/snappymail/go-backend/internal/httpx"
)

// Login is handler.LoginFlow: the login surface of one request.
//
// The method signatures match the interface structurally, so this package stays
// independent of internal/handler (like the Accounts, Admin and Mail adapters).
type Login struct {
	flow *auth.Login
}

// DoLogin is Actions\User::DoLogin(): the login itself, the optional sign-me
// token and the language picked on the login form.
//
// The error is returned unchanged: the dispatcher renders 102 (AuthError), 104
// (ConnectionError), 111 (CryptKeyError) or 903 (InvalidInputArgument), and the
// frontend remaps 903 to its own AuthError. loginErrorDelay() already ran inside
// the flow, so a wrong password also keeps the request busy for the configured
// login.fault_delay.
func (l *Login) DoLogin(email, password string, signMe bool, language string) error {
	if nil == l || nil == l.flow {
		return appctx.NewClientError(appctx.UnknownError, nil, "")
	}

	_, err := l.flow.DoLogin(auth.LoginParams{
		Email:    email,
		Password: password,
		SignMe:   signMe,
		Language: language,
	})

	return err
}

// DoLogout is Actions\User::DoLogout(): clear the account cookies (the main one
// always) and the sign-me data.
func (l *Login) DoLogout() error {
	if nil == l || nil == l.flow {
		return nil
	}
	return l.flow.DoLogout()
}

// NewLogin builds the login flow of the request the authenticator belongs to, so
// DoLogin() seals its cookies into the same jar AppData() then reads.
//
// The writer is the authenticator's response writer and the request is the one
// its cookie jar was built for (auth.New() in AppData.newSession()); both are nil
// where the wiring does not provide them, which only costs the request host of
// login.determine_user_domain and the auth log.
func (a *AppData) NewLogin(authenticator *auth.Authenticator) *Login {
	if nil == a || nil == authenticator {
		return nil
	}

	flow := a.loginFlow(authenticator, authenticator.Cookies.Request())
	if nil == flow {
		return nil
	}

	return &Login{flow: flow}
}

// loginFlow is the constructor behind NewLogin() (?/Json) and the unexported
// newLogin(w, r) (?/Sso), so both share exactly one construction path.
func (a *AppData) loginFlow(authenticator *auth.Authenticator, r *http.Request) *auth.Login {
	if nil == a || nil == authenticator {
		return nil
	}

	// Actions::SettingsProvider(): DoSso()/DoLogin() persist the language.
	// The provider only has to be a SettingsStore; a Load-only provider leaves
	// the language unpersisted, like a missing settings provider in PHP.
	settings, _ := a.options.Settings.(auth.SettingsStore)

	// A typed-nil *logx.Logger would be a non-nil auth.Logger and panic on the
	// first log line, so it is only set when usable.
	var logger auth.Logger
	if nil != a.options.Logger {
		logger = a.options.Logger
	}

	// Plugins\Manager (step 28): the login.success hook, which the CalDAV plugin
	// uses to store its "calendar_sync" configuration (step 29). A typed-nil
	// manager would be a non-nil interface, so it is only set when usable.
	var hooks account.Hooks
	if nil != a.options.Plugins {
		hooks = a.options.Plugins
	}

	host := ""
	if nil != r {
		host = r.Host
	}

	return &auth.Login{
		Context:          authenticator.Context,
		Session:          authenticator,
		Config:           a.config(),
		Logger:           logger,
		Plugins:          hooks,
		Host:             httpx.Host(r, false, true),
		HTTPHost:         host,
		Settings:         settings,
		ValidateLanguage: func(language string) string { return a.validateLanguage(language, "", false) },
		Cache:            a.options.Cache,
		// Account::ImapConnectAndLogin() (R1): without it the credentials of
		// DoLogin/the ?/Sso hash would never be checked against the IMAP server.
		IMAPLogin: a.options.IMAPLogin,
		ClientIP: httpx.ClientIP(r,
			a.config().GetBool("labs", "http_client_ip_check_proxy", false)),
		// $_SERVER['REQUEST_TIME_FLOAT'] is the reference point of
		// login.fault_delay; the flow is built at the start of the action.
		Start: time.Now(),
	}
}
