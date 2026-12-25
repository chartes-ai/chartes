package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"chartes/internal/store"
)

func newTestServer(t *testing.T, token, publicURL string) *Server {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	return New(st, nil, token, publicURL)
}

func doReq(srv *Server, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	srv.ServeHTTP(rec, req)
	return rec
}

func jsonBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("not json (%d): %s", rec.Code, rec.Body.String())
	}
	return m
}

const mcpInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`

func TestVersionInHealthConfigAndMCPInitialize(t *testing.T) {
	srv := newTestServer(t, "", "http://localhost:4200")

	// Without build info the server reports "dev".
	if v := jsonBody(t, doReq(srv, "GET", "/health", "", nil))["version"]; v != "dev" {
		t.Fatalf("/health version without build info = %v, want dev", v)
	}
	if v := jsonBody(t, doReq(srv, "GET", "/api/config", "", nil))["version"]; v != "dev" {
		t.Fatalf("/api/config version without build info = %v, want dev", v)
	}

	srv.SetBuildInfo("9.9.9", "abc1234def")
	t.Cleanup(func() { srv.SetBuildInfo("", "") })

	h := jsonBody(t, doReq(srv, "GET", "/health", "", nil))
	if h["version"] != "9.9.9" || h["commit"] != "abc1234def" {
		t.Fatalf("/health = version %v commit %v", h["version"], h["commit"])
	}
	c := jsonBody(t, doReq(srv, "GET", "/api/config", "", nil))
	if c["version"] != "9.9.9" || c["commit"] != "abc1234def" {
		t.Fatalf("/api/config = version %v commit %v", c["version"], c["commit"])
	}
	init := jsonBody(t, doReq(srv, "POST", "/mcp", mcpInit, nil))
	res, _ := init["result"].(map[string]any)
	info, _ := res["serverInfo"].(map[string]any)
	if info["version"] != "9.9.9" || info["name"] != "chartes" {
		t.Fatalf("initialize serverInfo = %v", info)
	}
}

func TestConfigMCPAuthRequired(t *testing.T) {
	open := newTestServer(t, "", "http://localhost:4200")
	if v := jsonBody(t, doReq(open, "GET", "/api/config", "", nil))["mcp_auth_required"]; v != false {
		t.Fatalf("no token: mcp_auth_required = %v, want false", v)
	}
	if v := jsonBody(t, doReq(open, "GET", "/api/config", "", nil))["locked"]; v != false {
		t.Fatalf("open server: locked = %v, want false", v)
	}
	locked := newTestServer(t, "root-secret-token", "http://localhost:4200")
	if v := jsonBody(t, doReq(locked, "GET", "/api/config", "", nil))["mcp_auth_required"]; v != true {
		t.Fatalf("token set: mcp_auth_required = %v, want true", v)
	}
}

func TestConnectLinksFollowRequestHostWhenPublicURLIsDefault(t *testing.T) {
	srv := newTestServer(t, "root-secret-token", "http://localhost:4200")
	srv.SetPublicURLAuto(true)
	hdr := map[string]string{"Host": "192.168.1.56:8080"}

	c := jsonBody(t, doReq(srv, "GET", "/api/config", "", hdr))
	if c["mcp_url"] != "http://192.168.1.56:8080/mcp" || c["public_url"] != "http://192.168.1.56:8080" {
		t.Fatalf("config urls = %v / %v", c["public_url"], c["mcp_url"])
	}
	rec := doReq(srv, "POST", "/mcp", mcpInit, hdr)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, `"http://192.168.1.56:8080/.well-known/oauth-protected-resource"`) {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	meta := jsonBody(t, doReq(srv, "GET", "/.well-known/oauth-authorization-server", "", hdr))
	if meta["issuer"] != "http://192.168.1.56:8080" {
		t.Fatalf("issuer = %v", meta["issuer"])
	}

	// A configured public URL always wins over the request host.
	fixed := newTestServer(t, "root-secret-token", "https://chartes.example.com")
	c = jsonBody(t, doReq(fixed, "GET", "/api/config", "", hdr))
	if c["mcp_url"] != "https://chartes.example.com/mcp" {
		t.Fatalf("configured mcp_url = %v", c["mcp_url"])
	}
}

func TestPrivateModeWithoutTokenFailsClosed(t *testing.T) {
	srv := newTestServer(t, "", "http://localhost:4200")
	_, adminKey, err := srv.rbac.CreateKey("admin-bot", "admin", nil, 0, "test")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// The anonymous owner of an open server cannot switch Private mode on: nobody could sign in afterwards.
	rec := doReq(srv, "PUT", "/api/admin/policy", `{"require_auth":true,"allow_public_shares":true}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("anonymous enable of private mode = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if srv.PrivateMode() {
		t.Fatalf("private mode must stay off after a refused change")
	}

	// Signed in with an admin key it is allowed, and then everything needs a credential.
	rec = doReq(srv, "PUT", "/api/admin/policy", `{"require_auth":true,"allow_public_shares":true}`, map[string]string{"Authorization": "Bearer " + adminKey})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin-key enable of private mode = %d: %s", rec.Code, rec.Body.String())
	}
	for _, p := range []string{"/api/artifacts", "/api/admin/keys"} {
		if rec := doReq(srv, "GET", p, "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s in private mode = %d, want 401", p, rec.Code)
		}
	}
	if rec := doReq(srv, "POST", "/mcp", mcpInit, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /mcp in private mode = %d, want 401", rec.Code)
	}
	if v := jsonBody(t, doReq(srv, "GET", "/api/config", "", nil)); v["mcp_auth_required"] != true {
		t.Fatalf("private mode: mcp_auth_required = %v, want true", v["mcp_auth_required"])
	} else if caller, _ := v["caller"].(map[string]any); caller["is_admin"] == true {
		t.Fatalf("anonymous caller must not be admin in private mode: %v", caller)
	}
	// The browser path: the page still loads, a same-origin read is refused,
	// and /api/config tells the UI it is locked (and why) so it can ask for a
	// credential instead of showing an empty workspace.
	if rec := doReq(srv, "GET", "/", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET / in private mode = %d, want 200", rec.Code)
	}
	browser := map[string]string{"Sec-Fetch-Site": "same-origin"}
	if rec := doReq(srv, "GET", "/api/artifacts", "", browser); rec.Code != http.StatusUnauthorized {
		t.Fatalf("browser GET /api/artifacts in private mode = %d, want 401", rec.Code)
	}
	cfg := jsonBody(t, doReq(srv, "GET", "/api/config", "", browser))
	if cfg["locked"] != true || cfg["private_mode"] != true || cfg["token_set"] != false {
		t.Fatalf("locked browser config = locked %v private_mode %v token_set %v", cfg["locked"], cfg["private_mode"], cfg["token_set"])
	}
	// The UI sends what the user typed as X-Artifacts-Token on every request.
	uiKey := map[string]string{"Sec-Fetch-Site": "same-origin", "X-Artifacts-Token": adminKey}
	if cfg := jsonBody(t, doReq(srv, "GET", "/api/config", "", uiKey)); cfg["locked"] != false {
		t.Fatalf("config with a valid key: locked = %v, want false", cfg["locked"])
	}
	if rec := doReq(srv, "GET", "/api/artifacts", "", uiKey); rec.Code != http.StatusOK {
		t.Fatalf("browser GET /api/artifacts with a valid key = %d, want 200", rec.Code)
	}
	if cfg := jsonBody(t, doReq(srv, "GET", "/api/config", "", map[string]string{"X-Artifacts-Token": "ka_live_wrong"})); cfg["locked"] != true {
		t.Fatalf("config with a bad key: locked = %v, want true", cfg["locked"])
	}
	key := map[string]string{"Authorization": "Bearer " + adminKey}
	if rec := doReq(srv, "GET", "/api/artifacts", "", key); rec.Code != http.StatusOK {
		t.Fatalf("admin key GET /api/artifacts = %d", rec.Code)
	}
	if rec := doReq(srv, "POST", "/mcp", mcpInit, key); rec.Code != http.StatusOK {
		t.Fatalf("admin key /mcp = %d", rec.Code)
	}

	// The browser sign-in page must not approve a connection without any code.
	form := url.Values{"client_id": {"c1"}, "redirect_uri": {"http://localhost:53123/callback"}, "state": {"s"}, "code_challenge": {"abc"}, "access_code": {adminKey}}
	arec := httptest.NewRecorder()
	areq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	areq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(arec, areq)
	if arec.Code == http.StatusFound {
		t.Fatalf("oauth authorize issued a code in private mode without a token")
	}
}

