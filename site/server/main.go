package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/smtp"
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
	Email          string `json:"email"`
	JoinedAt       string `json:"joined_at"`
	OptIn          bool   `json:"opt_in"`
	Status         string `json:"status"` // pending | confirmed | unsubscribed
	ConfirmedAt    string `json:"confirmed_at,omitempty"`
	UnsubscribedAt string `json:"unsubscribed_at,omitempty"`
}

// WaitlistStore persists email signups and opt-in status transitions as an
// append-only JSONL log on a mounted volume while keeping an in-memory map
// for O(1) idempotent lookups.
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
		e.Email = key
		if e.Status == "" {
			e.Status = "pending"
		}
		if prev, exists := w.entries[key]; exists {
			// Always preserve the earliest joined_at date
			if prev.JoinedAt != "" {
				e.JoinedAt = prev.JoinedAt
			}
			if e.ConfirmedAt == "" {
				e.ConfirmedAt = prev.ConfirmedAt
			}
		}
		w.entries[key] = e
	}
	return sc.Err()
}

func (w *WaitlistStore) appendLocked(entry waitlistEntry) error {
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	b = append(b, '\n')

	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open waitlist for append: %w", err)
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return fmt.Errorf("write waitlist entry: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync waitlist entry: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close waitlist file: %w", err)
	}
	w.entries[entry.Email] = entry
	return nil
}

// Add records email with opt-in consent if not already present (or re-opts in
// if previously unsubscribed). Repeat active signups are a no-op that preserve
// the original joined_at timestamp.
func (w *WaitlistStore) Add(email string, optIn bool, now time.Time) (added bool, cur waitlistEntry, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if prev, exists := w.entries[email]; exists {
		if prev.Status != "unsubscribed" {
			return false, prev, nil
		}
		// Previously unsubscribed user is explicitly opting back in
		updated := prev
		updated.OptIn = optIn
		updated.Status = "pending"
		updated.UnsubscribedAt = ""
		if err := w.appendLocked(updated); err != nil {
			return false, waitlistEntry{}, err
		}
		return true, updated, nil
	}

	entry := waitlistEntry{
		Email:    email,
		JoinedAt: now.UTC().Format(time.RFC3339),
		OptIn:    optIn,
		Status:   "pending",
	}
	if err := w.appendLocked(entry); err != nil {
		return false, waitlistEntry{}, err
	}
	return true, entry, nil
}

// Confirm marks a pending signup as confirmed. changed reports whether this
// call did that, so a replayed link can be told apart from the first click.
func (w *WaitlistStore) Confirm(email string, now time.Time) (entry waitlistEntry, found, changed bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	prev, exists := w.entries[email]
	if !exists {
		return waitlistEntry{}, false, false, nil
	}
	// Only a pending signup can be confirmed. An unsubscribed address stays
	// unsubscribed: confirmation links never expire, so an old one replayed by
	// a mail scanner or a second click must not put the address back on the
	// list. Rejoining takes a fresh signup, which sets the entry to pending.
	if prev.Status != "pending" {
		return prev, true, false, nil
	}
	updated := prev
	updated.Status = "confirmed"
	updated.OptIn = true
	updated.ConfirmedAt = now.UTC().Format(time.RFC3339)
	updated.UnsubscribedAt = ""
	if err := w.appendLocked(updated); err != nil {
		return waitlistEntry{}, false, false, err
	}
	return updated, true, true, nil
}

