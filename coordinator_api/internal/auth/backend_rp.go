package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sirupsen/logrus"
	"net/url"
	"strings"
	"time"

	localrp "github.com/catalystcommunity/linkkeys/sdks/local-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/local-rp/go/generated"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
)

// RPTransport is the CSIL-RPC transport seam RPBackend uses to reach the
// coordinator's own configured LinkKeys RP server (the "Rp" CSIL service:
// sign-request, decrypt-token, verify-assertion, userinfo-fetch — see
// linkkeys' sdks/local-rp/go/example.md, which RPBackend mirrors).
// Production uses newTCPRPTransport (channel binding checked against
// config.LinkKeysRPFingerprints, API key in the CSIL-RPC envelope's auth
// field); tests inject a fake so no real network/TLS is exercised.
type RPTransport interface {
	// Call performs one API-key-authenticated CSIL-RPC call to the "Rp"
	// service's op and returns the raw response payload bytes. Implementations
	// must surface a non-nil error for both transport failures and CSIL
	// ServiceError responses (mirroring rpctransport.RpcResponse.AsTransportError).
	Call(ctx context.Context, op string, payload []byte) ([]byte, error)
}

// RPBackend implements LoginBackend for REACTORCIDE_UI_AUTH_MODE=rp: a
// hand-written glue client for the regular (DNS-pinned) LinkKeys RP flow.
// There is no packaged Go SDK for this mode (see example.md's "Why there's
// no packaged client"); this mirrors that document's rpclient.go.
type RPBackend struct {
	transport RPTransport
	dns       localrp.DnsResolver
	now       func() time.Time
}

// rpPending is the JSON-serialized pending-login state persisted between
// BeginLogin and CompleteLogin: the nonce this RP minted and the domain the
// login was addressed to — the same facts example.md's own pendingLogin
// struct tracks, so CompleteLogin can re-check them against what
// verify-assertion reports.
type rpPending struct {
	Nonce      string `json:"nonce"`
	UserDomain string `json:"user_domain"`
}

// NewRPBackend constructs the rp-mode backend. apiKey is the decrypted RP
// API key (see LoadOrBootstrapRPAPIKey), which authenticates every Rp
// CSIL-RPC call via the envelope's auth field. transport, if nil, defaults
// to a TCP CSIL-RPC client that dials config.LinkKeysRPAddr and requires a
// channel-binding proof by a key in config.LinkKeysRPFingerprints.
func NewRPBackend(apiKey string, transport RPTransport) (*RPBackend, error) {
	if strings.TrimSpace(config.LinkKeysRPAddr) == "" {
		return nil, fmt.Errorf("auth: REACTORCIDE_LINKKEYS_RP_ADDR must be set for rp mode")
	}
	fingerprints := config.SplitTrustedFingerprints()
	if len(fingerprints) == 0 {
		return nil, fmt.Errorf("auth: REACTORCIDE_LINKKEYS_RP_FINGERPRINTS must be set for rp mode")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("auth: no RP API key available (set REACTORCIDE_LINKKEYS_RP_API_KEY on first boot)")
	}
	if transport == nil {
		transport = newTCPRPTransport(config.LinkKeysRPAddr, fingerprints, apiKey)
	}
	return &RPBackend{transport: transport, dns: localrp.DefaultDNSResolver(), now: time.Now}, nil
}

func (b *RPBackend) Mode() Mode { return ModeRP }

// rpRequestedClaims is what every rp-mode login asks the user to release,
// mirroring the local-rp SDK's defaults (localrp.DefaultRequestedClaims and
// DefaultRequiredClaims): the handle is required, display name and email
// are optional.
//
// Omitting requested_claims leaves the choice to the RP server's own
// RP_CLAIMS_CONFIG, and a server configured with none returns no claims at
// all. That is what production did: every login verified with a uuid
// subject and an EMPTY handle, so `handle@domain` selectors in
// REACTORCIDE_FIRST_ADMIN and the trusted-identity list could never match a
// handle, and users were provisioned with a uuid for a username. The
// datatype is advisory metadata for the consent screen (ClaimValueType
// text); the protocol carries claim values as opaque bytes.
func rpRequestedClaims() *api.ClaimRequest {
	return &api.ClaimRequest{
		Required: []api.RequestedClaim{{ClaimType: "handle", Datatype: api.ClaimValueTypeText}},
		Optional: []api.RequestedClaim{
			{ClaimType: "display_name", Datatype: api.ClaimValueTypeText},
			{ClaimType: "email", Datatype: api.ClaimValueTypeText},
		},
	}
}

