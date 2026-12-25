package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"chartes/internal/ai"
	"chartes/internal/builder"
	"chartes/internal/mcp"
	"chartes/internal/office"
	"chartes/internal/store"
	csync "chartes/internal/sync"
	"chartes/internal/ui"
)

type Server struct {
	store     *store.Store
	exporter  *csync.Exporter
	builder   *builder.Builder
	ai        *ai.Client
	oauth     *mcp.OAuthServer
	token     string
	publicURL string
	startedAt  time.Time
	refreshCh  chan string
	aiLimiter  aiRateLimiter
	backendMu   sync.Mutex
	connectors  *ConnectorStore
	tenants     *TenantManager
	org         *OrgManager
	rbac        *RBACManager
	oidc         *OIDCJWKSVerifier
	brandClient  *http.Client // optional test override; production uses SSRF-safe client
	demoReadOnly bool
	version      string
	commit       string
	pubAuto      bool // no PUBLIC_URL configured: links for a request follow the address it came in on
}

// SetBuildInfo records the running version (and optional build commit) so the
// UI, /health, /api/config and MCP initialize all report the same value.
func (s *Server) SetBuildInfo(version, commit string) {
	if s == nil {
		return
	}
	s.version = strings.TrimSpace(version)
	s.commit = strings.TrimSpace(commit)
	mcp.ServerVersion = s.Version()
}

func (s *Server) Version() string {
	if s == nil || s.version == "" {
		return "dev"
	}
	return s.version
}

// SetPublicURLAuto marks the public URL as a default rather than configured.
// The Connect dialog and the OAuth discovery documents then use the host the
// request arrived on, so a server reached on another port or from another
// machine does not hand out localhost links.
func (s *Server) SetPublicURLAuto(v bool) {
	if s == nil {
		return
	}
	s.pubAuto = v
	if s.oauth != nil {
		s.oauth.SetBaseURLFromRequest(v)
	}
}

func (s *Server) baseURL(r *http.Request) string {
	if s.pubAuto && r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return s.publicURL
}

// PrivateMode reports whether every view and export needs a signed-in caller
// (CHARTES_PRIVATE_MODE=true or the Private mode policy switch).
func (s *Server) PrivateMode() bool {
	if s == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_PRIVATE_MODE")), "true") {
		return true
	}
	return s.rbac != nil && s.rbac.Policy().RequireAuth
}

// TokenSet reports whether the server was started with an access token.
func (s *Server) TokenSet() bool {
	return s != nil && s.token != ""
}

// badKeyPresented reports whether the request carries a ka_live_ API key that
// is unknown, revoked or expired. Such a request is never treated as the open
// anonymous caller, even on a server without an access token.
func (s *Server) badKeyPresented(r *http.Request) bool {
	tok := s.extractBearerOrHeaderToken(r)
	if s.rbac == nil || !strings.HasPrefix(tok, "ka_live_") {
		return false
	}
	_, ok := s.rbac.ValidateKey(tok)
	return !ok
}

// mcpCredentialRejected reports whether an MCP client sent a credential that
// can only be a mistake: a placeholder copied from the Connect dialog or the
// docs without the key filled in (for example "<your-api-key>"). On a server
// without an access token the request would otherwise succeed as the open
// caller and hide the mistake. Unknown, revoked and expired ka_live_ keys are
// refused by tokenOK. Any other bearer on a server without an access token is
// ignored, as it always was, so clients that insist on sending some key keep
// working.
func (s *Server) mcpCredentialRejected(r *http.Request) bool {
	tok := s.extractBearerOrHeaderToken(r)
	return len(tok) > 2 && strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">")
}

// privateLocked reports whether this request is shut out by Private mode: the
// workspace API answers it with 401 until it carries a credential. The UI
// reads it from /api/config to show a sign-in prompt instead of an empty
// workspace.
func (s *Server) privateLocked(r *http.Request) bool {
	return s.PrivateMode() && !s.tokenOK(r) && s.requestUser(r) == ""
}

// SetDemoReadOnly switches the server into public read-only demo mode where
// anonymous visitors can browse, interact, and export deliverables while all
// mutating API/MCP/admin writes are rejected unless the master admin token is presented.
func (s *Server) SetDemoReadOnly(v bool) {
	if s != nil {
		s.demoReadOnly = v
	}
}

func (s *Server) DemoReadOnly() bool {
	return s != nil && s.demoReadOnly
}

func (s *Server) isMasterAdminToken(r *http.Request) bool {
	if s == nil || s.token == "" {
		return false
	}
	tok := s.extractBearerOrHeaderToken(r)
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1
}

func (s *Server) demoReadOnlyBlocked(r *http.Request) bool {
	if s == nil || !s.demoReadOnly {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return false
	}
	if r.URL.Path == "/api/auth/logout" {
		return false
	}
	if s.isMasterAdminToken(r) {
		return false
	}
	return true
}

type ctxCallerKey struct{}

func callerFromCtx(ctx context.Context) CallerIdentity {
	if c, ok := ctx.Value(ctxCallerKey{}).(CallerIdentity); ok {
		return c
	}
	return CallerIdentity{Role: RoleOwner, IsAdmin: true, Via: "mcp-stdio"}
}

func New(st *store.Store, exp *csync.Exporter, token, publicURL string) *Server {
	if exp == nil {
		exp = csync.NewExporter(csync.Config{})
	}
	aiCli := ai.New(ai.LoadConfig())
	tok := strings.TrimSpace(token)
	pub := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	oauthPath := ""
	var connStore *ConnectorStore
	dataDir := ""
	if st != nil && st.DataDir() != "" {
		dataDir = st.DataDir()
		oauthPath = filepath.Join(dataDir, ".oauth.json")
		exp.SetOAuth(csync.NewStorageOAuth(dataDir, pub))
		connStore = NewConnectorStore(dataDir)
	}
	rbacMgr := NewRBACManager(dataDir)
	oauthSrv := mcp.NewOAuthServer(pub, tok, aiCli.BrandName(), aiCli.BrandAccent(), oauthPath)
	if sso := rbacMgr.SSO(); sso.ExternalAuthServerURL != "" || (sso.Enabled && sso.IssuerURL != "") {
		ext := sso.ExternalAuthServerURL
		if ext == "" {
			ext = sso.IssuerURL
		}
		oauthSrv.SetExternalAuthServer(ext)
	}
	srv := &Server{
		store:      st,
		exporter:   exp,
		builder:    builder.New(""),
		ai:         aiCli,
		oauth:      oauthSrv,
		token:      tok,
		publicURL:  pub,
		startedAt:  time.Now(),
		refreshCh:  make(chan string, 32),
		connectors: connStore,
		tenants:    NewTenantManager(st, tok),
		org:        NewOrgManager(dataDir, aiCli.BrandName(), aiCli.BrandAccent(), st),
		rbac:       rbacMgr,
		oidc:       NewOIDCJWKSVerifier(),
	}
	// Private mode on a server without an access token: the sign-in page must
	// not approve a connection with no code at all.
	oauthSrv.SetCodeRequired(srv.PrivateMode)
	return srv
}

func (s *Server) trustProxyHeaders(r *http.Request) bool {
	return s.matchesProxyTrust(r)
}

// requestUser extracts the authenticated user identity from the signed session cookie
// or (when behind a trusted reverse proxy / MCP gateway) standard Entra ID / Cloudflare / Tailscale / oauth2-proxy headers.
func (s *Server) requestUser(r *http.Request) string {
	if s.trustProxyHeaders(r) {
		hdrs := []string{
			"X-Forwarded-Preferred-Username",
			"X-Forwarded-Email",
			"X-Auth-Request-Email",
			"Cf-Access-Authenticated-User-Email",
			"Tailscale-User-Login",
			"X-Forwarded-User",
			"X-Auth-Request-User",
			"Remote-User",
		}
		if s.rbac != nil {
			if custom := s.rbac.SSO().EmailHeader; custom != "" {
				hdrs = append([]string{custom}, hdrs...)
			}
		}
		for _, h := range hdrs {
			if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
				return v
			}
		}
	}
	if email := s.sessionEmail(r); email != "" {
		return email
	}
	return ""
}

// upstreamToken extracts the caller's delegated OBO / OAuth bearer token for
// OneDrive, SharePoint, or Google Drive publishing.
func (s *Server) upstreamToken(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Upstream-Bearer")); v != "" {
		return v
	}
	if s.trustProxyHeaders(r) {
		for _, h := range []string{
			"X-Forwarded-Access-Token",
			"X-Auth-Request-Access-Token",
		} {
			if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
				return v
			}
		}
	}
	return ""
}

func (s *Server) sameOriginBrowser(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "same-origin") {
		return true
	}
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if host == "" {
		return false
	}
	for _, hdr := range []string{r.Header.Get("Origin"), r.Header.Get("Referer")} {
		h := strings.ToLower(strings.TrimSpace(hdr))
		if strings.HasPrefix(h, "http://"+host) || strings.HasPrefix(h, "https://"+host) {
			rest := h[strings.Index(h, "://")+3+len(host):]
			if rest == "" || strings.HasPrefix(rest, "/") {
				return true
			}
		}
	}
	return false
}

func (s *Server) tokenOK(r *http.Request) bool {
	if s.token == "" && !s.PrivateMode() {
		return !s.badKeyPresented(r)
	}
	if s.ai != nil && s.ai.BrowserWrites() && s.sameOriginBrowser(r) {
		return true
	}
	if s.sessionEmail(r) != "" {
		return true
	}
	tok := s.extractBearerOrHeaderToken(r)
	if tok != "" {
		if s.rbac != nil && strings.HasPrefix(tok, "ka_live_") {
			if _, ok := s.rbac.ValidateKey(tok); ok {
				return true
			}
		}
		if s.rbac != nil && s.oidc != nil && strings.Count(tok, ".") == 2 {
			sso := s.rbac.SSO()
			if sso.Enabled && (sso.IssuerURL != "" || sso.JWKSURL != "") {
				if claims, err := s.oidc.VerifyBearer(r.Context(), sso, tok); err == nil && claims.Email != "" {
					_, disabled, _ := s.rbac.ResolveEffectiveRole(claims.Email, claims.Groups, RoleEditor)
					if !disabled {
						return true
					}
				}
			}
		}
		if s.oauth != nil && s.oauth.ValidateToken(tok) {
			return true
		}
		if s.token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1 {
			return true
		}
	}
	// Trusted reverse proxy / MCP gateway presenting authenticated SSO user
	if s.trustProxyHeaders(r) && s.requestUser(r) != "" {
		if s.rbac != nil {
			if u, ok := s.rbac.GetUser(s.requestUser(r)); ok && u.Disabled {
				return false
			}
		}
		return true
	}
	return false
}

func (s *Server) privateModeBlocked(r *http.Request) bool {
	if !s.PrivateMode() {
		return false
	}
	p := r.URL.Path
	// Always allow health, explicit public share pages, OAuth/MCP discovery, and auth endpoints
	if p == "/health" || p == "/api/config" || p == "/api/auth/magic-link" || p == "/api/auth/verify" || p == "/api/auth/me" || p == "/api/auth/logout" ||
		strings.HasPrefix(p, "/.well-known/") || strings.HasPrefix(p, "/oauth/") || strings.HasPrefix(p, "/s/") {
		return false
	}
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/export/") || strings.HasPrefix(p, "/preview/") {
		return !s.tokenOK(r) && s.requestUser(r) == ""
	}
	return false
}

