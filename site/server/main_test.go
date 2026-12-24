package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeMailer struct {
	sent []struct {
		to, subject, text string
	}
}

func (f *fakeMailer) Enabled() bool { return true }
func (f *fakeMailer) Send(_ context.Context, to, subject, textBody, _ string) error {
	f.sent = append(f.sent, struct{ to, subject, text string }{to, subject, textBody})
	return nil
}

func newTestServer(t *testing.T, adminToken string) (*SiteServer, *WaitlistStore, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	siteDir := filepath.Join(dir, "public")
	if err := os.MkdirAll(siteDir, 0o755); err != nil {
		t.Fatalf("mkdir public: %v", err)
	}
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("<!doctype html><title>Chartes</title>"), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	store, err := NewWaitlistStore(filepath.Join(dir, "data", "waitlist.jsonl"))
	if err != nil {
		t.Fatalf("NewWaitlistStore: %v", err)
	}
	now := time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)
	srv := NewSiteServer(siteDir, store, adminToken, 5)
	srv.nowFn = func() time.Time { return now }
	return srv, store, &now
}

func postWaitlist(srv http.Handler, body, origin, host, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://"+host+"/api/waitlist", strings.NewReader(body))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if ip != "" {
		req.Header.Set("X-Forwarded-For", ip)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestWaitlistValidAndRepeatPreservesFirstDate(t *testing.T) {
	srv, store, now := newTestServer(t, "secret-token")

	// Valid signup with mixed case and whitespace
	rec := postWaitlist(srv, `{"email":"  Alice@Example.COM "}`, "https://chartes.ai", "chartes.ai", "203.0.113.10")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res["ok"] != true {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}

	firstTime := now.Format(time.RFC3339)

	// Advance clock by 2 hours and repeat signup
	*now = now.Add(2 * time.Hour)
	rec2 := postWaitlist(srv, `{"email":"alice@example.com"}`, "https://chartes.ai", "chartes.ai", "203.0.113.10")
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on repeat, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// Reload from disk to verify persistence and single-entry dedup
	reloaded, err := NewWaitlistStore(store.path)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	entries := reloaded.List()
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d: %+v", len(entries), entries)
	}
	if entries[0].Email != "alice@example.com" || entries[0].JoinedAt != firstTime {
		t.Fatalf("expected alice@example.com at %s, got %+v", firstTime, entries[0])
	}
	raw, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatalf("read waitlist file: %v", err)
	}
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 1 {
		t.Fatalf("expected 1 line in jsonl file, got %d", len(lines))
	}
}

func TestWaitlistBadEmail(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	bad := []string{
		`{"email":""}`,
		`{"email":"not-an-email"}`,
		`{"email":"user@localhost"}`,
		`{"email":"user@domain.c"}`,
		`{"email":"two words@example.com"}`,
		`{"email":"` + strings.Repeat("a", 250) + `@b.co"}`,
	}
	for i, body := range bad {
		rec := postWaitlist(srv, body, "https://chartes.ai", "chartes.ai", "203.0.113."+string(rune('1'+i)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("case %d (%s): expected 400, got %d: %s", i, body, rec.Code, rec.Body.String())
		}
	}
}

func TestWaitlistBadJSON(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	rec := postWaitlist(srv, `{not json`, "https://chartes.ai", "chartes.ai", "203.0.113.20")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_json") {
		t.Fatalf("expected 400 invalid_json, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestWaitlistOversizedBody(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	big := `{"email":"a@b.co","pad":"` + strings.Repeat("x", 1100) + `"}`
	rec := postWaitlist(srv, big, "https://chartes.ai", "chartes.ai", "203.0.113.21")
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "too_large") {
		t.Fatalf("expected 413 too_large, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestWaitlistCrossOriginRejected(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	for _, orig := range []string{"https://evil.example", "http://chartes.ai.evil.com", "ftp://chartes.ai"} {
		rec := postWaitlist(srv, `{"email":"bob@example.com"}`, orig, "chartes.ai", "203.0.113.22")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden") {
			t.Fatalf("origin %q: expected 403 forbidden, got %d: %s", orig, rec.Code, rec.Body.String())
		}
	}
}

func TestWaitlistWrongMethod(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "https://chartes.ai/api/waitlist", nil)
		req.Host = "chartes.ai"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("method %s: expected 405, got %d", method, rec.Code)
		}
	}
}