// BeginLogin is steps 1-2 of example.md's flow: Rp/sign-request, then build
// the browser-redirect URL to the user's chosen LinkKeys domain
// (identitySelector's domain; its handle, if present, rides along as the
// optional `username` prefill).
func (b *RPBackend) BeginLogin(ctx context.Context, identitySelector, callbackURL string) (string, []byte, error) {
	handle, domain, err := ParseSelector(identitySelector)
	if err != nil {
		return "", nil, err
	}

	nonce, err := generateToken()
	if err != nil {
		return "", nil, err
	}

	signResp, err := callRP(ctx, b.transport, "sign-request", api.EncodeRpSignRequest, api.RpSignRequest{
		CallbackUrl:     callbackURL,
		Nonce:           nonce,
		RequestedClaims: rpRequestedClaims(),
	})
	if err != nil {
		return "", nil, fmt.Errorf("auth: rp sign-request: %w", err)
	}
	signed, err := api.DecodeRpSignResponse(signResp)
	if err != nil {
		return "", nil, fmt.Errorf("auth: decode sign-request response: %w", err)
	}

	// The browser URL is built by the SDK's shared discovery helpers
	// (localrp.BrowserRouteAuthorize), the same ones BeginLocalLogin uses, so
	// the `_linkkeys_apis` https= endpoint is honored in exactly one place.
	redirect, err := resolveBrowserEndpoint(b.dns, domain, localrp.BrowserRouteAuthorize, signed.SignedRequest)
	if err != nil {
		return "", nil, fmt.Errorf("auth: build rp browser endpoint: %w", err)
	}
	// The handle prefills the IDP's Username field. LinkKeys renamed this
	// parameter from `user_hint` to `username` (sdks/local-rp/go/example.md);
	// `user_hint` remains a compatibility alias, but new integrations must
	// send `username`. The IDP never treats it as identity or authentication
	// evidence — the user still authenticates.
	if handle != "" {
		u, err := url.Parse(redirect)
		if err != nil {
			return "", nil, fmt.Errorf("auth: parse rp browser endpoint: %w", err)
		}
		q := u.Query()
		q.Set("username", handle)
		u.RawQuery = q.Encode()
		redirect = u.String()
	}

	pendingBlob, err := json.Marshal(rpPending{Nonce: nonce, UserDomain: domain})
	if err != nil {
		return "", nil, fmt.Errorf("auth: marshal pending rp login: %w", err)
	}
	return redirect, pendingBlob, nil
}

// CompleteLogin is steps 3-6 of example.md's flow: Rp/decrypt-token,
// Rp/verify-assertion (MUST check Verified==true — a nil error only means
// the call round-tripped, not that the assertion is trustworthy),
// nonce/domain re-checks against the pending state, then a best-effort
// Rp/userinfo-fetch for handle/display_name/claims.
func (b *RPBackend) CompleteLogin(ctx context.Context, pendingBlob []byte, arrivedURL string) (*VerifiedIdentity, error) {
	var pending rpPending
	if err := json.Unmarshal(pendingBlob, &pending); err != nil {
		return nil, fmt.Errorf("auth: unmarshal pending rp login: %w", err)
	}

	encryptedToken, err := extractEncryptedToken(arrivedURL)
	if err != nil {
		return nil, err
	}

	decResp, err := callRP(ctx, b.transport, "decrypt-token", api.EncodeRpDecryptRequest, api.RpDecryptRequest{EncryptedToken: encryptedToken})
	if err != nil {
		return nil, fmt.Errorf("auth: rp decrypt-token: %w", err)
	}
	decoded, err := api.DecodeRpDecryptResponse(decResp)
	if err != nil {
		return nil, fmt.Errorf("auth: decode decrypt-token response: %w", err)
	}

	verResp, err := callRP(ctx, b.transport, "verify-assertion", api.EncodeRpVerifyRequest, api.RpVerifyRequest{
		SignedAssertion: decoded.SignedAssertion,
		ExpectedDomain:  pending.UserDomain,
	})
	if err != nil {
		return nil, fmt.Errorf("auth: rp verify-assertion: %w", err)
	}
	verifyResp, err := api.DecodeRpVerifyResponse(verResp)
	if err != nil {
		return nil, fmt.Errorf("auth: decode verify-assertion response: %w", err)
	}
	// MUST check Verified == true: a nil error above only means the call
	// round-tripped, not that the assertion is trustworthy (example.md,
	// step 5's explicit warning).
	if !verifyResp.Verified {
		return nil, ErrAssertionNotVerified
	}
	assertion := verifyResp.Assertion
	if assertion.Domain != pending.UserDomain {
		return nil, fmt.Errorf("auth: rp assertion domain mismatch: expected %s, got %s", pending.UserDomain, assertion.Domain)
	}
	if assertion.Nonce != pending.Nonce {
		return nil, fmt.Errorf("auth: rp assertion nonce mismatch (possible replay)")
	}

	claims := map[string]string{}
	displayName := ""
	if assertion.DisplayName != nil {
		displayName = *assertion.DisplayName
	}

	apiBase := resolveAPIBase(b.dns, pending.UserDomain)
	if info, err := b.userInfoFetch(ctx, decoded.SignedAssertion, apiBase, pending.UserDomain); err == nil {
		for _, c := range info.Claims {
			claims[c.ClaimType] = string(c.ClaimValue)
		}
		if info.DisplayName != "" {
			displayName = info.DisplayName
		}
	} else {
		// Non-fatal: the identity is already verified above, and claims
		// (handle, email, ...) are best effort. But a missing handle is not
		// harmless downstream: REACTORCIDE_FIRST_ADMIN matches on it, and
		// usernameFor falls back to the uuid subject. Say so, once per
		// login, so an operator staring at "no admin" has the cause.
		logrus.WithError(err).WithFields(logrus.Fields{
			"domain":  pending.UserDomain,
			"subject": assertion.UserId,
		}).Warn("auth: rp userinfo-fetch failed; login continues without handle/email claims")
	}

	return &VerifiedIdentity{
		Subject:     assertion.UserId,
		Domain:      assertion.Domain,
		Handle:      claims["handle"],
		DisplayName: displayName,
		Claims:      claims,
	}, nil
}

