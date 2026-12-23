package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/catalystcommunity/reactorcide/webapp/internal/uiclient"
	"github.com/catalystcommunity/reactorcide/webapp/internal/uiclient/csilapi"
	"github.com/sirupsen/logrus"
)

// defaultSessionTTL is the cookie lifetime used when a CompleteLogin/
// BootstrapAdmin response's expires_at can't be parsed. It mirrors the
// coordinator's 30-day session expiry.
const defaultSessionTTL = 30 * 24 * time.Hour

// LoginSubmit handles POST /app/auth/login (a native form post from the SPA's sign-in page): validates the identity selector,
// calls Auth.BeginLogin, and sends the browser to the coordinator's
// returned redirect_url with a form POST (an external LinkKeys IDP page, or a local-rp
// equivalent). The generated BeginLoginRequest carries no callback URL —
// the coordinator owns its own trusted callback destination so a browser
// can't redirect a login token to an attacker-controlled URL — so nothing
// is derived or sent here beyond the identity hint.
func (h *WebHandler) LoginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeAuthError(w, http.StatusBadRequest, "Invalid form submission")
		return
	}

	identity := strings.TrimSpace(r.FormValue("identity"))
	if identity == "" {
		h.redirectLoginError(w, r, "identity is required", identity)
		return
	}
	if h.uiClients == nil {
		h.redirectLoginError(w, r, "login is not available", identity)
		return
	}

	si := h.sessionInfo(r)
	if !si.LoginEnabled {
		h.redirectLoginError(w, r, "login is disabled", identity)
		return
	}

	resp, err := h.uiClients.Auth.BeginLogin(r.Context(), csilapi.BeginLoginRequest{IdentityHint: &identity})
	if err != nil {
		h.redirectLoginError(w, r, serviceErrorMessage(err, "begin-login", "login failed"), identity)
		return
	}
	if resp.RedirectUrl == "" {
		h.redirectLoginError(w, r, "login did not return a redirect", identity)
		return
	}
	if resp.AttemptToken == "" {
		h.redirectLoginError(w, r, "login did not return an attempt token", identity)
		return
	}

	page, err := loginHandoffPage(resp.RedirectUrl)
	if err != nil {
		// The error can hold the signed request, so it is not logged.
		logrus.Warn("begin-login returned an unusable redirect URL")
		h.redirectLoginError(w, r, "login did not return a usable redirect", identity)
		return
	}

	// Stash the attempt token before leaving for the IDP. The IDP sends
	// only `encrypted_token` to the callback URL, so this cookie is the sole
	// way /app/auth/callback can present the other half that
	// complete-login requires. Never logged, never rendered.
	h.setLoginAttemptCookie(w, resp.AttemptToken)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(page)
}

