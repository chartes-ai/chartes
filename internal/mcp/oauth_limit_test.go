package mcp

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func postAccessCode(o *OAuthServer, addr, code, forwarded string) *httptest.ResponseRecorder {
	form := url.Values{
		"client_id":      {"c1"},
		"redirect_uri":   {"http://localhost:9999/cb"},
		"state":          {"s"},
		"code_challenge": {strings.Repeat("a", 43)},
		"access_code":    {code},
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = addr
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
		req.Header.Set("X-Real-IP", forwarded)
	}
	rec := httptest.NewRecorder()
	o.handleAuthorize(rec, req)
	return rec
}

func TestAccessCodeGuessesAreLimited(t *testing.T) {
	o := NewOAuthServer("http://localhost:4200", "the-real-token", "", "", "")

	for i := 0; i < accessCodeMaxFails; i++ {
		// A forged forwarding header must not buy a fresh allowance.
		if rec := postAccessCode(o, "203.0.113.7:5000", "guess", "10.0.0."+string(rune('1'+i))); rec.Code != http.StatusOK {
			t.Fatalf("wrong code %d: got %d, want the form again (200)", i+1, rec.Code)
		}
	}
	rec := postAccessCode(o, "203.0.113.7:5001", "guess", "198.51.100.9")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("after %d wrong codes: got %d (Retry-After %q), want 429", accessCodeMaxFails, rec.Code, rec.Header().Get("Retry-After"))
	}
	// The right code is refused too while locked out, or guessing could simply continue.
	if rec := postAccessCode(o, "203.0.113.7:5002", "the-real-token", ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("correct code during lockout: got %d, want 429", rec.Code)
	}
	// Another address is unaffected.
	if rec := postAccessCode(o, "203.0.113.8:5000", "the-real-token", ""); rec.Code != http.StatusFound {
		t.Fatalf("correct code from another address: got %d, want 302", rec.Code)
	}

	// Once the window has passed the address may try again.
	o.mu.Lock()
	for k, v := range o.codeFails {
		for i := range v {
			v[i] = v[i].Add(-accessCodeWindow - time.Second)
		}
		o.codeFails[k] = v
	}
	o.mu.Unlock()
	if rec := postAccessCode(o, "203.0.113.7:5003", "the-real-token", ""); rec.Code != http.StatusFound {
		t.Fatalf("correct code after the window: got %d, want 302", rec.Code)
	}
}

func TestAccessCodeFewMistakesStillSignIn(t *testing.T) {
	o := NewOAuthServer("http://localhost:4200", "the-real-token", "", "", "")
	for i := 0; i < accessCodeMaxFails-1; i++ {
		postAccessCode(o, "203.0.113.20:1", "typo", "")
	}
	if rec := postAccessCode(o, "203.0.113.20:1", "the-real-token", ""); rec.Code != http.StatusFound {
		t.Fatalf("correct code after %d mistakes: got %d, want 302", accessCodeMaxFails-1, rec.Code)
	}
}
