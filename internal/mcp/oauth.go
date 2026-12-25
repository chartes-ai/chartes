package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OAuthServer implements lightweight, zero-dependency MCP OAuth 2.1 (RFC 9728,
// RFC 8414, RFC 7591 Dynamic Client Registration, and RFC 7636 S256 PKCE) so
// cloud web clients like claude.ai and chatgpt.com connect natively over HTTPS.
type OAuthServer struct {
	publicURL    string
	workspaceTok string
	brandName    string
	brandAccent  string
	statePath    string

	mu              sync.Mutex
	clients         map[string]oauthClient
	codes           map[string]oauthCode
	tokens          map[string]time.Time
	externalAuthURL string
	codeFails       map[string][]time.Time // wrong access codes per client address
	baseFromRequest bool                   // publicURL is only a default: build links from the request host
	codeRequired    func() bool            // extra reason to demand an access code when no token is set
}

// SetBaseURLFromRequest makes the discovery documents and the WWW-Authenticate
// header follow the host a request arrived on instead of the default public
// URL. Used when no PUBLIC_URL was configured.
func (o *OAuthServer) SetBaseURLFromRequest(v bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.baseFromRequest = v
}

// SetCodeRequired installs a check that makes the sign-in page demand an
// access code even when the server has no token (Private mode). With no token
// there is no code that can match, so sign-in is refused with an explanation.
func (o *OAuthServer) SetCodeRequired(f func() bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.codeRequired = f
}

func (o *OAuthServer) needCode() bool {
	if o.workspaceTok != "" {
		return true
	}
	o.mu.Lock()
	f := o.codeRequired
	o.mu.Unlock()
	return f != nil && f()
}

// SetExternalAuthServer configures an upstream corporate IdP or MCP Gateway authorization server
// advertised via RFC 9728 /.well-known/oauth-protected-resource.
func (o *OAuthServer) SetExternalAuthServer(u string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.externalAuthURL = strings.TrimRight(strings.TrimSpace(u), "/")
}

type oauthClient struct {
	ClientID     string
	ClientName   string
	RedirectURIs []string
	CreatedAt    time.Time
}

type oauthCode struct {
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	ExpiresAt     time.Time
}

type persistedOAuth struct {
	Clients map[string]oauthClient `json:"clients"`
	Tokens  map[string]time.Time   `json:"tokens"`
}

func NewOAuthServer(publicURL, workspaceToken, brandName, brandAccent, statePath string) *OAuthServer {
	if strings.TrimSpace(brandName) == "" || strings.EqualFold(strings.TrimSpace(brandName), "Space") {
		brandName = "Chartes"
	}
	if strings.TrimSpace(brandAccent) == "" {
		brandAccent = "#1E6F5C"
	}
	o := &OAuthServer{
		publicURL:    strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		workspaceTok: strings.TrimSpace(workspaceToken),
		brandName:    brandName,
		brandAccent:  brandAccent,
		statePath:    strings.TrimSpace(statePath),
		clients:      map[string]oauthClient{},
		codes:        map[string]oauthCode{},
		tokens:       map[string]time.Time{},
		codeFails:    map[string][]time.Time{},
	}
	o.loadState()
	return o
}

func (o *OAuthServer) loadState() {
	if o.statePath == "" {
		return
	}
	b, err := os.ReadFile(o.statePath)
	if err != nil {
		return
	}
	var ps persistedOAuth
	if json.Unmarshal(b, &ps) != nil {
		return
	}
	now := time.Now()
	for k, cl := range ps.Clients {
		o.clients[k] = cl
	}
	for tok, exp := range ps.Tokens {
		if now.Before(exp) {
			o.tokens[tok] = exp
		}
	}
}

func (o *OAuthServer) saveStateLocked() {
	if o.statePath == "" {
		return
	}
	now := time.Now()
	liveTokens := make(map[string]time.Time, len(o.tokens))
	for tok, exp := range o.tokens {
		if now.Before(exp) {
			liveTokens[tok] = exp
		}
	}
	ps := persistedOAuth{
		Clients: o.clients,
		Tokens:  liveTokens,
	}
	b, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(o.statePath), 0o755)
	tmp := o.statePath + ".tmp." + randomToken(4)
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, o.statePath)
	}
}

func randomToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (o *OAuthServer) baseURL(r *http.Request) string {
	o.mu.Lock()
	fromReq := o.baseFromRequest
	o.mu.Unlock()
	if o.publicURL != "" && !(fromReq && r != nil && r.Host != "") {
		return o.publicURL
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (o *OAuthServer) ResourceMetadataURL(r *http.Request) string {
	return o.baseURL(r) + "/.well-known/oauth-protected-resource"
}

// ValidateToken checks whether a Bearer token was issued by this OAuth server.
func (o *OAuthServer) ValidateToken(tok string) bool {
	if o == nil || strings.TrimSpace(tok) == "" {
		return false
	}
	now := time.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	exp, ok := o.tokens[tok]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(o.tokens, tok)
		return false
	}
	return true
}

// HandleHTTP serves all OAuth 2.1 discovery, registration, consent, and token routes.
// Returns true if the request path was handled.
func (o *OAuthServer) HandleHTTP(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	switch p {
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
		o.handleProtectedResource(w, r)
		return true
	case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
		o.handleAuthServerMetadata(w, r)
		return true
	case "/oauth/register":
		o.handleRegister(w, r)
		return true
	case "/oauth/authorize":
		o.handleAuthorize(w, r)
		return true
	case "/oauth/token":
		o.handleToken(w, r)
		return true
	default:
		return false
	}
}

func writeOAuthJSON(w http.ResponseWriter, code int, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func (o *OAuthServer) handleProtectedResource(w http.ResponseWriter, r *http.Request) {
	base := o.baseURL(r)
	o.mu.Lock()
	ext := o.externalAuthURL
	o.mu.Unlock()
	servers := []string{base}
	if ext != "" && !strings.EqualFold(ext, base) {
		servers = []string{ext, base}
	}
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    servers,
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"artifacts:read", "artifacts:write"},
	})
}

func (o *OAuthServer) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := o.baseURL(r)
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"artifacts:read", "artifacts:write"},
	})
}

func (o *OAuthServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOAuthJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	for _, ru := range req.RedirectURIs {
		u, err := url.Parse(ru)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
			return
		}
	}
	cid := "mcp_" + randomToken(12)
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "AI Assistant"
	}
	o.mu.Lock()
	o.clients[cid] = oauthClient{
		ClientID:     cid,
		ClientName:   name,
		RedirectURIs: req.RedirectURIs,
		CreatedAt:    time.Now(),
	}
	o.saveStateLocked()
	o.mu.Unlock()

	writeOAuthJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  cid,
		"client_name":                name,
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code"},
		"response_types":             []string{"code"},
	})
}

