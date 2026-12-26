package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// SSOConfig controls enterprise SSO (OIDC / JWKS JWT verification) and upstream MCP Gateway / Reverse Proxy trust.
// Supports Microsoft Entra ID, Okta, Auth0, Keycloak, Google Workspace, Cloudflare Access, Tailscale,
// oauth2-proxy, Kong, Envoy, LiteLLM, Azure APIM, and any RFC 9728 / OIDC-compliant gateway.
type SSOConfig struct {
	Enabled               bool     `json:"enabled"`
	ProviderPreset        string   `json:"provider_preset,omitempty"` // custom | entra | okta | google | auth0 | keycloak | cloudflare | mcp_gateway
	IssuerURL             string   `json:"issuer_url,omitempty"`
	JWKSURL               string   `json:"jwks_url,omitempty"`
	Audience              string   `json:"audience,omitempty"`
	ClientID              string   `json:"client_id,omitempty"`              // OIDC Client ID for browser Authorization Code + PKCE sign-in
	ClientSecret          string   `json:"client_secret,omitempty"`          // Confidential client secret (never returned in SSOPublic)
	HasClientSecret       bool     `json:"has_client_secret,omitempty"`
	AllowedTenantIDs      []string `json:"allowed_tenant_ids,omitempty"`     // Microsoft Entra ID tenant IDs (tid claim)
	AllowedHostedDomains  []string `json:"allowed_hosted_domains,omitempty"` // Google Workspace hosted domains / org domains (hd claim)
	BrowserLoginEnabled   bool     `json:"browser_login_enabled,omitempty"`
	ExternalAuthServerURL string   `json:"external_auth_server_url,omitempty"` // advertised in /.well-known/oauth-protected-resource
	UserClaim             string   `json:"user_claim,omitempty"`               // default: email (fallbacks: preferred_username, upn, sub)
	GroupsClaim           string   `json:"groups_claim,omitempty"`             // default: groups (fallbacks: roles)
	TrustProxyHeaders     bool     `json:"trust_proxy_headers"`
	TrustedProxyCIDRs     []string `json:"trusted_proxy_cidrs,omitempty"`
	GatewaySecretHash     string   `json:"gateway_secret_hash,omitempty"` // SHA-256 of X-Gateway-Secret (never returned raw)
	HasGatewaySecret      bool     `json:"has_gateway_secret,omitempty"`
	EmailHeader           string   `json:"email_header,omitempty"`
	GroupsHeader          string   `json:"groups_header,omitempty"`
	RoleHeader            string   `json:"role_header,omitempty"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func defaultSSOConfig() SSOConfig {
	cfg := SSOConfig{
		ProviderPreset: "custom",
		UserClaim:      "email",
		GroupsClaim:    "groups",
		IssuerURL:      strings.TrimSpace(os.Getenv("CHARTES_OIDC_ISSUER")),
		JWKSURL:        strings.TrimSpace(os.Getenv("CHARTES_OIDC_JWKS_URL")),
		Audience:       strings.TrimSpace(os.Getenv("CHARTES_OIDC_AUDIENCE")),
		ClientID:       strings.TrimSpace(os.Getenv("CHARTES_OIDC_CLIENT_ID")),
		ClientSecret:   strings.TrimSpace(os.Getenv("CHARTES_OIDC_CLIENT_SECRET")),
		ExternalAuthServerURL: strings.TrimSpace(os.Getenv("CHARTES_EXTERNAL_AUTH_SERVER")),
		TrustProxyHeaders: strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_TRUST_PROXY_HEADERS")), "true"),
		UpdatedAt:      time.Now().UTC(),
	}
	if tids := strings.TrimSpace(os.Getenv("CHARTES_OIDC_ALLOWED_TENANT_IDS")); tids != "" {
		cfg.AllowedTenantIDs = cleanStringList([]string{tids})
	}
	if hds := strings.TrimSpace(os.Getenv("CHARTES_OIDC_ALLOWED_HOSTED_DOMAINS")); hds != "" {
		cfg.AllowedHostedDomains = cleanStringList([]string{hds})
	}
	if cfg.ClientSecret != "" {
		cfg.HasClientSecret = true
	}
	if cfg.IssuerURL != "" || cfg.JWKSURL != "" {
		cfg.Enabled = true
	}
	if sec := strings.TrimSpace(os.Getenv("CHARTES_GATEWAY_SECRET")); sec != "" {
		cfg.GatewaySecretHash = hashKeySecret(sec)
		cfg.HasGatewaySecret = true
	}
	if cidrs := strings.TrimSpace(os.Getenv("CHARTES_TRUSTED_PROXY_CIDRS")); cidrs != "" {
		cfg.TrustedProxyCIDRs = cleanStringList([]string{cidrs})
	}
	return cfg
}

func sanitizeSSOConfig(in, prev SSOConfig, newGatewaySecret, newClientSecret string) SSOConfig {
	out := in
	out.ProviderPreset = strings.ToLower(strings.TrimSpace(out.ProviderPreset))
	if out.ProviderPreset == "" {
		out.ProviderPreset = "custom"
	}
	out.IssuerURL = strings.TrimRight(strings.TrimSpace(out.IssuerURL), "/")
	out.JWKSURL = strings.TrimSpace(out.JWKSURL)
	out.Audience = strings.TrimSpace(out.Audience)
	out.ClientID = strings.TrimSpace(out.ClientID)
	out.AllowedTenantIDs = cleanStringList(out.AllowedTenantIDs)
	out.AllowedHostedDomains = cleanStringList(out.AllowedHostedDomains)
	out.ExternalAuthServerURL = strings.TrimRight(strings.TrimSpace(out.ExternalAuthServerURL), "/")
	out.UserClaim = strings.TrimSpace(out.UserClaim)
	if out.UserClaim == "" {
		out.UserClaim = "email"
	}
	out.GroupsClaim = strings.TrimSpace(out.GroupsClaim)
	if out.GroupsClaim == "" {
		out.GroupsClaim = "groups"
	}
	out.EmailHeader = strings.TrimSpace(out.EmailHeader)
	out.GroupsHeader = strings.TrimSpace(out.GroupsHeader)
	out.RoleHeader = strings.TrimSpace(out.RoleHeader)
	out.TrustedProxyCIDRs = cleanStringList(out.TrustedProxyCIDRs)
	if strings.TrimSpace(newGatewaySecret) != "" {
		if strings.TrimSpace(newGatewaySecret) == "__CLEAR__" {
			out.GatewaySecretHash = ""
			out.HasGatewaySecret = false
		} else {
			out.GatewaySecretHash = hashKeySecret(strings.TrimSpace(newGatewaySecret))
			out.HasGatewaySecret = true
		}
	} else {
		out.GatewaySecretHash = prev.GatewaySecretHash
		out.HasGatewaySecret = prev.GatewaySecretHash != ""
	}
	if strings.TrimSpace(newClientSecret) != "" {
		if strings.TrimSpace(newClientSecret) == "__CLEAR__" {
			out.ClientSecret = ""
			out.HasClientSecret = false
		} else {
			out.ClientSecret = strings.TrimSpace(newClientSecret)
			out.HasClientSecret = true
		}
	} else {
		out.ClientSecret = prev.ClientSecret
		out.HasClientSecret = prev.ClientSecret != ""
	}
	out.BrowserLoginEnabled = out.Enabled && out.ClientID != "" && out.IssuerURL != ""
	out.UpdatedAt = time.Now().UTC()
	return out
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type jwksCacheEntry struct {
	URL       string
	Keys      []jwkKey
	FetchedAt time.Time
}

type oidcDiscoveryDoc struct {
	Issuer        string    `json:"issuer"`
	AuthEndpoint  string    `json:"authorization_endpoint"`
	TokenEndpoint string    `json:"token_endpoint"`
	JWKSURI       string    `json:"jwks_uri"`
	FetchedAt     time.Time `json:"-"`
}

// OIDCJWKSVerifier performs zero-dependency RS256/RS384/RS512 & ES256/ES384 JWT validation
// against OIDC Discovery + JWKS endpoints with thread-safe TTL caching.
type OIDCJWKSVerifier struct {
	mu     sync.RWMutex
	client *http.Client
	cache  map[string]jwksCacheEntry    // issuer/jwks -> cached keys
	disc   map[string]oidcDiscoveryDoc  // issuer -> cached discovery endpoints
}

func NewOIDCJWKSVerifier() *OIDCJWKSVerifier {
	return &OIDCJWKSVerifier{
		client: &http.Client{Timeout: 6 * time.Second},
		cache:  map[string]jwksCacheEntry{},
		disc:   map[string]oidcDiscoveryDoc{},
	}
}

type VerifiedJWT struct {
	Subject      string
	Email        string
	TenantID     string // Microsoft Entra ID tid claim
	HostedDomain string // Google Workspace hd claim
	Nonce        string
	Groups       []string
	Roles        []string
	Issuer       string
	Claims       map[string]any
}

func b64URLDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
}

func (v *OIDCJWKSVerifier) discoverJWKS(ctx context.Context, cfg SSOConfig, force bool) (string, []jwkKey, error) {
	jwksURL := strings.TrimSpace(cfg.JWKSURL)
	cacheKey := jwksURL
	if cacheKey == "" {
		cacheKey = strings.TrimRight(strings.TrimSpace(cfg.IssuerURL), "/")
	}
	if cacheKey == "" {
		return "", nil, fmt.Errorf("neither issuer_url nor jwks_url configured")
	}
	if !force {
		v.mu.RLock()
		if ent, ok := v.cache[cacheKey]; ok && time.Since(ent.FetchedAt) < 15*time.Minute && len(ent.Keys) > 0 {
			v.mu.RUnlock()
			return ent.URL, ent.Keys, nil
		}
		v.mu.RUnlock()
	}

	if jwksURL == "" {
		discURL := strings.TrimRight(cfg.IssuerURL, "/") + "/.well-known/openid-configuration"
		u, err := url.Parse(discURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return "", nil, fmt.Errorf("invalid issuer_url")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, discURL, nil)
		if err != nil {
			return "", nil, err
		}
		resp, err := v.client.Do(req)
		if err != nil {
			return "", nil, fmt.Errorf("oidc discovery failed: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", nil, fmt.Errorf("oidc discovery HTTP %d", resp.StatusCode)
		}
		var disc struct {
			JWKSURI string `json:"jwks_uri"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&disc); err != nil || strings.TrimSpace(disc.JWKSURI) == "" {
			return "", nil, fmt.Errorf("oidc discovery missing jwks_uri")
		}
		jwksURL = strings.TrimSpace(disc.JWKSURI)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return "", nil, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("jwks fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", nil, fmt.Errorf("jwks fetch HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Keys []jwkKey `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&doc); err != nil {
		return "", nil, fmt.Errorf("jwks decode failed: %w", err)
	}
	if len(doc.Keys) == 0 {
		return "", nil, fmt.Errorf("jwks returned 0 keys")
	}

	v.mu.Lock()
	v.cache[cacheKey] = jwksCacheEntry{URL: jwksURL, Keys: doc.Keys, FetchedAt: time.Now()}
	v.mu.Unlock()
	return jwksURL, doc.Keys, nil
}

