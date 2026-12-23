package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"chartes/internal/store"
)

func TestMCPOAuth21PKCEAndSearchFlow(t *testing.T) {
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "true")
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	_, _ = st.Create(store.CreateInput{
		Title:   "Q2 Hiring Plan",
		Type:    store.TypeSheet,
		Content: `{"sheets":[{"name":"Hiring","columns":["Role","Count"],"rows":[["Engineer",3]]}]}`,
	})
	srv := New(st, nil, "ws-secret", "https://artifacts.example.com")

	// 1. Unauthorized POST /mcp returns 401 + RFC 9728 WWW-Authenticate header
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource") {
		t.Fatalf("missing resource_metadata in WWW-Authenticate: %q", rec.Header().Get("WWW-Authenticate"))
	}

	// 2. OAuth Protected Resource & Auth Server discovery
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-authorization-server"} {
		r2 := httptest.NewRecorder()
		srv.ServeHTTP(r2, httptest.NewRequest(http.MethodGet, p, nil))
		if r2.Code != http.StatusOK {
			t.Fatalf("%s returned %d", p, r2.Code)
		}
	}

	// 3. Dynamic Client Registration
	regRec := httptest.NewRecorder()
	regReq := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"Claude Web","redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`))
	srv.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register returned %d: %s", regRec.Code, regRec.Body.String())
	}
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)
	if regOut.ClientID == "" {
		t.Fatalf("expected client_id")
	}

	// 4. PKCE Authorize POST with workspace access code
	verifier := "pkce-test-verifier-1234567890abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	form := url.Values{
		"client_id":      {regOut.ClientID},
		"redirect_uri":   {"https://claude.ai/api/mcp/auth_callback"},
		"state":          {"xyz"},
		"code_challenge": {challenge},
		"access_code":    {"ws-secret"},
	}
	authRec := httptest.NewRecorder()
	authReq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d", authRec.Code)
	}
	loc, _ := url.Parse(authRec.Header().Get("Location"))
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("unexpected redirect location: %s", authRec.Header().Get("Location"))
	}

	// 5. Exchange code + PKCE verifier for OAuth Bearer token
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
	}
	tokRec := httptest.NewRecorder()
	tokReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token exchange failed %d: %s", tokRec.Code, tokRec.Body.String())
	}
	var tokOut struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokOut)
	if !strings.HasPrefix(tokOut.AccessToken, "ka_oauth_") {
		t.Fatalf("unexpected access token: %q", tokOut.AccessToken)
	}

	// 6. Use OAuth Bearer token for MCP initialize, notifications/initialized (202), and artifact_search
	initRec := httptest.NewRecorder()
	initReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	initReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	srv.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK || initRec.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("initialize failed: code=%d sid=%q", initRec.Code, initRec.Header().Get("Mcp-Session-Id"))
	}

	notifRec := httptest.NewRecorder()
	notifReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	notifReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	srv.ServeHTTP(notifRec, notifReq)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted on notification, got %d", notifRec.Code)
	}

	searchRec := httptest.NewRecorder()
	searchReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"artifact_search","arguments":{"query":"Hiring"}}}`))
	searchReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	srv.ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK || !strings.Contains(searchRec.Body.String(), "q2-hiring-plan") {
		t.Fatalf("artifact_search failed: %d %s", searchRec.Code, searchRec.Body.String())
	}

	// 7. Persistent OAuth reload: brand-new Server over same data dir still accepts the OAuth token!
	stReload, err := store.New(st.DataDir())
	if err != nil {
		t.Fatalf("store reload: %v", err)
	}
	srv2 := New(stReload, nil, "ws-secret", "https://artifacts.example.com")
	pRec := httptest.NewRecorder()
	pReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":3,"method":"prompts/list"}`))
	pReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	srv2.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK || !strings.Contains(pRec.Body.String(), "build_board_deck") {
		t.Fatalf("persisted OAuth token failed after restart: %d %s", pRec.Code, pRec.Body.String())
	}

	// 8. Folders + Multi-user SSO identity + ZIP vault backup
	mvRec := httptest.NewRecorder()
	mvReq := httptest.NewRequest(http.MethodPatch, "/api/artifacts/q2-hiring-plan", strings.NewReader(`{"folder":"Finance"}`))
	mvReq.Header.Set("Authorization", "Bearer "+tokOut.AccessToken)
	srv2.ServeHTTP(mvRec, mvReq)
	if mvRec.Code != http.StatusOK || !strings.Contains(mvRec.Body.String(), `"folder":"Finance"`) {
		t.Fatalf("folder move failed: %d %s", mvRec.Code, mvRec.Body.String())
	}

	cfgRec := httptest.NewRecorder()
	cfgReq := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	cfgReq.Header.Set("X-Forwarded-Email", "alex@company.com")
	srv2.ServeHTTP(cfgRec, cfgReq)
	if !strings.Contains(cfgRec.Body.String(), `"current_user":"alex@company.com"`) {
		t.Fatalf("SSO current_user not detected: %s", cfgRec.Body.String())
	}

	zipRec := httptest.NewRecorder()
	zipReq := httptest.NewRequest(http.MethodGet, "/api/backup.zip", nil)
	zipReq.Header.Set("X-Artifacts-Token", "ws-secret")
	srv2.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK || zipRec.Header().Get("Content-Type") != "application/zip" || zipRec.Body.Len() < 100 {
		t.Fatalf("backup.zip failed: code=%d ct=%q len=%d", zipRec.Code, zipRec.Header().Get("Content-Type"), zipRec.Body.Len())
	}
}

