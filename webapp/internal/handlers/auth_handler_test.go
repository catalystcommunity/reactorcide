package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/catalystcommunity/reactorcide/webapp/internal/config"
	"github.com/catalystcommunity/reactorcide/webapp/internal/uiclient"
	"github.com/catalystcommunity/reactorcide/webapp/internal/uiclient/csilapi"
)

func newTestWebHandler(t *testing.T, fc *fakeCoordinator) *WebHandler {
	t.Helper()
	srv := newTestServer(t, fc)
	return NewWebHandler(uiclient.NewWithTransport(&uiclient.CSILRPCTransport{
		BaseURL: srv.URL, AllowInsecureTransport: true,
	}))
}

// withAuthMode registers a get-auth-config fakeOp returning the given mode.
func withAuthMode(fc *fakeCoordinator, mode string, bootstrapAvailable, hasGlobalAdmin bool) {
	fc.handle("ReactorcideAuth", "get-auth-config", func(_ []byte, _ string, _ bool) ([]byte, string, bool) {
		resp := csilapi.GetAuthConfigResponse{
			AuthMode:                mode,
			BootstrapAdminAvailable: bootstrapAvailable,
			HasGlobalAdmin:          hasGlobalAdmin,
		}
		return mustEncode(csilapi.EncodeGetAuthConfigResponse(resp)), "GetAuthConfigResponse", false
	})
}

// withNoopCapabilities registers a get-capabilities fakeOp returning all-false
// capabilities so tests that don't care about it don't need their own stub.
func withNoopCapabilities(fc *fakeCoordinator) {
	fc.handle("ReactorcideUi", "get-capabilities", func(_ []byte, _ string, _ bool) ([]byte, string, bool) {
		return mustEncode(csilapi.EncodeGetCapabilitiesResponse(csilapi.GetCapabilitiesResponse{})), "GetCapabilitiesResponse", false
	})
}

func TestLoginSubmit_BeginsLoginAndPostsToIDP(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	fc.handle("ReactorcideAuth", "begin-login", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		req, err := csilapi.DecodeBeginLoginRequest(payload)
		if err != nil {
			return fakeServiceErrorPayload("bad_request", err.Error()), "ServiceError", true
		}
		if req.IdentityHint == nil || *req.IdentityHint != "user@example.com" {
			return fakeServiceErrorPayload("bad_request", "unexpected identity hint"), "ServiceError", true
		}
		resp := csilapi.BeginLoginResponse{RedirectUrl: "https://idp.example/auth/authorize?signed_request=signed-blob&username=user", AttemptToken: "attempt-1"}
		return mustEncode(csilapi.EncodeBeginLoginResponse(resp)), "BeginLoginResponse", false
	})
	h := newTestWebHandler(t, fc)

	form := strings.NewReader("identity=user%40example.com")
	req := httptest.NewRequest(http.MethodPost, "/app/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.withSession(h.LoginSubmit)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	for _, want := range []string{
		`method="post" action="https://idp.example/auth/authorize"`,
		`name="signed_request" value="signed-blob"`,
		`name="username" value="user"`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("hand-off page has no %s; body=%s", want, rec.Body.String())
		}
	}

	// The attempt token must be stashed before leaving for the IDP: the
	// callback carries only encrypted_token, so this cookie is the
	// only way complete-login ever sees the other half.
	attemptCookie := findCookie(rec, loginAttemptCookieName)
	if attemptCookie == nil {
		t.Fatalf("expected a %s cookie to be set", loginAttemptCookieName)
	}
	if attemptCookie.Value != "attempt-1" {
		t.Errorf("cookie value = %q, want the attempt token", attemptCookie.Value)
	}
	if !attemptCookie.HttpOnly {
		t.Errorf("attempt cookie must be HttpOnly")
	}
	if !attemptCookie.Secure {
		t.Errorf("attempt cookie must be Secure by default")
	}
	if attemptCookie.SameSite != http.SameSiteNoneMode {
		t.Errorf("attempt cookie SameSite = %v, want None so the IDP's cross-site POST carries it", attemptCookie.SameSite)
	}
}

func TestLoginHandoffPage(t *testing.T) {
	page, err := loginHandoffPage("https://idp.example/auth/authorize?username=%22%3E%3Cscript%3Ealert(1)%3C%2Fscript%3E")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(page), "<script>alert") {
		t.Errorf("field value is not escaped: %s", page)
	}
	for _, bad := range []string{"javascript:alert(1)", "/relative?a=b", "https://"} {
		if _, err := loginHandoffPage(bad); err == nil {
			t.Errorf("loginHandoffPage(%q) succeeded, want an error", bad)
		}
	}
}

