package sync

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"time"
)

// OAuthTokenSet stores persisted cloud storage OAuth2 tokens (0600 on disk)
// with automatic refresh-token renewal for Microsoft (OneDrive/SharePoint),
// Google Drive, and Dropbox.
type OAuthTokenSet struct {
	Provider     string    `json:"provider"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Account      string    `json:"account,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ProviderOAuthCfg struct {
	ClientID     string
	ClientSecret string
	Tenant       string // Microsoft tenant ("common" default)
	AuthURL      string
	TokenURL     string
	Scopes       string
}

type StorageOAuth struct {
	mu        stdsync.Mutex
	filePath  string
	publicURL string
	cfgs      map[string]ProviderOAuthCfg
	tokens    map[string]OAuthTokenSet
	states    map[string]string // state -> provider
	http      *http.Client
}

func NewStorageOAuth(dataDir, publicURL string) *StorageOAuth {
	msTenant := defaultStr(os.Getenv("CHARTES_MS_TENANT_ID"), "common")
	so := &StorageOAuth{
		filePath:  filepath.Join(dataDir, ".storage_oauth.json"),
		publicURL: strings.TrimRight(publicURL, "/"),
		tokens:    map[string]OAuthTokenSet{},
		states:    map[string]string{},
		http:      &http.Client{Timeout: 30 * time.Second},
		cfgs: map[string]ProviderOAuthCfg{
			"microsoft": {
				ClientID:     strings.TrimSpace(os.Getenv("CHARTES_MS_CLIENT_ID")),
				ClientSecret: strings.TrimSpace(os.Getenv("CHARTES_MS_CLIENT_SECRET")),
				Tenant:       msTenant,
				AuthURL:      fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/authorize", msTenant),
				TokenURL:     fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", msTenant),
				Scopes:       "offline_access Files.ReadWrite Sites.ReadWrite.All User.Read",
			},
			"google": {
				ClientID:     strings.TrimSpace(os.Getenv("CHARTES_GOOGLE_CLIENT_ID")),
				ClientSecret: strings.TrimSpace(os.Getenv("CHARTES_GOOGLE_CLIENT_SECRET")),
				AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL:     "https://oauth2.googleapis.com/token",
				Scopes:       "https://www.googleapis.com/auth/drive.file",
			},
			"dropbox": {
				ClientID:     strings.TrimSpace(os.Getenv("CHARTES_DROPBOX_CLIENT_ID")),
				ClientSecret: strings.TrimSpace(os.Getenv("CHARTES_DROPBOX_CLIENT_SECRET")),
				AuthURL:      "https://www.dropbox.com/oauth2/authorize",
				TokenURL:     "https://api.dropboxapi.com/oauth2/token",
				Scopes:       "files.content.write files.content.read",
			},
		},
	}
	so.load()
	return so
}

func (so *StorageOAuth) load() {
	if so == nil || so.filePath == "" {
		return
	}
	b, err := os.ReadFile(so.filePath)
	if err != nil {
		return
	}
	var m map[string]OAuthTokenSet
	if json.Unmarshal(b, &m) == nil && m != nil {
		so.tokens = m
	}
}

func (so *StorageOAuth) saveLocked() {
	if so == nil || so.filePath == "" {
		return
	}
	b, err := json.MarshalIndent(so.tokens, "", "  ")
	if err != nil {
		return
	}
	tmp := so.filePath + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, so.filePath)
	}
}

func (so *StorageOAuth) ProviderStatus() map[string]map[string]any {
	if so == nil {
		return nil
	}
	so.mu.Lock()
	defer so.mu.Unlock()
	out := map[string]map[string]any{}
	for name, cfg := range so.cfgs {
		tok, ok := so.tokens[name]
		out[name] = map[string]any{
			"oauth_ready": cfg.ClientID != "" && cfg.ClientSecret != "",
			"connected":   ok && tok.AccessToken != "",
			"account":     tok.Account,
			"connect_url": fmt.Sprintf("%s/auth/storage/%s", so.publicURL, name),
		}
	}
	return out
}

