package server

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"chartes/internal/office"
	"chartes/internal/store"
	csync "chartes/internal/sync"
)

func TestOrgContextBrandKitScopedACLsGraphAndMCP(t *testing.T) {
	t.Setenv("CHARTES_TRUST_PROXY_HEADERS", "true")
	dataDir := t.TempDir()
	mirrorDir := t.TempDir()
	st, err := store.New(dataDir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	exp := csync.NewExporter(csync.Config{LocalMirrorDir: mirrorDir})
	srv := New(st, exp, "admin-tok", "http://127.0.0.1:4200")

	reqJSON := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	adminHdr := map[string]string{"X-Artifacts-Token": "admin-tok"}

	// 1. Update Company Brand Kit & verify persistence + OOXML export cascade
	rec := reqJSON(http.MethodPut, "/api/brand-kit", `{
		"company_name": "Acme Robotics",
		"primary": "#0F4C81",
		"secondary": "#0B1F3A",
		"accent": "#22C55E",
		"chart_colors": ["#0F4C81","#22C55E","#F59E0B","#6366F1"],
		"heading_font": "Newsreader",
		"body_font": "Inter",
		"footer": "Confidential — Acme Robotics"
	}`, adminHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Acme Robotics") {
		t.Fatalf("PUT /api/brand-kit failed: %d %s", rec.Code, rec.Body.String())
	}

	// Verify Brand Kit cascades into .pptx, .docx, and .xlsx exports
	bt := srv.org.Brand().OfficeTheme()
	pptxBytes, err := office.BuildPPTXWithBrand("# Q3 Plan\n- Expand Enterprise\n---\n# Targets\n- $10M ARR", bt)
	if err != nil {
		t.Fatalf("BuildPPTXWithBrand: %v", err)
	}
	pptxMap := readZipFiles(t, pptxBytes)
	if !strings.Contains(pptxMap["ppt/slides/slide1.xml"], "0B1F3A") || !strings.Contains(pptxMap["ppt/slides/slide1.xml"], "Confidential — Acme Robotics") {
		t.Fatalf("pptx missing brand secondary color or footer: %s", pptxMap["ppt/slides/slide1.xml"])
	}
	docxBytes, err := office.BuildDOCXWithBrand("Strategy", "# Executive Summary\nGrow ARR.", bt)
	if err != nil {
		t.Fatalf("BuildDOCXWithBrand: %v", err)
	}
	docxMap := readZipFiles(t, docxBytes)
	if !strings.Contains(docxMap["word/document.xml"], "0F4C81") || !strings.Contains(docxMap["word/document.xml"], "Confidential — Acme Robotics") {
		t.Fatalf("docx missing brand primary color or footer: %s", docxMap["word/document.xml"])
	}
	xlsxBytes, err := office.BuildXLSXWithBrand(`{"sheets":[{"name":"P&L","columns":["Line","Amount"],"rows":[["Revenue",1000]]}]}`, bt)
	if err != nil {
		t.Fatalf("BuildXLSXWithBrand: %v", err)
	}
	xlsxMap := readZipFiles(t, xlsxBytes)
	if !strings.Contains(xlsxMap["xl/styles.xml"], "FF0F4C81") {
		t.Fatalf("xlsx missing brand primary header fill: %s", xlsxMap["xl/styles.xml"])
	}

	// 2. Create two Spaces: org-wide "General" and Entra/Google-restricted "Finance" bound to local_mirror
	rec = reqJSON(http.MethodPost, "/api/spaces", `{
		"name": "Finance",
		"description": "Confidential revenue and board models",
		"visibility": "restricted",
		"allowed_groups": ["finance@acme.com", "grp-exec"],
		"allowed_users": ["cfo@acme.com"],
		"drive_provider": "local_mirror",
		"drive_folder": "finance-drive"
	}`, adminHdr)
	if rec.Code != 201 {
		t.Fatalf("POST /api/spaces Finance failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = reqJSON(http.MethodPost, "/api/spaces", `{"name":"Public Ops","visibility":"org"}`, adminHdr)
	if rec.Code != 201 {
		t.Fatalf("POST /api/spaces Public Ops failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Create a Certified Finance model + a derived Finance deck (via Remix) + a Public Ops SOP
	rec = reqJSON(http.MethodPost, "/api/artifacts", `{
		"id": "fin-q3-model",
		"title": "Q3 Financial Model",
		"type": "sheet",
		"folder": "Finance",
		"content": "{\"sheets\":[{\"name\":\"Summary\",\"columns\":[\"Item\",\"USD\"],\"rows\":[[\"ARR\",4200000]]}]}"
	}`, adminHdr)
	if rec.Code != 201 {
		t.Fatalf("create fin-q3-model: %d %s", rec.Code, rec.Body.String())
	}
	rec = reqJSON(http.MethodPost, "/api/artifacts/fin-q3-model/certify", `{"version":1,"note":"Board approved Q3 baseline"}`, adminHdr)
	if rec.Code != 200 {
		t.Fatalf("certify fin-q3-model: %d %s", rec.Code, rec.Body.String())
	}
	// Remix creates a linked child artifact in Finance space
	rec = reqJSON(http.MethodPost, "/api/artifacts/fin-q3-model/remix", `{}`, adminHdr)
	if rec.Code != 201 {
		t.Fatalf("remix fin-q3-model: %d %s", rec.Code, rec.Body.String())
	}
	var remixOut struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &remixOut)
	if remixOut.Artifact.ID == "" {
		t.Fatalf("missing remix artifact id")
	}

	rec = reqJSON(http.MethodPost, "/api/artifacts", `{
		"id": "ops-runbook",
		"title": "Incident Response SOP",
		"type": "doc",
		"folder": "Public Ops",
		"content": "# Incident Response SOP\n\nFollow steps."
	}`, adminHdr)
	if rec.Code != 201 {
		t.Fatalf("create ops-runbook: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Scoped ACL enforcement: Sales rep CANNOT see Finance artifacts anywhere (REST, Explore, Graph, Pack, MCP!)
	salesHdr := map[string]string{
		"X-Artifacts-Token":  "admin-tok",
		"X-Forwarded-Email":  "rep@acme.com",
		"X-Forwarded-Groups": "sales@acme.com",
	}
	if r := reqJSON(http.MethodGet, "/api/artifacts/fin-q3-model", "", salesHdr); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for sales rep on restricted Finance artifact, got %d", r.Code)
	}
	if r := reqJSON(http.MethodGet, "/api/artifacts", "", salesHdr); strings.Contains(r.Body.String(), "fin-q3-model") || !strings.Contains(r.Body.String(), "ops-runbook") {
		t.Fatalf("sales rep artifact list leaked Finance or hid Public Ops: %s", r.Body.String())
	}
	if r := reqJSON(http.MethodGet, "/api/explore", "", salesHdr); strings.Contains(r.Body.String(), "fin-q3-model") {
		t.Fatalf("sales rep /api/explore leaked Finance artifact: %s", r.Body.String())
	}
	if r := reqJSON(http.MethodGet, "/api/context/pack?q=Q3", "", salesHdr); strings.Contains(r.Body.String(), "fin-q3-model") {
		t.Fatalf("sales rep /api/context/pack leaked Finance artifact: %s", r.Body.String())
	}

	// MCP org_explore & artifact_get as Sales rep MUST ALSO enforce Entra/Google ACL!
	mcpCall := func(tool string, args map[string]any, hdrs map[string]string) string {
		p, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args},
		})
		return reqJSON(http.MethodPost, "/mcp", string(p), hdrs).Body.String()
	}
	if s := mcpCall("org_explore", map[string]any{}, salesHdr); strings.Contains(s, "fin-q3-model") {
		t.Fatalf("MCP org_explore leaked Finance to sales rep: %s", s)
	}
	if s := mcpCall("artifact_get", map[string]any{"id": "fin-q3-model"}, salesHdr); !strings.Contains(s, "forbidden") {
		t.Fatalf("MCP artifact_get allowed sales rep to read Finance: %s", s)
	}

	// 5. Finance group member CAN see Finance in Explore, Context Graph, Context Pack, and MCP!
	finHdr := map[string]string{
		"X-Artifacts-Token":  "admin-tok",
		"X-Forwarded-Email":  "analyst@acme.com",
		"X-Forwarded-Groups": "finance@acme.com",
	}
	if r := reqJSON(http.MethodGet, "/api/artifacts/fin-q3-model", "", finHdr); r.Code != 200 {
		t.Fatalf("finance analyst denied access to Finance artifact: %d %s", r.Code, r.Body.String())
	}
	if r := reqJSON(http.MethodGet, "/api/explore", "", finHdr); r.Code != 200 || !strings.Contains(r.Body.String(), `"artifact_count":2`) || !strings.Contains(r.Body.String(), `"artifact_count":1`) {
		t.Fatalf("finance /api/explore missing accurate per-space counts: %d %s", r.Code, r.Body.String())
	}
	if r := reqJSON(http.MethodGet, "/api/context/graph", "", finHdr); !strings.Contains(r.Body.String(), "fin-q3-model") || !strings.Contains(r.Body.String(), remixOut.Artifact.ID) {
		t.Fatalf("context graph missing remix edge: %s", r.Body.String())
	}
	if s := mcpCall("org_context_pack", map[string]any{"query": "Q3", "space": "finance"}, finHdr); !strings.Contains(s, "Acme Robotics") || !strings.Contains(s, "fin-q3-model") {
		t.Fatalf("MCP org_context_pack missing brand kit or certified model: %s", s)
	}
	if s := mcpCall("artifact_lineage", map[string]any{"id": "fin-q3-model"}, finHdr); !strings.Contains(s, remixOut.Artifact.ID) {
		t.Fatalf("MCP artifact_lineage missing downstream remix: %s", s)
	}

	// 6. Upstream change staleness propagation + Drive webhook + Portable .workspace.json sidecar sync!
	rec = reqJSON(http.MethodPut, "/api/artifacts/fin-q3-model", `{"content":"{\"sheets\":[{\"name\":\"Summary\",\"columns\":[\"Item\",\"USD\"],\"rows\":[[\"ARR\",4500000]]}]}","summary":"Updated Q3 ARR"}`, adminHdr)
	if rec.Code != 200 {
		t.Fatalf("update fin-q3-model: %d %s", rec.Code, rec.Body.String())
	}
	// Downstream remix must now be marked stale automatically!
	remixed, err := st.Get(remixOut.Artifact.ID)
	if err != nil || remixed.Refresh == nil || !remixed.Refresh.Stale {
		t.Fatalf("expected downstream remix to be marked stale after parent update: %+v", remixed.Refresh)
	}

	// Sync fin-q3-model using Space's inherited Drive binding (empty target/folder -> local_mirror/finance-drive) + verify .workspace.json sidecar!
	rec = reqJSON(http.MethodPost, "/api/artifacts/fin-q3-model/sync", `{"format":"xlsx"}`, adminHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"sidecar_synced":true`) {
		t.Fatalf("sync with space drive binding + sidecar failed: %d %s", rec.Code, rec.Body.String())
	}
	sidecarPath := filepath.Join(mirrorDir, "finance-drive", "fin-q3-model.workspace.json")
	sb, err := os.ReadFile(sidecarPath)
	if err != nil || !strings.Contains(string(sb), "chartes/v1") || !strings.Contains(string(sb), "Acme Robotics") {
		t.Fatalf("sidecar file missing or invalid at %s: err=%v body=%s", sidecarPath, err, string(sb))
	}

	// Drive change webhook marks space artifacts stale
	rec = reqJSON(http.MethodPost, "/api/spaces/finance/webhook", `{"provider":"SharePoint","filename":"Q3 Financial Model.xlsx"}`, adminHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("space webhook failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBrandKitWebsiteAndUploadExtraction(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	srv := New(st, nil, "admin-tok", "http://127.0.0.1:4200")
	adminHdr := map[string]string{"X-Artifacts-Token": "admin-tok", "Content-Type": "application/json"}
	call := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		for k, v := range adminHdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Production SSRF guard MUST block loopback and private LAN addresses
	for _, blocked := range []string{"http://127.0.0.1:4200/", "http://192.168.1.1/", "http://169.254.169.254/latest/meta-data/"} {
		rec := call("/api/brand-kit/extract-url", `{"url":"`+blocked+`"}`)
		if rec.Code == 200 {
			t.Fatalf("SSRF guard failed to block %s: %s", blocked, rec.Body.String())
		}
	}

	// 2. Mock company website extraction (with test-only client override)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" fill="#635BFF"/><circle cx="16" cy="16" r="8" fill="#00D4B6"/></svg>`))
		case "/styles.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`:root{--brand-primary:#635BFF;--brand-accent:#00D4B6;--bg-dark:#0A2540;} body{font-family:"Plus Jakarta Sans",Inter,sans-serif;}`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><html><head>
				<title>Nimbus Pay | Global Payments</title>
				<meta property="og:site_name" content="Nimbus Pay">
				<meta name="theme-color" content="#635BFF">
				<link rel="icon" type="image/svg+xml" href="/logo.svg">
				<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Plus+Jakarta+Sans:wght@500;700&family=Inter:wght@400;600">
				<link rel="stylesheet" href="/styles.css">
			</head><body><h1>Nimbus Pay</h1></body></html>`))
		}
	}))
	defer site.Close()
	srv.brandClient = site.Client()

	rec := call("/api/brand-kit/extract-url", `{"url":"`+site.URL+`","apply":true}`)
	if rec.Code != 200 {
		t.Fatalf("extract-url failed: %d %s", rec.Code, rec.Body.String())
	}
	b := rec.Body.String()
	for _, want := range []string{"Nimbus Pay", "#635BFF", "data:image/svg+xml;base64,", "Plus Jakarta Sans", "Confidential — Nimbus Pay"} {
		if !strings.Contains(b, want) {
			t.Fatalf("extract-url missing %q in response: %s", want, b)
		}
	}

	// 3. PNG logo upload -> dominant color sampling + embedded data URL
	img := image.NewRGBA(image.Rect(0, 0, 48, 48))
	navy := color.RGBA{R: 0x0F, G: 0x4C, B: 0x81, A: 0xFF}
	emerald := color.RGBA{R: 0x10, G: 0xB9, B: 0x81, A: 0xFF}
	for y := 0; y < 48; y++ {
		for x := 0; x < 48; x++ {
			if x < 34 {
				img.Set(x, y, navy)
			} else {
				img.Set(x, y, emerald)
			}
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	payload, _ := json.Marshal(map[string]any{
		"filename":     "acme-logo.png",
		"content_type": "image/png",
		"data_base64":  base64.StdEncoding.EncodeToString(pngBuf.Bytes()),
	})
	rec = call("/api/brand-kit/extract-file", string(payload))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "data:image/png;base64,") || !strings.Contains(rec.Body.String(), "#0F4C81") {
		t.Fatalf("PNG logo extraction failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Brand Guide Markdown upload -> company, colors, fonts, footer, voice
	mdGuide := "Company: Northstar Cloud\nPrimary: #C2410C\nAccent: #0284C7\nTypography: Montserrat and Inter\nFooter: Internal — Northstar Cloud\nVoice: Direct, data-driven, zero hype."
	guidePayload, _ := json.Marshal(map[string]any{
		"filename": "brand-guidelines.md",
		"content":  mdGuide,
	})
	rec = call("/api/brand-kit/extract-file", string(guidePayload))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Northstar Cloud") || !strings.Contains(rec.Body.String(), "#C2410C") || !strings.Contains(rec.Body.String(), "Montserrat") {
		t.Fatalf("brand guide upload failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Minimal monochrome site (0 vibrant colors) must never panic and falls back cleanly
	monoSite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Plain Co</title></head><body>Hello</body></html>`))
	}))
	defer monoSite.Close()
	srv.brandClient = monoSite.Client()
	rec = call("/api/brand-kit/extract-url", `{"url":"`+monoSite.URL+`"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Plain Co") {
		t.Fatalf("monochrome site extraction failed: %d %s", rec.Code, rec.Body.String())
	}
}

func readZipFiles(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(b)
	}
	return out
}
