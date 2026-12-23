package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"chartes/internal/store"
)

// WorkspaceInfo describes an isolated tenant workspace (SaaS multi-tenancy or team spaces).
type WorkspaceInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Owner     string    `json:"owner,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type magicToken struct {
	Email     string
	ExpiresAt time.Time
}

// TenantManager manages isolated per-workspace stores plus zero-dependency HMAC magic-link user sessions.
type TenantManager struct {
	mu           sync.RWMutex
	rootDir      string
	defaultStore *store.Store
	stores       map[string]*store.Store
	meta         map[string]WorkspaceInfo
	secret       []byte
	magic        map[string]magicToken
}

func NewTenantManager(defaultStore *store.Store, signingKey string) *TenantManager {
	rootDir := ""
	if defaultStore != nil {
		rootDir = defaultStore.DataDir()
	}
	sec := []byte(strings.TrimSpace(signingKey))
	if len(sec) < 16 {
		var rnd [32]byte
		_, _ = rand.Read(rnd[:])
		sec = rnd[:]
	}
	tm := &TenantManager{
		rootDir:      rootDir,
		defaultStore: defaultStore,
		stores:       map[string]*store.Store{"default": defaultStore},
		meta: map[string]WorkspaceInfo{
			"default": {ID: "default", Name: "Main Workspace", CreatedAt: time.Now().UTC()},
		},
		secret: sec,
		magic:  map[string]magicToken{},
	}
	if rootDir != "" {
		if b, err := os.ReadFile(filepath.Join(rootDir, ".workspaces.json")); err == nil {
			var list []WorkspaceInfo
			if json.Unmarshal(b, &list) == nil {
				for _, w := range list {
					if w.ID != "" && w.ID != "default" {
						tm.meta[w.ID] = w
					}
				}
			}
		}
	}
	return tm
}

var reWSSlug = regexp.MustCompile(`[^a-z0-9-]+`)

func (tm *TenantManager) List() []WorkspaceInfo {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	out := make([]WorkspaceInfo, 0, len(tm.meta))
	for _, w := range tm.meta {
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == "default" {
			return true
		}
		if out[j].ID == "default" {
			return false
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (tm *TenantManager) Create(name, owner string) (WorkspaceInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return WorkspaceInfo{}, fmt.Errorf("workspace name is required")
	}
	slug := strings.Trim(reWSSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if slug == "" || slug == "default" {
		slug = "ws-" + fmt.Sprintf("%d", time.Now().Unix()%100000)
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if _, exists := tm.meta[slug]; exists {
		var b [2]byte
		_, _ = rand.Read(b[:])
		slug = slug + "-" + hex.EncodeToString(b[:])
	}
	wsDir := filepath.Join(tm.rootDir, "workspaces", slug)
	st, err := store.New(wsDir)
	if err != nil {
		return WorkspaceInfo{}, err
	}
	info := WorkspaceInfo{ID: slug, Name: name, Owner: owner, CreatedAt: time.Now().UTC()}
	tm.meta[slug] = info
	tm.stores[slug] = st
	_ = tm.saveLocked()
	return info, nil
}

func (tm *TenantManager) StoreFor(wsID string) (*store.Store, string) {
	wsID = strings.TrimSpace(wsID)
	if wsID == "" || wsID == "default" {
		return tm.defaultStore, "default"
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if st, ok := tm.stores[wsID]; ok {
		return st, wsID
	}
	if _, ok := tm.meta[wsID]; !ok {
		return tm.defaultStore, "default"
	}
	wsDir := filepath.Join(tm.rootDir, "workspaces", wsID)
	st, err := store.New(wsDir)
	if err != nil {
		return tm.defaultStore, "default"
	}
	tm.stores[wsID] = st
	return st, wsID
}

func (tm *TenantManager) saveLocked() error {
	if tm.rootDir == "" {
		return nil
	}
	list := make([]WorkspaceInfo, 0, len(tm.meta))
	for _, w := range tm.meta {
		if w.ID != "default" {
			list = append(list, w)
		}
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	return os.WriteFile(filepath.Join(tm.rootDir, ".workspaces.json"), b, 0o600)
}

func (tm *TenantManager) IssueMagicLink(email, publicURL string) (string, bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") || len(email) < 5 {
		return "", false, fmt.Errorf("valid email address required")
	}
	var b [24]byte
	_, _ = rand.Read(b[:])
	tok := hex.EncodeToString(b[:])
	tm.mu.Lock()
	tm.magic[tok] = magicToken{Email: email, ExpiresAt: time.Now().Add(15 * time.Minute)}
	tm.mu.Unlock()
	link := fmt.Sprintf("%s/api/auth/verify?token=%s", strings.TrimRight(publicURL, "/"), tok)

	// Send via SMTP when configured; otherwise return link for self-hosted / dev login
	smtpHost := strings.TrimSpace(os.Getenv("CHARTES_SMTP_HOST"))
	if smtpHost != "" {
		port := strings.TrimSpace(os.Getenv("CHARTES_SMTP_PORT"))
		if port == "" {
			port = "587"
		}
		user := strings.TrimSpace(os.Getenv("CHARTES_SMTP_USER"))
		pass := strings.TrimSpace(os.Getenv("CHARTES_SMTP_PASS"))
		from := strings.TrimSpace(os.Getenv("CHARTES_SMTP_FROM"))
		if from == "" {
			from = user
		}
		var auth smtp.Auth
		if user != "" && pass != "" {
			auth = smtp.PlainAuth("", user, pass, smtpHost)
		}
		msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: Sign in to Workspace\r\n\r\nClick to sign in (valid 15 minutes):\r\n%s\r\n", from, email, link)
		if err := smtp.SendMail(smtpHost+":"+port, auth, from, []string{email}, []byte(msg)); err == nil {
			return "", true, nil
		}
	}
	return link, false, nil
}

func (tm *TenantManager) VerifyMagicToken(tok string) (string, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	mt, ok := tm.magic[tok]
	if !ok {
		return "", false
	}
	delete(tm.magic, tok)
	if time.Now().After(mt.ExpiresAt) {
		return "", false
	}
	return mt.Email, true
}

func (tm *TenantManager) SignSession(email string) string {
	payload := fmt.Sprintf("%s|%d", email, time.Now().Add(30*24*time.Hour).Unix())
	mac := hmac.New(sha256.New, tm.secret)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload + "|" + sig))
}

func (tm *TenantManager) SignRichSession(email, orgID string, groups []string) string {
	b, _ := json.Marshal(struct {
		E   string   `json:"e"`
		O   string   `json:"o,omitempty"`
		G   []string `json:"g,omitempty"`
		Exp int64    `json:"exp"`
	}{
		E:   strings.ToLower(strings.TrimSpace(email)),
		O:   strings.TrimSpace(orgID),
		G:   groups,
		Exp: time.Now().Add(30 * 24 * time.Hour).Unix(),
	})
	body := "v2." + base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, tm.secret)
	mac.Write([]byte(body))
	return body + "." + hex.EncodeToString(mac.Sum(nil))
}

func (tm *TenantManager) VerifySessionRich(cookieVal string) (email, orgID string, groups []string, ok bool) {
	if strings.HasPrefix(cookieVal, "v2.") {
		parts := strings.Split(cookieVal, ".")
		if len(parts) != 3 {
			return "", "", nil, false
		}
		body := parts[0] + "." + parts[1]
		mac := hmac.New(sha256.New, tm.secret)
		mac.Write([]byte(body))
		if !hmac.Equal([]byte(parts[2]), []byte(hex.EncodeToString(mac.Sum(nil)))) {
			return "", "", nil, false
		}
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return "", "", nil, false
		}
		var doc struct {
			E   string   `json:"e"`
			O   string   `json:"o"`
			G   []string `json:"g"`
			Exp int64    `json:"exp"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.E == "" || time.Now().Unix() > doc.Exp {
			return "", "", nil, false
		}
		return doc.E, doc.O, doc.G, true
	}
	e, valid := tm.VerifySession(cookieVal)
	return e, "", nil, valid
}