func TestInvalidKeyIsNotTreatedAsOpenCaller(t *testing.T) {
	srv := newTestServer(t, "", "http://localhost:4200")
	k, secret, err := srv.rbac.CreateKey("viewer-bot", "viewer", nil, 0, "test")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	// No credential on an open server still works.
	if rec := doReq(srv, "POST", "/mcp", mcpInit, nil); rec.Code != http.StatusOK {
		t.Fatalf("open /mcp = %d", rec.Code)
	}
	// A valid key works.
	if rec := doReq(srv, "POST", "/mcp", mcpInit, map[string]string{"Authorization": "Bearer " + secret}); rec.Code != http.StatusOK {
		t.Fatalf("valid key /mcp = %d", rec.Code)
	}
	// A made-up key, an unreplaced placeholder and a revoked key are all refused.
	for _, bad := range []string{"ka_live_bogus", "<your-api-key>"} {
		if rec := doReq(srv, "POST", "/mcp", mcpInit, map[string]string{"Authorization": "Bearer " + bad}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("/mcp with %q = %d, want 401", bad, rec.Code)
		}
	}
	// Any other bearer on a server without an access token is ignored, as in
	// 0.1.5: clients that must send some key, or a leftover CHARTES_TOKEN in a
	// proxy's environment, keep working.
	for _, hdr := range []map[string]string{
		{"Authorization": "Bearer none"},
		{"X-Chartes-Token": "anything"},
		{"X-Artifacts-Token": "leftover-token"},
	} {
		if rec := doReq(srv, "POST", "/mcp", mcpInit, hdr); rec.Code != http.StatusOK {
			t.Fatalf("/mcp on an open server with %v = %d, want 200", hdr, rec.Code)
		}
	}
	if err := srv.rbac.RevokeKey(k.ID); err != nil {
		t.Fatalf("RevokeKey: %v", err)
	}
	revoked := map[string]string{"Authorization": "Bearer " + secret}
	if rec := doReq(srv, "POST", "/mcp", mcpInit, revoked); rec.Code != http.StatusUnauthorized {
		t.Fatalf("/mcp with revoked key = %d, want 401", rec.Code)
	}
	// On the REST API a bad key is never the owner and cannot write.
	if rec := doReq(srv, "GET", "/api/admin/keys", "", revoked); rec.Code == http.StatusOK {
		t.Fatalf("revoked key reached the admin API")
	}
	if rec := doReq(srv, "POST", "/api/artifacts", `{"title":"x","type":"doc","content":"# x"}`, revoked); rec.Code == http.StatusOK || rec.Code == http.StatusCreated {
		t.Fatalf("revoked key created an artifact (%d)", rec.Code)
	}
}