func TestWaitlistPerIPRateLimit(t *testing.T) {
	srv, _, now := newTestServer(t, "")

	for i := 0; i < 5; i++ {
		rec := postWaitlist(srv, `{"email":"u@example.com"}`, "https://chartes.ai", "chartes.ai", "198.51.100.7")
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}
	// 6th within the same minute from same IP must be 429
	rec6 := postWaitlist(srv, `{"email":"u@example.com"}`, "https://chartes.ai", "chartes.ai", "198.51.100.7")
	if rec6.Code != http.StatusTooManyRequests || !strings.Contains(rec6.Body.String(), "rate_limited") {
		t.Fatalf("6th request: expected 429 rate_limited, got %d: %s", rec6.Code, rec6.Body.String())
	}

	// Different IP is unaffected
	other := postWaitlist(srv, `{"email":"other@example.com"}`, "https://chartes.ai", "chartes.ai", "198.51.100.8")
	if other.Code != http.StatusOK {
		t.Fatalf("different IP expected 200, got %d", other.Code)
	}

	// After 61 seconds, original IP is allowed again
	*now = now.Add(61 * time.Second)
	recAfter := postWaitlist(srv, `{"email":"u@example.com"}`, "https://chartes.ai", "chartes.ai", "198.51.100.7")
	if recAfter.Code != http.StatusOK {
		t.Fatalf("after window expected 200, got %d", recAfter.Code)
	}
}

func TestExportAuthAndStaticAndRedirects(t *testing.T) {
	// Export disabled when adminToken is empty -> 404
	srvNoTok, _, _ := newTestServer(t, "")
	req := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/export", nil)
	req.Host = "chartes.ai"
	rec := httptest.NewRecorder()
	srvNoTok.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when export token unset, got %d", rec.Code)
	}

	// Export enabled with token
	srv, _, _ := newTestServer(t, "top-secret-export")
	_ = postWaitlist(srv, `{"email":"founder@acme.io"}`, "https://chartes.ai", "chartes.ai", "203.0.113.50")

	// Unauthenticated export -> 401
	unauth := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/export", nil)
	unauth.Host = "chartes.ai"
	unauthRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthRec.Code)
	}

	// Authenticated JSON & CSV export -> 200
	authReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/export", nil)
	authReq.Host = "chartes.ai"
	authReq.Header.Set("Authorization", "Bearer top-secret-export")
	authRec := httptest.NewRecorder()
	srv.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK || !strings.Contains(authRec.Body.String(), "founder@acme.io") {
		t.Fatalf("expected 200 JSON export, got %d: %s", authRec.Code, authRec.Body.String())
	}

	csvReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/export?format=csv", nil)
	csvReq.Host = "chartes.ai"
	csvReq.Header.Set("Authorization", "Bearer top-secret-export")
	csvRec := httptest.NewRecorder()
	srv.ServeHTTP(csvRec, csvReq)
	if csvRec.Code != http.StatusOK || !strings.Contains(csvRec.Body.String(), "email,joined_at,opt_in,status,confirmed_at,unsubscribed_at\nfounder@acme.io,") {
		t.Fatalf("expected 200 CSV export, got %d: %s", csvRec.Code, csvRec.Body.String())
	}

	// www -> apex 301 redirect
	wwwReq := httptest.NewRequest(http.MethodGet, "https://www.chartes.ai/?ref=hn", nil)
	wwwReq.Host = "www.chartes.ai"
	wwwRec := httptest.NewRecorder()
	srv.ServeHTTP(wwwRec, wwwReq)
	if wwwRec.Code != http.StatusMovedPermanently || wwwRec.Header().Get("Location") != "https://chartes.ai/?ref=hn" {
		t.Fatalf("expected 301 to apex, got %d loc=%q", wwwRec.Code, wwwRec.Header().Get("Location"))
	}

	// /health returns 200 even on www host
	hReq := httptest.NewRequest(http.MethodGet, "http://www.chartes.ai/health", nil)
	hReq.Host = "www.chartes.ai"
	hRec := httptest.NewRecorder()
	srv.ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", hRec.Code)
	}

	// Root serves index.html
	idxReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/", nil)
	idxReq.Host = "chartes.ai"
	idxRec := httptest.NewRecorder()
	srv.ServeHTTP(idxRec, idxReq)
	if idxRec.Code != http.StatusOK || !strings.Contains(idxRec.Body.String(), "<title>Chartes</title>") {
		t.Fatalf("expected index.html, got %d", idxRec.Code)
	}
}