func (tm *TenantManager) SignOpaqueCookie(data string, ttl time.Duration) string {
	exp := time.Now().Add(ttl).Unix()
	body := fmt.Sprintf("%d.%s", exp, base64.RawURLEncoding.EncodeToString([]byte(data)))
	mac := hmac.New(sha256.New, tm.secret)
	mac.Write([]byte(body))
	return body + "." + hex.EncodeToString(mac.Sum(nil))
}

func (tm *TenantManager) VerifyOpaqueCookie(cookieVal string) (string, bool) {
	parts := strings.Split(cookieVal, ".")
	if len(parts) != 3 {
		return "", false
	}
	body := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, tm.secret)
	mac.Write([]byte(body))
	if !hmac.Equal([]byte(parts[2]), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return "", false
	}
	var exp int64
	if _, err := fmt.Sscanf(parts[0], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func (tm *TenantManager) VerifySession(cookieVal string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cookieVal)
	if err != nil {
		return "", false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 3 {
		return "", false
	}
	email, expStr, sig := parts[0], parts[1], parts[2]
	var exp int64
	if _, err := fmt.Sscanf(expStr, "%d", &exp); err != nil || time.Now().Unix() > exp {
		return "", false
	}
	mac := hmac.New(sha256.New, tm.secret)
	mac.Write([]byte(email + "|" + expStr))
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return "", false
	}
	return email, true
}

