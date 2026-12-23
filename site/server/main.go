package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxBodyBytes    = 1024
	maxEmailLen     = 254
	defaultLimitRPM = 5
	rateWindow      = time.Minute
)

var emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]{2,}$`)

type waitlistEntry struct {
	Email    string `json:"email"`
	JoinedAt string `json:"joined_at"`
}

// WaitlistStore persists email signups as append-only JSONL on a mounted volume
// while keeping an in-memory map for O(1) idempotent duplicate checks.
type WaitlistStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]waitlistEntry
}

func NewWaitlistStore(path string) (*WaitlistStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("waitlist path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create waitlist dir: %w", err)
	}
	ws := &WaitlistStore{
		path:    path,
		entries: make(map[string]waitlistEntry),
	}
	if err := ws.load(); err != nil {
		return nil, err
	}
	return ws, nil
}

func (w *WaitlistStore) load() error {
	f, err := os.Open(w.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open waitlist file: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e waitlistEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Email == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(e.Email))
		if _, exists := w.entries[key]; !exists {
			e.Email = key
			w.entries[key] = e
		}
	}
	return sc.Err()
}

// Add records email with now if not already present. Repeat signups are a no-op
// that preserve the original joined_at timestamp.
func (w *WaitlistStore) Add(email string, now time.Time) (added bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if _, exists := w.entries[email]; exists {
		return false, nil
	}

	entry := waitlistEntry{
		Email:    email,
		JoinedAt: now.UTC().Format(time.RFC3339),
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return false, err
	}
	b = append(b, '\n')

	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return false, fmt.Errorf("open waitlist for append: %w", err)
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("write waitlist entry: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("sync waitlist entry: %w", err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close waitlist file: %w", err)
	}

	w.entries[email] = entry
	return true, nil
}

func (w *WaitlistStore) List() []waitlistEntry {
	w.mu.Lock()
	defer w.mu.Unlock()

	out := make([]waitlistEntry, 0, len(w.entries))
	for _, e := range w.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].JoinedAt == out[j].JoinedAt {
			return out[i].Email < out[j].Email
		}
		return out[i].JoinedAt < out[j].JoinedAt
	})
	return out
}

// ipLimiter implements a bounded per-IP sliding window rate limiter.
type ipLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	hits    map[string][]time.Time
	lastGC  time.Time
}

func newIPLimiter(limit int, window time.Duration) *ipLimiter {
	if limit <= 0 {
		limit = defaultLimitRPM
	}
	if window <= 0 {
		window = rateWindow
	}
	return &ipLimiter{
		limit:  limit,
		window: window,
		hits:   make(map[string][]time.Time),
	}
}

func (l *ipLimiter) Allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-l.window)
	if now.Sub(l.lastGC) > l.window {
		for k, ts := range l.hits {
			kept := ts[:0]
			for _, t := range ts {
				if t.After(cutoff) {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(l.hits, k)
			} else {
				l.hits[k] = kept
			}
		}
		l.lastGC = now
	}

	ts := l.hits[ip]
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[ip] = kept
		return false
	}
	l.hits[ip] = append(kept, now)
	return true
}

type SiteServer struct {
	siteDir    string
	store      *WaitlistStore
	limiter    *ipLimiter
	adminToken string
	nowFn      func() time.Time
}

func NewSiteServer(siteDir string, store *WaitlistStore, adminToken string, limitRPM int) *SiteServer {
	return &SiteServer{
		siteDir:    siteDir,
		store:      store,
		limiter:    newIPLimiter(limitRPM, rateWindow),
		adminToken: strings.TrimSpace(adminToken),
		nowFn:      time.Now,
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func requestHost(r *http.Request) string {
	if xf := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xf != "" {
		if idx := strings.IndexByte(xf, ','); idx >= 0 {
			xf = xf[:idx]
		}
		return strings.ToLower(strings.TrimSpace(xf))
	}
	return strings.ToLower(strings.TrimSpace(r.Host))
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx >= 0 {
			xff = xff[:idx]
		}
		if ip := strings.TrimSpace(xff); ip != "" {
			return ip
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func sameOrigin(originHeader, reqHost string) bool {
	if strings.TrimSpace(originHeader) == "" {
		return true
	}
	u, err := url.Parse(originHeader)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(u.Host, reqHost)
}

func (s *SiteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")

	if r.URL.Path == "/health" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	// Permanent redirect from www.<domain> to apex https://<domain>
	host := requestHost(r)
	if strings.HasPrefix(host, "www.") && len(host) > 4 {
		apex := strings.TrimPrefix(host, "www.")
		target := "https://" + apex + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}

	switch r.URL.Path {
	case "/api/waitlist":
		s.handleWaitlist(w, r, host)
		return
	case "/api/waitlist/export":
		s.handleWaitlistExport(w, r)
		return
	}

	s.handleStatic(w, r)
}

func (s *SiteServer) handleWaitlist(w http.ResponseWriter, r *http.Request, reqHost string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}

	if !sameOrigin(r.Header.Get("Origin"), reqHost) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden"})
		return
	}

	now := s.nowFn()
	if !s.limiter.Allow(clientIP(r), now) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "rate_limited"})
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "too_large"})
		return
	}

	var body struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(body.Email))
	if len(email) == 0 || len(email) > maxEmailLen || !emailRe.MatchString(email) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_email"})
		return
	}

	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "waitlist_unavailable"})
		return
	}
	if _, err := s.store.Add(email, now); err != nil {
		log.Printf("waitlist write error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "storage_error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *SiteServer) handleWaitlistExport(w http.ResponseWriter, r *http.Request) {
	if s.adminToken == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not_found"})
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
	if subtle.ConstantTimeCompare([]byte(tok), []byte(s.adminToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}

	entries := s.store.List()
	if strings.EqualFold(r.URL.Query().Get("format"), "csv") {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="chartes-waitlist.csv"`)
		w.Header().Set("Cache-Control", "no-store")
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"email", "joined_at"})
		for _, e := range entries {
			_ = cw.Write([]string{e.Email, e.JoinedAt})
		}
		cw.Flush()
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"count":   len(entries),
		"entries": entries,
	})
}