func (s *Server) applySecurityHeaders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	p := r.URL.Path
	if !strings.HasPrefix(p, "/embed/") && !strings.HasPrefix(p, "/w/") {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	}
	if strings.HasPrefix(strings.ToLower(s.publicURL), "https://") {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
	// Restrict CORS: allow MCP/OAuth/Widget endpoints or explicit CHARTES_CORS_ORIGIN
	corsOrigin := strings.TrimSpace(os.Getenv("CHARTES_CORS_ORIGIN"))
	if p == "/mcp" || strings.HasPrefix(p, "/oauth/") || strings.HasPrefix(p, "/.well-known/") || (strings.HasPrefix(p, "/api/artifacts/") && strings.HasSuffix(p, "/widget")) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else if corsOrigin != "" {
		w.Header().Set("Access-Control-Allow-Origin", corsOrigin)
		w.Header().Set("Vary", "Origin")
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func defaultExt(t store.ArtifactType) string {
	switch t {
	case store.TypeSheet:
		return "xlsx"
	case store.TypeDoc:
		return "docx"
	case store.TypeSlides:
		return "pptx"
	case store.TypeHTML:
		return "html"
	case store.TypeReact:
		return "html"
	case store.TypeSVG:
		return "svg"
	case store.TypeMermaid:
		return "mmd"
	case store.TypeWhiteboard:
		return "svg"
	case store.Type3D:
		return "json"
	default:
		return "txt"
	}
}

func (s *Server) urlsFor(a *store.Artifact) map[string]string {
	base := s.publicURL
	ext := defaultExt(a.Type)
	out := map[string]string{
		"live":    fmt.Sprintf("%s/a/%s", base, a.ID),
		"share":   fmt.Sprintf("%s/s/%s", base, a.ID),
		"embed":   fmt.Sprintf("%s/embed/%s", base, a.ID),
		"export":  fmt.Sprintf("%s/export/%s.%s", base, a.ID, ext),
		"mcp_uri": fmt.Sprintf("ui://chartes/artifact/%s", a.ID),
	}
	if a.Type == store.TypeReact || a.Type == store.TypeHTML {
		out["app"] = fmt.Sprintf("%s/app/%s", base, a.ID)
	}
	if a.Type == store.TypeReact || a.Type == store.TypeSheet {
		out["widget"] = fmt.Sprintf("%s/w/%s", base, a.ID)
	}
	return out
}

func (s *Server) maybeCompileReact(ctx context.Context, a *store.Artifact) *store.Artifact {
	if a == nil || a.Type != store.TypeReact || s.builder == nil || !s.builder.HasReactStudio() {
		return a
	}
	_, v, err := s.store.GetVersion(a.ID, a.CurrentVersion)
	if err != nil || (strings.TrimSpace(v.Content) == "" && len(v.Files) == 0) {
		return a
	}
	var buildLog []string
	emit := func(stage, detail string) {
		buildLog = append(buildLog, fmt.Sprintf("[%s] %s", stage, detail))
		s.store.PublishEvent(store.Event{
			Kind:       "build.progress",
			ArtifactID: a.ID,
			Version:    v.Number,
			Stage:      stage,
			Detail:     detail,
		})
	}

	curCode := v.Content
	emit("compiling", "Compiling React/TypeScript bundle with Vite…")
	compiled, err := s.builder.CompileReactFiles(ctx, curCode, v.Files)

	// Multi-pass automatic self-healing compiler loop (up to 3 passes)
	const maxRepairPasses = 3
	for pass := 1; err != nil && pass <= maxRepairPasses && s.ai != nil && s.ai.Enabled(); pass++ {
		emit("repairing", fmt.Sprintf("Compile error detected — auto-healing pass %d/%d…", pass, maxRepairPasses))
		fixed, fixErr := s.ai.FixReact(ctx, "", curCode, err.Error())
		if fixErr != nil || strings.TrimSpace(fixed) == "" {
			emit("repair_failed", fmt.Sprintf("Repair pass %d failed: %v", pass, fixErr))
			break
		}
		curCode = fixed
		compiled, err = s.builder.CompileReactFiles(ctx, curCode, v.Files)
		if err == nil && compiled != "" {
			emit("repaired", fmt.Sprintf("Auto-healed cleanly on pass %d/%d", pass, maxRepairPasses))
			break
		}
	}

	if err != nil || compiled == "" {
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		emit("failed", errMsg)
		_ = s.store.SetBuildResult(a.ID, v.Number, "", buildLog, errMsg)
		if updated, gerr := s.store.Get(a.ID); gerr == nil {
			return updated
		}
		return a
	}

	emit("ready", fmt.Sprintf("Bundle ready (%d KB)", len(compiled)/1024))
	if err := s.store.SetBuildResult(a.ID, v.Number, compiled, buildLog, ""); err == nil {
		if updated, gerr := s.store.Get(a.ID); gerr == nil {
			return updated
		}
	}
	return a
}

func (s *Server) compileExport(ctx context.Context, a *store.Artifact, v store.Version, ext string) ([]byte, string, string, error) {
	ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
	if ext == "" {
		ext = defaultExt(a.Type)
	}
	filename := fmt.Sprintf("%s-v%d.%s", a.ID, v.Number, ext)
	brandTheme := office.BrandTheme{}
	if s.org != nil {
		brandTheme = s.org.BrandForFolder(a.Folder).OfficeTheme()
	}
	switch ext {
	case "xlsx":
		b, err := office.BuildXLSXWithBrand(v.Content, brandTheme)
		return b, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", filename, err
	case "docx":
		if s.builder != nil && s.builder.HasOfficeNode() {
			if b, err := s.builder.BuildDOCXNode(ctx, a.Title, v.Content); err == nil && len(b) > 0 {
				return b, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", filename, nil
			}
		}
		b, err := office.BuildDOCXWithBrand(a.Title, v.Content, brandTheme)
		return b, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", filename, err
	case "pptx":
		if s.builder != nil && s.builder.HasOfficeNode() {
			if b, err := s.builder.BuildPPTXNode(ctx, a.Title, v.Content); err == nil && len(b) > 0 {
				return b, "application/vnd.openxmlformats-officedocument.presentationml.presentation", filename, nil
			}
		}
		b, err := office.BuildPPTXTitled(a.Title, v.Content, brandTheme)
		return b, "application/vnd.openxmlformats-officedocument.presentationml.presentation", filename, err
	case "html", "htm":
		raw := v.Content
		if v.CompiledHTML != "" {
			raw = v.CompiledHTML
		}
		// Inject artifact title + saved design properties & offline localStorage persistence
		if strings.Contains(raw, "<title>Chartes Deliverable</title>") && a.Title != "" {
			raw = strings.Replace(raw, "<title>Chartes Deliverable</title>", "<title>"+html.EscapeString(a.Title)+"</title>", 1)
		}
		if strings.Contains(raw, "</head>") {
			propsJSON, _ := json.Marshal(a.Properties)
			shim := fmt.Sprintf(`<script>(function(){try{var st=%s;var aid=%q;window.addEventListener("DOMContentLoaded",function(){window.postMessage({type:"chartes:style",style:st},"*");if(window.parent===window&&window.storage){var p="chartes_app_"+aid+":";var ls=window.localStorage;window.storage={get:async function(k){var v=ls.getItem(p+k);return v===null?null:{key:k,value:v};},set:async function(k,v){ls.setItem(p+k,String(v));return{key:k,value:String(v)};},delete:async function(k){ls.removeItem(p+k);return{key:k,deleted:true};},list:async function(pref){pref=pref||"";var out=[];for(var i=0;i<ls.length;i++){var kk=ls.key(i);if(kk&&kk.indexOf(p+pref)===0)out.push(kk.slice(p.length));}return{keys:out};}};}});}catch(e){}})();</script></head>`, string(propsJSON), a.ID)
			raw = strings.Replace(raw, "</head>", shim, 1)
		}
		return []byte(raw), "text/html; charset=utf-8", filename, nil
	case "svg":
		if a.Type == store.TypeWhiteboard {
			return renderWhiteboardSVG(a.Title, v.Content), "image/svg+xml", filename, nil
		}
		return []byte(v.Content), "image/svg+xml", filename, nil
	case "json":
		return []byte(v.Content), "application/json", filename, nil
	case "csv":
		if a.Type == store.TypeWhiteboard {
			return renderWhiteboardCSV(v.Content), "text/csv; charset=utf-8", filename, nil
		}
		return []byte(v.Content), "text/csv; charset=utf-8", filename, nil
	case "md", "mmd", "tsx", "jsx", "txt":
		return []byte(v.Content), "text/plain; charset=utf-8", filename, nil
	default:
		return nil, "", "", fmt.Errorf("unsupported export format %q", ext)
	}
}

func (s *Server) artifactViewPayload(a *store.Artifact, v store.Version) map[string]any {
	openComments := []store.Comment{}
	for _, c := range a.Comments {
		if !c.Resolved {
			openComments = append(openComments, c)
		}
	}
	vers := make([]map[string]any, 0, len(a.Versions))
	for _, ver := range a.Versions {
		vers = append(vers, map[string]any{
			"number":         ver.Number,
			"author":         ver.Author,
			"summary":        ver.Summary,
			"created_at":     ver.CreatedAt,
			"certified_by":   ver.CertifiedBy,
			"certified_note": ver.CertifiedNote,
			"certified_at":   ver.CertifiedAt,
		})
	}
	hasBackend := v.Files != nil && (strings.TrimSpace(v.Files["server.mjs"]) != "" || strings.TrimSpace(v.Files["api/server.mjs"]) != "")
	spaceName, spaceID, spaceVis := s.spaceMetaForFolder(a.Folder)
	return map[string]any{
		"id":                a.ID,
		"title":             a.Title,
		"type":              a.Type,
		"folder":            a.Folder,
		"space":             spaceName,
		"space_id":          spaceID,
		"space_visibility":  spaceVis,
		"description":       a.Description,
		"properties":        a.Properties,
		"sources":           a.Sources,
		"calculations":      a.Calculations,
		"refresh":           a.Refresh,
		"current_version":   a.CurrentVersion,
		"version_number":    v.Number,
		"author":            v.Author,
		"summary":           v.Summary,
		"certified_by":      v.CertifiedBy,
		"certified_note":    v.CertifiedNote,
		"certified_at":      v.CertifiedAt,
		"versions":          vers,
		"content":           v.Content,
		"files":             v.Files,
		"has_backend":       hasBackend,
		"has_compiled_html": v.CompiledHTML != "",
		"compiled_bytes":    len(v.CompiledHTML),
		"compiled_html":     v.CompiledHTML,
		"build_log":         v.BuildLog,
		"build_error":       v.BuildError,
		"open_comments":     openComments,
		"comments":          a.Comments,
		"urls":              s.urlsFor(a),
	}
}

// artifactViewPayloadSlim omits the multi-hundred-KB compiled_html bundle from
// model-facing MCP tool responses so React builds never overflow client context
// or result size limits. MCP App iframes lazily load compiled_html via the
// app-only artifact_get_bundle tool.
func (s *Server) artifactViewPayloadSlim(a *store.Artifact, v store.Version) map[string]any {
	p := s.artifactViewPayload(a, v)
	delete(p, "compiled_html")
	return p
}

func (s *Server) spaceMetaForFolder(folder string) (name, id, vis string) {
	if s.org == nil || strings.TrimSpace(folder) == "" {
		return "", "", ""
	}
	if sp, ok := s.org.GetSpace(folder); ok {
		return sp.Name, sp.ID, sp.Visibility
	}
	return "", "", ""
}

func (s *Server) resolveFolderAndSpace(spaceArg, folderArg string) (folder, spaceName, spaceID, spaceVis string) {
	raw := strings.TrimSpace(spaceArg)
	if raw == "" {
		raw = strings.TrimSpace(folderArg)
	}
	if raw == "" {
		return "", "", "", ""
	}
	if s.org != nil {
		if sp, ok := s.org.GetSpace(raw); ok {
			return sp.Name, sp.Name, sp.ID, sp.Visibility
		}
	}
	return raw, "", "", ""
}

func formatLineageCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func parseLineageArgs(args map[string]any) ([]store.DataSource, []store.Calculation) {
	now := time.Now().UTC()
	var sources []store.DataSource
	if rawSrcs, ok := args["sources"].([]any); ok {
		sources = make([]store.DataSource, 0, len(rawSrcs))
		for i, item := range rawSrcs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			getS := func(k string) string { v, _ := m[k].(string); return strings.TrimSpace(v) }
			ds := store.DataSource{
				ID:         getS("id"),
				Group:      getS("group"),
				Provider:   getS("provider"),
				Name:       getS("name"),
				Scope:      getS("scope"),
				ArtifactID: getS("artifact_id"),
				UpdatedAt:  now,
			}
			if u := getS("updated_at"); u != "" {
				if ts, err := time.Parse(time.RFC3339, u); err == nil {
					ds.UpdatedAt = ts
				}
			}
			if ds.ID == "" {
				ds.ID = fmt.Sprintf("src-%d", i+1)
			}
			if ds.Group == "" {
				if ds.ArtifactID != "" {
					ds.Group = "file"
				} else {
					ds.Group = "connector"
				}
			}
			if ds.Provider == "" && ds.ArtifactID != "" {
				ds.Provider = "Chartes"
			}
			if ds.Name == "" {
				ds.Name = ds.ArtifactID
			}
			sources = append(sources, ds)
		}
	}

	var calcs []store.Calculation
	if rawCalcs, ok := args["calculations"].([]any); ok {
		calcs = make([]store.Calculation, 0, len(rawCalcs))
		for i, item := range rawCalcs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			getS := func(k string) string { v, _ := m[k].(string); return strings.TrimSpace(v) }
			getN := func(k string) int {
				switch n := m[k].(type) {
				case float64:
					return int(n)
				case int:
					return n
				case string:
					v, _ := strconv.Atoi(strings.TrimSpace(n))
					return v
				}
				return 0
			}
			var preview [][]string
			if pr, ok := m["preview_rows"].([]any); ok {
				for _, rowAny := range pr {
					if rowArr, ok := rowAny.([]any); ok {
						row := make([]string, 0, len(rowArr))
						for _, cell := range rowArr {
							row = append(row, formatLineageCell(cell))
						}
						preview = append(preview, row)
					}
				}
			}
			rows := getN("rows")
			if rows <= 0 {
				rows = getN("row_count")
			}
			if rows <= 0 && len(preview) > 0 {
				rows = len(preview)
			}
			c := store.Calculation{
				ID:          getS("id"),
				Name:        getS("name"),
				Rows:        rows,
				Summary:     getS("summary"),
				PreviewRows: preview,
			}
			if c.ID == "" {
				c.ID = fmt.Sprintf("calc-%d", i+1)
			}
			calcs = append(calcs, c)
		}
	}
	return sources, calcs
}

