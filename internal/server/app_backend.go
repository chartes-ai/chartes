package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// simple fixed-window rate limiter for in-app window.ai.complete() calls
type aiRateLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *aiRateLimiter) Allow(key string, limit int, win time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	now := time.Now()
	cut := now.Add(-win)
	arr := l.hits[key]
	kept := arr[:0]
	for _, ts := range arr {
		if ts.After(cut) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= limit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

// resolveStorageScope returns "" for shared app storage, or a stable per-user scope key
// for personal storage (derived from SSO email header or an auto-issued chartes_uid cookie).
func (s *Server) resolveStorageScope(w http.ResponseWriter, r *http.Request, sharedFlag string, bodyShared *bool) string {
	if bodyShared != nil && *bodyShared {
		return ""
	}
	sf := strings.ToLower(strings.TrimSpace(sharedFlag))
	if sf == "true" || sf == "1" || sf == "shared" {
		return ""
	}
	// Backwards compatibility: if caller didn't pass shared/scope at all, default to shared
	if sf == "" && bodyShared == nil {
		return ""
	}
	user := s.requestUser(r)
	if user == "" {
		if c, err := r.Cookie("chartes_uid"); err == nil && len(c.Value) >= 8 {
			user = "anon:" + c.Value
		} else {
			var b [12]byte
			_, _ = rand.Read(b[:])
			uid := hex.EncodeToString(b[:])
			if w != nil {
				http.SetCookie(w, &http.Cookie{
					Name:     "chartes_uid",
					Value:    uid,
					Path:     "/",
					MaxAge:   86400 * 365,
					HttpOnly: true,
					Secure:   strings.HasPrefix(s.publicURL, "https://"),
					SameSite: http.SameSiteLaxMode,
				})
			}
			user = "anon:" + uid
		}
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(user))))
	return "u_" + hex.EncodeToString(sum[:8])
}

// handleAppAIComplete powers window.ai.complete() / window.claude.complete() inside running apps.
func (s *Server) handleAppAIComplete(w http.ResponseWriter, r *http.Request, artifactID string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !s.tokenOK(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}
	a, err := s.store.Get(artifactID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !s.org.CanAccessFolder(s.callerIdentity(r), a.Folder) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
		return
	}
	if s.ai == nil || !s.ai.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "no AI provider configured on server"})
		return
	}
	clientKey := r.RemoteAddr
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		clientKey = strings.Split(xff, ",")[0]
	}
	if !s.aiLimiter.Allow(artifactID+":"+clientKey, 30, time.Minute) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "in-app AI rate limit exceeded (30/min)"})
		return
	}
	var body struct {
		Prompt    string `json:"prompt"`
		System    string `json:"system"`
		MaxTokens int    `json:"max_tokens"`
		Provider  string `json:"provider"`
		JSON      bool   `json:"json"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "prompt is required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	txt, err := s.ai.Complete(ctx, body.Provider, body.System, body.Prompt, body.MaxTokens, body.JSON)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "text": txt})
}

// appBackendResp is the structured JSON contract returned by a sandboxed app server.mjs handler.
type appBackendResp struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body"`
	DBState string            `json:"__db_b64,omitempty"`
}

// handleAppBackend executes an artifact's server.mjs backend inside an optional remote cgroup v2 remote-sandbox
// (with persistent per-app SQLite + JSON storage) and returns the HTTP/JSON response.
func (s *Server) handleAppBackend(w http.ResponseWriter, r *http.Request, artifactID, subPath string) {
	a, v, err := s.store.GetVersion(artifactID, 0)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !s.org.CanAccessFolder(s.callerIdentity(r), a.Folder) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.tokenOK(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}
	serverCode := ""
	if v.Files != nil {
		serverCode = v.Files["server.mjs"]
		if serverCode == "" {
			serverCode = v.Files["api/server.mjs"]
		}
	}
	if strings.TrimSpace(serverCode) == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "this app has no server.mjs backend"})
		return
	}
	rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 512<<10))
	var parsedBody any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &parsedBody); err != nil {
			parsedBody = string(rawBody)
		}
	}
	queryMap := map[string]string{}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			queryMap[k] = vals[0]
		}
	}
	reqPayload, _ := json.Marshal(map[string]any{
		"method": r.Method,
		"path":   "/" + strings.TrimPrefix(subPath, "/"),
		"query":  queryMap,
		"body":   parsedBody,
		"user":   s.requestUser(r),
	})

	resp, err := s.runAppBackendCode(r.Context(), a.ID, serverCode, string(reqPayload))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	for hk, hv := range resp.Headers {
		if !strings.EqualFold(hk, "content-length") && !strings.EqualFold(hk, "set-cookie") {
			w.Header().Set(hk, hv)
		}
	}
	code := resp.Status
	if code < 100 || code > 599 {
		code = http.StatusOK
	}
	writeJSON(w, code, map[string]any{"ok": code < 400, "status": code, "body": resp.Body})
}