// findCookie returns the named cookie from a recorded response, or nil.
func findCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			found = c
		}
	}
	return found
}

// TestAuthCallback_UsesAttemptCookie exercises the shape a real IDP callback
// has: only encrypted_token in the posted form, the attempt token in the cookie
// LoginSubmit set. Before the cookie existed this request could not complete
// a login at all.
func TestAuthCallback_UsesAttemptCookie(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "rp", false, true)
	withNoopCapabilities(fc)
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	fc.handle("ReactorcideAuth", "complete-login", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		req, err := csilapi.DecodeCompleteLoginRequest(payload)
		if err != nil {
			return fakeServiceErrorPayload("bad_request", err.Error()), "ServiceError", true
		}
		if req.AttemptToken != "attempt-1" || req.EncryptedToken != "enc-abc" {
			return fakeServiceErrorPayload("bad_request", "unexpected attempt/encrypted token"), "ServiceError", true
		}
		return mustEncode(csilapi.EncodeCompleteLoginResponse(csilapi.CompleteLoginResponse{
			SessionToken: "session-token-xyz",
			ExpiresAt:    expires,
		})), "CompleteLoginResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodPost, "/app/auth/callback", strings.NewReader("encrypted_token=enc-abc"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: loginAttemptCookieName, Value: "attempt-1"})
	rec := httptest.NewRecorder()
	h.withSession(h.AuthCallback)(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/app/" {
		t.Errorf("Location = %q, want /app/", loc)
	}
	if c := findCookie(rec, sessionCookieName); c == nil || c.Value != "session-token-xyz" {
		t.Fatalf("expected the session cookie to be set from the completed login")
	}
	// Single-use server-side, so the browser must not keep it.
	spent := findCookie(rec, loginAttemptCookieName)
	if spent == nil || spent.MaxAge >= 0 {
		t.Errorf("expected the spent attempt cookie to be cleared, got %+v", spent)
	}
}

func TestLoginSubmit_EmptyIdentityRejectedServerSide(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	beginLoginCalled := false
	fc.handle("ReactorcideAuth", "begin-login", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		beginLoginCalled = true
		return mustEncode(csilapi.EncodeBeginLoginResponse(csilapi.BeginLoginResponse{})), "BeginLoginResponse", false
	})
	h := newTestWebHandler(t, fc)

	form := strings.NewReader("identity=")
	req := httptest.NewRequest(http.MethodPost, "/app/login", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.withSession(h.LoginSubmit)(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 back to the login form; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/app/signin?") || !strings.Contains(loc, "login_error=") {
		t.Errorf("Location = %q, want a redirect back to /app/signin with login_error", loc)
	}
	if beginLoginCalled {
		t.Errorf("begin-login should not be called for an empty identity")
	}
}

func TestAuthCallback_HappyPathSetsCookieAndRedirects(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	expires := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	fc.handle("ReactorcideAuth", "complete-login", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		req, err := csilapi.DecodeCompleteLoginRequest(payload)
		if err != nil {
			return fakeServiceErrorPayload("bad_request", err.Error()), "ServiceError", true
		}
		if req.AttemptToken != "attempt-1" || req.EncryptedToken != "enc-abc" {
			return fakeServiceErrorPayload("bad_request", "unexpected attempt/encrypted token"), "ServiceError", true
		}
		resp := csilapi.CompleteLoginResponse{
			SessionToken: "session-token-xyz",
			ExpiresAt:    expires,
			Identity: csilapi.AuthenticatedIdentity{
				UserId:      "user-1",
				Subject:     "user-1@example.com",
				Handle:      "user1",
				Domain:      "example.com",
				DisplayName: "User One",
			},
		}
		return mustEncode(csilapi.EncodeCompleteLoginResponse(resp)), "CompleteLoginResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/auth/callback?attempt=attempt-1&encrypted_token=enc-abc", nil)
	rec := httptest.NewRecorder()
	h.withSession(h.AuthCallback)(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/app/" {
		t.Errorf("Location = %q, want /app/", loc)
	}

	cookies := rec.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected a %s cookie to be set", sessionCookieName)
	}
	if sessionCookie.Value != "session-token-xyz" {
		t.Errorf("cookie value = %q, want the session token", sessionCookie.Value)
	}
	if !sessionCookie.HttpOnly {
		t.Errorf("session cookie must be HttpOnly")
	}
	if sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie SameSite = %v, want Lax", sessionCookie.SameSite)
	}
	if sessionCookie.Path != "/" {
		t.Errorf("session cookie Path = %q, want /", sessionCookie.Path)
	}
	if !sessionCookie.Secure {
		t.Errorf("session cookie must be Secure by default (REACTORCIDE_WEB_COOKIE_INSECURE unset)")
	}
}