func mcpUIMeta() map[string]any {
	return map[string]any{
		"ui": map[string]any{
			"prefersBorder": true,
			"csp": map[string]any{
				"connectDomains":  []string{},
				"resourceDomains": []string{"https://fonts.googleapis.com", "https://fonts.gstatic.com", "https://cdn.jsdelivr.net"},
				"frameDomains":    []string{},
			},
		},
	}
}

// ---- SEP-1865 MCP Apps ResourceProvider ----

func (s *Server) ListResources(ctx context.Context) []map[string]any {
	out := []map[string]any{
		{
			"uri":         mcp.CanvasResourceURI,
			"name":        "chartes_canvas",
			"description": "Interactive MCP Apps canvas rendering React/shadcn/ui bundles, editable formula spreadsheets, 16:9 slide decks, documents, SVG, Properties, Sources, and Certify.",
			"mimeType":    mcp.UIMimeType,
			"_meta":       mcpUIMeta(),
		},
	}
	for _, it := range s.store.List("") {
		out = append(out, map[string]any{
			"uri":         fmt.Sprintf("ui://chartes/artifact/%s", it.ID),
			"name":        it.ID,
			"description": fmt.Sprintf("%s (%s, v%d)", it.Title, it.Type, it.CurrentVersion),
			"mimeType":    mcp.UIMimeType,
			"_meta":       mcpUIMeta(),
		})
	}
	return out
}

func (s *Server) ListResourceTemplates(ctx context.Context) []map[string]any {
	return []map[string]any{
		{
			"uriTemplate": "ui://chartes/artifact/{id}",
			"name":        "chartes_view",
			"description": "Interactive MCP App view preloaded with a specific Chartes Deliverable by ID.",
			"mimeType":    mcp.UIMimeType,
		},
	}
}

func (s *Server) ReadResource(ctx context.Context, uri string) ([]mcp.ResourceContent, error) {
	uiMeta := mcpUIMeta()
	if uri == mcp.CanvasResourceURI {
		return []mcp.ResourceContent{{
			URI:      uri,
			MimeType: mcp.UIMimeType,
			Text:     string(ui.MCPAppHTML),
			Meta:     uiMeta,
		}}, nil
	}
	const prefix = "ui://chartes/artifact/"
	if strings.HasPrefix(uri, prefix) {
		id := strings.TrimSpace(strings.TrimPrefix(uri, prefix))
		a, v, err := s.store.GetVersion(id, 0)
		if err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(s.artifactViewPayload(a, v))
		// Escape </script> defensively before injecting initial state into MCPAppHTML.
		safePayload := strings.ReplaceAll(string(payload), "</", `<\/`)
		bootTag := "<script>window.__INITIAL_ARTIFACT__=" + safePayload + ";</script></head>"
		htmlDoc := strings.Replace(string(ui.MCPAppHTML), "</head>", bootTag, 1)
		return []mcp.ResourceContent{{
			URI:      uri,
			MimeType: mcp.UIMimeType,
			Text:     htmlDoc,
			Meta:     uiMeta,
		}}, nil
	}
	return nil, fmt.Errorf("resource not found: %s", uri)
}