func (so *StorageOAuth) HasConnected(provider string) bool {
	if so == nil {
		return false
	}
	so.mu.Lock()
	defer so.mu.Unlock()
	t, ok := so.tokens[provider]
	return ok && (t.AccessToken != "" || t.RefreshToken != "")
}

func (so *StorageOAuth) Disconnect(provider string) {
	if so == nil {
		return
	}
	so.mu.Lock()
	delete(so.tokens, provider)
	so.saveLocked()
	so.mu.Unlock()
}

// ResolveToken returns a live OAuth access token for microsoft|google|dropbox,
// transparently exchanging the refresh token if within 2 minutes of expiry.
func (so *StorageOAuth) ResolveToken(ctx context.Context, provider string) string {
	if so == nil {
		return ""
	}
	so.mu.Lock()
	tok, ok := so.tokens[provider]
	cfg := so.cfgs[provider]
	so.mu.Unlock()
	if !ok {
		return ""
	}
	if tok.AccessToken != "" && (tok.ExpiresAt.IsZero() || time.Now().Add(2*time.Minute).Before(tok.ExpiresAt)) {
		return tok.AccessToken
	}
	if tok.RefreshToken == "" || cfg.ClientID == "" || cfg.ClientSecret == "" {
		return tok.AccessToken
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tok.RefreshToken},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tok.AccessToken
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := so.http.Do(req)
	if err != nil {
		return tok.AccessToken
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode >= 300 {
		return tok.AccessToken
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &tr) != nil || tr.AccessToken == "" {
		return tok.AccessToken
	}
	so.mu.Lock()
	tok.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		tok.RefreshToken = tr.RefreshToken
	}
	if tr.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().UTC().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	tok.UpdatedAt = time.Now().UTC()
	so.tokens[provider] = tok
	so.saveLocked()
	so.mu.Unlock()
	return tok.AccessToken
}

func (so *StorageOAuth) StartAuthURL(provider string) (string, error) {
	if so == nil {
		return "", fmt.Errorf("storage oauth unavailable")
	}
	cfg, ok := so.cfgs[provider]
	if !ok {
		return "", fmt.Errorf("unknown storage provider %q", provider)
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return "", fmt.Errorf("%s OAuth client credentials are not configured yet", provider)
	}
	var rb [16]byte
	_, _ = rand.Read(rb[:])
	state := hex.EncodeToString(rb[:])
	so.mu.Lock()
	so.states[state] = provider
	so.mu.Unlock()

	cb := fmt.Sprintf("%s/auth/storage/%s/callback", so.publicURL, provider)
	q := url.Values{
		"client_id":     {cfg.ClientID},
		"redirect_uri":  {cb},
		"response_type": {"code"},
		"state":         {state},
	}
	if cfg.Scopes != "" {
		q.Set("scope", cfg.Scopes)
	}
	if provider == "google" {
		q.Set("access_type", "offline")
		q.Set("prompt", "consent")
	} else if provider == "dropbox" {
		q.Set("token_access_type", "offline")
	}
	return cfg.AuthURL + "?" + q.Encode(), nil
}

func (so *StorageOAuth) HandleCallback(ctx context.Context, provider, state, code string) error {
	so.mu.Lock()
	expected, ok := so.states[state]
	if ok {
		delete(so.states, state)
	}
	cfg := so.cfgs[provider]
	so.mu.Unlock()
	if !ok || expected != provider {
		return fmt.Errorf("invalid oauth state")
	}
	if strings.TrimSpace(code) == "" {
		return fmt.Errorf("missing authorization code")
	}
	cb := fmt.Sprintf("%s/auth/storage/%s/callback", so.publicURL, provider)
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {cb},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := so.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s token exchange HTTP %d: %s", provider, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return fmt.Errorf("invalid token response from %s", provider)
	}
	now := time.Now().UTC()
	exp := time.Time{}
	if tr.ExpiresIn > 0 {
		exp = now.Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	so.mu.Lock()
	so.tokens[provider] = OAuthTokenSet{
		Provider:     provider,
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		Account:      provider + " connected",
		ExpiresAt:    exp,
		UpdatedAt:    now,
	}
	so.saveLocked()
	so.mu.Unlock()
	return nil
}
