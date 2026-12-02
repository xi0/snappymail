package web

// Tests of the step 33 hardening surface: the "main.content-security-policy"
// plugin hook, the CSP nonce injection and the security.max_sys_getloadavg
// 503 guard.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/xi0/snappymail/go-backend/internal/httpx"
)

func TestRouterCSPHook(t *testing.T) {
	router, _ := newTestRouter(t, DefaultConfig())
	router.SetCSPHook(func(csp *CSP) {
		csp.Add("img-src", "https://images.example.com")
		csp.Add("worker-src", "'self'")
	})

	policy := serve(router, get("/?/Ping/0/")).Header().Get("Content-Security-Policy")

	if !strings.Contains(policy, "https://images.example.com") {
		t.Errorf("CSP %q does not contain the hooked img-src source", policy)
	}
	if !strings.Contains(policy, "worker-src 'self'") {
		t.Errorf("CSP %q does not contain the hooked worker-src directive", policy)
	}
}

func TestRequestCSPWithHookAddsNonceBeforeTheHook(t *testing.T) {
	var seen []string
	csp := RequestCSPWithHook(DefaultConfig(), "/", "abc123", func(policy *CSP) {
		// Api::getCSP() adds the nonce, then runs the hook.
		seen = policy.Get("script-src")
	})

	if 0 == len(seen) {
		t.Fatal("the hook must see the script-src directive")
	}
	if !containsString(seen, "'nonce-abc123'") {
		t.Errorf("script-src = %q, want the nonce before the hook", seen)
	}
	if !strings.Contains(csp.String(), "'nonce-abc123'") {
		t.Errorf("CSP = %q, want the nonce", csp.String())
	}
}

func TestRequestCSPWithoutHook(t *testing.T) {
	csp := RequestCSP(DefaultConfig(), "/", "abc123")
	if !strings.Contains(csp.String(), "'nonce-abc123'") {
		t.Errorf("CSP = %q, want the nonce", csp.String())
	}
}

func TestRouterServerBusyGuard(t *testing.T) {
	config := DefaultConfig()
	config.MaxSysGetLoadAverage = 2
	config.LoadAverage = func() (float64, bool) { return 9.5, true }

	router, _ := newTestRouter(t, config)

	recorder := serve(router, get("/?/Ping/0/"))
	if http.StatusServiceUnavailable != recorder.Code {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); "120" != got {
		t.Errorf("Retry-After = %q, want 120", got)
	}
	if got := recorder.Header().Get("Content-Type"); "text/html; charset=utf-8" != got {
		t.Errorf("Content-Type = %q", got)
	}
	if got := recorder.Body.String(); "Mailserver too busy (9.5). Please try again later." != got {
		t.Errorf("body = %q", got)
	}
	// The guard runs before the normal security headers.
	if "" != recorder.Header().Get("Content-Security-Policy") {
		t.Error("the 503 must not carry the CSP")
	}
}

func TestRouterServerBusyGuardInactive(t *testing.T) {
	tests := []struct {
		name    string
		maximum float64
		load    float64
		ok      bool
		setup   bool
	}{
		{name: "below the maximum", maximum: 2, load: 1.5, ok: true, setup: true},
		{name: "equal to the maximum", maximum: 2, load: 2, ok: true, setup: true},
		{name: "no load average", maximum: 2, load: 0, ok: false, setup: true},
		{name: "guard disabled", maximum: 0, load: 9.5, ok: true, setup: true},
		{name: "no callback", maximum: 2, load: 9.5, ok: true, setup: false},
	}

	for _, test := range tests {
		config := DefaultConfig()
		config.MaxSysGetLoadAverage = test.maximum
		if test.setup {
			load, ok := test.load, test.ok
			config.LoadAverage = func() (float64, bool) { return load, ok }
		}

		router, _ := newTestRouter(t, config)
		if recorder := serve(router, get("/?/Ping/0/")); http.StatusOK != recorder.Code {
			t.Errorf("%s: status = %d, want 200", test.name, recorder.Code)
		}
	}
}

func TestPipelineBusyMessageFormat(t *testing.T) {
	// The load average is rendered like the PHP float interpolation.
	if got := httpx.FormatFloat(1.5); "1.5" != got {
		t.Errorf("FormatFloat(1.5) = %q", got)
	}
}