func (s *Server) executeMCPTool(ctx context.Context, upstreamBearer string, name string, args map[string]any) mcp.ToolResult {
	str := func(k string) string { v, _ := args[k].(string); return strings.TrimSpace(v) }
	num := func(k string) int {
		if f, ok := args[k].(float64); ok {
			return int(f)
		}
		return 0
	}
	okJSON := func(summaryObj map[string]any, structured map[string]any) mcp.ToolResult {
		b, _ := json.MarshalIndent(summaryObj, "", "  ")
		return mcp.ToolResult{Text: string(b), Structured: structured}
	}
	errRes := func(msg string) mcp.ToolResult {
		return mcp.ToolResult{Text: msg, IsError: true}
	}

	switch name {
	case "artifact_create":
		caller := callerFromCtx(ctx)
		folder, spaceName, spaceID, spaceVis := s.resolveFolderAndSpace(str("space"), str("folder"))
		if !s.canWriteFolder(caller, folder) {
			if len(caller.AllowedSpaces) > 0 && roleRank(caller.EffectiveRole()) >= roleRank(RoleEditor) && !s.folderInSpaceList(folder, caller.AllowedSpaces) {
				return errRes("forbidden: this key is limited to these spaces: " + strings.Join(caller.AllowedSpaces, ", ") + ". Pass space=<one of them>.")
			}
			return errRes("forbidden: editor role required to create in this space")
		}
		var tags []string
		if arr, ok := args["tags"].([]any); ok {
			for _, it := range arr {
				if ts, ok := it.(string); ok && ts != "" {
					tags = append(tags, ts)
				}
			}
		}
		var filesMap map[string]string
		if rawFiles, ok := args["files"].(map[string]any); ok && len(rawFiles) > 0 {
			filesMap = make(map[string]string, len(rawFiles))
			for fk, fv := range rawFiles {
				filesMap[fk] = fmt.Sprint(fv)
			}
		}
		a, err := s.store.Create(store.CreateInput{
			ID:          str("id"),
			Title:       str("title"),
			Type:        store.ArtifactType(str("type")),
			Folder:      folder,
			Content:     fmt.Sprint(args["content"]),
			Files:       filesMap,
			Description: str("description"),
			Tags:        tags,
			Author:      str("author"),
			Summary:     str("summary"),
		})
		if err != nil {
			return errRes("create error: " + err.Error())
		}
		if dk := str("diagram_kind"); dk != "" {
			props := a.Properties
			props.DiagramKind = dk
			if updated, perr := s.store.SetProperties(a.ID, props); perr == nil {
				a = updated
			}
		}
		a = s.maybeCompileReact(ctx, a)
		_, v, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		urls := s.urlsFor(a)
		summary := map[string]any{
			"ok":             true,
			"id":             a.ID,
			"version":        a.CurrentVersion,
			"type":           a.Type,
			"folder":         a.Folder,
			"compiled":       v.CompiledHTML != "",
			"compiled_bytes": len(v.CompiledHTML),
			"build_error":    v.BuildError,
			"urls":           urls,
		}
		if spaceID != "" {
			summary["space"] = spaceName
			summary["space_id"] = spaceID
			summary["space_visibility"] = spaceVis
		}
		return okJSON(
			summary,
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, v)},
		)

	case "artifact_update", "artifact_save_edit":
		id := str("id")
		caller := callerFromCtx(ctx)
		if curArt, gerr := s.store.Get(id); gerr == nil && !s.canWriteFolder(caller, curArt.Folder) {
			return errRes("forbidden: editor role required to update in this space")
		}
		author := str("author")
		if name == "artifact_save_edit" && author == "" {
			author = "human"
		}
		var filesMap map[string]string
		if rawFiles, ok := args["files"].(map[string]any); ok && len(rawFiles) > 0 {
			filesMap = make(map[string]string, len(rawFiles))
			for fk, fv := range rawFiles {
				filesMap[fk] = fmt.Sprint(fv)
			}
		}
		updIn := store.UpdateInput{
			Title:   str("title"),
			Content: fmt.Sprint(args["content"]),
			Files:   filesMap,
			Author:  author,
			Summary: str("summary"),
		}
		if str("space") != "" || str("folder") != "" {
			nf, _, _, _ := s.resolveFolderAndSpace(str("space"), str("folder"))
			if !s.canWriteFolder(caller, nf) {
				return errRes("forbidden: editor role required to move into this space")
			}
			updIn.Folder = &nf
		}
		a, err := s.store.Update(id, updIn)
		if err != nil {
			return errRes("update error: " + err.Error())
		}
		if dk := str("diagram_kind"); dk != "" {
			props := a.Properties
			props.DiagramKind = dk
			if updated, perr := s.store.SetProperties(a.ID, props); perr == nil {
				a = updated
			}
		}
		a = s.maybeCompileReact(ctx, a)
		s.notifySourceUpdated(a.ID, a.Title)
		_, v, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		spaceName, spaceID, spaceVis := s.spaceMetaForFolder(a.Folder)
		summary := map[string]any{
			"ok":             true,
			"id":             a.ID,
			"version":        a.CurrentVersion,
			"folder":         a.Folder,
			"compiled":       v.CompiledHTML != "",
			"compiled_bytes": len(v.CompiledHTML),
			"build_error":    v.BuildError,
			"urls":           s.urlsFor(a),
		}
		if spaceID != "" {
			summary["space"] = spaceName
			summary["space_id"] = spaceID
			summary["space_visibility"] = spaceVis
		}
		return okJSON(
			summary,
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, v)},
		)

	case "artifact_get":
		a, v, err := s.store.GetVersion(str("id"), num("version"))
		if err != nil {
			return errRes("get error: " + err.Error())
		}
		if !s.org.CanAccessFolder(callerFromCtx(ctx), a.Folder) {
			return errRes("forbidden: you do not have access to this space")
		}
		openComments := []store.Comment{}
		for _, c := range a.Comments {
			if !c.Resolved {
				openComments = append(openComments, c)
			}
		}
		spaceName, spaceID, spaceVis := s.spaceMetaForFolder(a.Folder)
		summary := map[string]any{
			"id":              a.ID,
			"title":           a.Title,
			"type":            a.Type,
			"folder":          a.Folder,
			"current_version": a.CurrentVersion,
			"version":         map[string]any{"number": v.Number, "author": v.Author, "summary": v.Summary, "content": v.Content, "created_at": v.CreatedAt},
			"open_comments":   openComments,
			"urls":            s.urlsFor(a),
		}
		if spaceID != "" {
			summary["space"] = spaceName
			summary["space_id"] = spaceID
			summary["space_visibility"] = spaceVis
		}
		return okJSON(
			summary,
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, v)},
		)

	case "artifact_get_bundle":
		a, v, err := s.store.GetVersion(str("id"), num("version"))
		if err != nil {
			return errRes("bundle error: " + err.Error())
		}
		if !s.org.CanAccessFolder(callerFromCtx(ctx), a.Folder) {
			return errRes("forbidden: you do not have access to this space")
		}
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "version": v.Number, "compiled_bytes": len(v.CompiledHTML)},
			map[string]any{"ok": true, "id": a.ID, "version": v.Number, "compiled_html": v.CompiledHTML},
		)

	case "artifact_list":
		caller := callerFromCtx(ctx)
		items := s.store.List(store.ArtifactType(str("type")))
		out := make([]map[string]any, 0, len(items))
		for _, it := range items {
			if !s.org.CanAccessFolder(caller, it.Folder) {
				continue
			}
			out = append(out, map[string]any{
				"id":              it.ID,
				"title":           it.Title,
				"type":            it.Type,
				"folder":          it.Folder,
				"current_version": it.CurrentVersion,
				"certified":       it.Certified,
				"stale":           it.Stale,
				"refresh_mode":    it.RefreshMode,
				"open_comments":   it.OpenComments,
				"last_author":     it.LastAuthor,
				"updated_at":      it.UpdatedAt,
				"live_url":        fmt.Sprintf("%s/a/%s", s.publicURL, it.ID),
			})
		}
		res := map[string]any{"artifacts": out, "count": len(out)}
		return okJSON(res, res)

	case "artifact_diff":
		a, err := s.store.Get(str("id"))
		if err != nil {
			return errRes("diff error: " + err.Error())
		}
		toV := num("to")
		if toV <= 0 {
			toV = a.CurrentVersion
		}
		fromV := num("from")
		if fromV <= 0 {
			fromV = toV - 1
			if fromV < 1 {
				fromV = 1
			}
		}
		_, v1, err1 := s.store.GetVersion(a.ID, fromV)
		_, v2, err2 := s.store.GetVersion(a.ID, toV)
		if err1 != nil || err2 != nil {
			return errRes("version not found")
		}
		return mcp.ToolResult{Text: store.UnifiedDiff(fromV, v1.Content, toV, v2.Content)}

	case "artifact_comments":
		id := str("id")
		act := str("action")
		if act == "" {
			act = "list"
		}
		switch act {
		case "list":
			a, err := s.store.Get(id)
			if err != nil {
				return errRes("comments error: " + err.Error())
			}
			res := map[string]any{"id": id, "comments": a.Comments}
			return okJSON(res, res)
		case "add":
			var xp, yp *float64
			if xv, ok := args["x"].(float64); ok {
				xp = &xv
			}
			if yv, ok := args["y"].(float64); ok {
				yp = &yv
			}
			author := str("author")
			if author == "" {
				author = "agent"
			}
			c, err := s.store.AddCommentPinned(id, num("version"), str("anchor"), str("quote"), author, str("text"), xp, yp)
			if err != nil {
				return errRes("comment add error: " + err.Error())
			}
			a, v, _ := s.store.GetVersion(id, 0)
			res := map[string]any{"ok": true, "comment": c, "artifact": s.artifactViewPayloadSlim(a, v)}
			return okJSON(res, res)
		case "reply":
			author := str("author")
			if author == "" {
				author = "agent"
			}
			c, err := s.store.ReplyComment(id, str("comment_id"), author, str("text"))
			if err != nil {
				return errRes("comment reply error: " + err.Error())
			}
			a, v, _ := s.store.GetVersion(id, 0)
			res := map[string]any{"ok": true, "comment": c, "artifact": s.artifactViewPayloadSlim(a, v)}
			return okJSON(res, res)
		case "resolve", "reopen":
			c, err := s.store.ResolveComment(id, str("comment_id"), act == "resolve")
			if err != nil {
				return errRes("comment resolve error: " + err.Error())
			}
			a, v, _ := s.store.GetVersion(id, 0)
			res := map[string]any{"ok": true, "comment": c, "artifact": s.artifactViewPayloadSlim(a, v)}
			return okJSON(res, res)
		case "delete":
			if err := s.store.DeleteComment(id, str("comment_id")); err != nil {
				return errRes("comment delete error: " + err.Error())
			}
			a, v, _ := s.store.GetVersion(id, 0)
			res := map[string]any{"ok": true, "deleted": str("comment_id"), "artifact": s.artifactViewPayloadSlim(a, v)}
			return okJSON(res, res)
		case "clear_resolved":
			n, err := s.store.ClearResolvedComments(id)
			if err != nil {
				return errRes("clear resolved error: " + err.Error())
			}
			a, v, _ := s.store.GetVersion(id, 0)
			res := map[string]any{"ok": true, "cleared": n, "artifact": s.artifactViewPayloadSlim(a, v)}
			return okJSON(res, res)
		default:
			return errRes("unknown action " + act)
		}

	case "artifact_revert":
		a, err := s.store.Revert(str("id"), num("version"), str("author"))
		if err != nil {
			return errRes("revert error: " + err.Error())
		}
		if dk := str("diagram_kind"); dk != "" {
			props := a.Properties
			props.DiagramKind = dk
			if updated, perr := s.store.SetProperties(a.ID, props); perr == nil {
				a = updated
			}
		}
		a = s.maybeCompileReact(ctx, a)
		_, v, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "version": a.CurrentVersion, "urls": s.urlsFor(a)},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, v)},
		)

	case "artifact_search":
		q := strings.ToLower(str("query"))
		typeFilter := store.ArtifactType(str("type"))
		items := s.store.List(typeFilter)
		matches := make([]map[string]any, 0)
		for _, it := range items {
			hay := strings.ToLower(it.ID + " " + it.Title + " " + it.Description + " " + strings.Join(it.Tags, " "))
			if !strings.Contains(hay, q) {
				if a, v, err := s.store.GetVersion(it.ID, 0); err == nil && a != nil {
					if !strings.Contains(strings.ToLower(v.Content), q) {
						continue
					}
				} else {
					continue
				}
			}
			matches = append(matches, map[string]any{
				"id":              it.ID,
				"title":           it.Title,
				"type":            it.Type,
				"current_version": it.CurrentVersion,
				"certified":       it.Certified,
				"stale":           it.Stale,
				"refresh_mode":    it.RefreshMode,
				"open_comments":   it.OpenComments,
				"live_url":        fmt.Sprintf("%s/a/%s", s.publicURL, it.ID),
			})
		}
		out := map[string]any{"query": str("query"), "count": len(matches), "artifacts": matches}
		return okJSON(out, out)

	case "artifact_export":
		a, v, err := s.store.GetVersion(str("id"), num("version"))
		if err != nil {
			return errRes("export error: " + err.Error())
		}
		format := str("format")
		if format == "" {
			format = defaultExt(a.Type)
		}
		target := str("target")
		if target == "" || target == "url" {
			return okJSON(
				map[string]any{
					"ok":         true,
					"id":         a.ID,
					"version":    v.Number,
					"format":     format,
					"export_url": fmt.Sprintf("%s/export/%s.%s?v=%d", s.publicURL, a.ID, format, v.Number),
					"live_url":   fmt.Sprintf("%s/a/%s", s.publicURL, a.ID),
				},
				map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, v)},
			)
		}
		data, ct, fname, err := s.compileExport(ctx, a, v, format)
		if err != nil {
			return errRes("compile error: " + err.Error())
		}
		switch target {
		case "local_mirror":
			res, err := s.exporter.PushLocalMirror(str("folder"), fname, data)
			if err != nil {
				return errRes("local_mirror sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "onedrive":
			res, err := s.exporter.PushOneDrive(ctx, upstreamBearer, str("folder"), fname, ct, data)
			if err != nil {
				return errRes("onedrive sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "sharepoint":
			res, err := s.exporter.PushSharePoint(ctx, upstreamBearer, str("drive_id"), str("folder"), fname, ct, data)
			if err != nil {
				return errRes("sharepoint sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "gdrive":
			conv, _ := args["convert_native"].(bool)
			res, err := s.exporter.PushGDrive(ctx, upstreamBearer, str("folder"), fname, ct, data, conv)
			if err != nil {
				return errRes("gdrive sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "dropbox":
			res, err := s.exporter.PushDropbox(ctx, upstreamBearer, str("folder"), fname, data)
			if err != nil {
				return errRes("dropbox sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "s3":
			res, err := s.exporter.PushS3(ctx, str("folder"), fname, ct, data)
			if err != nil {
				return errRes("s3 sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		case "gcs":
			res, err := s.exporter.PushGCS(ctx, upstreamBearer, str("folder"), fname, ct, data)
			if err != nil {
				return errRes("gcs sync error: " + err.Error())
			}
			out := map[string]any{"ok": true, "sync": res}
			return okJSON(out, out)
		default:
			return errRes("unknown export target " + target)
		}

	// App-only persistent window.storage tools (supports personal vs shared scope)
	case "artifact_storage_get":
		scope := ""
		if sh, ok := args["shared"].(bool); ok && !sh {
			scope = "mcp_user"
		}
		v, exists, err := s.store.StorageGetScoped(str("id"), scope, str("key"))
		if err != nil {
			return errRes(err.Error())
		}
		out := map[string]any{"key": str("key"), "value": v, "exists": exists, "shared": scope == ""}
		return okJSON(out, out)

	case "artifact_storage_set":
		scope := ""
		if sh, ok := args["shared"].(bool); ok && !sh {
			scope = "mcp_user"
		}
		if err := s.store.StorageSetScoped(str("id"), scope, str("key"), fmt.Sprint(args["value"])); err != nil {
			return errRes(err.Error())
		}
		out := map[string]any{"ok": true, "key": str("key"), "shared": scope == ""}
		return okJSON(out, out)

	case "artifact_storage_delete":
		scope := ""
		if sh, ok := args["shared"].(bool); ok && !sh {
			scope = "mcp_user"
		}
		if err := s.store.StorageDeleteScoped(str("id"), scope, str("key")); err != nil {
			return errRes(err.Error())
		}
		out := map[string]any{"ok": true, "deleted": str("key"), "shared": scope == ""}
		return okJSON(out, out)

	case "artifact_storage_list":
		scope := ""
		if sh, ok := args["shared"].(bool); ok && !sh {
			scope = "mcp_user"
		}
		kv, err := s.store.StorageListScoped(str("id"), scope, str("prefix"))
		if err != nil {
			return errRes(err.Error())
		}
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		out := map[string]any{"keys": keys, "items": kv, "shared": scope == ""}
		return okJSON(out, out)

	// App-only in-app AI completion & full-stack backend execution tools (so apps work inside Claude Web too!)
	case "artifact_ai_complete":
		if s.ai == nil || !s.ai.Enabled() {
			return errRes("no AI provider configured on server")
		}
		jsonMode, _ := args["json"].(bool)
		txt, err := s.ai.Complete(ctx, str("provider"), str("system"), str("prompt"), num("max_tokens"), jsonMode)
		if err != nil {
			return errRes("ai error: " + err.Error())
		}
		out := map[string]any{"ok": true, "text": txt}
		return okJSON(out, out)

	case "artifact_backend_call":
		a, v, err := s.store.GetVersion(str("id"), 0)
		if err != nil {
			return errRes("backend error: " + err.Error())
		}
		serverCode := ""
		if v.Files != nil {
			serverCode = v.Files["server.mjs"]
			if serverCode == "" {
				serverCode = v.Files["api/server.mjs"]
			}
		}
		if strings.TrimSpace(serverCode) == "" {
			return errRes("this app has no server.mjs backend")
		}
		method := strings.ToUpper(str("method"))
		if method == "" {
			method = "GET"
		}
		p := "/" + strings.TrimPrefix(str("path"), "/")
		reqPayload, _ := json.Marshal(map[string]any{
			"method": method,
			"path":   p,
			"query":  map[string]string{},
			"body":   args["body"],
			"user":   "mcp",
		})
		resp, err := s.runAppBackendCode(ctx, a.ID, serverCode, string(reqPayload))
		if err != nil {
			return errRes("backend error: " + err.Error())
		}
		out := map[string]any{"ok": resp.Status < 400, "status": resp.Status, "body": resp.Body}
		return okJSON(out, out)

	case "artifact_set_properties":
		id := str("id")
		cur, err := s.store.Get(id)
		if err != nil {
			return errRes("properties error: " + err.Error())
		}
		props := cur.Properties
		if v := str("preset"); v != "" {
			props.Preset = v
		}
		if v := str("chart_palette"); v != "" {
			props.ChartPalette = v
		}
		if v := str("page_color"); v != "" {
			props.PageColor = v
		}
		if v := str("font"); v != "" {
			props.Font = v
		}
		if _, has := args["corners"]; has {
			props.Corners = num("corners")
		}
		if v := num("text_size"); v > 0 {
			props.TextSize = v
		}
		if v := str("doc_layout"); v != "" {
			props.DocLayout = v
		}
		if v := str("diagram_kind"); v != "" {
			props.DiagramKind = v
		}
		a, err := s.store.SetProperties(id, props)
		if err != nil {
			return errRes("properties error: " + err.Error())
		}
		_, ver, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "properties": a.Properties},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, ver)},
		)

	case "artifact_set_sources":
		id := str("id")
		sources, calcs := parseLineageArgs(args)
		a, err := s.store.SetLineage(id, sources, calcs)
		if err != nil {
			return errRes("sources error: " + err.Error())
		}
		_, ver, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "sources": a.Sources, "calculations": a.Calculations},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, ver)},
		)

	case "artifact_certify":
		id := str("id")
		a, err := s.store.CertifyVersion(id, num("version"), str("by"), str("note"))
		if err != nil {
			return errRes("certify error: " + err.Error())
		}
		verNum := num("version")
		if verNum <= 0 {
			verNum = a.CurrentVersion
		}
		_, ver, _ := s.store.GetVersion(a.ID, verNum)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "version": ver.Number, "certified_by": ver.CertifiedBy, "certified_at": ver.CertifiedAt},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, ver)},
		)

	case "artifact_transform":
		if s.ai == nil || !s.ai.Enabled() {
			return errRes("server-side AI transform is not configured")
		}
		cur, v, err := s.store.GetVersion(str("id"), 0)
		if err != nil {
			return errRes("transform error: " + err.Error())
		}
		res, err := s.ai.Transform(ctx, "", cur.Title, string(cur.Type), v.Content, str("target_type"))
		if err != nil {
			return errRes("transform failed: " + err.Error())
		}
		created, err := s.store.Create(store.CreateInput{
			Title:   res.Title,
			Type:    store.ArtifactType(res.Type),
			Content: res.Content,
			Author:  "assistant",
			Summary: res.Summary,
		})
		if err != nil {
			return errRes("create error: " + err.Error())
		}
		srcs, calcs := extractLineageFromArtifact(cur, v)
		if updatedLin, err := s.store.SetLineage(created.ID, srcs, calcs); err == nil {
			created = updatedLin
		}
		created = s.maybeCompileReact(ctx, created)
		_, cv, _ := s.store.GetVersion(created.ID, created.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": created.ID, "version": created.CurrentVersion, "urls": s.urlsFor(created)},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(created, cv)},
		)

	case "artifact_set_refresh":
		a, err := s.store.SetRefreshPolicy(str("id"), store.RefreshPolicy{
			Mode:        str("mode"),
			Prompt:      str("prompt"),
			AutoPublish: str("auto_publish"),
			AutoFolder:  str("auto_folder"),
		})
		if err != nil {
			return errRes("refresh policy error: " + err.Error())
		}
		_, ver, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "refresh": a.Refresh},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, ver)},
		)

	case "artifact_refresh":
		a, err := s.RefreshArtifact(ctx, str("id"), "manual mcp refresh")
		if err != nil {
			return errRes("refresh error: " + err.Error())
		}
		_, ver, _ := s.store.GetVersion(a.ID, a.CurrentVersion)
		return okJSON(
			map[string]any{"ok": true, "id": a.ID, "version": a.CurrentVersion, "refresh": a.Refresh},
			map[string]any{"ok": true, "artifact": s.artifactViewPayloadSlim(a, ver)},
		)

	case "connector_list":
		if s.connectors == nil {
			return okJSON(map[string]any{"connectors": []any{}}, nil)
		}
		list := s.connectors.ListPublic()
		return okJSON(map[string]any{"connectors": list, "count": len(list)}, nil)

	case "connector_query":
		if s.connectors == nil {
			return errRes("data connectors unavailable")
		}
		conn, ok := s.connectors.Get(str("connector_id"))
		if !ok {
			return errRes("connector not found: " + str("connector_id"))
		}
		qr, err := s.runConnectorQuery(ctx, conn, str("query"))
		if err != nil {
			return errRes("query error: " + err.Error())
		}
		if aid := str("artifact_id"); aid != "" {
			s.attachQueryToArtifact(aid, conn, str("calc_name"), qr)
		}
		out := map[string]any{"ok": qr.OK, "connector": qr.Connector, "columns": qr.Columns, "rows": qr.Rows, "row_count": qr.RowCount, "ran_at": qr.RanAt}
		return okJSON(out, out)

	case "org_explore":
		boolArg := func(k string) bool { b, _ := args[k].(bool); return b }
		res := s.buildExplore(callerFromCtx(ctx), str("query"), str("space"), str("type"), str("source"), boolArg("certified_only"), boolArg("stale_only"))
		return okJSON(res, res)

	case "org_context_pack":
		res := s.buildContextPack(callerFromCtx(ctx), str("query"), str("space"), num("limit"))
		return okJSON(res, res)

	case "artifact_lineage":
		res, err := s.artifactLineage(callerFromCtx(ctx), str("id"))
		if err != nil {
			return errRes("lineage error: " + err.Error())
		}
		return okJSON(res, res)

	case "brand_kit_get":
		bk := s.org.Brand()
		if sp := str("space"); sp != "" {
			bk = s.org.BrandForFolder(sp)
		}
		res := map[string]any{"ok": true, "brand_kit": bk}
		return okJSON(res, res)

	case "brand_kit_set":
		if !callerFromCtx(ctx).IsAdmin {
			return errRes("forbidden: admin role required to edit brand kit")
		}
		strSlice := func(k string) []string {
			var out []string
			if arr, ok := args[k].([]any); ok {
				for _, x := range arr {
					if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, s)
					}
				}
			}
			return out
		}
		in := BrandKit{
			CompanyName: str("company_name"),
			Tagline:     str("tagline"),
			LogoDataURL: str("logo_data_url"),
			Primary:     str("primary"),
			Secondary:   str("secondary"),
			Accent:      str("accent"),
			ChartColors: strSlice("chart_colors"),
			HeadingFont: str("heading_font"),
			BodyFont:    str("body_font"),
			Footer:      str("footer"),
			Voice:       str("voice"),
		}
		bk, err := s.org.SetBrand(in)
		if err != nil {
			return errRes("brand_kit_set error: " + err.Error())
		}
		res := map[string]any{"ok": true, "brand_kit": bk}
		return okJSON(res, res)

	case "brand_kit_extract":
		extRes, err := s.ExtractBrandFromWebsite(ctx, str("url"))
		if err != nil {
			return errRes("brand_kit_extract error: " + err.Error())
		}
		applied := false
		if b, _ := args["apply"].(bool); b {
			if saved, serr := s.org.SetBrand(extRes.BrandKit); serr == nil {
				extRes.BrandKit = saved
				applied = true
			}
		}
		res := map[string]any{"ok": true, "applied": applied, "extraction": extRes}
		return okJSON(res, res)

	case "space_list":
		caller := callerFromCtx(ctx)
		all := s.org.ListSpaces()
		vis := make([]Space, 0, len(all))
		for _, sp := range all {
			if s.org.CanAccessSpace(caller, sp) {
				vis = append(vis, sp)
			}
		}
		res := map[string]any{"ok": true, "spaces": vis, "count": len(vis)}
		return okJSON(res, res)

	case "space_upsert":
		if !callerFromCtx(ctx).IsAdmin {
			return errRes("forbidden: admin role required to manage spaces")
		}
		strSlice := func(k string) []string {
			var out []string
			if arr, ok := args[k].([]any); ok {
				for _, x := range arr {
					if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, s)
					}
				}
			}
			return out
		}
		sp, err := s.org.UpsertSpace(Space{
			ID:            str("id"),
			Name:          str("name"),
			Description:   str("description"),
			Color:         str("color"),
			Visibility:    str("visibility"),
			AllowedGroups: strSlice("allowed_groups"),
			AllowedUsers:  strSlice("allowed_users"),
			DriveProvider: str("drive_provider"),
			DriveID:       str("drive_id"),
			DriveFolder:   str("drive_folder"),
		})
		if err != nil {
			return errRes("space_upsert error: " + err.Error())
		}
		res := map[string]any{"ok": true, "space": sp}
		return okJSON(res, res)

	default:
		return errRes(fmt.Sprintf("unknown tool %q", name))
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.applySecurityHeaders(w, r)
	if r.Method == http.MethodOptions {
		if w.Header().Get("Access-Control-Allow-Origin") == "" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Artifacts-Token, X-Upstream-Bearer, Mcp-Session-Id, MCP-Protocol-Version")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if s.privateModeBlocked(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "authentication required (private mode)"})
		return
	}
	if s.demoReadOnlyBlocked(r) {
		// Allow harmless view telemetry pings silently so demo browser sessions stay error-free
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/artifacts/") && strings.HasSuffix(r.URL.Path, "/view") {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "demo_readonly": true})
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":            false,
			"error":         "demo_readonly",
			"demo_readonly": true,
			"message":       "Public read-only demo — deploy your own writable Chartes in 10s: docker run -p 4200:4200 -e CHARTES_DEMO=true ghcr.io/chartes-ai/chartes:latest",
		})
		return
	}

	if s.oauth != nil && s.oauth.HandleHTTP(w, r) {
		return
	}

	if s.handlePWAAndWidget(w, r) {
		return
	}

	if s.handleConnectorsHTTP(w, r) {
		return
	}

	if s.handleWorkspacesAndAuthHTTP(w, r) {
		return
	}

	if s.handleAdminHTTP(w, r) {
		return
	}

	if s.handleOrgContextHTTP(w, r) {
		return
	}

	// 1-Click Cloud Storage OAuth Connect (/auth/storage/{microsoft|google|dropbox}[/callback])
	if strings.HasPrefix(r.URL.Path, "/auth/storage/") && s.exporter != nil && s.exporter.OAuth() != nil {
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/auth/storage/"), "/")
		parts := strings.Split(rest, "/")
		prov := strings.ToLower(parts[0])
		if len(parts) == 1 && r.Method == http.MethodGet {
			u, err := s.exporter.OAuth().StartAuthURL(prov)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			http.Redirect(w, r, u, http.StatusFound)
			return
		}
		if len(parts) == 1 && r.Method == http.MethodDelete {
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			s.exporter.OAuth().Disconnect(prov)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "disconnected": prov})
			return
		}
		if len(parts) == 2 && parts[1] == "callback" && r.Method == http.MethodGet {
			if err := s.exporter.OAuth().HandleCallback(r.Context(), prov, r.URL.Query().Get("state"), r.URL.Query().Get("code")); err != nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, "<h3>Storage connect failed</h3><p>%s</p><p><a href=\"/\">Back to Workspace</a></p>", html.EscapeString(err.Error()))
				return
			}
			http.Redirect(w, r, "/?storage_connected="+url.QueryEscape(prov), http.StatusFound)
			return
		}
	}

	path := r.URL.Path

	// Portable Agent Skill (open — any agent can curl /SKILL.md to install the skill)
	if r.Method == http.MethodGet && (path == "/SKILL.md" || path == "/skill.md") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(ui.SkillMD)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(ui.SkillMD)
		return
	}

	// Health & Kubernetes probes (always open for ALB / Cloud Run / GKE / EKS / K8s)
	if r.Method == http.MethodGet && (path == "/livez" || path == "/readyz") {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "ready"})
		return
	}
	if r.Method == http.MethodGet && path == "/health" {
		st := s.store.Stats()
		st["ok"] = true
		st["uptime_s"] = int64(time.Since(s.startedAt).Seconds())
		st["sync_targets"] = s.exporter.Capabilities()
		st["mcp_apps"] = true
		st["version"] = s.Version()
		if s.commit != "" {
			st["commit"] = s.commit
		}
		if s.builder != nil {
			st["builders"] = s.builder.Capabilities()
		}
		writeJSON(w, http.StatusOK, st)
		return
	}

	// Native browser OIDC SSO (Entra ID, Google Workspace, Okta, Auth0 — always open before private-mode gate)
	if s.handleBrowserOIDC(w, r) {
		return
	}

	// Streamable HTTP MCP endpoint (/mcp) — OAuth 2.1 + Bearer token gated
	if path == "/mcp" {
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "use POST /mcp"})
			return
		}
		if !s.tokenOK(r) || s.mcpCredentialRejected(r) {
			if s.oauth != nil {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, s.oauth.ResourceMetadataURL(r)))
			}
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		var req mcp.RPCRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, mcp.RPCResponse{JSONRPC: "2.0", Error: &mcp.RPCError{Code: -32700, Message: "parse error"}})
			return
		}
		sessID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		if req.Method == "initialize" && sessID == "" {
			sessID = fmt.Sprintf("mcp_%d", time.Now().UnixNano())
		}
		if sessID != "" {
			w.Header().Set("Mcp-Session-Id", sessID)
		}
		upstreamBearer := s.upstreamToken(r)
		caller := s.callerIdentity(r)
		if caller.Via == "" || caller.Via == "web" {
			caller.Via = "mcp"
		}
		mcpCtx := context.WithValue(r.Context(), ctxCallerKey{}, caller)
		resp := mcp.HandleRPC(mcpCtx, req, func(ctx context.Context, name string, args map[string]any) mcp.ToolResult {
			res := s.executeMCPTool(ctx, upstreamBearer, name, args)
			if req.Method == "tools/call" {
				tgt, _ := args["id"].(string)
				sp, _ := args["folder"].(string)
				s.recordAudit(r, caller, "mcp."+name, tgt, sp, "", !res.IsError)
			}
			return res
		}, s)
		if resp == nil {
			// MCP Streamable HTTP spec: JSON-RPC notifications return 202 Accepted with empty body.
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// Lightweight real-artifact preview frame for Gallery cards (/preview/{id})
	if r.Method == http.MethodGet && strings.HasPrefix(path, "/preview/") {
		id := strings.Trim(strings.TrimPrefix(path, "/preview/"), "/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		a, v, err := s.store.GetVersion(id, 0)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if !s.org.CanAccessFolder(s.callerIdentity(r), a.Folder) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		inner := v.CompiledHTML
		if inner == "" && a.Type == store.TypeHTML {
			inner = v.Content
		}
		if inner == "" {
			inner = fmt.Sprintf(`<!doctype html><html class="dark"><head><meta charset="utf-8"><style>body{margin:0;background:#141416;color:#F4F4F5;font-family:Inter,system-ui,sans-serif;display:grid;place-items:center;height:100vh;padding:24px;text-align:center}h2{font-weight:500;margin:0;font-size:22px}</style></head><body><h2>%s</h2></body></html>`, html.EscapeString(a.Title))
		}
		wantLight := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("theme")), "light")
		outHTML := inner
		if a.Type == store.TypeReact {
			pc := strings.ToLower(strings.TrimSpace(a.Properties.PageColor))
			effectiveDark := pc == "dark" || ((pc == "" || pc == "default") && !wantLight)
			if effectiveDark {
				outHTML = injectDarkHTMLClass(outHTML)
			}
		}
		propsJSON, _ := json.Marshal(a.Properties)
		thumbShim := fmt.Sprintf(`<style id="chartes-thumb-css">html,body{overflow:hidden!important;scrollbar-width:none!important}::-webkit-scrollbar{display:none!important}</style><script id="chartes-thumb-js">(function(){var st=%s;function syncBg(){try{var r=document.querySelector('#root > *')||document.body.firstElementChild;if(!r)return;var bg=getComputedStyle(r).backgroundColor;if(bg&&bg!=='rgba(0, 0, 0, 0)'&&bg!=='transparent'){document.documentElement.style.background=bg;document.body.style.background=bg;}}catch(_){}}function go(){try{if(st&&Object.keys(st).length)window.postMessage({type:'chartes:style',style:st},'*');}catch(_){}syncBg();setTimeout(syncBg,180);setTimeout(syncBg,500);}if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',go);else go();window.addEventListener('load',syncBg);})();</script>`, string(propsJSON))
		inject := thumbShim
		if !strings.Contains(outHTML, `id="chartes-cguard"`) {
			inject = contrastGuardSnippet + thumbShim
		}
		if idx := strings.Index(strings.ToLower(outHTML), "</head>"); idx >= 0 {
			outHTML = outHTML[:idx] + inject + outHTML[idx:]
		} else {
			outHTML = inject + outHTML
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, max-age=60")
		w.Header().Set("Content-Length", strconv.Itoa(len(outHTML)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(outHTML))
		return
	}

	// Live Canvas UI pages (including /explore, /context, /admin/* control plane, and public share /s/{id} with Open Graph unfurl tags)
	if r.Method == http.MethodGet && (path == "/" || path == "/explore" || path == "/context" || path == "/admin" || strings.HasPrefix(path, "/admin/") || strings.HasPrefix(path, "/a/") || strings.HasPrefix(path, "/embed/") || strings.HasPrefix(path, "/s/")) {
		page := ui.IndexHTML
		if strings.HasPrefix(path, "/s/") {
			if s.rbac != nil && !s.rbac.Policy().AllowPublicShares && !s.tokenOK(r) && s.requestUser(r) == "" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>Restricted Share</title><style>body{background:#0E0E10;color:#F4F4F5;font-family:Inter,system-ui,sans-serif;display:grid;place-items:center;height:100vh;margin:0}div{max-width:420px;text-align:center;padding:28px;border:1px solid rgba(255,255,255,.12);border-radius:14px;background:#161618}p{color:#A1A1AA;font-size:14px;line-height:1.5}a{color:#34B395}</style></head><body><div><h2>Public sharing is disabled</h2><p>Your organization policy requires signing in to view shared artifacts.</p><p><a href="/">Go to Workspace</a></p></div></body></html>`))
				return
			}
			aid := strings.Trim(strings.TrimPrefix(path, "/s/"), "/")
			if a, err := s.store.Get(aid); err == nil {
				og := fmt.Sprintf(`<meta property="og:title" content="%s"><meta property="og:description" content="Interactive %s — open, export, or remix with any AI."><meta property="og:type" content="website"></head>`,
					html.EscapeString(a.Title), html.EscapeString(string(a.Type)))
				page = []byte(strings.Replace(string(page), "</head>", og, 1))
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(page)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(page)
		return
	}

	// Export endpoint: GET/HEAD /export/{id}.{ext}?v=N
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(path, "/export/") {
		spec := strings.TrimPrefix(path, "/export/")
		dot := strings.LastIndex(spec, ".")
		id, ext := spec, ""
		if dot > 0 {
			id = spec[:dot]
			ext = spec[dot+1:]
		}
		ver := 0
		if vs := r.URL.Query().Get("v"); vs != "" {
			ver, _ = strconv.Atoi(vs)
		}
		a, v, err := s.store.GetVersion(id, ver)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var data []byte
		var ct, fname string
		if strings.EqualFold(ext, "svg") && a.Type == store.TypeWhiteboard && strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("theme")), "light") {
			data = renderWhiteboardSVGThemed(a.Title, v.Content, true)
			ct = "image/svg+xml"
			fname = a.ID + ".svg"
		} else {
			data, ct, fname, err = s.compileExport(r.Context(), a, v, ext)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}

	// SSE live events: GET /api/events
	if r.Method == http.MethodGet && path == "/api/events" {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "streaming unsupported"})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, ": connected\n\n")
		flusher.Flush()

		ch, unsub := s.store.Subscribe(r.URL.Query().Get("id"))
		defer unsub()
		hb := time.NewTicker(20 * time.Second)
		defer hb.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case ev := <-ch:
				b, _ := json.Marshal(ev)
				if _, err := fmt.Fprintf(w, "event: artifact\ndata: %s\n\n", b); err != nil {
					return
				}
				flusher.Flush()
			case <-hb.C:
				if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}

	// Public UI capabilities, branding & SSO identity (never returns secrets)
	if r.Method == http.MethodGet && path == "/api/config" {
		bk := s.org.Brand()
		caller := s.callerIdentity(r)
		allSp := s.org.ListSpaces()
		visSp := make([]Space, 0, len(allSp))
		for _, sp := range allSp {
			if s.org.CanAccessSpace(caller, sp) {
				visSp = append(visSp, sp)
			}
		}
		var polSummary any
		if s.rbac != nil {
			pol := s.rbac.Policy()
			polSummary = map[string]any{
				"require_auth":        pol.RequireAuth,
				"allow_public_shares": pol.AllowPublicShares,
				"allow_external_ai":   pol.AllowExternalAI,
				"certify_policy":      pol.CertifyPolicy,
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"demo_readonly":    s.demoReadOnly,
			"ai_enabled":       s.ai != nil && s.ai.Enabled(),
			"browser_writes":   s.ai != nil && s.ai.BrowserWrites(),
			"auth_required":    s.token != "" && (s.ai == nil || !s.ai.BrowserWrites()),
			// MCP and API clients must send a credential (the browser exemption above does not apply to them).
			"mcp_auth_required": s.token != "" || s.PrivateMode(),
			// Private mode is on and this request has no valid credential: the UI must ask for one.
			"locked":            s.privateLocked(r),
			"private_mode":      s.PrivateMode(),
			"token_set":         s.token != "",
			"version":           s.Version(),
			"commit":            s.commit,
			"current_user":     s.requestUser(r),
			"caller":           caller,
			"policy":           polSummary,
			"brand_name":       bk.CompanyName,
			"brand_accent":     bk.Primary,
			"brand_kit":        bk,
			"spaces":           visSp,
			"providers":        s.ai.ProvidersPublic(),
			"default_provider": s.ai.DefaultProviderID(),
			"public_url":       s.baseURL(r),
			"mcp_url":          s.baseURL(r) + "/mcp",
			"sync_targets":     s.exporter.Capabilities(),
			"storage_oauth":    s.exporter.OAuth().ProviderStatus(),
		})
		return
	}

	// 1-Click Portable Vault Backup: GET /api/backup.zip (Admin-only + ACL-scoped!)
	if r.Method == http.MethodGet && path == "/api/backup.zip" {
		caller, ok := s.requireAdmin(w, r)
		if !ok {
			return
		}
		s.recordAudit(r, caller, "backup.download", "backup.zip", "", "", true)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, sm := range s.store.List("") {
			if !s.org.CanAccessFolder(caller, sm.Folder) {
				continue
			}
			a, v, err := s.store.GetVersion(sm.ID, 0)
			if err != nil {
				continue
			}
			prefix := a.ID
			if a.Folder != "" {
				prefix = strings.Trim(a.Folder, "/") + "/" + a.ID
			}
			// Metadata + full version history JSON
			if mb, err := json.MarshalIndent(a, "", "  "); err == nil {
				if fw, err := zw.Create(prefix + "/artifact.json"); err == nil {
					_, _ = fw.Write(mb)
				}
			}
			// Compiled portable export (.xlsx / .docx / .pptx / .html / .svg / .mmd)
			ext := defaultExt(a.Type)
			if data, _, _, err := s.compileExport(r.Context(), a, v, ext); err == nil && len(data) > 0 {
				if fw, err := zw.Create(prefix + "/" + a.ID + "." + ext); err == nil {
					_, _ = fw.Write(data)
				}
			}
		}
		_ = zw.Close()
		fname := fmt.Sprintf("workspace-backup-%s.zip", time.Now().Format("20060102-1504"))
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
		return
	}

	// Universal Import: POST /api/import
	// Drop or paste a Claude Artifact (.tsx/.html/.svg/.mmd), Excel (.xlsx/.csv),
	// ChatGPT Canvas, or Markdown/Text — imports as a new deliverable OR vN+1 on target_id.
	if r.Method == http.MethodPost && path == "/api/import" {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		var body struct {
			Filename      string `json:"filename"`
			Title         string `json:"title"`
			Content       string `json:"content"`
			ContentBase64 string `json:"content_base64"`
			TargetID      string `json:"target_id"`
			Source        string `json:"source"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 24<<20)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(body.Filename), "."))
		baseTitle := strings.TrimSpace(body.Title)
		if baseTitle == "" && body.Filename != "" {
			baseTitle = strings.TrimSuffix(filepath.Base(body.Filename), filepath.Ext(body.Filename))
			baseTitle = strings.ReplaceAll(strings.ReplaceAll(baseTitle, "-", " "), "_", " ")
		}

		var artType store.ArtifactType
		var finalContent string

		switch ext {
		case "xlsx":
			rawBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.ContentBase64))
			if err != nil || len(rawBytes) == 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid xlsx upload"})
				return
			}
			wbJSON, err := office.ParseXLSX(rawBytes)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			artType = store.TypeSheet
			finalContent = wbJSON
		case "csv":
			rawText := body.Content
			if rawText == "" && body.ContentBase64 != "" {
				if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.ContentBase64)); err == nil {
					rawText = string(b)
				}
			}
			wbJSON, err := office.ParseCSV(baseTitle, rawText)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			artType = store.TypeSheet
			finalContent = wbJSON
		default:
			rawText := body.Content
			if rawText == "" && body.ContentBase64 != "" {
				if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.ContentBase64)); err == nil {
					rawText = string(b)
				}
			}
			artType, finalContent, baseTitle = detectImportedDeliverable(ext, baseTitle, rawText)
		}

		if strings.TrimSpace(finalContent) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "nothing to import"})
			return
		}
		if baseTitle == "" {
			baseTitle = "Imported Deliverable"
		}
		author := strings.TrimSpace(body.Source)
		if author == "" {
			author = "import"
		}

		if strings.TrimSpace(body.TargetID) != "" {
			updated, err := s.store.Update(strings.TrimSpace(body.TargetID), store.UpdateInput{
				Content: finalContent,
				Author:  author,
				Summary: "Imported update",
			})
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			updated = s.maybeCompileReact(r.Context(), updated)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": "updated", "artifact": updated, "urls": s.urlsFor(updated)})
			return
		}

		created, err := s.store.Create(store.CreateInput{
			Title:   baseTitle,
			Type:    artType,
			Content: finalContent,
			Author:  author,
			Summary: "Imported from " + author,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		created = s.maybeCompileReact(r.Context(), created)
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "action": "created", "artifact": created, "urls": s.urlsFor(created)})
		return
	}

	// Inline AI creation: POST /api/ai/create
	if r.Method == http.MethodPost && path == "/api/ai/create" {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		if s.ai == nil || !s.ai.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "AI assistant is not configured"})
			return
		}
		var body struct {
			Prompt   string `json:"prompt"`
			Type     string `json:"type"`
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.Prompt) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "prompt is required"})
			return
		}
		if s.rbac != nil && !s.rbac.AIProviderAllowed(body.Provider) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "AI provider is restricted by organization policy"})
			return
		}
		promptWithBrand := body.Prompt
		if s.org != nil {
			promptWithBrand = body.Prompt + "\n\n[" + s.org.Brand().PromptContext() + "]"
		}
		res, err := s.ai.Create(r.Context(), body.Provider, promptWithBrand, body.Type)
		if err != nil {
			log.Printf("ai/create failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a, err := s.store.Create(store.CreateInput{
			Title:   res.Title,
			Type:    store.ArtifactType(res.Type),
			Content: res.Content,
			Author:  "assistant",
			Summary: res.Summary,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a = s.maybeCompileReact(r.Context(), a)
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "artifact": a, "summary": res.Summary, "urls": s.urlsFor(a)})
		return
	}

	// Inline AI editing: POST /api/ai/edit
	if r.Method == http.MethodPost && path == "/api/ai/edit" {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		if s.ai == nil || !s.ai.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "AI assistant is not configured"})
			return
		}
		var body struct {
			ID          string `json:"id"`
			Instruction string `json:"instruction"`
			Provider    string `json:"provider"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.ID) == "" || strings.TrimSpace(body.Instruction) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id and instruction are required"})
			return
		}
		cur, v, err := s.store.GetVersion(body.ID, 0)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res, err := s.ai.Edit(r.Context(), body.Provider, cur.Title, string(cur.Type), v.Content, body.Instruction)
		if err != nil {
			log.Printf("ai/edit failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		updated, err := s.store.Update(cur.ID, store.UpdateInput{
			Title:   res.Title,
			Content: res.Content,
			Author:  "assistant",
			Summary: res.Summary,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		updated = s.maybeCompileReact(r.Context(), updated)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": updated, "summary": res.Summary, "urls": s.urlsFor(updated)})
		return
	}

	// Conversational Chat-or-Build: POST /api/ai/chat
	if r.Method == http.MethodPost && path == "/api/ai/chat" {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		if s.ai == nil || !s.ai.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "AI assistant is not configured"})
			return
		}
		var body struct {
			ID       string           `json:"id"`
			Message  string           `json:"message"`
			History  []ai.ChatMessage `json:"history"`
			Provider string           `json:"provider"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil || strings.TrimSpace(body.ID) == "" || strings.TrimSpace(body.Message) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id and message are required"})
			return
		}
		cur, v, err := s.store.GetVersion(body.ID, 0)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		cr, err := s.ai.Converse(r.Context(), body.Provider, cur.Title, string(cur.Type), v.Content, body.History, body.Message)
		if err != nil {
			log.Printf("ai/chat failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if !cr.HasArtifact {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":     true,
				"action": "reply",
				"reply":  cr.Reply,
			})
			return
		}
		if cr.Mode == "new" || store.ArtifactType(cr.Artifact.Type) != cur.Type {
			created, err := s.store.Create(store.CreateInput{
				Title:   cr.Artifact.Title,
				Type:    store.ArtifactType(cr.Artifact.Type),
				Content: cr.Artifact.Content,
				Author:  "assistant",
				Summary: cr.Artifact.Summary,
			})
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			created = s.maybeCompileReact(r.Context(), created)
			writeJSON(w, http.StatusCreated, map[string]any{
				"ok":       true,
				"action":   "created",
				"reply":    cr.Reply,
				"artifact": created,
				"urls":     s.urlsFor(created),
			})
			return
		}
		updated, err := s.store.Update(cur.ID, store.UpdateInput{
			Title:   cr.Artifact.Title,
			Content: cr.Artifact.Content,
			Author:  "assistant",
			Summary: cr.Artifact.Summary,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		updated = s.maybeCompileReact(r.Context(), updated)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"action":   "updated",
			"reply":    cr.Reply,
			"artifact": updated,
			"urls":     s.urlsFor(updated),
		})
		return
	}

	// Cross-Modality 1-click Transform: POST /api/ai/transform
	if r.Method == http.MethodPost && path == "/api/ai/transform" {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		if s.ai == nil || !s.ai.Enabled() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "AI assistant is not configured"})
			return
		}
		var body struct {
			ID         string `json:"id"`
			TargetType string `json:"target_type"`
			Provider   string `json:"provider"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || strings.TrimSpace(body.ID) == "" || strings.TrimSpace(body.TargetType) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "id and target_type are required"})
			return
		}
		cur, v, err := s.store.GetVersion(body.ID, 0)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		res, err := s.ai.Transform(r.Context(), body.Provider, cur.Title, string(cur.Type), v.Content, body.TargetType)
		if err != nil {
			log.Printf("ai/transform failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		created, err := s.store.Create(store.CreateInput{
			Title:   res.Title,
			Type:    store.ArtifactType(res.Type),
			Content: res.Content,
			Author:  "assistant",
			Summary: res.Summary,
		})
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		// Automatically record source file & calculation lineage for full transparency.
		srcs, calcs := extractLineageFromArtifact(cur, v)
		if updatedLin, err := s.store.SetLineage(created.ID, srcs, calcs); err == nil {
			created = updatedLin
		}
		created = s.maybeCompileReact(r.Context(), created)
		writeJSON(w, http.StatusCreated, map[string]any{
			"ok":       true,
			"action":   "created",
			"reply":    res.Summary,
			"artifact": created,
			"urls":     s.urlsFor(created),
		})
		return
	}

	// REST API: /api/artifacts...
	if path == "/api/artifacts" {
		switch r.Method {
		case http.MethodGet:
			caller := s.callerIdentity(r)
			rawList := s.store.List(store.ArtifactType(r.URL.Query().Get("type")))
			list := make([]store.Summary, 0, len(rawList))
			for _, it := range rawList {
				if s.org.CanAccessFolder(caller, it.Folder) {
					list = append(list, it)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifacts": list})
		case http.MethodPost:
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			caller := s.callerIdentity(r)
			var in store.CreateInput
			if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
			if !s.canWriteFolder(caller, in.Folder) {
				s.recordAudit(r, caller, "artifact.create.denied", in.ID, in.Folder, "write permission required", false)
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: editor role required for this space"})
				return
			}
			if u := s.requestUser(r); u != "" && (in.Author == "" || in.Author == "human") {
				in.Author = u
			}
			a, err := s.store.Create(in)
			if err != nil {
				code := http.StatusInternalServerError
				if errors.Is(err, store.ErrBadRequest) {
					code = http.StatusBadRequest
				}
				writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			a = s.maybeCompileReact(r.Context(), a)
			s.recordAudit(r, caller, "artifact.create", a.ID, a.Folder, string(a.Type), true)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		}
		return
	}

	if strings.HasPrefix(path, "/api/artifacts/") {
		rest := strings.TrimPrefix(path, "/api/artifacts/")
		parts := strings.Split(rest, "/")
		id := parts[0]

		if len(parts) == 1 {
			switch r.Method {
			case http.MethodGet:
				a, err := s.store.Get(id)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				if !s.org.CanAccessFolder(s.callerIdentity(r), a.Folder) {
					writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
					return
				}
				if r.URL.Query().Get("noview") != "1" {
					s.store.IncrementViews(a.ID)
					a.Views++
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
			case http.MethodPut:
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				caller := s.callerIdentity(r)
				if curArt, gerr := s.store.Get(id); gerr == nil && !s.canWriteFolder(caller, curArt.Folder) {
					s.recordAudit(r, caller, "artifact.update.denied", id, curArt.Folder, "write permission required", false)
					writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: editor role required for this space"})
					return
				}
				var in store.UpdateInput
				if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				if u := s.requestUser(r); u != "" && (in.Author == "" || in.Author == "human") {
					in.Author = u
				}
				a, err := s.store.Update(id, in)
				if err != nil {
					code := http.StatusInternalServerError
					if errors.Is(err, store.ErrNotFound) {
						code = http.StatusNotFound
					}
					writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				a = s.maybeCompileReact(r.Context(), a)
				s.notifySourceUpdated(a.ID, a.Title)
				s.recordAudit(r, caller, "artifact.update", a.ID, a.Folder, fmt.Sprintf("v%d", a.CurrentVersion), true)
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
			case http.MethodPatch:
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				var body struct {
					Title      *string                `json:"title"`
					Folder     *string                `json:"folder"`
					Properties *store.StyleProperties `json:"properties"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				var (
					a   *store.Artifact
					err error
				)
				if body.Title != nil {
					a, err = s.store.Rename(id, *body.Title)
				}
				if err == nil && body.Folder != nil {
					a, err = s.store.MoveFolder(id, *body.Folder)
				}
				if err == nil && body.Properties != nil {
					a, err = s.store.SetProperties(id, *body.Properties)
				}
				if a == nil && err == nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "title, folder, or properties required"})
					return
				}
				if err != nil {
					code := http.StatusBadRequest
					if errors.Is(err, store.ErrNotFound) {
						code = http.StatusNotFound
					}
					writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
			case http.MethodDelete:
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				caller := s.callerIdentity(r)
				folder := ""
				if curArt, gerr := s.store.Get(id); gerr == nil {
					folder = curArt.Folder
					if !s.canWriteFolder(caller, curArt.Folder) {
						s.recordAudit(r, caller, "artifact.delete.denied", id, curArt.Folder, "write permission required", false)
						writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: editor role required for this space"})
						return
					}
				}
				if err := s.store.Delete(id); err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				s.recordAudit(r, caller, "artifact.delete", id, folder, "", true)
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
			default:
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
			}
			return
		}

		sub := parts[1]
		switch sub {
		case "storage":
			// Persistent window.storage REST bridge (supports Personal vs Shared scopes)
			artCheck, aerr := s.store.Get(id)
			if aerr != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": aerr.Error()})
				return
			}
			if !s.org.CanAccessFolder(s.callerIdentity(r), artCheck.Folder) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
				return
			}
			switch r.Method {
			case http.MethodGet:
				scope := s.resolveStorageScope(w, r, r.URL.Query().Get("shared"), nil)
				key := r.URL.Query().Get("key")
				if key != "" {
					val, exists, err := s.store.StorageGetScoped(id, scope, key)
					if err != nil {
						writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": key, "value": val, "exists": exists, "shared": scope == ""})
					return
				}
				kv, err := s.store.StorageListScoped(id, scope, r.URL.Query().Get("prefix"))
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				keys := make([]string, 0, len(kv))
				for k := range kv {
					keys = append(keys, k)
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": keys, "items": kv, "shared": scope == ""})
			case http.MethodPost, http.MethodPut:
				var body struct {
					Key    string `json:"key"`
					Value  string `json:"value"`
					Shared *bool  `json:"shared"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				scope := s.resolveStorageScope(w, r, r.URL.Query().Get("shared"), body.Shared)
				if scope == "" && !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				if err := s.store.StorageSetScoped(id, scope, body.Key, body.Value); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": body.Key, "shared": scope == ""})
			case http.MethodDelete:
				scope := s.resolveStorageScope(w, r, r.URL.Query().Get("shared"), nil)
				if scope == "" && !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				key := r.URL.Query().Get("key")
				if err := s.store.StorageDeleteScoped(id, scope, key); err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": key, "shared": scope == ""})
			default:
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
			}
			return

		case "ai-complete":
			s.handleAppAIComplete(w, r, id)
			return

		case "backend":
			subPath := "/"
			if len(parts) > 2 {
				subPath = "/" + strings.Join(parts[2:], "/")
			}
			s.handleAppBackend(w, r, id, subPath)
			return

		case "diff":
			if r.Method != http.MethodGet {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			a, err := s.store.Get(id)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			toV, _ := strconv.Atoi(r.URL.Query().Get("to"))
			if toV <= 0 {
				toV = a.CurrentVersion
			}
			fromV, _ := strconv.Atoi(r.URL.Query().Get("from"))
			if fromV <= 0 {
				fromV = toV - 1
				if fromV < 1 {
					fromV = 1
				}
			}
			_, v1, e1 := s.store.GetVersion(id, fromV)
			_, v2, e2 := s.store.GetVersion(id, toV)
			if e1 != nil || e2 != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "version not found"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":   true,
				"from": fromV,
				"to":   toV,
				"diff": store.UnifiedDiff(fromV, v1.Content, toV, v2.Content),
			})
			return

		case "certify":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			caller := s.callerIdentity(r)
			if curArt, gerr := s.store.Get(id); gerr == nil && !s.canCertifyFolder(caller, curArt.Folder) {
				s.recordAudit(r, caller, "artifact.certify.denied", id, curArt.Folder, "certification authority required", false)
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: certification restricted by organization policy"})
				return
			}
			var body struct {
				Version int    `json:"version"`
				Note    string `json:"note"`
				Author  string `json:"author"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
			author := strings.TrimSpace(body.Author)
			if author == "" {
				author = caller.User
			}
			s.recordAudit(r, caller, "artifact.certify", id, "", fmt.Sprintf("v%d %s", body.Version, body.Note), true)
			if u := s.requestUser(r); u != "" {
				author = u
			}
			if author == "" {
				author = "Mike"
			}
			a, err := s.store.CertifyVersion(id, body.Version, author, body.Note)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a})
			return

		case "sources":
			if r.Method != http.MethodPost && r.Method != http.MethodPut {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			var body struct {
				Sources      []store.DataSource  `json:"sources"`
				Calculations []store.Calculation `json:"calculations"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
			a, err := s.store.SetLineage(id, body.Sources, body.Calculations)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a})
			return

		case "remix":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			src, v, err := s.store.GetVersion(id, 0)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			author := s.requestUser(r)
			if author == "" {
				author = "human"
			}
			created, err := s.store.Create(store.CreateInput{
				Title:       src.Title + " (Remix)",
				Type:        src.Type,
				Folder:      src.Folder,
				Content:     v.Content,
				Description: src.Description,
				Tags:        src.Tags,
				Author:      author,
				Summary:     "Remixed from " + src.Title,
			})
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if v.CompiledHTML != "" {
				_ = s.store.SetCompiledHTML(created.ID, 1, v.CompiledHTML)
				if refreshed, err := s.store.Get(created.ID); err == nil {
					created = refreshed
				}
			} else {
				created = s.maybeCompileReact(r.Context(), created)
			}
			// Link parent artifact in Context Graph so upstream updates flag this remix automatically
			parentSrc := []store.DataSource{{
				ID:         "parent-" + src.ID,
				Group:      "file",
				Provider:   "Workspace",
				Name:       src.Title,
				Scope:      "snapshot",
				ArtifactID: src.ID,
				UpdatedAt:  src.UpdatedAt,
			}}
			if linked, lerr := s.store.SetLineage(created.ID, parentSrc, src.Calculations); lerr == nil {
				created = linked
			}
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "artifact": created, "urls": s.urlsFor(created)})
			return

		case "revert":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			var body struct {
				Version int    `json:"version"`
				Author  string `json:"author"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
			a, err := s.store.Revert(id, body.Version, body.Author)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			a = s.maybeCompileReact(r.Context(), a)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
			return

		case "comments":
			if len(parts) == 2 && r.Method == http.MethodPost {
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				var body struct {
					Version int      `json:"version"`
					Anchor  string   `json:"anchor"`
					Quote   string   `json:"quote"`
					X       *float64 `json:"x"`
					Y       *float64 `json:"y"`
					Author  string   `json:"author"`
					Text    string   `json:"text"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				author := body.Author
				if u := s.requestUser(r); u != "" && (author == "" || author == "human" || author == "You") {
					author = u
				}
				c, err := s.store.AddCommentPinned(id, body.Version, body.Anchor, body.Quote, author, body.Text, body.X, body.Y)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "comment": c})
				return
			}
			if len(parts) == 2 && r.Method == http.MethodDelete && r.URL.Query().Get("resolved") == "true" {
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				n, err := s.store.ClearResolvedComments(id)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": n})
				return
			}
			if len(parts) == 3 && r.Method == http.MethodPatch {
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				var body struct {
					Resolved bool `json:"resolved"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				c, err := s.store.ResolveComment(id, parts[2], body.Resolved)
				if err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "comment": c})
				return
			}
			if len(parts) == 3 && r.Method == http.MethodDelete {
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				if err := s.store.DeleteComment(id, parts[2]); err != nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": parts[2]})
				return
			}
			if len(parts) == 4 && parts[3] == "reply" && r.Method == http.MethodPost {
				if !s.tokenOK(r) {
					writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
					return
				}
				var body struct {
					Author string `json:"author"`
					Text   string `json:"text"`
				}
				if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				author := body.Author
				if u := s.requestUser(r); u != "" && (author == "" || author == "human" || author == "You") {
					author = u
				}
				c, err := s.store.ReplyComment(id, parts[2], author, body.Text)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "comment": c})
				return
			}

		case "refresh":
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			if r.Method == http.MethodPatch {
				var body store.RefreshPolicy
				if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
					return
				}
				a, err := s.store.SetRefreshPolicy(id, body)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a})
				return
			}
			if r.Method == http.MethodPost {
				a, err := s.RefreshArtifact(r.Context(), id, "manual refresh")
				if err != nil {
					writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "artifact": a, "urls": s.urlsFor(a)})
				return
			}
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
			return

		case "sync":
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return
			}
			var body struct {
				Target        string `json:"target"` // "local_mirror" | "onedrive" | "sharepoint" | "gdrive" | "dropbox"
				Format        string `json:"format"`
				Version       int    `json:"version"`
				DriveID       string `json:"drive_id"`
				Folder        string `json:"folder"`
				ConvertNative bool   `json:"convert_native"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
			a, v, err := s.store.GetVersion(id, body.Version)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			data, ct, fname, err := s.compileExport(r.Context(), a, v, body.Format)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			obo := s.upstreamToken(r)
			target := strings.ToLower(strings.TrimSpace(body.Target))
			folder := strings.TrimSpace(body.Folder)
			driveID := strings.TrimSpace(body.DriveID)
			// Inherit Drive binding from the artifact's Space when not overridden explicitly
			if sp, ok := s.org.GetSpace(a.Folder); ok {
				if target == "" && sp.DriveProvider != "" {
					target = sp.DriveProvider
				}
				if driveID == "" && sp.DriveID != "" {
					driveID = sp.DriveID
				}
				if folder == "" && sp.DriveFolder != "" {
					folder = sp.DriveFolder
				}
			}
			var res csync.UploadResult
			switch target {
			case "local_mirror":
				res, err = s.exporter.PushLocalMirror(folder, fname, data)
			case "onedrive":
				res, err = s.exporter.PushOneDrive(r.Context(), obo, folder, fname, ct, data)
			case "sharepoint":
				res, err = s.exporter.PushSharePoint(r.Context(), obo, driveID, folder, fname, ct, data)
			case "gdrive":
				res, err = s.exporter.PushGDrive(r.Context(), obo, folder, fname, ct, data, body.ConvertNative)
			case "dropbox":
				res, err = s.exporter.PushDropbox(r.Context(), obo, folder, fname, data)
			case "s3":
				res, err = s.exporter.PushS3(r.Context(), folder, fname, ct, data)
			case "gcs":
				res, err = s.exporter.PushGCS(r.Context(), obo, folder, fname, ct, data)
			default:
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "target must be 'local_mirror', 'onedrive', 'sharepoint', 'gdrive', 'dropbox', 's3', or 'gcs'"})
				return
			}
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			// Best-effort portable `.workspace.json` sidecar beside the native file so lineage never locks in
			sidecarName := a.ID + ".workspace.json"
			sidecarBytes := s.BuildSidecarManifest(a, v)
			sidecarSynced := false
			switch target {
			case "local_mirror":
				if _, serr := s.exporter.PushLocalMirror(folder, sidecarName, sidecarBytes); serr == nil {
					sidecarSynced = true
				}
			case "onedrive":
				if _, serr := s.exporter.PushOneDrive(r.Context(), obo, folder, sidecarName, "application/json", sidecarBytes); serr == nil {
					sidecarSynced = true
				}
			case "sharepoint":
				if _, serr := s.exporter.PushSharePoint(r.Context(), obo, driveID, folder, sidecarName, "application/json", sidecarBytes); serr == nil {
					sidecarSynced = true
				}
			case "gdrive":
				if _, serr := s.exporter.PushGDrive(r.Context(), obo, folder, sidecarName, "application/json", sidecarBytes, false); serr == nil {
					sidecarSynced = true
				}
			case "s3":
				if _, serr := s.exporter.PushS3(r.Context(), folder, sidecarName, "application/json", sidecarBytes); serr == nil {
					sidecarSynced = true
				}
			case "gcs":
				if _, serr := s.exporter.PushGCS(r.Context(), obo, folder, sidecarName, "application/json", sidecarBytes); serr == nil {
					sidecarSynced = true
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sync": res, "sidecar_synced": sidecarSynced, "sidecar_file": sidecarName})
			return
		}
	}

	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not found"})
}

// detectImportedDeliverable classifies dropped/pasted content from Claude, ChatGPT,
// Gemini, or local files into our native deliverable types.
func detectImportedDeliverable(ext, title, raw string) (store.ArtifactType, string, string) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.Index(s, "\n"); nl > 0 {
			fence := strings.ToLower(strings.TrimSpace(s[3:nl]))
			inner := s[nl+1:]
			if end := strings.LastIndex(inner, "```"); end >= 0 {
				inner = inner[:end]
			}
			s = strings.TrimSpace(inner)
			if ext == "" && fence != "" {
				ext = fence
			}
		}
	}
	for _, tag := range []string{"<antArtifact", "<artifact"} {
		if idx := strings.Index(s, tag); idx >= 0 {
			if gt := strings.Index(s[idx:], ">"); gt > 0 {
				body := s[idx+gt+1:]
				for _, cl := range []string{"</antArtifact>", "</artifact>"} {
					if cidx := strings.LastIndex(body, cl); cidx >= 0 {
						body = body[:cidx]
					}
				}
				s = strings.TrimSpace(body)
			}
		}
	}

	switch ext {
	case "tsx", "jsx", "react":
		return store.TypeReact, s, title
	case "html", "htm":
		return store.TypeHTML, s, title
	case "svg":
		return store.TypeSVG, s, title
	case "mmd", "mermaid":
		return store.TypeMermaid, s, title
	case "json":
		var probe map[string]any
		if json.Unmarshal([]byte(s), &probe) == nil {
			if _, ok := probe["sheets"]; ok {
				return store.TypeSheet, s, title
			}
			if _, ok := probe["rows"]; ok {
				return store.TypeSheet, s, title
			}
		}
	}

	low := strings.ToLower(s)
	if strings.HasPrefix(low, "<!doctype html") || strings.HasPrefix(low, "<html") {
		return store.TypeHTML, s, title
	}
	if strings.HasPrefix(low, "<svg") {
		return store.TypeSVG, s, title
	}
	if strings.HasPrefix(low, "flowchart ") || strings.HasPrefix(low, "graph ") || strings.HasPrefix(low, "sequencediagram") || strings.HasPrefix(low, "erdiagram") {
		return store.TypeMermaid, s, title
	}
	if strings.Contains(s, "export default") && (strings.Contains(s, "useState") || strings.Contains(s, "React") || strings.Contains(s, "return (")) {
		return store.TypeReact, s, title
	}
	if strings.HasPrefix(s, "{") && strings.Contains(s, `"sheets"`) {
		return store.TypeSheet, s, title
	}
	if strings.Contains(s, "\n---\n") && strings.Contains(s, "# ") {
		if title == "" {
			for _, ln := range strings.Split(s, "\n") {
				if strings.HasPrefix(strings.TrimSpace(ln), "# ") {
					title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "# "))
					break
				}
			}
		}
		return store.TypeSlides, s, title
	}
	if title == "" {
		for _, ln := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "# ") {
				title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ln), "# "))
				break
			}
		}
	}
	return store.TypeDoc, s, title
}