func (v *OIDCJWKSVerifier) VerifyBearer(ctx context.Context, cfg SSOConfig, token string) (*VerifiedJWT, error) {
	if !cfg.Enabled || (cfg.IssuerURL == "" && cfg.JWKSURL == "") {
		return nil, fmt.Errorf("oidc sso not enabled")
	}
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("not a jwt")
	}
	hdrBytes, err := b64URLDecode(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt header")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hdrBytes, &hdr) != nil || hdr.Alg == "" {
		return nil, fmt.Errorf("invalid jwt header json")
	}
	if hdr.Alg == "none" || strings.HasPrefix(strings.ToUpper(hdr.Alg), "HS") {
		return nil, fmt.Errorf("unsupported jwt alg %s", hdr.Alg)
	}
	payBytes, err := b64URLDecode(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt payload")
	}
	sigBytes, err := b64URLDecode(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid jwt signature")
	}

	_, keys, err := v.discoverJWKS(ctx, cfg, false)
	if err != nil {
		return nil, err
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	verified := verifyAgainstJWKS(hdr.Alg, hdr.Kid, signingInput, sigBytes, keys)
	if !verified {
		// Key rotation fallback: refresh JWKS once
		if _, freshKeys, ferr := v.discoverJWKS(ctx, cfg, true); ferr == nil {
			verified = verifyAgainstJWKS(hdr.Alg, hdr.Kid, signingInput, sigBytes, freshKeys)
		}
	}
	if !verified {
		return nil, fmt.Errorf("jwt signature verification failed")
	}

	var claims map[string]any
	if err := json.Unmarshal(payBytes, &claims); err != nil {
		return nil, fmt.Errorf("invalid jwt claims")
	}
	now := float64(time.Now().Unix())
	if exp, ok := claimNumber(claims["exp"]); ok && now > exp+60 {
		return nil, fmt.Errorf("jwt expired")
	}
	if nbf, ok := claimNumber(claims["nbf"]); ok && now+60 < nbf {
		return nil, fmt.Errorf("jwt not yet valid")
	}
	iss, _ := claims["iss"].(string)
	tid := firstStringClaim(claims, "tid")
	hd := strings.ToLower(firstStringClaim(claims, "hd"))
	nonce := firstStringClaim(claims, "nonce")

	if cfg.IssuerURL != "" && !oidcIssuerMatches(cfg.IssuerURL, iss, tid) {
		return nil, fmt.Errorf("jwt issuer mismatch")
	}
	wantAud := strings.TrimSpace(cfg.Audience)
	if wantAud == "" {
		wantAud = strings.TrimSpace(cfg.ClientID)
	}
	if wantAud != "" && !claimMatchesAudience(claims["aud"], wantAud) {
		return nil, fmt.Errorf("jwt audience mismatch")
	}
	// Microsoft Entra ID tenant allowlist (tid claim)
	if len(cfg.AllowedTenantIDs) > 0 {
		if tid == "" || !sliceContainsFold(cfg.AllowedTenantIDs, tid) {
			return nil, fmt.Errorf("entra tenant %q is not in allowed_tenant_ids", tid)
		}
	}
	// Google Workspace hosted domain / org allowlist (hd claim — blocks consumer @gmail.com)
	if len(cfg.AllowedHostedDomains) > 0 {
		if hd == "" || !sliceContainsFold(cfg.AllowedHostedDomains, hd) {
			return nil, fmt.Errorf("google workspace org domain %q is not in allowed_hosted_domains", hd)
		}
	}

	userClaim := cfg.UserClaim
	if userClaim == "" {
		userClaim = "email"
	}
	email := firstStringClaim(claims, userClaim, "email", "preferred_username", "upn", "unique_name", "sub")
	sub, _ := claims["sub"].(string)
	groupsClaim := cfg.GroupsClaim
	if groupsClaim == "" {
		groupsClaim = "groups"
	}
	groups := extractStringSliceClaim(claims[groupsClaim])
	roles := extractStringSliceClaim(claims["roles"])
	if len(roles) > 0 {
		groups = cleanStringList(append(groups, roles...))
	}

	return &VerifiedJWT{
		Subject:      sub,
		Email:        strings.ToLower(strings.TrimSpace(email)),
		TenantID:     tid,
		HostedDomain: hd,
		Nonce:        nonce,
		Groups:       groups,
		Roles:        roles,
		Issuer:       iss,
		Claims:       claims,
	}, nil
}