func (o *OAuthServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		clientID := strings.TrimSpace(q.Get("client_id"))
		redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
		state := q.Get("state")
		challenge := strings.TrimSpace(q.Get("code_challenge"))
		method := strings.TrimSpace(q.Get("code_challenge_method"))
		if redirectURI == "" || challenge == "" || (method != "" && method != "S256") {
			http.Error(w, "Missing required OAuth PKCE parameters (redirect_uri, code_challenge)", http.StatusBadRequest)
			return
		}
		clientName := "AI Assistant"
		o.mu.Lock()
		if cl, ok := o.clients[clientID]; ok {
			clientName = cl.ClientName
		}
		o.mu.Unlock()
		o.renderConsentPage(w, clientID, clientName, redirectURI, state, challenge, "")
		return
	}
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		clientID := strings.TrimSpace(r.FormValue("client_id"))
		redirectURI := strings.TrimSpace(r.FormValue("redirect_uri"))
		state := r.FormValue("state")
		challenge := strings.TrimSpace(r.FormValue("code_challenge"))
		accessCode := strings.TrimSpace(r.FormValue("access_code"))

		u, err := url.Parse(redirectURI)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			http.Error(w, "Invalid redirect_uri", http.StatusBadRequest)
			return
		}
		if o.needCode() {
			if o.workspaceTok == "" {
				o.renderConsentPage(w, clientID, "AI Assistant", redirectURI, state, challenge, "This server is in Private mode without an access token, so browser sign-in is unavailable. Connect with an API key header instead, or restart the server with CHARTES_TOKEN set.")
				return
			}
			addr := remoteHost(r)
			if wait := o.accessCodeLockout(addr); wait > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
				http.Error(w, fmt.Sprintf("Too many incorrect access codes. Try again in %d minutes.", int(wait.Minutes())+1), http.StatusTooManyRequests)
				return
			}
			if subtle.ConstantTimeCompare([]byte(accessCode), []byte(o.workspaceTok)) != 1 {
				o.recordAccessCodeFailure(addr)
				msg := "Incorrect access token. Enter the CHARTES_TOKEN this server was started with."
				if strings.HasPrefix(accessCode, "ka_live_") {
					msg = "That is an API key. This page takes the server access token (CHARTES_TOKEN). To connect with an API key, add it to your client as the header Authorization: Bearer <key> (see Connect AI in the app)."
				}
				msg += fmt.Sprintf(" After %d wrong tries, sign-in from your address is paused for %d minutes.", accessCodeMaxFails, int(accessCodeWindow.Minutes()))
				o.renderConsentPage(w, clientID, "AI Assistant", redirectURI, state, challenge, msg)
				return
			}
		}
		code := randomToken(24)
		o.mu.Lock()
		o.codes[code] = oauthCode{
			ClientID:      clientID,
			RedirectURI:   redirectURI,
			CodeChallenge: challenge,
			ExpiresAt:     time.Now().Add(5 * time.Minute),
		}
		o.mu.Unlock()

		vq := u.Query()
		vq.Set("code", code)
		if state != "" {
			vq.Set("state", state)
		}
		u.RawQuery = vq.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
		return
	}
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// Wrong access codes are limited per connecting address, so the workspace
// token cannot be guessed through the sign-in form. The address is the TCP
// peer, never a forwarded header: a header can be forged to dodge the limit.
// Behind a reverse proxy every visitor shares the proxy's address, which
// makes the limit global there; that is the safe direction.
const (
	accessCodeMaxFails = 10
	accessCodeWindow   = 10 * time.Minute
	accessCodeMaxAddrs = 20000
)

func remoteHost(r *http.Request) string {
	if h, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil {
		return h
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// accessCodeLockout returns how long addr must wait before trying again, or 0.
func (o *OAuthServer) accessCodeLockout(addr string) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	cutoff := time.Now().Add(-accessCodeWindow)
	fails := o.codeFails[addr]
	for len(fails) > 0 && fails[0].Before(cutoff) {
		fails = fails[1:]
	}
	if len(fails) == 0 {
		delete(o.codeFails, addr)
		return 0
	}
	o.codeFails[addr] = fails
	if len(fails) < accessCodeMaxFails {
		return 0
	}
	return time.Until(fails[0].Add(accessCodeWindow))
}

func (o *OAuthServer) recordAccessCodeFailure(addr string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.codeFails) >= accessCodeMaxAddrs {
		cutoff := time.Now().Add(-accessCodeWindow)
		for k, v := range o.codeFails {
			if len(v) == 0 || v[len(v)-1].Before(cutoff) {
				delete(o.codeFails, k)
			}
		}
		if len(o.codeFails) >= accessCodeMaxAddrs {
			o.codeFails = map[string][]time.Time{}
		}
	}
	o.codeFails[addr] = append(o.codeFails[addr], time.Now())
}

