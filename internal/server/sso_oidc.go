package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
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
		ExternalAuthServerURL: strings.TrimSpace(os.Getenv("CHARTES_EXTERNAL_AUTH_SERVER")),
		TrustProxyHeaders: strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_TRUST_PROXY_HEADERS")), "true"),
		UpdatedAt:      time.Now().UTC(),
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

func sanitizeSSOConfig(in, prev SSOConfig, newGatewaySecret string) SSOConfig {
	out := in
	out.ProviderPreset = strings.ToLower(strings.TrimSpace(out.ProviderPreset))
	if out.ProviderPreset == "" {
		out.ProviderPreset = "custom"
	}
	out.IssuerURL = strings.TrimRight(strings.TrimSpace(out.IssuerURL), "/")
	out.JWKSURL = strings.TrimSpace(out.JWKSURL)
	out.Audience = strings.TrimSpace(out.Audience)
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

// OIDCJWKSVerifier performs zero-dependency RS256/RS384/RS512 & ES256/ES384 JWT validation
// against OIDC Discovery + JWKS endpoints with thread-safe TTL caching.
type OIDCJWKSVerifier struct {
	mu     sync.RWMutex
	client *http.Client
	cache  map[string]jwksCacheEntry // issuer/jwks -> cached keys
}

func NewOIDCJWKSVerifier() *OIDCJWKSVerifier {
	return &OIDCJWKSVerifier{
		client: &http.Client{Timeout: 6 * time.Second},
		cache:  map[string]jwksCacheEntry{},
	}
}

type VerifiedJWT struct {
	Subject string
	Email   string
	Groups  []string
	Roles   []string
	Issuer  string
	Claims  map[string]any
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
	if cfg.IssuerURL != "" && !strings.EqualFold(strings.TrimRight(iss, "/"), strings.TrimRight(cfg.IssuerURL, "/")) {
		return nil, fmt.Errorf("jwt issuer mismatch")
	}
	if cfg.Audience != "" && !claimMatchesAudience(claims["aud"], cfg.Audience) {
		return nil, fmt.Errorf("jwt audience mismatch")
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
		Subject: sub,
		Email:   strings.ToLower(strings.TrimSpace(email)),
		Groups:  groups,
		Roles:   roles,
		Issuer:  iss,
		Claims:  claims,
	}, nil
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
// 1. Loopback always trusted (local reverse proxy / same-host MCP gateway), OR
// 2. X-Gateway-Secret matches configured GatewaySecretHash (works across multi-hop clouds), OR
// 3. Env CHARTES_TRUST_PROXY_HEADERS=true or SSOConfig.TrustProxyHeaders=true (and if TrustedProxyCIDRs
//    is non-empty, RemoteAddr IP MUST fall within one of the configured CIDRs).
func (s *Server) matchesProxyTrust(r *http.Request) bool {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip != nil && ip.IsLoopback() {
		return true
	}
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