func sliceContainsFold(list []string, want string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return false
	}
	for _, it := range list {
		if strings.EqualFold(strings.TrimSpace(it), want) {
			return true
		}
	}
	return false
}

// oidcIssuerMatches supports exact OIDC issuer matching plus Microsoft Entra ID
// multi-tenant issuer templates (/common/v2.0, /organizations/v2.0, /{tenantid}/v2.0)
// where the token's iss carries the concrete tid.
func oidcIssuerMatches(configured, tokenIss, tid string) bool {
	c := strings.TrimRight(strings.TrimSpace(configured), "/")
	t := strings.TrimRight(strings.TrimSpace(tokenIss), "/")
	if strings.EqualFold(c, t) {
		return true
	}
	if tid != "" {
		for _, placeholder := range []string{"/common/", "/organizations/", "/consumers/", "/{tenantid}/"} {
			if strings.Contains(strings.ToLower(c), placeholder) {
				idx := strings.Index(strings.ToLower(c), placeholder)
				expanded := c[:idx] + "/" + tid + "/" + c[idx+len(placeholder):]
				if strings.EqualFold(strings.TrimRight(expanded, "/"), t) {
					return true
				}
			}
		}
	}
	return false
}

func (v *OIDCJWKSVerifier) discoverMetadata(ctx context.Context, issuer string) (oidcDiscoveryDoc, error) {
	key := strings.TrimRight(strings.TrimSpace(issuer), "/")
	if key == "" {
		return oidcDiscoveryDoc{}, fmt.Errorf("issuer_url not configured")
	}
	v.mu.RLock()
	if d, ok := v.disc[key]; ok && time.Since(d.FetchedAt) < 15*time.Minute && d.AuthEndpoint != "" && d.TokenEndpoint != "" {
		v.mu.RUnlock()
		return d, nil
	}
	v.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, key+"/.well-known/openid-configuration", nil)
	if err != nil {
		return oidcDiscoveryDoc{}, err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery HTTP %d", resp.StatusCode)
	}
	var doc oidcDiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&doc); err != nil {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery decode: %w", err)
	}
	if doc.AuthEndpoint == "" || doc.TokenEndpoint == "" {
		return oidcDiscoveryDoc{}, fmt.Errorf("oidc discovery missing authorization_endpoint or token_endpoint")
	}
	doc.FetchedAt = time.Now()
	v.mu.Lock()
	v.disc[key] = doc
	v.mu.Unlock()
	return doc, nil
}