func (o *OAuthServer) renderConsentPage(w http.ResponseWriter, clientID, clientName, redirectURI, state, challenge, errMsg string) {
	needCode := o.needCode()
	errHTML := ""
	if errMsg != "" {
		errHTML = fmt.Sprintf(`<div style="color:#cc3d3d;background:rgba(204,61,61,.08);border:1px solid rgba(204,61,61,.2);padding:9px 12px;border-radius:9px;font-size:13px">%s</div>`, html.EscapeString(errMsg))
	}
	inputHTML := ""
	if needCode {
		inputHTML = `<input name="access_code" type="password" required autofocus placeholder="Server access token (CHARTES_TOKEN)" style="width:100%;padding:10px 12px;border-radius:10px;border:1px solid rgba(28,27,24,.18);background:#FAF9F5;font-size:14px;outline:none">
  <p style="font-size:12.5px">Enter the access token this server was started with (the <b>CHARTES_TOKEN</b> setting). API keys made in Settings are not entered here: add one to your client as the header <code>Authorization: Bearer &lt;key&gt;</code> instead.</p>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Authorize %s</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#F5F4EF;color:#1F1E1C;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Inter,sans-serif;padding:20px}
.card{width:min(420px,100%%);background:#fff;border:1px solid rgba(28,27,24,.1);border-radius:18px;padding:28px;box-shadow:0 16px 48px rgba(20,19,17,.08);display:flex;flex-direction:column;gap:14px}
h1{margin:0;font-size:22px;font-weight:600;letter-spacing:-.02em}p{margin:0;color:#625E57;font-size:13.5px;line-height:1.55}
button{width:100%%;padding:10px 14px;border-radius:10px;border:none;background:%s;color:#fff;font-size:14px;font-weight:600;cursor:pointer}
button:hover{filter:brightness(1.06)}</style></head><body>
<form class="card" method="POST" action="/oauth/authorize">
  <h1>Connect %s</h1>
  <p><b>%s</b> is requesting permission to create, read, and update deliverables in your <b>%s</b>.</p>
  %s
  <input type="hidden" name="client_id" value="%s">
  <input type="hidden" name="redirect_uri" value="%s">
  <input type="hidden" name="state" value="%s">
  <input type="hidden" name="code_challenge" value="%s">
  %s
  <button type="submit">Approve &amp; Connect</button>
</form></body></html>`,
		html.EscapeString(o.brandName),
		html.EscapeString(o.brandAccent),
		html.EscapeString(o.brandName),
		html.EscapeString(clientName),
		html.EscapeString(o.brandName),
		errHTML,
		html.EscapeString(clientID),
		html.EscapeString(redirectURI),
		html.EscapeString(state),
		html.EscapeString(challenge),
		inputHTML,
	)
}

func (o *OAuthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOAuthJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	var grantType, code, verifier, redirectURI string
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var j map[string]string
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&j)
		grantType, code, verifier, redirectURI = j["grant_type"], j["code"], j["code_verifier"], j["redirect_uri"]
	} else {
		_ = r.ParseForm()
		grantType = r.FormValue("grant_type")
		code = r.FormValue("code")
		verifier = r.FormValue("code_verifier")
		redirectURI = r.FormValue("redirect_uri")
	}
	if grantType != "authorization_code" || strings.TrimSpace(code) == "" || strings.TrimSpace(verifier) == "" {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	o.mu.Lock()
	rec, ok := o.codes[code]
	if ok {
		delete(o.codes, code)
	}
	o.mu.Unlock()

	if !ok || time.Now().After(rec.ExpiresAt) {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	if redirectURI != "" && redirectURI != rec.RedirectURI {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	// Verify PKCE S256: base64url(sha256(verifier)) == code_challenge
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(computed), []byte(rec.CodeChallenge)) != 1 {
		writeOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}

	accessTok := "ka_oauth_" + randomToken(28)
	o.mu.Lock()
	o.tokens[accessTok] = time.Now().Add(30 * 24 * time.Hour)
	o.saveStateLocked()
	o.mu.Unlock()

	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token": accessTok,
		"token_type":   "Bearer",
		"expires_in":   int((30 * 24 * time.Hour).Seconds()),
		"scope":        "artifacts:read artifacts:write",
	})
}