func (w *WaitlistStore) Unsubscribe(email string, now time.Time) (waitlistEntry, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	prev, exists := w.entries[email]
	if !exists {
		return waitlistEntry{}, false, nil
	}
	if prev.Status == "unsubscribed" {
		return prev, true, nil
	}
	updated := prev
	updated.Status = "unsubscribed"
	updated.OptIn = false
	updated.UnsubscribedAt = now.UTC().Format(time.RFC3339)
	if err := w.appendLocked(updated); err != nil {
		return waitlistEntry{}, false, err
	}
	return updated, true, nil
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

// Mailer sends waitlist confirmation and owner notification emails using either
// Resend's HTTP API (RESEND_API_KEY) or standard SMTP (SMTP_HOST).
type Mailer interface {
	Enabled() bool
	Send(ctx context.Context, to, subject, textBody, htmlBody string) error
}

type envMailer struct {
	resendKey string
	smtpHost  string
	smtpPort  string
	smtpUser  string
	smtpPass  string
	from      string
	client    *http.Client
}

func newEnvMailer() *envMailer {
	return &envMailer{
		resendKey: strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
		smtpHost:  strings.TrimSpace(os.Getenv("SMTP_HOST")),
		smtpPort:  envOr("SMTP_PORT", "587"),
		smtpUser:  strings.TrimSpace(os.Getenv("SMTP_USER")),
		smtpPass:  strings.TrimSpace(os.Getenv("SMTP_PASS")),
		from:      envOr("MAIL_FROM", "Chartes <hello@chartes.ai>"),
		client:    &http.Client{Timeout: 8 * time.Second},
	}
}

func (m *envMailer) Enabled() bool {
	return m != nil && (m.resendKey != "" || m.smtpHost != "")
}

func (m *envMailer) Send(ctx context.Context, to, subject, textBody, htmlBody string) error {
	if !m.Enabled() {
		return nil
	}
	if m.resendKey != "" {
		payload := map[string]any{
			"from":    m.from,
			"to":      []string{to},
			"subject": subject,
			"text":    textBody,
			"html":    htmlBody,
		}
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+m.resendKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := m.client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("resend status %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
		}
		return nil
	}

	// Standard SMTP fallback
	fromAddr := m.from
	if i := strings.IndexByte(fromAddr, '<'); i >= 0 {
		if j := strings.IndexByte(fromAddr[i:], '>'); j > 1 {
			fromAddr = fromAddr[i+1 : i+j]
		}
	}
	var auth smtp.Auth
	if m.smtpUser != "" {
		auth = smtp.PlainAuth("", m.smtpUser, m.smtpPass, m.smtpHost)
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n",
		m.from, to, subject, textBody)
	return smtp.SendMail(net.JoinHostPort(m.smtpHost, m.smtpPort), auth, fromAddr, []string{to}, []byte(msg))
}

// ipLimiter implements a bounded per-IP sliding window rate limiter.
type ipLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string][]time.Time
	lastGC time.Time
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
	publicURL  string
	notifyTo   string
	mailer     Mailer
	nowFn      func() time.Time
}

func NewSiteServer(siteDir string, store *WaitlistStore, adminToken string, limitRPM int) *SiteServer {
	return &SiteServer{
		siteDir:    siteDir,
		store:      store,
		limiter:    newIPLimiter(limitRPM, rateWindow),
		adminToken: strings.TrimSpace(adminToken),
		publicURL:  strings.TrimRight(envOr("PUBLIC_URL", "https://chartes.ai"), "/"),
		notifyTo:   strings.TrimSpace(os.Getenv("WAITLIST_NOTIFY_TO")),
		mailer:     newEnvMailer(),
		nowFn:      time.Now,
	}
}