func TestAgentDiscoveryEndpointsAndContentNegotiation(t *testing.T) {
	srv, _, _ := newTestServer(t, "")
	if err := os.WriteFile(filepath.Join(srv.siteDir, "llms.txt"), []byte("# Chartes\nMCP workspace\n"), 0o644); err != nil {
		t.Fatalf("write llms.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srv.siteDir, "AGENTS.md"), []byte("# Chartes for Agents\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srv.siteDir, "SKILL.md"), []byte("# Chartes Skill\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/llms.txt", "# Chartes"},
		{"/AGENTS.md", "# Chartes for Agents"},
		{"/SKILL.md", "# Chartes Skill"},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://chartes.ai"+tc.path, nil)
		req.Host = "chartes.ai"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s: expected 200 containing %q, got %d: %s", tc.path, tc.want, rec.Code, rec.Body.String())
		}
	}

	// Accept: text/markdown on / serves llms.txt directly for AI agents
	mdReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/", nil)
	mdReq.Host = "chartes.ai"
	mdReq.Header.Set("Accept", "text/markdown")
	mdRec := httptest.NewRecorder()
	srv.ServeHTTP(mdRec, mdReq)
	if mdRec.Code != http.StatusOK || !strings.Contains(mdRec.Body.String(), "# Chartes") || !strings.Contains(mdRec.Header().Get("Content-Type"), "text/markdown") {
		t.Fatalf("expected markdown negotiation on /, got %d ct=%q body=%q", mdRec.Code, mdRec.Header().Get("Content-Type"), mdRec.Body.String())
	}
}