func extractLineageFromArtifact(src *store.Artifact, v store.Version) ([]store.DataSource, []store.Calculation) {
	now := time.Now().UTC()
	srcs := append([]store.DataSource(nil), src.Sources...)
	srcs = append(srcs, store.DataSource{
		ID:         "src-" + src.ID,
		Group:      "file",
		Provider:   "Workspace",
		Name:       src.Title,
		Scope:      "snapshot",
		ArtifactID: src.ID,
		UpdatedAt:  now,
	})
	calcs := append([]store.Calculation(nil), src.Calculations...)
	if src.Type == store.TypeSheet {
		var wb office.Workbook
		if json.Unmarshal([]byte(v.Content), &wb) == nil {
			for i, sh := range wb.Sheets {
				preview := [][]string{}
				if len(sh.Columns) > 0 {
					preview = append(preview, sh.Columns)
				}
				for _, r := range sh.Rows {
					row := make([]string, len(r))
					for j, c := range r {
						row[j] = fmt.Sprint(c)
					}
					preview = append(preview, row)
				}
				calcs = append(calcs, store.Calculation{
					ID:          fmt.Sprintf("calc-%d", i+1),
					Name:        sh.Name,
					Rows:        len(sh.Rows),
					Summary:     fmt.Sprintf("%d columns · live workbook formulas", len(sh.Columns)),
					PreviewRows: preview,
				})
			}
		}
	}
	return srcs, calcs
}
