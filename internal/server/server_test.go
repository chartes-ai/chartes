package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"chartes/internal/mcp"
	"chartes/internal/store"
	csync "chartes/internal/sync"
)

func readZipMap(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestArtifactsLifecycleOOXMLSyncAndMCP(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}

	// Mock SharePoint Graph & Google Drive servers
	var gotSPAuth string
	var gotSPPaths []string
	spMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSPAuth = r.Header.Get("Authorization")
		gotSPPaths = append(gotSPPaths, r.URL.Path)
		_, _ = w.Write([]byte(`{"id":"sp-123","webUrl":"https://contoso.sharepoint.com/sites/ai/Shared%20Documents/model.xlsx"}`))
	}))
	defer spMock.Close()

	var gotGDAuth string
	gdMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotGDAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"id":"gd-456","webViewLink":"https://docs.google.com/spreadsheets/d/gd-456/edit"}`))
	}))
	defer gdMock.Close()

	exp := csync.NewExporter(csync.Config{
		SharePointDriveID: "drive-abc",
		SharePointFolder:  "AI-Artifacts",
		GraphBaseURL:      spMock.URL,
		GDriveFolderID:    "folder-xyz",
		GDriveBaseURL:     gdMock.URL,
	})

	srv := New(st, exp, "art-secret", "http://localhost:4200")
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. UI & Health open
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>Chartes</title>") {
		t.Fatalf("GET / failed: %d", rec.Code)
	}

	// 2. Write without token -> 401
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/artifacts", strings.NewReader(`{"title":"T","type":"doc","content":"hi"}`)))
	if rec.Code != 401 {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// 3. Create sheet with real formula via Streamable HTTP MCP (/mcp)
	sheetContent := `{"sheets":[{"name":"Budget","columns":["Item","Cost"],"rows":[["GPU",1200],["PSU",300],["Total","=SUM(B2:B3)"]]}]}`
	mcpCreate, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "artifact_create",
			"arguments": map[string]any{
				"title":   "Q1 Budget",
				"type":    "sheet",
				"content": sheetContent,
				"author":  "claude-code",
			},
		},
	})
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(mcpCreate))
	req.Header.Set("Authorization", "Bearer art-secret")
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "q1-budget") {
		t.Fatalf("MCP create failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Verify compiled OOXML .xlsx preserves real Excel <f>SUM(B2:B3)</f>
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/export/q1-budget.xlsx", nil))
	if rec.Code != 200 {
		t.Fatalf("export xlsx failed: %d %s", rec.Code, rec.Body.String())
	}
	zfiles := readZipMap(t, rec.Body.Bytes())
	if !strings.Contains(zfiles["xl/worksheets/sheet1.xml"], "<f>SUM(B2:B3)</f>") {
		t.Fatalf("missing Excel formula in sheet1.xml: %s", zfiles["xl/worksheets/sheet1.xml"])
	}

	// 5. Create doc + slides and verify .docx and .pptx OOXML exports
	_, err = st.Create(store.CreateInput{Title: "Spec Doc", Type: store.TypeDoc, Content: "# Architecture\n\n- Zero vendor lock-in\n- Runs on SharePoint\n"})
	if err != nil {
		t.Fatalf("create doc: %v", err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/export/spec-doc.docx", nil))
	if rec.Code != 200 {
		t.Fatalf("export docx failed: %d", rec.Code)
	}
	df := readZipMap(t, rec.Body.Bytes())
	if !strings.Contains(df["word/document.xml"], "Zero vendor lock-in") {
		t.Fatalf("missing doc text in word/document.xml")
	}

	_, err = st.Create(store.CreateInput{Title: "Pitch Deck", Type: store.TypeSlides, Content: "# Slide One\n- Bullet A\n---\n# Slide Two\n- Bullet B\n"})
	if err != nil {
		t.Fatalf("create slides: %v", err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/export/pitch-deck.pptx", nil))
	if rec.Code != 200 {
		t.Fatalf("export pptx failed: %d", rec.Code)
	}
	pf := readZipMap(t, rec.Body.Bytes())
	if !strings.Contains(pf["ppt/slides/slide1.xml"], "Slide One") || !strings.Contains(pf["ppt/slides/slide2.xml"], "Slide Two") {
		t.Fatalf("missing slide XML content")
	}

	// 6. Human edit v2 + diff + comment + revert
	_, err = st.Update("spec-doc", store.UpdateInput{Content: "# Architecture\n\n- Zero vendor lock-in\n- Runs on SharePoint & Drive\n", Author: "human"})
	if err != nil {
		t.Fatalf("update doc: %v", err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/artifacts/spec-doc/diff?from=1&to=2", nil))
	var diffResp struct {
		OK   bool   `json:"ok"`
		Diff string `json:"diff"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &diffResp) != nil || !strings.Contains(diffResp.Diff, "+- Runs on SharePoint & Drive") {
		t.Fatalf("unexpected diff: %d %s", rec.Code, rec.Body.String())
	}

	// 7. SharePoint OBO sync + Google Drive sync
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/artifacts/q1-budget/sync", strings.NewReader(`{"target":"sharepoint","format":"xlsx"}`))
	req.Header.Set("X-Artifacts-Token", "art-secret")
	req.Header.Set("X-Upstream-Bearer", "user-obo-jwt")
	srv.ServeHTTP(rec, req)
	spJoined := strings.Join(gotSPPaths, ",")
	if rec.Code != 200 || gotSPAuth != "Bearer user-obo-jwt" || !strings.Contains(spJoined, "/drives/drive-abc/root:/AI-Artifacts/q1-budget-v1.xlsx:/content") || !strings.Contains(spJoined, "q1-budget.workspace.json") {
		t.Fatalf("sharepoint sync failed: code=%d auth=%q paths=%v body=%s", rec.Code, gotSPAuth, gotSPPaths, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/artifacts/q1-budget/sync", strings.NewReader(`{"target":"gdrive","format":"xlsx","convert_native":true}`))
	req.Header.Set("X-Artifacts-Token", "art-secret")
	req.Header.Set("X-Upstream-Bearer", "user-google-jwt")
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 || gotGDAuth != "Bearer user-google-jwt" || !strings.Contains(rec.Body.String(), "docs.google.com/spreadsheets") {
		t.Fatalf("gdrive sync failed: code=%d auth=%q body=%s", rec.Code, gotGDAuth, rec.Body.String())
	}

	// 8. Stdio MCP proxy round-trip + SEP-1865 MCP Apps capabilities, ui:// resources & window.storage
	var out bytes.Buffer
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"ui://chartes/canvas"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"artifact_storage_set","arguments":{"id":"q1-budget","key":"scenario","value":"aggressive"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"artifact_storage_get","arguments":{"id":"q1-budget","key":"scenario"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"artifact_list","arguments":{}}}`,
	}, "\n") + "\n"
	if err := mcp.ServeStdioProxy(context.Background(), ts.URL, "art-secret", strings.NewReader(in), &out); err != nil {
		t.Fatalf("ServeStdioProxy: %v", err)
	}
	s := out.String()
	for _, want := range []string{
		"io.modelcontextprotocol/ui",
		"ui://chartes/canvas",
		"text/html;profile=mcp-app",
		"ui/initialize",
		"aggressive",
		"q1-budget",
		"artifact_export",
		"structuredContent",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in MCP Apps output: %s", want, s)
		}
	}
}

func TestContrastGuardInjectedAcrossSurfaces(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, csync.NewExporter(csync.Config{}), "tok", "http://127.0.0.1:4200")

	// Create an HTML app with hardcoded light-mode classes to verify standalone /app/{id} injects contrast guard.
	body := `{"title":"Light Dashboard","type":"html","content":"<!doctype html><html><head><title>Light</title></head><body><div style=\"background:#fafafa;color:#171717\"><h1>Revenue</h1></div></body></html>"}`
	req := httptest.NewRequest(http.MethodPost, "/api/artifacts", strings.NewReader(body))
	req.Header.Set("X-Artifacts-Token", "tok")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 && rec.Code != 201 {
		t.Fatalf("create html artifact: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("decode created artifact: %v body=%s", err, rec.Body.String())
	}

	// 1. Workspace Canvas (/)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "chartes-cguard") {
		t.Fatalf("workspace canvas missing contrast guard: code=%d", rec.Code)
	}

	// 2. Standalone App (/app/{id})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/"+created.Artifact.ID, nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "chartes-cguard") {
		t.Fatalf("standalone app missing contrast guard: code=%d", rec.Code)
	}
}

func TestSeedDemoIfEmpty(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "demo-tok", "http://localhost:4200")
	srv.SeedDemoIfEmpty()
	if got := len(st.List("")); got != 6 {
		t.Fatalf("expected 6 seeded demo artifacts, got %d", got)
	}
	// Idempotent: calling again must not duplicate or overwrite
	srv.SeedDemoIfEmpty()
	if got := len(st.List("")); got != 6 {
		t.Fatalf("expected idempotent 6 artifacts, got %d", got)
	}
}