func randomB64URL(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func oidcProviderDisplayName(preset string) string {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "entra":
		return "Sign in with Microsoft Entra ID"
	case "google":
		return "Sign in with Google Workspace"
	case "okta":
		return "Sign in with Okta"
	case "auth0":
		return "Sign in with Auth0"
	case "keycloak":
		return "Sign in with Keycloak"
	default:
		return "Sign in with SSO"
	}
}

// handleBrowserOIDC implements native zero-dependency browser OIDC Authorization Code + PKCE sign-in
// (/api/auth/sso-info, /auth/oidc/login, /auth/oidc/callback) for Microsoft Entra ID, Google Workspace,
// Okta, Auth0, Keycloak, and any standards-compliant OIDC provider.
func (s *Server) handleBrowserOIDC(w http.ResponseWriter, r *http.Request) bool {
	if s.rbac == nil || s.oidc == nil || s.tenants == nil {
		return false
	}
	path := r.URL.Path

	switch path {
	case "/api/auth/sso-info":
		if r.Method != http.MethodGet {
			return false
		}
		cfg := s.rbac.SSO()
		browserReady := cfg.Enabled && cfg.ClientID != "" && cfg.IssuerURL != ""
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"enabled":         cfg.Enabled,
			"browser_login":   browserReady,
			"provider_preset": cfg.ProviderPreset,
			"label":           oidcProviderDisplayName(cfg.ProviderPreset),
			"login_url":       "/auth/oidc/login",
		})
		return true

	case "/auth/oidc/login":
		if r.Method != http.MethodGet {
			return false
		}
		cfg := s.rbac.SSO()
		if !cfg.Enabled || cfg.ClientID == "" || cfg.IssuerURL == "" {
			http.Error(w, "Browser OIDC SSO is not configured (set Issuer URL + Client ID in Settings -> SSO & Gateways)", http.StatusServiceUnavailable)
			return true
		}
		disc, err := s.oidc.discoverMetadata(r.Context(), cfg.IssuerURL)
		if err != nil {
			http.Error(w, "OIDC discovery failed: "+err.Error(), http.StatusBadGateway)
			return true
		}
		state := randomB64URL(24)
		nonce := randomB64URL(24)
		verifier := randomB64URL(32)
		sum := sha256.Sum256([]byte(verifier))
		challenge := base64.RawURLEncoding.EncodeToString(sum[:])

		ret := strings.TrimSpace(r.URL.Query().Get("next"))
		if ret == "" || !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") {
			ret = "/"
		}
		stateBlob := strings.Join([]string{state, nonce, verifier, ret}, "\n")
		http.SetCookie(w, &http.Cookie{
			Name:     "chartes_oidc_state",
			Value:    s.tenants.SignOpaqueCookie(stateBlob, 10*time.Minute),
			Path:     "/auth/oidc",
			MaxAge:   600,
			HttpOnly: true,
			Secure:   strings.HasPrefix(s.publicURL, "https://"),
			SameSite: http.SameSiteLaxMode,
		})

		redirectURI := strings.TrimRight(s.publicURL, "/") + "/auth/oidc/callback"
		q := url.Values{}
		q.Set("response_type", "code")
		q.Set("client_id", cfg.ClientID)
		q.Set("redirect_uri", redirectURI)
		q.Set("scope", "openid email profile")
		q.Set("state", state)
		q.Set("nonce", nonce)
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
		if len(cfg.AllowedHostedDomains) == 1 && (cfg.ProviderPreset == "google" || strings.Contains(strings.ToLower(cfg.IssuerURL), "accounts.google.com")) {
			q.Set("hd", cfg.AllowedHostedDomains[0])
		}
		sep := "?"
		if strings.Contains(disc.AuthEndpoint, "?") {
			sep = "&"
		}
		http.Redirect(w, r, disc.AuthEndpoint+sep+q.Encode(), http.StatusFound)
		return true

	case "/auth/oidc/callback":
		if r.Method != http.MethodGet {
			return false
		}
		// Always clear state cookie after callback
		http.SetCookie(w, &http.Cookie{Name: "chartes_oidc_state", Value: "", Path: "/auth/oidc", MaxAge: -1, HttpOnly: true})

		if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
			desc := strings.TrimSpace(r.URL.Query().Get("error_description"))
			http.Error(w, "SSO sign-in failed: "+errParam+" "+desc, http.StatusForbidden)
			return true
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		state := strings.TrimSpace(r.URL.Query().Get("state"))
		c, err := r.Cookie("chartes_oidc_state")
		if err != nil || code == "" || state == "" {
			http.Error(w, "Missing OIDC state or authorization code", http.StatusBadRequest)
			return true
		}
		stateBlob, ok := s.tenants.VerifyOpaqueCookie(c.Value)
		if !ok {
			http.Error(w, "Expired or invalid OIDC state cookie", http.StatusBadRequest)
			return true
		}
		parts := strings.Split(stateBlob, "\n")
		if len(parts) < 4 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(state)) != 1 {
			http.Error(w, "OIDC state mismatch", http.StatusForbidden)
			return true
		}
		wantNonce, verifier, ret := parts[1], parts[2], parts[3]

		cfg := s.rbac.SSO()
		disc, err := s.oidc.discoverMetadata(r.Context(), cfg.IssuerURL)
		if err != nil {
			http.Error(w, "OIDC discovery failed: "+err.Error(), http.StatusBadGateway)
			return true
		}

		redirectURI := strings.TrimRight(s.publicURL, "/") + "/auth/oidc/callback"
		form := url.Values{}
		form.Set("grant_type", "authorization_code")
		form.Set("code", code)
		form.Set("redirect_uri", redirectURI)
		form.Set("client_id", cfg.ClientID)
		form.Set("code_verifier", verifier)
		if cfg.ClientSecret != "" {
			form.Set("client_secret", cfg.ClientSecret)
		}
		treq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, disc.TokenEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			http.Error(w, "Token request build error", http.StatusInternalServerError)
			return true
		}
		treq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		tresp, err := s.oidc.client.Do(treq)
		if err != nil {
			http.Error(w, "OIDC token exchange failed: "+err.Error(), http.StatusBadGateway)
			return true
		}
		defer tresp.Body.Close()
		tbody, _ := io.ReadAll(io.LimitReader(tresp.Body, 128<<10))
		if tresp.StatusCode >= 400 {
			http.Error(w, fmt.Sprintf("OIDC token exchange HTTP %d", tresp.StatusCode), http.StatusForbidden)
			return true
		}
		var tokDoc struct {
			IDToken     string `json:"id_token"`
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(tbody, &tokDoc); err != nil || tokDoc.IDToken == "" {
			http.Error(w, "OIDC provider did not return an id_token", http.StatusBadGateway)
			return true
		}

		claims, err := s.oidc.VerifyBearer(r.Context(), cfg, tokDoc.IDToken)
		if err != nil {
			s.recordAudit(r, CallerIdentity{Via: "oidc"}, "auth.oidc.denied", cfg.ProviderPreset, "", err.Error(), false)
			http.Error(w, "SSO verification rejected: "+err.Error(), http.StatusForbidden)
			return true
		}
		if wantNonce != "" && claims.Nonce != "" && subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(wantNonce)) != 1 {
			http.Error(w, "OIDC nonce mismatch", http.StatusForbidden)
			return true
		}
		if claims.Email == "" {
			http.Error(w, "OIDC token missing user email claim", http.StatusForbidden)
			return true
		}
		if !s.rbac.DomainAllowed(claims.Email) {
			s.recordAudit(r, CallerIdentity{User: claims.Email, Via: "oidc"}, "auth.oidc.denied", claims.Email, "", "domain not allowed", false)
			http.Error(w, "Email domain is not allowed by organization policy", http.StatusForbidden)
			return true
		}
		_, disabled, mergedGroups := s.rbac.ResolveEffectiveRole(claims.Email, claims.Groups, RoleEditor)
		if disabled {
			s.recordAudit(r, CallerIdentity{User: claims.Email, Via: "oidc"}, "auth.oidc.denied", claims.Email, "", "user disabled", false)
			http.Error(w, "Account is disabled by organization administrator", http.StatusForbidden)
			return true
		}
		orgID := claims.TenantID
		if orgID == "" {
			orgID = claims.HostedDomain
		}
		s.rbac.TouchUserSeen(claims.Email)
		s.recordAudit(r, CallerIdentity{User: claims.Email, Groups: mergedGroups, Via: "oidc"}, "auth.oidc.login", claims.Email, orgID, "preset="+cfg.ProviderPreset, true)

		http.SetCookie(w, &http.Cookie{
			Name:     "chartes_session",
			Value:    s.tenants.SignRichSession(claims.Email, orgID, mergedGroups),
			Path:     "/",
			MaxAge:   86400 * 30,
			HttpOnly: true,
			Secure:   strings.HasPrefix(s.publicURL, "https://"),
			SameSite: http.SameSiteLaxMode,
		})
		if !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") {
			ret = "/"
		}
		http.Redirect(w, r, ret, http.StatusFound)
		return true
	}
	return false
}