func TestAuthCallback_MissingParams(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/auth/callback", nil)
	rec := httptest.NewRecorder()
	h.withSession(h.AuthCallback)(rec, req)

	// The IDP callback is a top-level navigation, so a failure has to answer
	// with a redirect the browser can follow, not a JSON body nobody is
	// listening for.
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 back into the SPA", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "login_error=") {
		t.Errorf("Location = %q, want the failure reason carried back to the sign-in route", loc)
	}
}

func TestAuthCallback_ServiceErrorRedirectsWithoutLeakingTokens(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	fc.handle("ReactorcideAuth", "complete-login", func(_ []byte, _ string, _ bool) ([]byte, string, bool) {
		return fakeServiceErrorPayload("invalid_attempt", "login attempt expired or already used"), "ServiceError", true
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/auth/callback?attempt=attempt-1&encrypted_token=enc-secret-value", nil)
	rec := httptest.NewRecorder()
	h.withSession(h.AuthCallback)(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302; body=%s", rec.Code, rec.Body.String())
	}
	location := rec.Header().Get("Location")
	if !strings.Contains(location, "login+attempt+expired") {
		t.Errorf("expected the service error reason carried into the redirect, got: %s", location)
	}
	// The redirect target lands in the address bar and in browser history, so
	// an echoed token would persist far beyond this response.
	if strings.Contains(location, "enc-secret-value") || strings.Contains(rec.Body.String(), "enc-secret-value") {
		t.Errorf("the encrypted token must never be echoed back, got: %s", location)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			t.Errorf("no session cookie should be set on a failed login")
		}
	}
}

func TestLogout_ClearsCookieAndCallsLogoutWithToken(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	fc.handle("ReactorcideAuth", "logout", func(_ []byte, auth string, hasAuth bool) ([]byte, string, bool) {
		if !hasAuth || auth != "session-token-xyz" {
			return fakeServiceErrorPayload("unauthenticated", "missing/wrong token"), "ServiceError", true
		}
		return mustEncode(csilapi.EncodeLogoutResponse(csilapi.LogoutResponse{Ok: true})), "LogoutResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodPost, "/app/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-token-xyz"})
	rec := httptest.NewRecorder()
	h.withSession(h.Logout)(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/app/" {
		t.Errorf("Location = %q, want /app/", loc)
	}

	call, ok := fc.lastCall()
	if !ok || call.Service != "ReactorcideAuth" || call.Op != "logout" {
		t.Fatalf("expected the fake to have received a logout call, got %+v (ok=%v)", call, ok)
	}
	if !call.HasAuth || call.Auth != "session-token-xyz" {
		t.Errorf("logout call should carry the cookie's token in the envelope auth field, got %+v", call)
	}

	var cleared *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			cleared = c
		}
	}
	if cleared == nil {
		t.Fatalf("expected a Set-Cookie clearing %s", sessionCookieName)
	}
	if cleared.Value != "" {
		t.Errorf("cleared cookie value = %q, want empty", cleared.Value)
	}
	if cleared.MaxAge >= 0 {
		t.Errorf("cleared cookie MaxAge = %d, want negative (delete)", cleared.MaxAge)
	}
}

func TestCookieInsecureFlag(t *testing.T) {
	old := config.WebCookieInsecure
	config.WebCookieInsecure = true
	defer func() { config.WebCookieInsecure = old }()

	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	fc.handle("ReactorcideAuth", "complete-login", func(_ []byte, _ string, _ bool) ([]byte, string, bool) {
		resp := csilapi.CompleteLoginResponse{SessionToken: "tok", ExpiresAt: expires}
		return mustEncode(csilapi.EncodeCompleteLoginResponse(resp)), "CompleteLoginResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/auth/callback?attempt=a&encrypted_token=b", nil)
	rec := httptest.NewRecorder()
	h.withSession(h.AuthCallback)(rec, req)

	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Secure {
			t.Errorf("cookie must not be Secure when REACTORCIDE_WEB_COOKIE_INSECURE is set")
		}
	}
}

func TestBootstrapSubmit_HappyPathSetsCookie(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", true, false)
	withNoopCapabilities(fc)
	var seenToken string
	fc.handle("ReactorcideAuth", "bootstrap-admin", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		req, err := csilapi.DecodeBootstrapAdminRequest(payload)
		if err != nil {
			return fakeServiceErrorPayload("bad_request", err.Error()), "ServiceError", true
		}
		seenToken = req.BootstrapToken
		resp := csilapi.BootstrapAdminResponse{SessionToken: "bootstrap-session", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		return mustEncode(csilapi.EncodeBootstrapAdminResponse(resp)), "BootstrapAdminResponse", false
	})
	h := newTestWebHandler(t, fc)

	form := strings.NewReader("token=super-secret-bootstrap-token")
	req := httptest.NewRequest(http.MethodPost, "/app/bootstrap", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.withSession(h.BootstrapSubmit)(rec, req)

	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/app/" {
		t.Fatalf("status=%d location=%q, want 302 to /app/; body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if seenToken != "super-secret-bootstrap-token" {
		t.Errorf("fake coordinator did not receive the bootstrap token")
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value != "bootstrap-session" {
		t.Errorf("expected the session cookie to be set from bootstrap-admin's response")
	}
}

func TestBootstrapSubmit_ErrorDoesNotSetCookie(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", true, false)
	withNoopCapabilities(fc)
	fc.handle("ReactorcideAuth", "bootstrap-admin", func(_ []byte, _ string, _ bool) ([]byte, string, bool) {
		return fakeServiceErrorPayload("invalid_token", "bootstrap token is invalid"), "ServiceError", true
	})
	h := newTestWebHandler(t, fc)

	form := strings.NewReader("token=wrong")
	req := httptest.NewRequest(http.MethodPost, "/app/bootstrap", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.withSession(h.BootstrapSubmit)(rec, req)

	// Bootstrap is submitted by a fetch from the SPA, so a failure answers with
	// JSON the client can render in place rather than a redirect.
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 with a JSON reason", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "bootstrap token is invalid") {
		t.Errorf("body = %s, want the service error reason", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "wrong") {
		t.Errorf("the submitted token must never be echoed back, got: %s", rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			t.Errorf("no session cookie should be set on a failed bootstrap")
		}
	}
}

func TestSessionInfo_AnonymousHasNoIdentity(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/", nil)
	si := h.sessionInfo(req)

	if si.LoggedIn {
		t.Errorf("anonymous request (no cookie) should not be LoggedIn")
	}
	if !si.LoginEnabled {
		t.Errorf("LoginEnabled should be true when auth mode is local-rp")
	}
	if call, ok := fc.lastCall(); ok && call.Op == "authenticate" {
		t.Errorf("authenticate should not be called when there is no session cookie")
	}
}

func TestSessionInfo_LoggedInResolvesIdentity(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	fc.handle("ReactorcideAuth", "authenticate", func(_ []byte, auth string, hasAuth bool) ([]byte, string, bool) {
		if !hasAuth || auth != "valid-token" {
			resp := csilapi.AuthenticateResponse{Authenticated: false}
			return mustEncode(csilapi.EncodeAuthenticateResponse(resp)), "AuthenticateResponse", false
		}
		resp := csilapi.AuthenticateResponse{
			Authenticated: true,
			Identity: &csilapi.AuthenticatedIdentity{
				UserId:      "u-42",
				Subject:     "u-42@example.com",
				DisplayName: "Jane Admin",
			},
		}
		return mustEncode(csilapi.EncodeAuthenticateResponse(resp)), "AuthenticateResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-token"})
	si := h.sessionInfo(req)

	if !si.LoggedIn {
		t.Fatalf("expected LoggedIn=true for a valid session cookie")
	}
	if si.UserID != "u-42" || si.DisplayName != "Jane Admin" {
		t.Errorf("unexpected identity: %+v", si)
	}
}

func TestSessionInfo_NilUIClientsIsAnonymousNoMode(t *testing.T) {
	h := NewWebHandler(nil)
	req := httptest.NewRequest(http.MethodGet, "/app/", nil)
	si := h.sessionInfo(req)

	if si.LoggedIn || si.LoginEnabled {
		t.Errorf("nil uiClients should resolve to a fully anonymous, login-disabled session: %+v", si)
	}
	if si.AuthMode != "none" {
		t.Errorf("AuthMode = %q, want none", si.AuthMode)
	}
}

func TestCapabilitiesForProject_ScopesRequestAndThreadsResult(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "none", false, true)
	var sawProjectID *string
	fc.handle("ReactorcideUi", "get-capabilities", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		req, err := csilapi.DecodeGetCapabilitiesRequest(payload)
		if err != nil {
			return fakeServiceErrorPayload("bad_request", err.Error()), "ServiceError", true
		}
		sawProjectID = req.ProjectId
		resp := csilapi.GetCapabilitiesResponse{CancelJob: true, KillJob: false}
		return mustEncode(csilapi.EncodeGetCapabilitiesResponse(resp)), "GetCapabilitiesResponse", false
	})
	h := newTestWebHandler(t, fc)

	projectID := "proj-123"
	req := httptest.NewRequest(http.MethodGet, "/app/jobs/j1", nil)
	caps := h.capabilitiesForProject(req, &projectID)

	if sawProjectID == nil || *sawProjectID != "proj-123" {
		t.Fatalf("expected get-capabilities to receive project_id=proj-123, got %v", sawProjectID)
	}
	if !caps.CancelJob || caps.KillJob {
		t.Errorf("unexpected capabilities threaded through: %+v", caps)
	}
}

func TestGetAuthConfig_CachedWithinTTL(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/", nil)
	h.resolveSession(req)
	h.resolveSession(req)

	if n := fc.callCount("ReactorcideAuth", "get-auth-config"); n != 1 {
		t.Errorf("get-auth-config called %d times within the cache TTL, want 1", n)
	}
}

// withIdentity registers an authenticate fakeOp that returns the given
// identity for the session token "valid-token" and Authenticated=false for
// anything else.
func withIdentity(fc *fakeCoordinator, id csilapi.AuthenticatedIdentity) {
	fc.handle("ReactorcideAuth", "authenticate", func(_ []byte, auth string, hasAuth bool) ([]byte, string, bool) {
		if !hasAuth || auth != "valid-token" {
			resp := csilapi.AuthenticateResponse{Authenticated: false}
			return mustEncode(csilapi.EncodeAuthenticateResponse(resp)), "AuthenticateResponse", false
		}
		identity := id
		resp := csilapi.AuthenticateResponse{Authenticated: true, Identity: &identity}
		return mustEncode(csilapi.EncodeAuthenticateResponse(resp)), "AuthenticateResponse", false
	})
}

// getSessionJSON runs GET /app/auth/session (with a session cookie when
// token is non-empty) and decodes the body into a generic map so tests can
// inspect the exact wire shape, not just what Go would round-trip.
func getSessionJSON(t *testing.T, h *WebHandler, token string) map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/app/auth/session", nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	}
	rr := httptest.NewRecorder()
	h.SessionInfoJSON(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /app/auth/session status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("session JSON did not decode: %v; body: %s", err, rr.Body.String())
	}
	return body
}

// capabilityJSONKeys derives the json key set of csilapi.GetCapabilitiesResponse
// from its struct tags, so the expectation tracks client regeneration instead
// of a hardcoded list going stale. webapp/ui/src/api/auth.test.ts pins the
// same key set on the SPA side.
func capabilityJSONKeys(t *testing.T) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	rt := reflect.TypeOf(csilapi.GetCapabilitiesResponse{})
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name == "" || name == "-" {
			t.Fatalf("GetCapabilitiesResponse field %s has no usable json tag %q", rt.Field(i).Name, tag)
		}
		keys[name] = true
	}
	return keys
}