func TestWaitlistOptInDoubleOptInConfirmAndUnsubscribe(t *testing.T) {
	srv, store, now := newTestServer(t, "signing-secret-123")
	fm := &fakeMailer{}
	srv.mailer = fm
	srv.notifyTo = "owner@chartes.ai"

	// Explicit opt_in: false rejected
	rej := postWaitlist(srv, `{"email":"no@example.com","opt_in":false}`, "https://chartes.ai", "chartes.ai", "203.0.113.80")
	if rej.Code != http.StatusBadRequest || !strings.Contains(rej.Body.String(), "opt_in_required") {
		t.Fatalf("expected 400 opt_in_required, got %d: %s", rej.Code, rej.Body.String())
	}

	// Valid opt_in signup sends confirmation email + owner notice
	rec := postWaitlist(srv, `{"email":"dana@example.com","opt_in":true}`, "https://chartes.ai", "chartes.ai", "203.0.113.81")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"confirmation_sent":true`) {
		t.Fatalf("expected 200 with confirmation_sent=true, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(fm.sent) != 2 || fm.sent[0].to != "dana@example.com" || fm.sent[1].to != "owner@chartes.ai" {
		t.Fatalf("expected user confirmation + owner notice, got %+v", fm.sent)
	}

	// Confirm via signed token
	tok := srv.signActionToken("confirm", "dana@example.com")
	*now = now.Add(5 * time.Minute)
	cReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/confirm?token="+url.QueryEscape(tok), nil)
	cReq.Host = "chartes.ai"
	cRec := httptest.NewRecorder()
	srv.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK || !strings.Contains(cRec.Body.String(), "dana@example.com") {
		t.Fatalf("expected 200 confirm HTML, got %d: %s", cRec.Code, cRec.Body.String())
	}

	// Reload from disk and verify confirmed status + original joined_at preserved
	reloaded, err := NewWaitlistStore(store.path)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	entries := reloaded.List()
	if len(entries) != 1 || entries[0].Status != "confirmed" || entries[0].ConfirmedAt == "" || !entries[0].OptIn {
		t.Fatalf("expected confirmed entry, got %+v", entries)
	}

	// Unsubscribe via signed token
	uTok := srv.signActionToken("unsubscribe", "dana@example.com")
	uReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/unsubscribe?token="+url.QueryEscape(uTok), nil)
	uReq.Host = "chartes.ai"
	uRec := httptest.NewRecorder()
	srv.ServeHTTP(uRec, uReq)
	if uRec.Code != http.StatusOK || !strings.Contains(uRec.Body.String(), "Unsubscribed") {
		t.Fatalf("expected 200 unsubscribe HTML, got %d: %s", uRec.Code, uRec.Body.String())
	}
	reloaded2, _ := NewWaitlistStore(store.path)
	if e := reloaded2.List()[0]; e.Status != "unsubscribed" || e.OptIn {
		t.Fatalf("expected unsubscribed entry, got %+v", e)
	}

	// The old confirmation link must not put an unsubscribed address back on the list.
	sentBefore := len(fm.sent)
	*now = now.Add(time.Minute)
	rReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/confirm?token="+url.QueryEscape(tok), nil)
	rReq.Host = "chartes.ai"
	rRec := httptest.NewRecorder()
	srv.ServeHTTP(rRec, rReq)
	if rRec.Code != http.StatusOK || !strings.Contains(rRec.Body.String(), "unsubscribed") {
		t.Fatalf("expected an unsubscribed notice for a replayed confirm link, got %d: %s", rRec.Code, rRec.Body.String())
	}
	if e := store.List()[0]; e.Status != "unsubscribed" || e.OptIn {
		t.Fatalf("replayed confirm link revived an unsubscribed entry: %+v", e)
	}
	if len(fm.sent) != sentBefore {
		t.Fatalf("replayed confirm link sent mail: %+v", fm.sent[sentBefore:])
	}

	// Signing up again is the way back: the entry returns to pending and can be confirmed.
	again := postWaitlist(srv, `{"email":"dana@example.com","opt_in":true}`, "https://chartes.ai", "chartes.ai", "203.0.113.82")
	if again.Code != http.StatusOK || store.List()[0].Status != "pending" {
		t.Fatalf("expected re-signup to return to pending, got %d %+v", again.Code, store.List()[0])
	}
	srv.ServeHTTP(httptest.NewRecorder(), rReq)
	if e := store.List()[0]; e.Status != "confirmed" {
		t.Fatalf("expected confirm after re-signup, got %+v", e)
	}
	sentAfterConfirm := len(fm.sent)
	srv.ServeHTTP(httptest.NewRecorder(), rReq)
	if len(fm.sent) != sentAfterConfirm {
		t.Fatalf("a repeated confirm notified the owner again")
	}

	// Tampered token rejected with 400
	badReq := httptest.NewRequest(http.MethodGet, "https://chartes.ai/api/waitlist/confirm?token=tampered.sig", nil)
	badReq.Host = "chartes.ai"
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on tampered token, got %d", badRec.Code)
	}
}

func TestSecurityHeadersAndCSVFormulaGuard(t *testing.T) {
	if got := csvSafe("=cmd|' /C calc'!A0@evil.example"); got != "'=cmd|' /C calc'!A0@evil.example" {
		t.Fatalf("formula cell not neutralised: %q", got)
	}
	for _, v := range []string{"+a@b.co", "-a@b.co", "@a.co"} {
		if csvSafe(v) != "'"+v {
			t.Fatalf("%q not neutralised", v)
		}
	}
	if csvSafe("founder@acme.io") != "founder@acme.io" || csvSafe("") != "" {
		t.Fatalf("ordinary values must pass through unchanged")
	}

	srv := NewSiteServer(t.TempDir(), nil, "tok", 5)
	plain := httptest.NewRecorder()
	srv.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "http://chartes.ai/health", nil))
	if csp := plain.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("missing Content-Security-Policy: %q", csp)
	}
	if plain.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("HSTS must not be sent over plain HTTP")
	}
	secure := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://chartes.ai/health", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	srv.ServeHTTP(secure, req)
	if !strings.HasPrefix(secure.Header().Get("Strict-Transport-Security"), "max-age=") {
		t.Fatalf("HSTS missing on an HTTPS request")
	}
}