func (b *RPBackend) userInfoFetch(ctx context.Context, signedAssertion, apiBase, domain string) (api.UserInfo, error) {
	resp, err := callRP(ctx, b.transport, "userinfo-fetch", api.EncodeRpUserInfoRequest, api.RpUserInfoRequest{
		Token:   signedAssertion,
		ApiBase: apiBase,
		Domain:  domain,
	})
	if err != nil {
		return api.UserInfo{}, err
	}
	return api.DecodeUserInfo(resp)
}

// resolveAPIBase looks up domain's `_linkkeys_apis` TXT record for its
// published HTTPS API base, falling back to `https://<domain>` if the
// domain publishes no override — mirrors example.md's resolveAPIBase,
// reusing the same DNS-resolver seam and parsing helpers the local-rp SDK
// exports for its own purposes.
func resolveAPIBase(dns localrp.DnsResolver, domain string) string {
	fallback := "https://" + domain
	if dns == nil {
		return fallback
	}
	txts, err := dns.TxtLookup(localrp.LinkKeysApisDNSName(domain))
	if err != nil {
		return fallback
	}
	for _, txt := range txts {
		apis, err := localrp.ParseLinkKeysApisTXT(txt)
		if err != nil || apis.HTTPSBase == nil {
			continue
		}
		return *apis.HTTPSBase
	}
	return fallback
}

// resolveBrowserEndpoint returns a browser-facing LinkKeys URL for route
// (localrp.BrowserRouteAuthorize or localrp.BrowserRouteLocalRp) carrying
// signedRequest. Discovery and URL assembly are the SDK's
// ResolveBrowserBase/BuildBrowserEndpoint — the identity domain is a trust
// domain, not necessarily the host serving the login routes, so the
// `_linkkeys_apis` https= endpoint wins. A domain that serves its browser
// routes at the apex, and so publishes no usable record, falls back to
// `https://<domain>`.
func resolveBrowserEndpoint(dns localrp.DnsResolver, domain, route, signedRequest string) (string, error) {
	base, err := localrp.ResolveBrowserBase(dns, domain)
	if err != nil {
		base = "https://" + domain
	}
	return localrp.BuildBrowserEndpoint(base, route, signedRequest)
}

// callRP encodes req and calls op on the RP server. An encode error (a value
// with no wire form) is returned before anything is sent.
func callRP[Req any](ctx context.Context, transport RPTransport, op string, encode func(Req) ([]byte, error), req Req) ([]byte, error) {
	payload, err := encode(req)
	if err != nil {
		return nil, fmt.Errorf("encode Rp/%s request: %w", op, err)
	}
	return transport.Call(ctx, op, payload)
}