func TestSessionInfoJSON_EmitsRolesAndSnakeCaseCapabilities(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	orgID, projectID := "org-1", "proj-9"
	withIdentity(fc, csilapi.AuthenticatedIdentity{
		UserId:      "u-42",
		Subject:     "u-42@example.com",
		DisplayName: "Jane Admin",
		Roles: []csilapi.RoleSummary{
			{ScopeType: "org", ScopeId: &orgID, Role: "admin"},
			{ScopeType: "project", ScopeId: &projectID, Role: "member"},
		},
	})
	h := newTestWebHandler(t, fc)

	body := getSessionJSON(t, h, "valid-token")

	if string(body["logged_in"]) != "true" {
		t.Errorf("logged_in = %s, want true", body["logged_in"])
	}

	var roles []map[string]string
	if err := json.Unmarshal(body["roles"], &roles); err != nil {
		t.Fatalf("roles did not decode as an array of objects: %v; raw: %s", err, body["roles"])
	}
	wantRoles := []map[string]string{
		{"scope_type": "org", "scope_id": "org-1", "role": "admin"},
		{"scope_type": "project", "scope_id": "proj-9", "role": "member"},
	}
	if !reflect.DeepEqual(roles, wantRoles) {
		t.Errorf("roles = %v, want %v", roles, wantRoles)
	}

	var caps map[string]json.RawMessage
	if err := json.Unmarshal(body["capabilities"], &caps); err != nil {
		t.Fatalf("capabilities did not decode as an object: %v; raw: %s", err, body["capabilities"])
	}
	want := capabilityJSONKeys(t)
	// Sanity-check that the derived set really is the snake_case shape the SPA
	// decodes; if regeneration ever flips the tags to camelCase this fails
	// loudly here rather than as silently-false gates in the browser.
	for _, mustHave := range []string{"view_private", "cancel_job", "is_global_admin", "manage_global_settings"} {
		if !want[mustHave] {
			t.Fatalf("GetCapabilitiesResponse json tags no longer include %q: %v", mustHave, want)
		}
	}
	for k := range caps {
		if !want[k] {
			t.Errorf("capabilities has unexpected key %q", k)
		}
	}
	for k := range want {
		if _, ok := caps[k]; !ok {
			t.Errorf("capabilities is missing key %q", k)
		}
	}
}