// handleWorkspacesAndAuthHTTP routes /api/workspaces and /api/auth/{magic-link,verify,me,logout}.
func (s *Server) handleWorkspacesAndAuthHTTP(w http.ResponseWriter, r *http.Request) bool {
	if s.tenants == nil {
		return false
	}
	path := r.URL.Path
	switch path {
	case "/api/workspaces":
		switch r.Method {
		case http.MethodGet:
			_, curWS := s.activeStore(r)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active": curWS, "workspaces": s.tenants.List()})
		case http.MethodPost:
			if !s.tokenOK(r) && s.sessionEmail(r) == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return true
			}
			var body struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return true
			}
			owner := s.requestUser(r)
			ws, err := s.tenants.Create(body.Name, owner)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			http.SetCookie(w, &http.Cookie{Name: "chartes_ws", Value: ws.ID, Path: "/", MaxAge: 86400 * 365, HttpOnly: true, Secure: strings.HasPrefix(s.publicURL, "https://"), SameSite: http.SameSiteLaxMode})
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "workspace": ws})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		}
		return true

	case "/api/workspaces/switch":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
			return true
		}
		var body struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		_, active := s.tenants.StoreFor(body.ID)
		http.SetCookie(w, &http.Cookie{Name: "chartes_ws", Value: active, Path: "/", MaxAge: 86400 * 365, HttpOnly: true, Secure: strings.HasPrefix(s.publicURL, "https://"), SameSite: http.SameSiteLaxMode})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "active": active})
		return true

	case "/api/auth/magic-link":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
			return true
		}
		var body struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return true
		}
		if s.rbac != nil && !s.rbac.DomainAllowed(body.Email) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "email domain is not allowed by organization policy"})
			return true
		}
		link, emailed, err := s.tenants.IssueMagicLink(body.Email, s.publicURL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		devLinks := strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_DEV_MAGIC_LINKS")), "true")
		if !emailed && !devLinks {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "SMTP email delivery is not configured (set CHARTES_SMTP_HOST or CHARTES_DEV_MAGIC_LINKS=true for local dev)"})
			return true
		}
		out := map[string]any{"ok": true, "emailed": emailed}
		if !emailed && devLinks && link != "" {
			out["dev_link"] = link
		}
		writeJSON(w, http.StatusOK, out)
		return true

	case "/api/auth/verify":
		if r.Method != http.MethodGet {
			return false
		}
		email, ok := s.tenants.VerifyMagicToken(r.URL.Query().Get("token"))
		if !ok {
			http.Error(w, "Invalid or expired sign-in link", http.StatusBadRequest)
			return true
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "chartes_session",
			Value:    s.tenants.SignSession(email),
			Path:     "/",
			MaxAge:   86400 * 30,
			HttpOnly: true,
			Secure:   strings.HasPrefix(s.publicURL, "https://"),
			SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, "/", http.StatusFound)
		return true

	case "/api/auth/me":
		caller := s.callerIdentity(r)
		_, activeWS := s.activeStore(r)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"demo_readonly": s.demoReadOnly,
			"user":          caller.User,
			"role":       caller.EffectiveRole(),
			"is_admin":   caller.IsAdmin,
			"can_write":  roleRank(caller.EffectiveRole()) >= roleRank(RoleEditor),
			"via":        caller.Via,
			"groups":     caller.Groups,
			"workspace":  activeWS,
			"workspaces": s.tenants.List(),
		})
		return true

	case "/api/auth/logout":
		http.SetCookie(w, &http.Cookie{Name: "chartes_session", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return true
	}
	return false
}

func (s *Server) sessionIdentity(r *http.Request) (email, orgID string, groups []string) {
	if s.tenants == nil {
		return "", "", nil
	}
	if c, err := r.Cookie("chartes_session"); err == nil && c.Value != "" {
		if e, o, g, ok := s.tenants.VerifySessionRich(c.Value); ok {
			return e, o, g
		}
	}
	return "", "", nil
}

func (s *Server) sessionEmail(r *http.Request) string {
	e, _, _ := s.sessionIdentity(r)
	return e
}

func (s *Server) activeStore(r *http.Request) (*store.Store, string) {
	if s.tenants == nil {
		return s.store, "default"
	}
	wsID := strings.TrimSpace(r.URL.Query().Get("ws"))
	if wsID == "" {
		wsID = strings.TrimSpace(r.Header.Get("X-Workspace-ID"))
	}
	if wsID == "" {
		if c, err := r.Cookie("chartes_ws"); err == nil {
			wsID = c.Value
		}
	}
	return s.tenants.StoreFor(wsID)
}
