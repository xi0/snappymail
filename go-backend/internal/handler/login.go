package handler

// The login actions of \RainLoop\Actions\User and \RainLoop\Actions\UserAuth:
// DoLogin, DoLogout and DoResealCryptKey (revision R1).
//
// Step 8 ported the flow itself (internal/auth: LoginProcess/imapConnect,
// DoLogin/DoLogout with the sign-me cookie, login.fault_delay, the language
// persisting and the login.credentials*/filter.account/login.success hooks) and
// Step 27 ported MainAccount::resealCryptKey(), but neither step registered an
// HTTP surface. The frontend calls all three through POST ?/Json, so the
// webmail could not be entered: "Login" answered UnknownError (999) and the
// login form never left its loading screen.
//
// The flow is reached through the LoginFlow interface, so this package stays off
// the cookie/crypt stack (like AccountsFactory and AdminPanelFactory); main
// wires the production implementation (internal/service) on the request's
// auth.Authenticator.

import (
	"github.com/xi0/snappymail/go-backend/internal/appctx"
)

// LoginFlow is the login surface of Actions\User::DoLogin()/DoLogout().
//
// The parameters are the action parameters of DoLogin() — "Email", "Password",
// the truthiness of "signMe" and "language" — as plain values instead of a
// shared struct, so the implementation (internal/service) does not have to
// import this package.
type LoginFlow interface {
	// DoLogin is Actions\User::DoLogin(): LoginProcess() plus the optional
	// sign-me token and the language picked on the login form. The error is
	// returned unchanged, because the dispatcher renders 102/104/111/903 and the
	// frontend maps 903 to its own AuthError.
	DoLogin(email, password string, signMe bool, language string) error
	// DoLogout is Actions\User::DoLogout(): clear the account cookies (the main
	// one always, see the $bMain comment in PHP) and the sign-me data.
	DoLogout() error
}

// LoginFactory builds the login flow of one request. It is the same shape as
// AccountsFactory/AdminPanelFactory: a nil factory disables the login actions,
// which is what a build without the auth stack amounts to.
type LoginFactory func(session Session) LoginFlow

// RegisterLogin registers DoLogin, DoLogout and DoResealCryptKey.
func RegisterLogin(d *Dispatcher) {
	d.Register("Login", doLogin)
	d.Register("Logout", doLogout)
	d.Register("ResealCryptKey", doResealCryptKey)
}

// loginFlow is the configured login flow of the request, or nil when the login
// actions are not wired.
func (c *Context) loginFlow() LoginFlow {
	if nil == c || nil == c.dispatcher || nil == c.dispatcher.newLogin {
		return nil
	}
	return c.dispatcher.newLogin(c.session)
}

// doLogin is Actions\User::DoLogin():
//
//	$oAccount = $this->LoginProcess(Trim($this->GetActionParam('Email', '')),
//		new SensitiveString($this->GetActionParam('Password', '')));
//	empty($this->GetActionParam('signMe', 0)) || $this->SetSignMeToken($oAccount);
//	return $this->DefaultResponse($this->AppData(false));
//
// The catch block (loginErrorDelay() before the rethrow) lives in the flow, so
// a wrong password is answered 102 only after login.fault_delay — and a 903
// (InvalidInputArgument) stays 903, because the client remaps that one itself.
func doLogin(ctx *Context) (any, error) {
	flow := ctx.loginFlow()
	if nil == flow {
		// Without a login flow PHP would fatal on the missing method, and the
		// dispatcher renders UnknownError (999) for it.
		return nil, clientError(appctx.UnknownError, "")
	}

	// PHP: empty($this->GetActionParam('signMe', 0)).
	signMe := !phpEmpty(ctx.GetParam("signMe", 0))

	if err := flow.DoLogin(
		ctx.stringParam("Email", ""),
		ctx.stringParam("Password", ""),
		signMe,
		ctx.stringParam("language", ""),
	); nil != err {
		return nil, err
	}

	// AppData() is built from the session the login ran on, so the document
	// reports the account and the cookies the flow just wrote.
	appData := ctx.buildAppData(false)
	if nil == appData {
		return ctx.FalseResponse(0, "", ""), nil
	}

	return ctx.DefaultResponse(appData, nil), nil
}

// doLogout is Actions\User::DoLogout():
//
//	$bMain = true; // empty($_COOKIE[self::AUTH_ADDITIONAL_TOKEN_KEY]);
//	$this->Logout($bMain);
//	$bMain && $this->ClearSignMeData();
//	return $this->TrueResponse();
//
// The dispatcher already skips the connection-token check for this action
// (ServiceJson: "if ('Logout' !== $sAction)"), so it is not exempted twice.
func doLogout(ctx *Context) (any, error) {
	if flow := ctx.loginFlow(); nil != flow {
		if err := flow.DoLogout(); nil != err {
			return nil, err
		}
	}

	return ctx.TrueResponse(nil), nil
}

// doResealCryptKey is Actions\UserAuth::DoResealCryptKey():
//
//	return $this->DefaultResponse($this->getMainAccountFromToken()->resealCryptKey(
//		new SensitiveString($this->GetActionParam('passphrase', ''))
//	));
//
// The *main* account is used, never the selected additional one: the crypt key
// seals the values the main account owns. A CryptKeyError (111) is propagated
// unchanged, because AskPopupView.cryptkey() retries while the answer is 111.
func doResealCryptKey(ctx *Context) (any, error) {
	main, err := ctx.MainAccount(true)
	if nil != err {
		return nil, err
	}
	if nil == main {
		return nil, clientError(appctx.InvalidToken, "Account undefined")
	}

	resealed, err := main.ResealCryptKey(ctx.AccountContext(), ctx.stringParam("passphrase", ""))
	if nil != err {
		return nil, err
	}

	return ctx.DefaultResponse(resealed, nil), nil
}