func (s *SiteServer) signActionToken(action, email string) string {
	secret := s.adminToken
	if secret == "" {
		return ""
	}
	payload := action + "|" + email
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (s *SiteServer) verifyActionToken(expectedAction, token string) (string, bool) {
	if s.adminToken == "" {
		return "", false
	}
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 {
		return "", false
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(s.adminToken))
	mac.Write(rawPayload)
	wantSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, wantSig) {
		return "", false
	}
	action, email, ok := strings.Cut(string(rawPayload), "|")
	if !ok || action != expectedAction || email == "" {
		return "", false
	}
	return email, true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeStatusHTML(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1.0"><title>%s</title><style>body{font-family:Inter,-apple-system,BlinkMacSystemFont,sans-serif;background:#F8F8F6;color:#121316;display:grid;place-items:center;min-height:100vh;margin:0;padding:24px}.card{max-width:440px;width:100%%;background:#fff;border:1px solid rgba(18,19,22,.12);border-radius:10px;padding:28px;display:flex;flex-direction:column;gap:14px}h1{font-size:20px;margin:0;letter-spacing:-.02em}p{margin:0;font-size:14px;color:#555861;line-height:1.55}.acts{display:flex;gap:10px;padding-top:6px}a{display:inline-flex;align-items:center;height:34px;padding:0 14px;border-radius:7px;font-size:13px;font-weight:500;text-decoration:none}a.pri{background:#121316;color:#fff}a.out{border:1px solid rgba(18,19,22,.2);color:#121316}</style></head><body><div class="card"><h1>%s</h1><p>%s</p><div class="acts"><a class="pri" href="https://demo.chartes.ai">Open Live Demo</a><a class="out" href="https://chartes.ai">Back to chartes.ai</a></div></div></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))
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

// siteCSP limits what the page may load and where it may send data. The page
// uses inline scripts and styles, so those stay allowed; everything else is
// same-origin apart from Google Fonts.
const siteCSP = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// csvSafe stops a spreadsheet from running a cell as a formula when the
// export is opened: values that start with =, +, - or @ get a leading quote.
func csvSafe(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

func (s *SiteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", siteCSP)
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	}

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
	case "/api/waitlist/confirm":
		s.handleWaitlistConfirm(w, r)
		return
	case "/api/waitlist/unsubscribe":
		s.handleWaitlistUnsubscribe(w, r)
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
		OptIn *bool  `json:"opt_in"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}
	if body.OptIn != nil && !*body.OptIn {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "opt_in_required"})
		return
	}
	optIn := body.OptIn == nil || *body.OptIn

	email := strings.ToLower(strings.TrimSpace(body.Email))
	if len(email) == 0 || len(email) > maxEmailLen || !emailRe.MatchString(email) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_email"})
		return
	}

	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "waitlist_unavailable"})
		return
	}
	added, entry, err := s.store.Add(email, optIn, now)
	if err != nil {
		log.Printf("waitlist write error: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "storage_error"})
		return
	}

	confirmationSent := false
	if s.mailer != nil && s.mailer.Enabled() && entry.Status == "pending" {
		if tok := s.signActionToken("confirm", email); tok != "" {
			unsubTok := s.signActionToken("unsubscribe", email)
			confirmURL := s.publicURL + "/api/waitlist/confirm?token=" + url.QueryEscape(tok)
			unsubURL := s.publicURL + "/api/waitlist/unsubscribe?token=" + url.QueryEscape(unsubTok)
			textBody := fmt.Sprintf(
				"Confirm your spot on the Chartes Cloud early-access list:\n\n%s\n\nIf you did not request this, you can ignore this email or unsubscribe here:\n%s\n",
				confirmURL, unsubURL,
			)
			htmlBody := fmt.Sprintf(
				`<p>Click below to confirm your email for the Chartes Cloud early-access list:</p><p><a href="%s" style="display:inline-block;padding:10px 16px;background:#121316;color:#fff;text-decoration:none;border-radius:6px;font-weight:500">Confirm email</a></p><p style="font-size:12px;color:#666">If you did not request this, ignore this message or <a href="%s">unsubscribe</a>.</p>`,
				html.EscapeString(confirmURL), html.EscapeString(unsubURL),
			)
			if err := s.mailer.Send(r.Context(), email, "Confirm your Chartes Cloud early-access spot", textBody, htmlBody); err != nil {
				log.Printf("waitlist confirmation mail error for %s: %v", email, err)
			} else {
				confirmationSent = true
			}
		}
		if added && s.notifyTo != "" {
			_ = s.mailer.Send(r.Context(), s.notifyTo, "New Chartes Cloud waitlist signup",
				fmt.Sprintf("New signup: %s at %s (status: pending confirmation)\n", email, entry.JoinedAt),
				fmt.Sprintf("<p>New Chartes Cloud waitlist signup: <b>%s</b> (%s, pending confirmation).</p>", html.EscapeString(email), html.EscapeString(entry.JoinedAt)),
			)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"status":            entry.Status,
		"confirmation_sent": confirmationSent,
	})
}

func (s *SiteServer) handleWaitlistConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	email, ok := s.verifyActionToken("confirm", r.URL.Query().Get("token"))
	if !ok {
		writeStatusHTML(w, http.StatusBadRequest, "Invalid confirmation link", "This confirmation link is invalid or malformed.")
		return
	}
	entry, found, newlyConfirmed, err := s.store.Confirm(email, s.nowFn())
	if err != nil {
		log.Printf("waitlist confirm error: %v", err)
		writeStatusHTML(w, http.StatusInternalServerError, "Something went wrong", "Could not update your confirmation status right now. Please try again.")
		return
	}
	if !found {
		writeStatusHTML(w, http.StatusNotFound, "Signup not found", "We could not find a matching waitlist signup for that link.")
		return
	}
	if entry.Status == "unsubscribed" {
		writeStatusHTML(w, http.StatusOK, "You are unsubscribed", "This address ("+entry.Email+") was unsubscribed, so this link no longer applies. To rejoin, sign up again at chartes.ai.")
		return
	}
	// Notify the owner once, when the signup is first confirmed, not on every replay of the link.
	if newlyConfirmed && s.mailer != nil && s.mailer.Enabled() && s.notifyTo != "" {
		_ = s.mailer.Send(r.Context(), s.notifyTo, "Confirmed Chartes Cloud waitlist signup",
			fmt.Sprintf("Confirmed signup: %s at %s\n", entry.Email, entry.ConfirmedAt),
			fmt.Sprintf("<p>Confirmed Chartes Cloud waitlist signup: <b>%s</b> (%s).</p>", html.EscapeString(entry.Email), html.EscapeString(entry.ConfirmedAt)),
		)
	}
	writeStatusHTML(w, http.StatusOK, "You're on the Chartes Cloud list", "Your email ("+entry.Email+") is confirmed. We will reach out when early-access team workspaces open.")
}

func (s *SiteServer) handleWaitlistUnsubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
		return
	}
	email, ok := s.verifyActionToken("unsubscribe", r.URL.Query().Get("token"))
	if !ok {
		writeStatusHTML(w, http.StatusBadRequest, "Invalid unsubscribe link", "This unsubscribe link is invalid or malformed.")
		return
	}
	if _, _, err := s.store.Unsubscribe(email, s.nowFn()); err != nil {
		log.Printf("waitlist unsubscribe error: %v", err)
		writeStatusHTML(w, http.StatusInternalServerError, "Something went wrong", "Could not process your unsubscribe request right now.")
		return
	}
	writeStatusHTML(w, http.StatusOK, "Unsubscribed", email+" has been removed from Chartes Cloud early-access emails.")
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
		_ = cw.Write([]string{"email", "joined_at", "opt_in", "status", "confirmed_at", "unsubscribed_at"})
		for _, e := range entries {
			_ = cw.Write([]string{csvSafe(e.Email), csvSafe(e.JoinedAt), fmt.Sprintf("%v", e.OptIn), csvSafe(e.Status), csvSafe(e.ConfirmedAt), csvSafe(e.UnsubscribedAt)})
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

	log.Printf("chartes-site listening on :%s (site=%s, waitlist=%s, export_enabled=%v, mailer_enabled=%v)",
		port, siteDir, waitlistFile, strings.TrimSpace(adminToken) != "", srv.mailer != nil && srv.mailer.Enabled())
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("listen: %v", err)
	}
}