func TestSessionInfoJSON_AnonymousHasEmptyRolesArray(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	withNoopCapabilities(fc)
	h := newTestWebHandler(t, fc)

	body := getSessionJSON(t, h, "")

	if string(body["logged_in"]) != "false" {
		t.Errorf("logged_in = %s, want false", body["logged_in"])
	}
	raw, ok := body["roles"]
	if !ok {
		t.Fatalf("roles key missing from anonymous session JSON")
	}
	if got := strings.TrimSpace(string(raw)); got != "[]" {
		t.Errorf("roles = %s, want [] (an empty array, never null)", got)
	}
}

func TestResolveSession_CapabilitiesRequestIsUnscoped(t *testing.T) {
	fc := newFakeCoordinator()
	withAuthMode(fc, "local-rp", false, true)
	orgID := "org-1"
	withIdentity(fc, csilapi.AuthenticatedIdentity{
		UserId:        "u-42",
		Subject:       "u-42@example.com",
		IsGlobalAdmin: false,
		Roles:         []csilapi.RoleSummary{{ScopeType: "org", ScopeId: &orgID, Role: "admin"}},
	})
	calls := 0
	fc.handle("ReactorcideUi", "get-capabilities", func(payload []byte, _ string, _ bool) ([]byte, string, bool) {
		calls++
		req, err := csilapi.DecodeGetCapabilitiesRequest(payload)
		if err != nil {
			t.Errorf("get-capabilities payload did not decode: %v", err)
		}
		if req.OrgId != nil {
			t.Errorf("nav get-capabilities must be unscoped, got org_id=%q (own-org scoping targets a phantom org)", *req.OrgId)
		}
		if req.ProjectId != nil {
			t.Errorf("nav get-capabilities must be unscoped, got project_id=%q", *req.ProjectId)
		}
		return mustEncode(csilapi.EncodeGetCapabilitiesResponse(csilapi.GetCapabilitiesResponse{})), "GetCapabilitiesResponse", false
	})
	h := newTestWebHandler(t, fc)

	req := httptest.NewRequest(http.MethodGet, "/app/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "valid-token"})
	si := h.resolveSession(req)

	if !si.LoggedIn || si.IsGlobalAdmin {
		t.Fatalf("test setup: expected a logged-in non-global-admin, got %+v", si)
	}
	if calls != 1 {
		t.Errorf("get-capabilities called %d times, want 1", calls)
	}
	if len(si.Roles) != 1 || si.Roles[0].Role != "admin" {
		t.Errorf("Roles not threaded from authenticate: %+v", si.Roles)
	}
}

// mustEncode returns the bytes of a generated encoder, or panics. A test
// fixture is always a valid value, so an error is a defect in the test.
func mustEncode(data []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return data
}