func TestOAuthSignInExplainsAPIKeys(t *testing.T) {
	srv := newTestServer(t, "root-secret-token", "http://localhost:4200")
	page := doReq(srv, "GET", "/oauth/authorize?client_id=c1&redirect_uri=http%3A%2F%2Flocalhost%3A53123%2Fcallback&code_challenge=abc&code_challenge_method=S256", "", nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "CHARTES_TOKEN") {
		t.Fatalf("sign-in page should name CHARTES_TOKEN (%d)", page.Code)
	}
	form := url.Values{"client_id": {"c1"}, "redirect_uri": {"http://localhost:53123/callback"}, "state": {"s"}, "code_challenge": {"abc"}, "access_code": {"ka_live_notthetoken"}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "That is an API key") {
		t.Fatalf("key at sign-in should get a specific explanation (%d): %s", rec.Code, rec.Body.String())
	}
}

func TestSpaceLockedKeyGetsAClearError(t *testing.T) {
	srv := newTestServer(t, "", "http://localhost:4200")
	_, secret, err := srv.rbac.CreateKey("fin-bot", "editor", []string{"Finance"}, 0, "test")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"artifact_create","arguments":{"title":"T","type":"doc","content":"# T"}}}`
	rec := doReq(srv, "POST", "/mcp", call, map[string]string{"Authorization": "Bearer " + secret})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "limited to these spaces: Finance") {
		t.Fatalf("space-locked create without a space (%d): %s", rec.Code, rec.Body.String())
	}
}