func TestDashboardPropertiesSourcesAndCertify(t *testing.T) {
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "true")
	emptyCfg := filepath.Join(t.TempDir(), "llm.json")
	_ = os.WriteFile(emptyCfg, []byte(`{}`), 0o600)
	t.Setenv("CHARTES_LLM_CONFIG", emptyCfg)

	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	art, err := st.Create(store.CreateInput{
		Title:   "Q1 Operations Dashboard",
		Type:    store.TypeReact,
		Content: "export default function App(){ return <div/> }",
	})
	if err != nil {
		t.Fatalf("st.Create: %v", err)
	}
	_ = st.SetCompiledHTML(art.ID, 1, "<!doctype html><html><head><title>Chartes Deliverable</title></head><body><div id='root'></div></body></html>")
	srv := New(st, nil, "ws-secret", "https://artifacts.example.com")
	auth := "Bearer ws-secret"

	// 1. Update Properties (Design system + Style controls)
	propReq := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+art.ID, strings.NewReader(`{
		"properties": {
			"preset": "editorial",
			"chart_palette": "spruce",
			"page_color": "paper",
			"font": "serif",
			"corners": 6,
			"text_size": 15
		}
	}`))
	propReq.Header.Set("Authorization", auth)
	propRec := httptest.NewRecorder()
	srv.ServeHTTP(propRec, propReq)
	if propRec.Code != http.StatusOK || !strings.Contains(propRec.Body.String(), `"chart_palette":"spruce"`) || !strings.Contains(propRec.Body.String(), `"corners":6`) {
		t.Fatalf("properties update failed: %d %s", propRec.Code, propRec.Body.String())
	}

	// 2. Attach Sources & Calculations lineage
	srcReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/sources", strings.NewReader(`{
		"sources": [
			{"id":"sp1","group":"connector","name":"Q1 Finance Library","provider":"SharePoint","scope":"each_viewer"},
			{"id":"f1","group":"file","name":"Q1 Operations Budget","artifact_id":"q1-operations-budget"}
		],
		"calculations": [
			{"id":"c1","name":"Q1 Operating Budget","rows":6,"preview_rows":[["Category","Planned"],["Compute","$10,400"]]}
		]
	}`))
	srcReq.Header.Set("Authorization", auth)
	srcRec := httptest.NewRecorder()
	srv.ServeHTTP(srcRec, srcReq)
	if srcRec.Code != http.StatusOK || !strings.Contains(srcRec.Body.String(), `"Q1 Finance Library"`) || !strings.Contains(srcRec.Body.String(), `"rows":6`) {
		t.Fatalf("sources update failed: %d %s", srcRec.Code, srcRec.Body.String())
	}

	// 3. Certify current version
	certReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/certify", strings.NewReader(`{
		"version": 1,
		"note": "Reconciled totals against SharePoint Q1 workbook"
	}`))
	certReq.Header.Set("Authorization", auth)
	certReq.Header.Set("X-Forwarded-Email", "alex@acme.example")
	certRec := httptest.NewRecorder()
	srv.ServeHTTP(certRec, certReq)
	if certRec.Code != http.StatusOK || !strings.Contains(certRec.Body.String(), `"certified_by":"alex@acme.example"`) || !strings.Contains(certRec.Body.String(), `Reconciled totals`) {
		t.Fatalf("certify failed: %d %s", certRec.Code, certRec.Body.String())
	}

	// 4. Verify list summary reflects certified=true and sources_count=2
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/artifacts", nil))
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"certified":true`) || !strings.Contains(listRec.Body.String(), `"sources_count":2`) {
		t.Fatalf("list summary missing certified/sources_count: %d %s", listRec.Code, listRec.Body.String())
	}

	// 5. Verify MCP Apps resource read & CSP allowlist + app-only MCP tools
	mcpCall := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		srv.ServeHTTP(r, req)
		return r
	}
	resRec := mcpCall(`{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"ui://chartes/artifact/` + art.ID + `"}}`)
	if resRec.Code != http.StatusOK || !strings.Contains(resRec.Body.String(), "fonts.googleapis.com") || !strings.Contains(resRec.Body.String(), "cdn.jsdelivr.net") || !strings.Contains(resRec.Body.String(), `"connectDomains":[]`) || !strings.Contains(resRec.Body.String(), "Design system") {
		t.Fatalf("resources/read MCP App parity check failed: %d %s", resRec.Code, resRec.Body.String()[:min(300, resRec.Body.Len())])
	}
	pTool := mcpCall(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"artifact_set_properties","arguments":{"id":"` + art.ID + `","preset":"executive","chart_palette":"ocean","corners":10,"diagram_kind":"technical"}}}`)
	if pTool.Code != http.StatusOK || !strings.Contains(pTool.Body.String(), `"chart_palette":"ocean"`) || !strings.Contains(pTool.Body.String(), `"diagram_kind":"technical"`) {
		t.Fatalf("MCP artifact_set_properties failed: %d %s", pTool.Code, pTool.Body.String())
	}
	cTool := mcpCall(`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"artifact_certify","arguments":{"id":"` + art.ID + `","version":1,"note":"Checked in Claude Web","by":"Mike"}}}`)
	if cTool.Code != http.StatusOK || !strings.Contains(cTool.Body.String(), `"certified_by":"Mike"`) {
		t.Fatalf("MCP artifact_certify failed: %d %s", cTool.Code, cTool.Body.String())
	}

	// 6. Verify Per-Artifact PWA ("Install as App") & Mobile Widget endpoints
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/sw.js", "workspace-pwa-v1"},
		{"/app/" + art.ID, "Save to Desktop"},
		{"/app/" + art.ID + "/manifest.webmanifest", `"display":"standalone"`},
		{"/app/" + art.ID + "/icon.png?size=192", "\x89PNG"},
		{"/app/" + art.ID + "/icon.ico", "\x00\x00\x01\x00"},
		{"/app/" + art.ID + "/icon.icns", "icns"},
		{"/app/" + art.ID + "/desktop-windows.zip", "PK\x03\x04"},
		{"/app/" + art.ID + "/desktop-macos.zip", "PK\x03\x04"},
		{"/export/" + art.ID + ".html", "chartes_app_"},
		{"/api/artifacts/" + art.ID + "/widget", `"app_url":"https://artifacts.example.com/app/` + art.ID + `"`},
		{"/w/" + art.ID, "Tap to open app"},
		{"/w/" + art.ID + "/scriptable.js", "ListWidget"},
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("GET %s failed: code=%d want=%q", tc.path, rec.Code, tc.want)
		}
	}

	// 7. Verify Spatial Pin Comments, Replies, Delete specific comment, and Clear Resolved
	pinReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/comments", strings.NewReader(`{"version":1,"anchor":"slide:2","quote":"Q1 Spend","x":42.5,"y":31.2,"author":"Mike","text":"Tighten this chart label"}`))
	pinReq.Header.Set("Authorization", auth)
	pinRec := httptest.NewRecorder()
	srv.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusCreated || !strings.Contains(pinRec.Body.String(), `"x":42.5`) {
		t.Fatalf("pinned comment create failed: %d %s", pinRec.Code, pinRec.Body.String())
	}
	var pinOut struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	_ = json.Unmarshal(pinRec.Body.Bytes(), &pinOut)

	repReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/comments/"+pinOut.Comment.ID+"/reply", strings.NewReader(`{"author":"AI","text":"Updated chart label"}`))
	repReq.Header.Set("Authorization", auth)
	repRec := httptest.NewRecorder()
	srv.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusCreated || !strings.Contains(repRec.Body.String(), `"Updated chart label"`) {
		t.Fatalf("comment reply failed: %d %s", repRec.Code, repRec.Body.String())
	}

	c2Req := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/comments", strings.NewReader(`{"version":1,"text":"Temp note"}`))
	c2Req.Header.Set("Authorization", auth)
	c2Rec := httptest.NewRecorder()
	srv.ServeHTTP(c2Rec, c2Req)
	var c2Out struct {
		Comment struct {
			ID string `json:"id"`
		} `json:"comment"`
	}
	_ = json.Unmarshal(c2Rec.Body.Bytes(), &c2Out)

	res2Req := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+art.ID+"/comments/"+c2Out.Comment.ID, strings.NewReader(`{"resolved":true}`))
	res2Req.Header.Set("Authorization", auth)
	srv.ServeHTTP(httptest.NewRecorder(), res2Req)

	clrReq := httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+art.ID+"/comments?resolved=true", nil)
	clrReq.Header.Set("Authorization", auth)
	clrRec := httptest.NewRecorder()
	srv.ServeHTTP(clrRec, clrReq)
	if clrRec.Code != http.StatusOK || !strings.Contains(clrRec.Body.String(), `"cleared":1`) {
		t.Fatalf("clear resolved failed: %d %s", clrRec.Code, clrRec.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/artifacts/"+art.ID+"/comments/"+pinOut.Comment.ID, nil)
	delReq.Header.Set("Authorization", auth)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK || !strings.Contains(delRec.Body.String(), pinOut.Comment.ID) {
		t.Fatalf("delete specific comment failed: %d %s", delRec.Code, delRec.Body.String())
	}

	// 8. Verify Living Refresh Policy, Automatic Staleness Propagation, and Refresh Execution
	srcSheet, err := st.Create(store.CreateInput{
		ID:      "q1-operations-budget",
		Title:   "Q1 Operations Budget",
		Type:    store.TypeSheet,
		Content: `{"sheets":[{"name":"Budget","columns":["Item","Cost"],"rows":[["Compute",10400]]}]}`,
	})
	if err != nil {
		t.Fatalf("create source sheet: %v", err)
	}
	polReq := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+art.ID+"/refresh", strings.NewReader(`{"mode":"daily","auto_publish":"local_mirror"}`))
	polReq.Header.Set("Authorization", auth)
	polRec := httptest.NewRecorder()
	srv.ServeHTTP(polRec, polReq)
	if polRec.Code != http.StatusOK || !strings.Contains(polRec.Body.String(), `"mode":"daily"`) || !strings.Contains(polRec.Body.String(), `"next_refresh_at"`) {
		t.Fatalf("set refresh policy failed: %d %s", polRec.Code, polRec.Body.String())
	}

	// Updating the linked source sheet automatically marks downstream dashboard stale=true
	updReq := httptest.NewRequest(http.MethodPut, "/api/artifacts/"+srcSheet.ID, strings.NewReader(`{"content":"{\"sheets\":[{\"name\":\"Budget\",\"columns\":[\"Item\",\"Cost\"],\"rows\":[[\"Compute\",12000]]}]}","author":"human"}`))
	updReq.Header.Set("Authorization", auth)
	updRec := httptest.NewRecorder()
	srv.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update source sheet failed: %d", updRec.Code)
	}
	dep, _ := st.Get(art.ID)
	if dep.Refresh == nil || !dep.Refresh.Stale {
		t.Fatalf("expected downstream dashboard to be marked stale after source sheet update, got %+v", dep.Refresh)
	}

	// Triggering POST /refresh clears staleness and updates last_refreshed_at
	refReq := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/refresh", nil)
	refReq.Header.Set("Authorization", auth)
	refRec := httptest.NewRecorder()
	srv.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusOK || !strings.Contains(refRec.Body.String(), `"last_refreshed_at"`) {
		t.Fatalf("manual refresh failed: %d %s", refRec.Code, refRec.Body.String())
	}
	dep2, _ := st.Get(art.ID)
	if dep2.Refresh.Stale {
		t.Fatalf("expected stale=false after refresh")
	}

	// 9. Verify Personal vs Shared Storage Scope Isolation
	setShared := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/storage", strings.NewReader(`{"key":"score","value":"999","shared":true}`))
	setShared.Header.Set("X-Artifacts-Token", "ws-secret")
	srv.ServeHTTP(httptest.NewRecorder(), setShared)
	setAlice := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/storage", strings.NewReader(`{"key":"score","value":"10","shared":false}`))
	setAlice.Header.Set("X-Forwarded-Email", "alice@company.com")
	srv.ServeHTTP(httptest.NewRecorder(), setAlice)
	setBob := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+art.ID+"/storage", strings.NewReader(`{"key":"score","value":"25","shared":false}`))
	setBob.Header.Set("X-Forwarded-Email", "bob@company.com")
	srv.ServeHTTP(httptest.NewRecorder(), setBob)

	getAlice := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+art.ID+"/storage?key=score&shared=false", nil)
	getAlice.Header.Set("X-Forwarded-Email", "alice@company.com")
	recAlice := httptest.NewRecorder()
	srv.ServeHTTP(recAlice, getAlice)
	if !strings.Contains(recAlice.Body.String(), `"value":"10"`) {
		t.Fatalf("expected alice personal score=10, got %s", recAlice.Body.String())
	}
	getBob := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+art.ID+"/storage?key=score&shared=false", nil)
	getBob.Header.Set("X-Forwarded-Email", "bob@company.com")
	recBob := httptest.NewRecorder()
	srv.ServeHTTP(recBob, getBob)
	if !strings.Contains(recBob.Body.String(), `"value":"25"`) {
		t.Fatalf("expected bob personal score=25, got %s", recBob.Body.String())
	}
	getShared := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+art.ID+"/storage?key=score&shared=true", nil)
	recShared := httptest.NewRecorder()
	srv.ServeHTTP(recShared, getShared)
	if !strings.Contains(recShared.Body.String(), `"value":"999"`) {
		t.Fatalf("expected shared score=999, got %s", recShared.Body.String())
	}

	// 10. Verify Full-Stack Multi-File App + Persistent server.mjs Backend (REST + MCP)
	t.Setenv("CHARTES_SANDBOX_TOKEN", "")
	fsArt, err := st.Create(store.CreateInput{
		Title:   "Fullstack Tasks App",
		Type:    store.TypeReact,
		Content: "export default function App(){ return <div/> }",
		Files: map[string]string{
			"components/Tag.tsx": "export const Tag = () => <span/>;",
			"server.mjs": `export default async function handler(req, { kv }) {
  const items = kv.get("items") || [];
  if (req.method === "POST") {
    items.push(req.body.title);
    kv.set("items", items);
    return { status: 201, body: { count: items.length, items } };
  }
  return { status: 200, body: { count: items.length, items } };
}`,
		},
	})
	if err != nil {
		t.Fatalf("create fullstack app: %v", err)
	}
	bePost := httptest.NewRequest(http.MethodPost, "/api/artifacts/"+fsArt.ID+"/backend/items", strings.NewReader(`{"title":"Ship fullstack runtime"}`))
	bePost.Header.Set("X-Artifacts-Token", "ws-secret")
	bePostRec := httptest.NewRecorder()
	srv.ServeHTTP(bePostRec, bePost)
	if bePostRec.Code != http.StatusCreated || !strings.Contains(bePostRec.Body.String(), "Ship fullstack runtime") {
		t.Fatalf("backend POST failed: %d %s", bePostRec.Code, bePostRec.Body.String())
	}
	beGetRec := httptest.NewRecorder()
	srv.ServeHTTP(beGetRec, httptest.NewRequest(http.MethodGet, "/api/artifacts/"+fsArt.ID+"/backend/items", nil))
	if beGetRec.Code != http.StatusOK || !strings.Contains(beGetRec.Body.String(), `"count":1`) {
		t.Fatalf("backend GET persistence failed: %d %s", beGetRec.Code, beGetRec.Body.String())
	}
	beMCP := mcpCall(`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"artifact_backend_call","arguments":{"id":"` + fsArt.ID + `","path":"/items","method":"GET"}}}`)
	if beMCP.Code != http.StatusOK || !strings.Contains(beMCP.Body.String(), "Ship fullstack runtime") {
		t.Fatalf("MCP artifact_backend_call failed: %d %s", beMCP.Code, beMCP.Body.String())
	}

	// 11. Verify Interactive Whiteboard creation, SVG export & Miro/Lucid CSV export
	wbArt, err := st.Create(store.CreateInput{
		Title:   "Q2 Product Strategy Whiteboard",
		Type:    store.TypeWhiteboard,
		Content: `{"title":"Q2 Strategy","zones":[{"id":"z1","title":"Now","x":40,"y":40,"w":340,"h":360,"color":"spruce"}],"nodes":[{"id":"n1","kind":"sticky","x":70,"y":100,"w":220,"h":120,"color":"amber","title":"Zero Lock-In","text":"MCP + OAuth","owner":"Mike","due":"May 15","votes":5}],"edges":[],"strokes":[]}`,
	})
	if err != nil {
		t.Fatalf("create whiteboard: %v", err)
	}
	wbSVG := httptest.NewRecorder()
	srv.ServeHTTP(wbSVG, httptest.NewRequest(http.MethodGet, "/export/"+wbArt.ID+".svg", nil))
	if wbSVG.Code != http.StatusOK || !strings.Contains(wbSVG.Body.String(), "<svg") || !strings.Contains(wbSVG.Body.String(), "@Mike") {
		t.Fatalf("whiteboard SVG export failed: %d %s", wbSVG.Code, wbSVG.Body.String()[:min(200, wbSVG.Body.Len())])
	}
	wbCSV := httptest.NewRecorder()
	srv.ServeHTTP(wbCSV, httptest.NewRequest(http.MethodGet, "/export/"+wbArt.ID+".csv", nil))
	if wbCSV.Code != http.StatusOK || !strings.Contains(wbCSV.Body.String(), "Now,sticky,Zero Lock-In,MCP + OAuth,Mike,May 15") {
		t.Fatalf("whiteboard CSV export failed: %d %s", wbCSV.Code, wbCSV.Body.String())
	}

	// 12. Verify 3D Builds creation & export
	d3Art, err := st.Create(store.CreateInput{
		Title:   "3D Server Node",
		Type:    store.Type3D,
		Content: `{"title":"3D Server Node","lighting":"studio","camera":[5,4,6],"objects":[{"name":"Base","shape":"box","size":[3,0.4,2],"pos":[0,0.2,0],"color":"#1E6F5C"}]}`,
	})
	if err != nil {
		t.Fatalf("create 3d build: %v", err)
	}
	d3Exp := httptest.NewRecorder()
	srv.ServeHTTP(d3Exp, httptest.NewRequest(http.MethodGet, "/export/"+d3Art.ID+".json", nil))
	if d3Exp.Code != http.StatusOK || !strings.Contains(d3Exp.Body.String(), `"shape":"box"`) {
		t.Fatalf("3d export failed: %d", d3Exp.Code)
	}

	// 13. Verify Live Data Connectors (REST/CRM JSON query + automatic Sources attachment + SQL write guard)
	t.Setenv("CHARTES_ALLOW_PRIVATE_CONNECTORS", "true")
	crmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":"deal-1","properties":{"dealname":"Acme Corp","amount":"48000","stage":"Closed Won"}},{"id":"deal-2","properties":{"dealname":"Meridian","amount":"72000","stage":"Proposal"}}]}`))
	}))
	defer crmSrv.Close()

	cAdd := httptest.NewRequest(http.MethodPost, "/api/connectors", strings.NewReader(`{"id":"hubspot-crm","name":"HubSpot Pipeline","kind":"hubspot","endpoint":"`+crmSrv.URL+`","secret":"test-key"}`))
	cAdd.Header.Set("Authorization", auth)
	cAddRec := httptest.NewRecorder()
	srv.ServeHTTP(cAddRec, cAdd)
	if cAddRec.Code != http.StatusCreated || !strings.Contains(cAddRec.Body.String(), `"has_secret":true`) || strings.Contains(cAddRec.Body.String(), "test-key") {
		t.Fatalf("connector add failed or leaked secret: %d %s", cAddRec.Code, cAddRec.Body.String())
	}
	cQuery := mcpCall(`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"connector_query","arguments":{"connector_id":"hubspot-crm","query":"/crm/v3/objects/deals","artifact_id":"` + art.ID + `","calc_name":"Live HubSpot Deals"}}}`)
	if cQuery.Code != http.StatusOK || !strings.Contains(cQuery.Body.String(), "Acme Corp") || !strings.Contains(cQuery.Body.String(), "Meridian") {
		t.Fatalf("MCP connector_query failed: %d %s", cQuery.Code, cQuery.Body.String())
	}
	artAfterConn, _ := st.Get(art.ID)
	foundCalc := false
	for _, c := range artAfterConn.Calculations {
		if c.Name == "Live HubSpot Deals" && c.Rows == 2 {
			foundCalc = true
		}
	}
	if !foundCalc {
		t.Fatalf("expected connector query to attach Live HubSpot Deals to artifact Sources/Calculations")
	}

	// 14. Verify Multi-Tenant Workspaces & HMAC Magic-Link Auth
	t.Setenv("CHARTES_DEV_MAGIC_LINKS", "true")
	mlReq := httptest.NewRequest(http.MethodPost, "/api/auth/magic-link", strings.NewReader(`{"email":"founder@acme.com"}`))
	mlRec := httptest.NewRecorder()
	srv.ServeHTTP(mlRec, mlReq)
	if mlRec.Code != http.StatusOK || !strings.Contains(mlRec.Body.String(), "/api/auth/verify?token=") {
		t.Fatalf("magic-link issue failed: %d %s", mlRec.Code, mlRec.Body.String())
	}
	var mlOut struct {
		DevLink string `json:"dev_link"`
	}
	_ = json.Unmarshal(mlRec.Body.Bytes(), &mlOut)
	uParsed, _ := url.Parse(mlOut.DevLink)
	verRec := httptest.NewRecorder()
	srv.ServeHTTP(verRec, httptest.NewRequest(http.MethodGet, uParsed.RequestURI(), nil))
	if verRec.Code != http.StatusFound || len(verRec.Result().Cookies()) == 0 {
		t.Fatalf("magic-link verify failed: %d", verRec.Code)
	}
	sessCookie := verRec.Result().Cookies()[0]
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	meReq.AddCookie(sessCookie)
	meRec := httptest.NewRecorder()
	srv.ServeHTTP(meRec, meReq)
	if !strings.Contains(meRec.Body.String(), `"user":"founder@acme.com"`) {
		t.Fatalf("session verification failed: %s", meRec.Body.String())
	}
	wsReq := httptest.NewRequest(http.MethodPost, "/api/workspaces", strings.NewReader(`{"name":"Acme Finance Team"}`))
	wsReq.AddCookie(sessCookie)
	wsRec := httptest.NewRecorder()
	srv.ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusCreated || !strings.Contains(wsRec.Body.String(), `"id":"acme-finance-team"`) {
		t.Fatalf("workspace create failed: %d %s", wsRec.Code, wsRec.Body.String())
	}
}

