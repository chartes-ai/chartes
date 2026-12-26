package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"chartes/internal/store"
)

func TestSecurityHardeningForPublicDeploy(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "super-secret-token", "https://workspace.example.com")

	// Seed a restricted Finance Space + artifact
	adminReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Artifacts-Token", "super-secret-token")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	if r := adminReq(http.MethodPost, "/api/spaces", `{"name":"Finance","visibility":"restricted","allowed_groups":["finance@acme.com"]}`); r.Code != 201 {
		t.Fatalf("create Finance space: %d %s", r.Code, r.Body.String())
	}
	if r := adminReq(http.MethodPost, "/api/artifacts", `{"id":"fin-secret","title":"Board P&L","type":"doc","folder":"Finance","content":"# Confidential"}`); r.Code != 201 {
		t.Fatalf("create fin-secret: %d %s", r.Code, r.Body.String())
	}

	// 1. Remote client attempting to spoof X-Workspace-Role: admin and X-Forwarded-Groups MUST be rejected!
	req := httptest.NewRequest(http.MethodGet, "/api/artifacts/fin-secret", nil)
	req.RemoteAddr = "203.0.113.42:54321" // non-loopback public IP
	req.Header.Set("X-Workspace-Role", "admin")
	req.Header.Set("X-Forwarded-Email", "cfo@acme.com")
	req.Header.Set("X-Forwarded-Groups", "finance@acme.com")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote header spoofing bypassed Space ACL! got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Unauthenticated GET /api/backup.zip MUST return 401
	req = httptest.NewRequest(http.MethodGet, "/api/backup.zip", nil)
	req.RemoteAddr = "203.0.113.42:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/backup.zip, got %d", rec.Code)
	}

	// 3. Unauthenticated GET /api/connectors MUST return 401
	req = httptest.NewRequest(http.MethodGet, "/api/connectors", nil)
	req.RemoteAddr = "203.0.113.42:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/connectors, got %d", rec.Code)
	}

	// 4. Unauthenticated POST /api/artifacts/{id}/ai-complete MUST return 401
	req = httptest.NewRequest(http.MethodPost, "/api/artifacts/fin-secret/ai-complete", strings.NewReader(`{"prompt":"hi"}`))
	req.RemoteAddr = "203.0.113.42:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /ai-complete, got %d", rec.Code)
	}

	// 5. POST /api/auth/magic-link MUST NOT return dev_link in production (when SMTP is unset and CHARTES_DEV_MAGIC_LINKS != true)
	req = httptest.NewRequest(http.MethodPost, "/api/auth/magic-link", strings.NewReader(`{"email":"cfo@acme.com"}`))
	req.RemoteAddr = "203.0.113.42:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "dev_link") || strings.Contains(rec.Body.String(), "/api/auth/verify") {
		t.Fatalf("magic-link leaked dev_link in production! code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Security headers + restricted CORS on private APIs
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" || rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") == "*" {
		t.Fatalf("private endpoint should not emit wildcard CORS header")
	}

	// 7. SQLite connector path traversal MUST be rejected
	if r := adminReq(http.MethodPost, "/api/connectors", `{"name":"Bad","kind":"sqlite","endpoint":"/data/../../etc/passwd"}`); r.Code == 201 {
		t.Fatalf("sqlite path traversal accepted: %s", r.Body.String())
	}

	// 8. CHARTES_PRIVATE_MODE=true blocks anonymous /api/explore while keeping /health open
	t.Setenv("CHARTES_PRIVATE_MODE", "true")
	req = httptest.NewRequest(http.MethodGet, "/api/explore", nil)
	req.RemoteAddr = "203.0.113.42:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("private mode failed to block anonymous /api/explore: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/health", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("private mode blocked /health: %d", rec.Code)
	}

	// 9. REST connector SSRF host-prefix spoofing MUST be rejected
	if _, err := queryRESTJSON(req.Context(), DataConnector{Endpoint: "https://api.acme.example/v1"}, "https://api.acme.example.evil.test/v1/steal"); err == nil {
		t.Fatalf("expected SSRF host-prefix spoof to be rejected")
	}
	if _, err := queryRESTJSON(req.Context(), DataConnector{Endpoint: "https://api.acme.example/v1"}, "https://api.acme.example/v10/steal"); err == nil {
		t.Fatalf("expected SSRF path-prefix spoof to be rejected")
	}

	// 10. X-Chartes-Token header authenticates cleanly
	req = httptest.NewRequest(http.MethodGet, "/api/connectors", nil)
	req.RemoteAddr = "203.0.113.42:54321"
	req.Header.Set("X-Chartes-Token", "super-secret-token")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("X-Chartes-Token failed auth: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestPreviewEndpointRespectsSpaceACLAndPrivateMode(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "secret-token", "https://workspace.example.com")
	if _, err := srv.org.UpsertSpace(Space{
		ID:            "exec",
		Name:          "Executive",
		Visibility:    "restricted",
		AllowedGroups: []string{"Exec-Team"},
	}); err != nil {
		t.Fatal(err)
	}
	a, err := srv.store.Create(store.CreateInput{
		ID:      "secret-app",
		Title:   "Board Console",
		Type:    store.TypeHTML,
		Folder:  "Executive",
		Content: "<!doctype html><html><head><title>Board</title></head><body><h1>Secret Board</h1></body></html>",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Admin caller gets 200 with real HTML + contrast guard + thumb CSS
	rOK := httptest.NewRequest(http.MethodGet, "/preview/"+a.ID, nil)
	rOK.Header.Set("X-Artifacts-Token", "secret-token")
	wOK := httptest.NewRecorder()
	srv.ServeHTTP(wOK, rOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed caller, got %d", wOK.Code)
	}
	body := wOK.Body.String()
	if !strings.Contains(body, "Secret Board") || !strings.Contains(body, "chartes-thumb-css") || !strings.Contains(body, "chartes-cguard") {
		t.Fatalf("expected compiled preview with guards, got %q", body)
	}

	// Non-member SSO user gets 403 Forbidden
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "true")
	rDeny := httptest.NewRequest(http.MethodGet, "/preview/"+a.ID, nil)
	rDeny.Header.Set("X-Forwarded-Email", "intern@company.com")
	rDeny.Header.Set("X-Forwarded-Groups", "Engineering")
	wDeny := httptest.NewRecorder()
	srv.ServeHTTP(wDeny, rDeny)
	if wDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member on restricted preview, got %d", wDeny.Code)
	}

	// Private mode blocks unauthenticated /preview/{id}
	t.Setenv("CHARTES_PRIVATE_MODE", "true")
	rPriv := httptest.NewRequest(http.MethodGet, "/preview/"+a.ID, nil)
	rPriv.RemoteAddr = "203.0.113.42:54321"
	wPriv := httptest.NewRecorder()
	srv.ServeHTTP(wPriv, rPriv)
	if wPriv.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /preview in private mode, got %d", wPriv.Code)
	}
}