const appBackendHarnessJS = `import fs from "fs";
import path from "path";

let DatabaseSync = null;
try { ({ DatabaseSync } = await import("node:sqlite")); } catch {}

const req = JSON.parse(fs.readFileSync("./_req.json", "utf8"));
const dbPath = "./app.sqlite";
const kvPath = "./kv.json";

const kv = {
  _load() { try { return JSON.parse(fs.readFileSync(kvPath, "utf8")); } catch { return {}; } },
  _save(o) { fs.writeFileSync(kvPath, JSON.stringify(o)); },
  get(k) { return this._load()[k] ?? null; },
  set(k, v) { const o = this._load(); o[k] = v; this._save(o); return v; },
  delete(k) { const o = this._load(); delete o[k]; this._save(o); return true; },
  all() { return this._load(); },
};

let db = null;
if (DatabaseSync) {
  db = new DatabaseSync(dbPath);
}

const mod = await import("./server.mjs");
const fn = mod.default || mod.handler;
if (typeof fn !== "function") {
  throw new Error("server.mjs must export default async function handler(req, ctx)");
}
const out = await fn(req, { db, kv });
if (db) { try { db.close(); } catch {} }

let state = {};
if (fs.existsSync(dbPath)) state.sqlite = fs.readFileSync(dbPath).toString("base64");
if (fs.existsSync(kvPath)) state.kv = fs.readFileSync(kvPath).toString("base64");

const payload = (out && typeof out === "object" && ("status" in out || "body" in out))
  ? { status: out.status || 200, headers: out.headers || {}, body: out.body }
  : { status: 200, headers: {}, body: out };
payload.__db_b64 = Buffer.from(JSON.stringify(state)).toString("base64");
process.stdout.write("__CHARTES_RESP__" + JSON.stringify(payload));
`