var loginHandoffTemplate = template.Must(template.New("login-handoff").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Continue to sign in</title></head><body>
<form id="login-handoff" method="post" action="{{.Action}}">
{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">
{{end}}<button type="submit">Continue</button></form>
<script>document.getElementById("login-handoff").submit();</script>
</body></html>
`))

type loginHandoffField struct{ Name, Value string }

// loginHandoffPage renders a page that posts redirectURL's query parameters
// (signed_request and username) to the IDP as a form. A post-quantum signed
// request is about 13 KB, which is too long for a URL on many proxies.
func loginHandoffPage(redirectURL string) ([]byte, error) {
	u, err := url.Parse(redirectURL)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("redirect URL is not an absolute http(s) URL")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, err
	}
	u.RawQuery = ""

	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	sort.Strings(names)
	var fields []loginHandoffField
	for _, name := range names {
		for _, value := range query[name] {
			fields = append(fields, loginHandoffField{Name: name, Value: value})
		}
	}

	var page bytes.Buffer
	err = loginHandoffTemplate.Execute(&page, struct {
		Action string
		Fields []loginHandoffField
	}{u.String(), fields})
	return page.Bytes(), err
}

// maxCallbackBodyBytes bounds the callback form. The coordinator accepts an
// encrypted_token of at most 64 KiB.
const maxCallbackBodyBytes = 128 * 1024

// callbackEncryptedToken reads encrypted_token from the form body of a POST
// callback, or from the query of a GET callback.
func callbackEncryptedToken(w http.ResponseWriter, r *http.Request) string {
	if r.Method != http.MethodPost {
		return r.URL.Query().Get("encrypted_token")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCallbackBodyBytes)
	if err := r.ParseForm(); err != nil {
		return ""
	}
	return r.PostForm.Get("encrypted_token")
}

// redirectLoginError sends the browser back to the SPA's sign-in route with
// the failure in `login_error`, the same parameter AuthCallback uses, and the
// typed identity so the form can prefill it. The SPA has no /login route;
// the earlier target of /app/login?error= landed on its not-found page.
func (h *WebHandler) redirectLoginError(w http.ResponseWriter, r *http.Request, msg, identity string) {
	v := url.Values{}
	v.Set("login_error", msg)
	if identity != "" {
		v.Set("identity", identity)
	}
	http.Redirect(w, r, "/app/signin?"+v.Encode(), http.StatusFound)
}

// AuthCallback handles POST and GET /app/auth/callback: the browser lands here after
// completing the external login flow, carrying the encrypted token the
// IDP/local-rp minted. The matching attempt token comes from the cookie
// LoginSubmit set — the IDP sends only `encrypted_token`, so it is never in
// the URL (an `attempt` query parameter is still honored for a caller that
// supplies one deliberately, e.g. a test harness). Trading the pair for a
// session token is Auth.CompleteLogin's job; success sets the session cookie
// and sends the browser on to /app/. Neither the attempt nor the encrypted
// token, nor the resulting session token, is ever logged.
func (h *WebHandler) AuthCallback(w http.ResponseWriter, r *http.Request) {
	attempt := h.loginAttemptToken(r)
	if attempt == "" {
		attempt = r.URL.Query().Get("attempt")
	}
	encryptedToken := callbackEncryptedToken(w, r)
	if attempt == "" || encryptedToken == "" {
		// The attempt is single-use and may simply have expired mid-login;
		// clear it so a retry starts from a clean slate.
		h.clearLoginAttemptCookie(w)
		h.redirectLoginFailure(w, r, "Missing login callback parameters")
		return
	}
	if h.uiClients == nil {
		h.redirectLoginFailure(w, r, "Login is not available")
		return
	}

	resp, err := h.uiClients.Auth.CompleteLogin(r.Context(), csilapi.CompleteLoginRequest{
		AttemptToken:   attempt,
		EncryptedToken: encryptedToken,
	})
	// The coordinator consumes the attempt whatever the outcome, so the
	// cookie is spent either way.
	h.clearLoginAttemptCookie(w)
	if err != nil {
		var svcErr *uiclient.ServiceCallError
		if errors.As(err, &svcErr) {
			h.redirectLoginFailure(w, r, "Login failed: "+svcErr.Message)
			return
		}
		logrus.WithError(err).Warn("uiclient: complete-login failed")
		h.redirectLoginFailure(w, r, "Login failed")
		return
	}

	h.setSessionCookie(w, resp.SessionToken, parseExpiresAt(resp.ExpiresAt))
	http.Redirect(w, r, "/app/", http.StatusFound)
}

// Logout handles POST /app/logout: best-effort revokes the session on the
// coordinator, then always clears the browser cookie regardless of whether
// that call succeeded (an unreachable coordinator must not strand the
// browser in a logged-in-looking state).
func (h *WebHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if token, ok := h.sessionToken(r); ok && h.uiClients != nil {
		ctx := uiclient.WithAuthToken(r.Context(), token)
		if _, err := h.uiClients.Auth.Logout(ctx, csilapi.LogoutRequest{}); err != nil {
			logrus.WithError(err).Debug("uiclient: logout failed")
		}
	}
	h.clearSessionCookie(w)
	http.Redirect(w, r, "/app/", http.StatusFound)
}

// BootstrapSubmit handles POST /app/bootstrap. The token is form-only: never
// logged, never echoed back into the re-rendered form on error.
func (h *WebHandler) BootstrapSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeAuthError(w, http.StatusBadRequest, "Invalid form submission")
		return
	}

	token := r.FormValue("token")
	if token == "" {
		h.redirectBootstrapError(w, r, "bootstrap token is required")
		return
	}
	if h.uiClients == nil {
		h.redirectBootstrapError(w, r, "bootstrap is not available")
		return
	}

	resp, err := h.uiClients.Auth.BootstrapAdmin(r.Context(), csilapi.BootstrapAdminRequest{BootstrapToken: token})
	if err != nil {
		h.redirectBootstrapError(w, r, serviceErrorMessage(err, "bootstrap-admin", "bootstrap failed"))
		return
	}

	h.setSessionCookie(w, resp.SessionToken, parseExpiresAt(resp.ExpiresAt))
	http.Redirect(w, r, "/app/", http.StatusFound)
}

func (h *WebHandler) redirectBootstrapError(w http.ResponseWriter, r *http.Request, msg string) {
	writeAuthError(w, http.StatusBadRequest, msg)
}

// redirectLoginFailure sends the browser back into the SPA with the reason in
// the query string.
//
// The IDP callback is a top-level NAVIGATION, not a fetch, so this one path
// must answer with a redirect rather than JSON: the browser is following a
// redirect chain and there is no client-side code listening for a response
// body. The SPA reads ?login_error= on its sign-in route and shows it.
func (h *WebHandler) redirectLoginFailure(w http.ResponseWriter, r *http.Request, msg string) {
	v := url.Values{}
	v.Set("login_error", msg)
	http.Redirect(w, r, "/app/signin?"+v.Encode(), http.StatusFound)
}

// writeAuthError answers a fetch from the SPA.
func writeAuthError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// serviceErrorMessage extracts a user-facing message from a uiclient call
// error: the coordinator's ServiceError.Message when there is one (safe to
// show — it's a fixed reason string, never a secret/token), otherwise a
// generic fallback after logging the real (transport-level) error.
func serviceErrorMessage(err error, op, fallback string) string {
	var svcErr *uiclient.ServiceCallError
	if errors.As(err, &svcErr) {
		return svcErr.Message
	}
	logrus.WithError(err).Warnf("uiclient: %s failed", op)
	return fallback
}

// parseExpiresAt parses a CompleteLogin/BootstrapAdmin expires_at (RFC 3339)
// into a cookie Expires time, falling back to defaultSessionTTL from now if
// it doesn't parse (the coordinator's actual session expiry still wins;
// this only affects when the browser stops sending an already-expired
// cookie).
func parseExpiresAt(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		logrus.WithError(err).Warn("uiclient: unparsable session expires_at, using default TTL")
		return time.Now().Add(defaultSessionTTL)
	}
	return t
}
