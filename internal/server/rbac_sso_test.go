package server

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"chartes/internal/store"
)

func signTestRS256JWT(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	pay, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestRBACScopedKeysPoliciesAuditAndOIDCSSO(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "root-admin-secret", "https://workspace.example.com")

	req := func(method, path, body string, hdrs map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "203.0.113.10:50000"
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdrs {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		return rec
	}
	adminHdr := map[string]string{"X-Artifacts-Token": "root-admin-secret"}

	// 1. Non-admin cannot access /api/admin/overview
	if r := req(http.MethodGet, "/api/admin/overview", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on anonymous /api/admin/overview, got %d", r.Code)
	}

	// 2. Create two Spaces: Finance (restricted, approvers=Finance-Leads) and Sales (org)
	if r := req(http.MethodPost, "/api/spaces", `{"name":"Finance","visibility":"restricted","allowed_groups":["Finance-View"],"editor_groups":["Finance-Edit"],"approver_groups":["Finance-Leads"]}`, adminHdr); r.Code != 201 {
		t.Fatalf("create Finance space: %d %s", r.Code, r.Body.String())
	}
	if r := req(http.MethodPost, "/api/spaces", `{"name":"Sales","visibility":"org"}`, adminHdr); r.Code != 201 {
		t.Fatalf("create Sales space: %d %s", r.Code, r.Body.String())
	}

	// Seed artifacts in both spaces
	if r := req(http.MethodPost, "/api/artifacts", `{"id":"fin-1","title":"Q4 P&L","type":"doc","folder":"Finance","content":"# Finance"}`, adminHdr); r.Code != 201 {
		t.Fatalf("seed fin-1: %d %s", r.Code, r.Body.String())
	}
	if r := req(http.MethodPost, "/api/artifacts", `{"id":"sales-1","title":"Sales Playbook","type":"doc","folder":"Sales","content":"# Sales"}`, adminHdr); r.Code != 201 {
		t.Fatalf("seed sales-1: %d %s", r.Code, r.Body.String())
	}

	// 3. Mint a Finance-only Editor scoped key
	kRec := req(http.MethodPost, "/api/admin/keys", `{"name":"Claude-Finance-MCP","role":"editor","spaces":["Finance"],"expires_days":30}`, adminHdr)
	if kRec.Code != 201 {
		t.Fatalf("create key: %d %s", kRec.Code, kRec.Body.String())
	}
	var kResp struct {
		Key    ScopedAPIKey `json:"key"`
		Secret string       `json:"secret"`
	}
	_ = json.Unmarshal(kRec.Body.Bytes(), &kResp)
	if !strings.HasPrefix(kResp.Secret, "ka_live_") {
		t.Fatalf("expected ka_live_ secret, got %q", kResp.Secret)
	}
	finKeyHdr := map[string]string{"Authorization": "Bearer " + kResp.Secret}

	// Scoped key can read & edit Finance, CANNOT see Sales, CANNOT access /api/admin/*
	if r := req(http.MethodGet, "/api/artifacts/fin-1", "", finKeyHdr); r.Code != 200 {
		t.Fatalf("scoped key should read fin-1, got %d %s", r.Code, r.Body.String())
	}
	if r := req(http.MethodGet, "/api/artifacts/sales-1", "", finKeyHdr); r.Code != 403 {
		t.Fatalf("scoped key should be forbidden from sales-1, got %d", r.Code)
	}
	if r := req(http.MethodGet, "/api/admin/overview", "", finKeyHdr); r.Code != 403 {
		t.Fatalf("editor key must get 403 on /api/admin/overview, got %d", r.Code)
	}
	// Revoke key -> immediately rejected
	if r := req(http.MethodDelete, "/api/admin/keys/"+kResp.Key.ID, "", adminHdr); r.Code != 200 {
		t.Fatalf("revoke key: %d", r.Code)
	}
	if r := req(http.MethodGet, "/api/artifacts/fin-1", "", finKeyHdr); r.Code == 200 {
		t.Fatalf("revoked key must not retain access")
	}

	// 4. Governance Policy: disable public shares, set certify_policy=space_approvers, disable external AI
	pRec := req(http.MethodPut, "/api/admin/policy", `{"require_auth":false,"allow_public_shares":false,"allow_external_ai":false,"certify_policy":"space_approvers","allowed_domains":["acme.com"]}`, adminHdr)
	if pRec.Code != 200 {
		t.Fatalf("set policy: %d %s", pRec.Code, pRec.Body.String())
	}
	// Public share /s/sales-1 is now blocked for anonymous users
	if r := req(http.MethodGet, "/s/sales-1", "", nil); r.Code != 403 {
		t.Fatalf("expected 403 on /s/sales-1 when allow_public_shares=false, got %d", r.Code)
	}
	// Magic link rejects non-acme.com domain
	if r := req(http.MethodPost, "/api/auth/magic-link", `{"email":"outsider@gmail.com"}`, nil); r.Code != 403 {
		t.Fatalf("expected 403 for disallowed email domain, got %d", r.Code)
	}

	// 5. Real OIDC Discovery + JWKS RS256 Verification (like Entra ID / Okta / MCP Gateway pass-through JWT)
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	var idpSrv *httptest.Server
	idpSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/.well-known/openid-configuration" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":   idpSrv.URL,
				"jwks_uri": idpSrv.URL + "/jwks",
			})
			return
		}
		if r.URL.Path == "/jwks" {
			eBytes := big.NewInt(int64(privKey.PublicKey.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": "k1",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(eBytes),
				}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer idpSrv.Close()

	// Configure SSO + Gateway Secret via /api/admin/sso
	ssoPayload, _ := json.Marshal(map[string]any{
		"enabled":                  true,
		"provider_preset":          "entra",
		"issuer_url":               idpSrv.URL,
		"audience":                 "workspace-mcp",
		"external_auth_server_url": idpSrv.URL,
		"trust_proxy_headers":      true,
		"trusted_proxy_cidrs":      []string{"10.99.0.0/16"},
		"gateway_secret":           "gw-hmac-shared-123",
	})
	if r := req(http.MethodPut, "/api/admin/sso", string(ssoPayload), adminHdr); r.Code != 200 {
		t.Fatalf("configure sso: %d %s", r.Code, r.Body.String())
	}

	// Verify RFC 9728 /.well-known/oauth-protected-resource advertises the external IdP!
	prRec := req(http.MethodGet, "/.well-known/oauth-protected-resource", "", nil)
	if prRec.Code != 200 || !strings.Contains(prRec.Body.String(), idpSrv.URL) {
		t.Fatalf("expected RFC 9728 protected resource to advertise external IdP %s, got %d %s", idpSrv.URL, prRec.Code, prRec.Body.String())
	}

	// Map Entra group "Workspace-Admins" -> admin via group-rules
	if r := req(http.MethodPost, "/api/admin/group-rules", `{"group":"Workspace-Admins","role":"admin"}`, adminHdr); r.Code != 201 {
		t.Fatalf("add group rule: %d %s", r.Code, r.Body.String())
	}

	// Mint RS256 JWT for a Finance Approver (non-admin) -> can certify fin-1, CANNOT access /api/admin/overview
	approverJWT := signTestRS256JWT(t, privKey, "k1", map[string]any{
		"iss":    idpSrv.URL,
		"aud":    "workspace-mcp",
		"sub":    "u-cfo",
		"email":  "cfo@acme.com",
		"groups": []string{"Finance-Leads"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	cfoHdr := map[string]string{"Authorization": "Bearer " + approverJWT}
	if r := req(http.MethodPost, "/api/artifacts/fin-1/certify", `{"version":1,"note":"CFO approved"}`, cfoHdr); r.Code != 200 {
		t.Fatalf("OIDC Finance-Leads approver should certify fin-1, got %d %s", r.Code, r.Body.String())
	}
	if r := req(http.MethodGet, "/api/admin/overview", "", cfoHdr); r.Code != 403 {
		t.Fatalf("non-admin OIDC user should get 403 on admin overview, got %d", r.Code)
	}

	// Mint RS256 JWT for a Workspace-Admins group member -> granted Admin automatically via GroupRoleRule!
	adminJWT := signTestRS256JWT(t, privKey, "k1", map[string]any{
		"iss":    idpSrv.URL,
		"aud":    "workspace-mcp",
		"sub":    "u-it",
		"email":  "it-admin@acme.com",
		"groups": []string{"Workspace-Admins"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	if r := req(http.MethodGet, "/api/admin/overview", "", map[string]string{"Authorization": "Bearer " + adminJWT}); r.Code != 200 {
		t.Fatalf("OIDC Workspace-Admins user should access /api/admin/overview, got %d %s", r.Code, r.Body.String())
	}

	// 6. Upstream MCP Gateway using X-Gateway-Secret (works from any IP even outside CIDR!)
	gwHdr := map[string]string{
		"X-Gateway-Secret":   "gw-hmac-shared-123",
		"X-Forwarded-Email":  "analyst@acme.com",
		"X-Forwarded-Groups": "Finance-View",
	}
	if r := req(http.MethodGet, "/api/artifacts/fin-1", "", gwHdr); r.Code != 200 {
		t.Fatalf("gateway-secret verified analyst should read fin-1, got %d %s", r.Code, r.Body.String())
	}
	// Finance-View is read-only on Finance (since EditorGroups is set to Finance-Edit) -> cannot edit fin-1!
	if r := req(http.MethodPut, "/api/artifacts/fin-1", `{"content":"# hacked"}`, gwHdr); r.Code != 403 {
		t.Fatalf("Finance-View should NOT edit Finance when EditorGroups is configured, got %d %s", r.Code, r.Body.String())
	}

	// 7. Audit log recorded all admin & certification events + exports CSV
	aRec := req(http.MethodGet, "/api/admin/audit?format=csv", "", adminHdr)
	if aRec.Code != 200 || !strings.Contains(aRec.Body.String(), "artifact.certify") || !strings.Contains(aRec.Body.String(), "admin.key.create") {
		t.Fatalf("audit csv missing expected events: %d %s", aRec.Code, aRec.Body.String())
	}
}

func TestEntraTenantIDGoogleHostedDomainAndBrowserOIDCPKCE(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	kid := "org-key-1"
	nB64 := base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes())
	eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes())

	signJWT := func(claims map[string]any) string {
		hB, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
		pB, _ := json.Marshal(claims)
		si := base64.RawURLEncoding.EncodeToString(hB) + "." + base64.RawURLEncoding.EncodeToString(pB)
		sum := sha256.Sum256([]byte(si))
		sig, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return si + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	var nextIDToken string
	var idp *httptest.Server
	idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 idp.URL + "/common/v2.0",
				"authorization_endpoint": idp.URL + "/oauth2/v2.0/authorize",
				"token_endpoint":         idp.URL + "/oauth2/v2.0/token",
				"jwks_uri":               idp.URL + "/jwks",
			})
		case r.URL.Path == "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]string{{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256", "n": nB64, "e": eB64}},
			})
		case r.URL.Path == "/oauth2/v2.0/token":
			_ = r.ParseForm()
			if r.FormValue("code_verifier") == "" || r.FormValue("code") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": nextIDToken, "access_token": "at-demo"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer idp.Close()

	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "root-admin-secret", "https://chartes.example.com")

	// 1. Microsoft Entra ID multi-tenant issuer + strict allowed_tenant_ids (tid)
	entraTenant := "72f988bf-86f1-41af-91ab-2d7cd011db47"
	entraCfg := SSOConfig{
		Enabled:          true,
		ProviderPreset:   "entra",
		IssuerURL:        idp.URL + "/common/v2.0",
		JWKSURL:          idp.URL + "/jwks",
		ClientID:         "entra-app-client-123",
		AllowedTenantIDs: []string{entraTenant},
		UserClaim:        "preferred_username",
		GroupsClaim:      "groups",
	}
	if _, err := srv.rbac.SetSSO(entraCfg, "", "entra-secret"); err != nil {
		t.Fatalf("SetSSO entra: %v", err)
	}
	// Wrong tenant ID MUST fail
	badEntraJWT := signJWT(map[string]any{
		"iss":                idp.URL + "/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/v2.0",
		"aud":                "entra-app-client-123",
		"tid":                "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"preferred_username": "intruder@othercorp.com",
		"exp":                time.Now().Add(time.Hour).Unix(),
	})
	if _, err := srv.oidc.VerifyBearer(context.Background(), srv.rbac.SSO(), badEntraJWT); err == nil {
		t.Fatalf("expected wrong Entra tid to be rejected")
	}
	// Matching tenant ID MUST pass (even with /common/v2.0 configured issuer!)
	goodEntraJWT := signJWT(map[string]any{
		"iss":                idp.URL + "/" + entraTenant + "/v2.0",
		"aud":                "entra-app-client-123",
		"tid":                entraTenant,
		"preferred_username": "alice@acme.com",
		"groups":             []string{"entra-finance-group"},
		"exp":                time.Now().Add(time.Hour).Unix(),
	})
	verified, err := srv.oidc.VerifyBearer(context.Background(), srv.rbac.SSO(), goodEntraJWT)
	if err != nil || verified.Email != "alice@acme.com" || verified.TenantID != entraTenant {
		t.Fatalf("expected valid Entra tid token to pass, got err=%v verified=%+v", err, verified)
	}

	// 2. Full Browser OIDC Authorization Code + PKCE login flow
	// Verify /api/auth/sso-info advertises Entra browser login without leaking client_secret
	infoRec := httptest.NewRecorder()
	srv.ServeHTTP(infoRec, httptest.NewRequest(http.MethodGet, "/api/auth/sso-info", nil))
	if infoRec.Code != http.StatusOK || !strings.Contains(infoRec.Body.String(), `"browser_login":true`) || strings.Contains(infoRec.Body.String(), "entra-secret") {
		t.Fatalf("unexpected /api/auth/sso-info: %d %s", infoRec.Code, infoRec.Body.String())
	}
	if pub := srv.rbac.SSOPublic(); pub.ClientSecret != "" || !pub.HasClientSecret {
		t.Fatalf("SSOPublic must scrub client_secret and set HasClientSecret: %+v", pub)
	}

	// Start /auth/oidc/login -> captures state cookie + redirect URL with state/nonce/PKCE
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/auth/oidc/login?next=/context", nil))
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/oidc/login, got %d %s", loginRec.Code, loginRec.Body.String())
	}
	locU, err := url.Parse(loginRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	stateVal := locU.Query().Get("state")
	nonceVal := locU.Query().Get("nonce")
	if stateVal == "" || nonceVal == "" || locU.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing PKCE/state/nonce in auth redirect: %s", locU.String())
	}
	stateCookies := loginRec.Result().Cookies()

	// Complete /auth/oidc/callback with matching Entra tid + nonce -> sets rich session cookie with groups!
	nextIDToken = signJWT(map[string]any{
		"iss":                idp.URL + "/" + entraTenant + "/v2.0",
		"aud":                "entra-app-client-123",
		"tid":                entraTenant,
		"nonce":              nonceVal,
		"preferred_username": "alice@acme.com",
		"groups":             []string{"entra-finance-group"},
		"exp":                time.Now().Add(time.Hour).Unix(),
	})
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=authcode-1&state="+url.QueryEscape(stateVal), nil)
	for _, ck := range stateCookies {
		cbReq.AddCookie(ck)
	}
	cbRec := httptest.NewRecorder()
	srv.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/context" {
		t.Fatalf("expected 302 -> /context on OIDC callback, got %d loc=%q body=%s", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
	}
	// Verify issued session cookie carries Alice's email + Entra group into /api/auth/me!
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	for _, ck := range cbRec.Result().Cookies() {
		if ck.MaxAge > 0 {
			meReq.AddCookie(ck)
		}
	}
	meRec := httptest.NewRecorder()
	srv.ServeHTTP(meRec, meReq)
	if !strings.Contains(meRec.Body.String(), `"user":"alice@acme.com"`) || !strings.Contains(meRec.Body.String(), `"entra-finance-group"`) {
		t.Fatalf("expected session cookie to carry email + Entra group, got: %s", meRec.Body.String())
	}

	// 3. Google Workspace hosted domain (hd) enforcement — blocks consumer @gmail.com!
	googleCfg := SSOConfig{
		Enabled:              true,
		ProviderPreset:       "google",
		IssuerURL:            idp.URL,
		JWKSURL:              idp.URL + "/jwks",
		ClientID:             "google-client-456.apps.googleusercontent.com",
		AllowedHostedDomains: []string{"acme.com"},
	}
	if _, err := srv.rbac.SetSSO(googleCfg, "", "google-secret"); err != nil {
		t.Fatalf("SetSSO google: %v", err)
	}
	// Consumer Gmail (no hd claim) MUST be rejected!
	gmailJWT := signJWT(map[string]any{
		"iss":   idp.URL,
		"aud":   "google-client-456.apps.googleusercontent.com",
		"email": "random@gmail.com",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	if _, err := srv.oidc.VerifyBearer(context.Background(), srv.rbac.SSO(), gmailJWT); err == nil {
		t.Fatalf("expected consumer @gmail.com (missing hd claim) to be rejected!")
	}
	// External Workspace domain (hd: rival.com) MUST be rejected!
	rivalJWT := signJWT(map[string]any{
		"iss":   idp.URL,
		"aud":   "google-client-456.apps.googleusercontent.com",
		"email": "bob@rival.com",
		"hd":    "rival.com",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	if _, err := srv.oidc.VerifyBearer(context.Background(), srv.rbac.SSO(), rivalJWT); err == nil {
		t.Fatalf("expected rival Google Workspace hd to be rejected!")
	}
	// Matching Google Workspace org (hd: acme.com) MUST pass!
	acmeGoogleJWT := signJWT(map[string]any{
		"iss":   idp.URL,
		"aud":   "google-client-456.apps.googleusercontent.com",
		"email": "carol@acme.com",
		"hd":    "acme.com",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	gv, err := srv.oidc.VerifyBearer(context.Background(), srv.rbac.SSO(), acmeGoogleJWT)
	if err != nil || gv.Email != "carol@acme.com" || gv.HostedDomain != "acme.com" {
		t.Fatalf("expected acme.com Google Workspace token to pass, got err=%v gv=%+v", err, gv)
	}
}

func TestDemoReadOnlyMode(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "demo-admin-secret", "https://demo.chartes.ai")
	srv.SetDemoReadOnly(true)
	srv.SeedDemoIfEmpty()

	// 1. Anonymous GETs (config, list, export) succeed and advertise demo_readonly=true
	cfgReq := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	cfgRec := httptest.NewRecorder()
	srv.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/config, got %d", cfgRec.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfg); err != nil || cfg["demo_readonly"] != true {
		t.Fatalf("expected demo_readonly=true in /api/config, got %s", cfgRec.Body.String())
	}

	expReq := httptest.NewRequest(http.MethodGet, "/export/q2-operating-budget-model.xlsx", nil)
	expRec := httptest.NewRecorder()
	srv.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || expRec.Body.Len() < 500 {
		t.Fatalf("expected valid xlsx export in demo_readonly mode, got %d len=%d", expRec.Code, expRec.Body.Len())
	}

	// 2. Anonymous writes (artifact create, admin SSO PUT, DELETE) are blocked with 403 demo_readonly
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/artifacts", `{"title":"Spam","type":"doc","content":"hi"}`},
		{http.MethodPut, "/api/admin/sso", `{"enabled":true}`},
		{http.MethodDelete, "/api/artifacts/q2-launch-brief", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "demo_readonly") {
			t.Fatalf("%s %s: expected 403 demo_readonly, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. View ping stays 200 so public demo browsers have zero console errors
	viewReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/q2-launch-brief/view", nil)
	viewRec := httptest.NewRecorder()
	srv.ServeHTTP(viewRec, viewReq)
	if viewRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on demo view ping, got %d", viewRec.Code)
	}

	// 4. Master CHARTES_TOKEN can still administer the instance
	admReq := httptest.NewRequest(http.MethodPost, "/api/artifacts", strings.NewReader(`{"title":"Admin Note","type":"doc","content":"# Hello"}`))
	admReq.Header.Set("Content-Type", "application/json")
	admReq.Header.Set("Authorization", "Bearer demo-admin-secret")
	admRec := httptest.NewRecorder()
	srv.ServeHTTP(admRec, admReq)
	if admRec.Code != http.StatusCreated && admRec.Code != http.StatusOK {
		t.Fatalf("expected master token write to succeed in demo_readonly, got %d: %s", admRec.Code, admRec.Body.String())
	}
}