func verifyAgainstJWKS(alg, kid string, signingInput, sig []byte, keys []jwkKey) bool {
	// Try matching kid first, then fallback to compatible keys if kid is empty
	for pass := 0; pass < 2; pass++ {
		for _, k := range keys {
			if pass == 0 && kid != "" && k.Kid != kid {
				continue
			}
			if pass == 1 && (kid == "" || k.Kid == kid) {
				continue
			}
			if k.Use != "" && k.Use != "sig" {
				continue
			}
			if verifySingleJWK(alg, k, signingInput, sig) {
				return true
			}
		}
	}
	return false
}

func verifySingleJWK(alg string, k jwkKey, signingInput, sig []byte) bool {
	switch strings.ToUpper(alg) {
	case "RS256", "RS384", "RS512":
		if k.Kty != "RSA" || k.N == "" || k.E == "" {
			return false
		}
		nb, err1 := b64URLDecode(k.N)
		eb, err2 := b64URLDecode(k.E)
		if err1 != nil || err2 != nil {
			return false
		}
		pub := &rsa.PublicKey{
			N: new(big.Int).SetBytes(nb),
			E: int(new(big.Int).SetBytes(eb).Int64()),
		}
		var h crypto.Hash
		var hasher hash.Hash
		switch strings.ToUpper(alg) {
		case "RS256":
			h, hasher = crypto.SHA256, sha256.New()
		case "RS384":
			h, hasher = crypto.SHA384, sha512.New384()
		default:
			h, hasher = crypto.SHA512, sha512.New()
		}
		_, _ = hasher.Write(signingInput)
		return rsa.VerifyPKCS1v15(pub, h, hasher.Sum(nil), sig) == nil

	case "ES256", "ES384":
		if k.Kty != "EC" || k.X == "" || k.Y == "" {
			return false
		}
		xb, err1 := b64URLDecode(k.X)
		yb, err2 := b64URLDecode(k.Y)
		if err1 != nil || err2 != nil {
			return false
		}
		var curve elliptic.Curve
		var keySize int
		var hasher hash.Hash
		if strings.ToUpper(alg) == "ES256" {
			curve, keySize, hasher = elliptic.P256(), 32, sha256.New()
		} else {
			curve, keySize, hasher = elliptic.P384(), 48, sha512.New384()
		}
		if len(sig) != keySize*2 {
			return false
		}
		pub := &ecdsa.PublicKey{
			Curve: curve,
			X:     new(big.Int).SetBytes(xb),
			Y:     new(big.Int).SetBytes(yb),
		}
		_, _ = hasher.Write(signingInput)
		r := new(big.Int).SetBytes(sig[:keySize])
		s := new(big.Int).SetBytes(sig[keySize:])
		return ecdsa.Verify(pub, hasher.Sum(nil), r, s)
	}
	return false
}

func claimNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func claimMatchesAudience(aud any, want string) bool {
	switch a := aud.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(a), want)
	case []any:
		for _, it := range a {
			if s, ok := it.(string); ok && strings.EqualFold(strings.TrimSpace(s), want) {
				return true
			}
		}
	}
	return false
}

func firstStringClaim(claims map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := claims[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func extractStringSliceClaim(v any) []string {
	switch x := v.(type) {
	case string:
		return cleanStringList([]string{x})
	case []any:
		var out []string
		for _, it := range x {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return cleanStringList(out)
	}
	return nil
}

// matchesProxyTrust checks whether reverse-proxy / MCP gateway forwarded identity headers are trusted:
// 1. X-Gateway-Secret matches configured GatewaySecretHash (works across multi-hop clouds), OR
// 2. Env CHARTES_TRUST_PROXY_HEADERS=true or SSOConfig.TrustProxyHeaders=true (and if TrustedProxyCIDRs
//    is non-empty, RemoteAddr IP MUST fall within one of the configured CIDRs).
//
// A loopback peer is NOT trusted on its own: a same-host reverse proxy or tunnel (nginx, Caddy,
// cloudflared, Tailscale Funnel) connects from 127.0.0.1 and passes client-supplied headers through,
// so trusting loopback let any internet caller sign in with a forged X-Forwarded-Email.
func (s *Server) matchesProxyTrust(r *http.Request) bool {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	var sso SSOConfig
	if s.rbac != nil {
		sso = s.rbac.SSO()
	}
	if sso.GatewaySecretHash != "" {
		if sec := strings.TrimSpace(r.Header.Get("X-Gateway-Secret")); sec != "" {
			if subtle.ConstantTimeCompare([]byte(hashKeySecret(sec)), []byte(sso.GatewaySecretHash)) == 1 {
				return true
			}
		}
	}
	envTrust := strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_TRUST_PROXY_HEADERS")), "true")
	if !envTrust && !sso.TrustProxyHeaders {
		return false
	}
	if len(sso.TrustedProxyCIDRs) == 0 {
		return true
	}
	if ip == nil {
		return false
	}
	for _, cidr := range sso.TrustedProxyCIDRs {
		if !strings.Contains(cidr, "/") {
			if parsed := net.ParseIP(cidr); parsed != nil && parsed.Equal(ip) {
				return true
			}
			continue
		}
		if _, ipNet, err := net.ParseCIDR(cidr); err == nil && ipNet.Contains(ip) {
			return true
		}
	}
	return false
}