func (s *Server) appDataDir(artifactID string) string {
	dir := filepath.Join(s.store.DataDir(), "app-data", artifactID)
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func (s *Server) runAppBackendCode(ctx context.Context, artifactID, serverCode, reqJSON string) (appBackendResp, error) {
	s.backendMu.Lock()
	defer s.backendMu.Unlock()

	dataDir := s.appDataDir(artifactID)
	dbFile := filepath.Join(dataDir, "app.sqlite")
	kvFile := filepath.Join(dataDir, "kv.json")

	// Optional external cgroup v2 sandbox runner when configured via CHARTES_SANDBOX_URL + token
	sandboxURL := strings.TrimSpace(os.Getenv("CHARTES_SANDBOX_URL"))
	sandboxToken := strings.TrimSpace(os.Getenv("CHARTES_SANDBOX_TOKEN"))
	if sandboxToken == "" {
		if tf := strings.TrimSpace(os.Getenv("CHARTES_SANDBOX_TOKEN_FILE")); tf != "" {
			if b, err := os.ReadFile(tf); err == nil {
				sandboxToken = strings.TrimSpace(string(b))
			}
		}
	}

	var stdout string
	var err error
	if sandboxURL != "" && sandboxToken != "" {
		stdout, err = runViaRemoteSandbox(ctx, sandboxURL, sandboxToken, artifactID, serverCode, reqJSON, dbFile, kvFile)
	}
	if sandboxURL == "" || sandboxToken == "" || err != nil {
		// Fallback to isolated temp directory local node execution (used in unit tests or standalone installs)
		stdout, err = runBackendLocalNode(ctx, serverCode, reqJSON, dbFile, kvFile)
		if err != nil {
			return appBackendResp{}, err
		}
	}

	marker := "__CHARTES_RESP__"
	idx := strings.LastIndex(stdout, marker)
	if idx < 0 {
		return appBackendResp{}, fmt.Errorf("backend handler returned invalid output: %s", strings.TrimSpace(stdout))
	}
	var resp appBackendResp
	if err := json.Unmarshal([]byte(stdout[idx+len(marker):]), &resp); err != nil {
		return appBackendResp{}, fmt.Errorf("parse backend response: %w", err)
	}
	if resp.DBState != "" {
		if rawState, decErr := base64.StdEncoding.DecodeString(resp.DBState); decErr == nil {
			var st struct {
				SQLite string `json:"sqlite"`
				KV     string `json:"kv"`
			}
			if json.Unmarshal(rawState, &st) == nil {
				if st.SQLite != "" {
					if b, err := base64.StdEncoding.DecodeString(st.SQLite); err == nil {
						_ = os.WriteFile(dbFile, b, 0o600)
					}
				}
				if st.KV != "" {
					if b, err := base64.StdEncoding.DecodeString(st.KV); err == nil {
						_ = os.WriteFile(kvFile, b, 0o600)
					}
				}
			}
		}
		resp.DBState = ""
	}
	return resp, nil
}

func runViaRemoteSandbox(ctx context.Context, baseURL, token, artifactID, serverCode, reqJSON, dbFile, kvFile string) (string, error) {
	files := map[string]string{
		"server.mjs":  serverCode,
		"_harness.mjs": appBackendHarnessJS,
		"_req.json":   reqJSON,
	}
	if b, err := os.ReadFile(kvFile); err == nil {
		files["kv.json"] = string(b)
	}
	var preCmd string
	if b, err := os.ReadFile(dbFile); err == nil && len(b) > 0 {
		files["_db.b64"] = base64.StdEncoding.EncodeToString(b)
		preCmd = "base64 -d _db.b64 > app.sqlite && "
	}
	createPayload, _ := json.Marshal(map[string]any{
		"label":     "app-" + artifactID,
		"cpu_pct":   100,
		"memory_mb": 256,
		"tasks_max": 64,
		"ttl_s":     30,
		"network":   "none",
		"files":     files,
	})
	client := &http.Client{Timeout: 10 * time.Second}
	req1, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/sandboxes", bytes.NewReader(createPayload))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-Sandbox-Token", token)
	res1, err := client.Do(req1)
	if err != nil {
		return "", err
	}
	defer res1.Body.Close()
	if res1.StatusCode >= 300 {
		return "", fmt.Errorf("sandbox create HTTP %d", res1.StatusCode)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(res1.Body).Decode(&created); err != nil || created.ID == "" {
		return "", fmt.Errorf("sandbox create bad response")
	}
	defer func() {
		delReq, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(baseURL, "/")+"/v1/sandboxes/"+created.ID, nil)
		delReq.Header.Set("X-Sandbox-Token", token)
		if r, e := client.Do(delReq); e == nil {
			r.Body.Close()
		}
	}()

	execPayload, _ := json.Marshal(map[string]any{
		"shell":     preCmd + "node _harness.mjs",
		"timeout_s": 8,
	})
	req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/sandboxes/"+created.ID+"/exec", bytes.NewReader(execPayload))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Sandbox-Token", token)
	res2, err := client.Do(req2)
	if err != nil {
		return "", err
	}
	defer res2.Body.Close()
	var ex struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.NewDecoder(res2.Body).Decode(&ex); err != nil {
		return "", err
	}
	if ex.ExitCode != 0 {
		return "", fmt.Errorf("backend error (exit %d): %s", ex.ExitCode, strings.TrimSpace(ex.Stderr))
	}
	return ex.Stdout, nil
}

func runBackendLocalNode(ctx context.Context, serverCode, reqJSON, dbFile, kvFile string) (string, error) {
	tmp, err := os.MkdirTemp("", "chartes-app-be-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	_ = os.WriteFile(filepath.Join(tmp, "server.mjs"), []byte(serverCode), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, "_harness.mjs"), []byte(appBackendHarnessJS), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, "_req.json"), []byte(reqJSON), 0o600)
	if b, err := os.ReadFile(dbFile); err == nil {
		_ = os.WriteFile(filepath.Join(tmp, "app.sqlite"), b, 0o600)
	}
	if b, err := os.ReadFile(kvFile); err == nil {
		_ = os.WriteFile(filepath.Join(tmp, "kv.json"), b, 0o600)
	}
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", "_harness.mjs")
	cmd.Dir = tmp
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("backend error: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