func (s *SiteServer) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	clean := filepath.Clean("/" + r.URL.Path)
	if clean == "/" || clean == "/index.html" {
		// Content negotiation for AI agents requesting markdown/plain text at /
		acc := strings.ToLower(r.Header.Get("Accept"))
		if clean == "/" && (strings.Contains(acc, "text/markdown") || (strings.Contains(acc, "text/plain") && !strings.Contains(acc, "text/html"))) {
			llmsPath := filepath.Join(s.siteDir, "llms.txt")
			if _, err := os.Stat(llmsPath); err == nil {
				w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
				w.Header().Set("Cache-Control", "public, max-age=300")
				w.Header().Set("Vary", "Accept")
				http.ServeFile(w, r, llmsPath)
				return
			}
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("Vary", "Accept")
		http.ServeFile(w, r, filepath.Join(s.siteDir, "index.html"))
		return
	}

	// Machine-readable agent discovery files
	switch clean {
	case "/llms.txt", "/AGENTS.md", "/agents.md", "/SKILL.md", "/skill.md":
		name := strings.TrimPrefix(clean, "/")
		if name == "agents.md" {
			name = "AGENTS.md"
		} else if name == "skill.md" {
			name = "SKILL.md"
		}
		full := filepath.Join(s.siteDir, name)
		if _, err := os.Stat(full); err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(name, ".md") {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		http.ServeFile(w, r, full)
		return
	}

	rel := strings.TrimPrefix(clean, "/")
	// Never expose server source, build files, or dotfiles if siteDir points at site/
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || seg == "server" || seg == "Dockerfile" || seg == "railway.json" {
			http.NotFound(w, r)
			return
		}
	}
	full := filepath.Join(s.siteDir, filepath.FromSlash(rel))
	st, err := os.Stat(full)
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, full)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	port := envOr("PORT", "8080")
	siteDir := envOr("SITE_DIR", "/srv/public")
	waitlistFile := envOr("WAITLIST_FILE", "/data/waitlist.jsonl")
	adminToken := os.Getenv("WAITLIST_ADMIN_TOKEN")

	store, err := NewWaitlistStore(waitlistFile)
	if err != nil {
		log.Fatalf("init waitlist store: %v", err)
	}
	srv := NewSiteServer(siteDir, store, adminToken, defaultLimitRPM)

	httpSrv := &http.Server{
		Addr:              "0.0.0.0:" + port,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("chartes-site listening on :%s (site=%s, waitlist=%s, export_enabled=%v)", port, siteDir, waitlistFile, strings.TrimSpace(adminToken) != "")
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("listen: %v", err)
	}
}