// A same-host reverse proxy or tunnel (nginx, Caddy, cloudflared, Tailscale Funnel) connects from
// 127.0.0.1 and forwards whatever identity headers the internet client sent. Loopback alone must
// therefore never authenticate a caller.
func TestLoopbackPeerDoesNotTrustForgedIdentityHeaders(t *testing.T) {
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "")
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "super-secret-token", "https://workspace.example.com")

	adminReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Artifacts-Token", "super-secret-token")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	if r := adminReq(http.MethodPost, "/api/spaces", `{"name":"Finance","visibility":"restricted","allowed_groups":["finance@acme.com"]}`); r.Code != 201 {
		t.Fatalf("create Finance space: %d %s", r.Code, r.Body.String())
	}
	if r := adminReq(http.MethodPost, "/api/artifacts", `{"id":"fin-secret","title":"Board P&L","type":"doc","folder":"Finance","content":"# Confidential"}`); r.Code != 201 {
		t.Fatalf("create fin-secret: %d %s", r.Code, r.Body.String())
	}

	identityHeaders := []string{
		"X-Forwarded-Preferred-Username",
		"X-Forwarded-Email",
		"X-Auth-Request-Email",
		"Cf-Access-Authenticated-User-Email",
		"Tailscale-User-Login",
		"X-Forwarded-User",
		"X-Auth-Request-User",
		"Remote-User",
	}
	for _, remote := range []string{"127.0.0.1:40000", "[::1]:40000"} {
		for _, h := range identityHeaders {
			// Write with a forged identity and no token: must be refused.
			req := httptest.NewRequest(http.MethodPost, "/api/artifacts", strings.NewReader(`{"id":"forged","title":"Forged","type":"doc","content":"x"}`))
			req.RemoteAddr = remote
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(h, "cfo@acme.com")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("forged %s from %s was accepted for a write: got %d %s", h, remote, rec.Code, rec.Body.String())
			}

			// Read of a restricted Space with forged identity + groups: must be refused.
			req = httptest.NewRequest(http.MethodGet, "/api/artifacts/fin-secret", nil)
			req.RemoteAddr = remote
			req.Header.Set(h, "cfo@acme.com")
			req.Header.Set("X-Forwarded-Groups", "finance@acme.com")
			req.Header.Set("X-Workspace-Role", "admin")
			rec = httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("forged %s from %s read a restricted Space: got %d %s", h, remote, rec.Code, rec.Body.String())
			}

			// MCP with a forged identity and no token: must be refused.
			req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.RemoteAddr = remote
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set(h, "cfo@acme.com")
			rec = httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("forged %s from %s reached MCP: got %d %s", h, remote, rec.Code, rec.Body.String())
			}
		}
	}
	if _, err := st.Get("forged"); err == nil {
		t.Fatalf("a forged-identity write created an artifact")
	}

	// The documented opt-in still works: an operator who fronts Chartes with an authenticating
	// proxy turns trust on explicitly.
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "true")
	req := httptest.NewRequest(http.MethodGet, "/api/artifacts/fin-secret", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("X-Forwarded-Email", "cfo@acme.com")
	req.Header.Set("X-Forwarded-Groups", "finance@acme.com")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit proxy trust should admit a finance member: got %d %s", rec.Code, rec.Body.String())
	}
}