func TestMCPCompactPayloadLineageNumericAndSpaceEcho(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "mcp-tok", "https://chartes.example.com")
	if _, err := srv.org.UpsertSpace(Space{ID: "finance", Name: "Finance", Visibility: "org"}); err != nil {
		t.Fatalf("UpsertSpace: %v", err)
	}

	callTool := func(toolName string, args map[string]any) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": args},
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer mcp-tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s HTTP %d: %s", toolName, rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s decode: %v", toolName, err)
		}
		return resp
	}

	createResp := callTool("artifact_create", map[string]any{
		"id":      "q3-dash",
		"title":   "Q3 Dashboard",
		"type":    "react",
		"space":   "finance",
		"content": "export default function App(){ return <div>Hello</div>; }",
	})
	rawCreate, _ := json.Marshal(createResp)
	if !strings.Contains(string(rawCreate), `"space_id":"finance"`) || !strings.Contains(string(rawCreate), `"space":"Finance"`) {
		t.Fatalf("expected space echo in artifact_create, got: %s", string(rawCreate))
	}

	bigBundle := "<!doctype html><html><body>" + strings.Repeat("x", 250_000) + "</body></html>"
	if err := st.SetCompiledHTML("q3-dash", 1, bigBundle); err != nil {
		t.Fatalf("SetCompiledHTML: %v", err)
	}
	getResp := callTool("artifact_get", map[string]any{"id": "q3-dash"})
	rawGet, _ := json.Marshal(getResp)
	if len(rawGet) > 15_000 {
		t.Fatalf("expected compact MCP artifact_get (<15KB), got %d bytes", len(rawGet))
	}
	if !strings.Contains(string(rawGet), `"has_compiled_html":true`) {
		t.Fatalf("expected has_compiled_html:true in slim payload: %s", string(rawGet))
	}

	bundleResp := callTool("artifact_get_bundle", map[string]any{"id": "q3-dash", "version": 1})
	rawBundle, _ := json.Marshal(bundleResp)
	if len(rawBundle) < 250_000 {
		t.Fatalf("expected full bundle from artifact_get_bundle, got %d bytes", len(rawBundle))
	}

	srcResp := callTool("artifact_set_sources", map[string]any{
		"id": "q3-dash",
		"sources": []map[string]any{
			{"name": "Q3 Pricing Model", "artifact_id": "q3-model"},
		},
		"calculations": []map[string]any{
			{
				"name": "Quarterly cost by item",
				"preview_rows": [][]any{
					{"Cloud Infrastructure", 28500, "35.3%"},
					{"Model Inference", 18600, "23.0%"},
				},
			},
		},
	})
	rawSrc, _ := json.Marshal(srcResp)
	if len(rawSrc) > 15_000 {
		t.Fatalf("artifact_set_sources should stay compact (<15KB), got %d bytes", len(rawSrc))
	}
	a, err := st.Get("q3-dash")
	if err != nil {
		t.Fatalf("st.Get: %v", err)
	}
	if len(a.Sources) != 1 || a.Sources[0].Group != "file" || a.Sources[0].UpdatedAt.IsZero() {
		t.Fatalf("expected normalized source metadata, got %+v", a.Sources)
	}
	if len(a.Calculations) != 1 || a.Calculations[0].Rows != 2 || a.Calculations[0].PreviewRows[0][1] != "28500" {
		t.Fatalf("expected rows=2 and preserved numeric cell '28500', got %+v", a.Calculations)
	}
}
