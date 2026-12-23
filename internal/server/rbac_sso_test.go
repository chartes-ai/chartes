package server

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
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
