package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"chartes/internal/store"
)

// DataConnector represents a configured live SQLite, Postgres, or REST/CRM data source.
type DataConnector struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"` // sqlite | postgres | rest | hubspot | stripe
	Endpoint   string            `json:"endpoint"` // file path for sqlite, DSN for postgres, base URL for rest/crm
	AuthHeader string            `json:"auth_header,omitempty"` // e.g. "Authorization"
	Secret     string            `json:"secret,omitempty"`      // never returned in public JSON
	Headers    map[string]string `json:"headers,omitempty"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

type PublicConnector struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Endpoint  string    `json:"endpoint"`
	HasSecret bool      `json:"has_secret"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type QueryResult struct {
	OK        bool       `json:"ok"`
	Connector string     `json:"connector"`
	Columns   []string   `json:"columns"`
	Rows      [][]string `json:"rows"`
	RowCount  int        `json:"row_count"`
	RanAt     time.Time  `json:"ran_at"`
}

type ConnectorStore struct {
	mu    sync.RWMutex
	path  string
	items map[string]DataConnector
}

func NewConnectorStore(dataDir string) *ConnectorStore {
	cs := &ConnectorStore{
		path:  filepath.Join(dataDir, ".connectors.json"),
		items: map[string]DataConnector{},
	}
	if b, err := os.ReadFile(cs.path); err == nil {
		var list []DataConnector
		if json.Unmarshal(b, &list) == nil {
			for _, c := range list {
				if c.ID != "" {
					cs.items[c.ID] = c
				}
			}
		}
	}
	return cs
}

func (cs *ConnectorStore) saveLocked() error {
	list := make([]DataConnector, 0, len(cs.items))
	for _, c := range cs.items {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	b, _ := json.MarshalIndent(list, "", "  ")
	return os.WriteFile(cs.path, b, 0o600)
}

func (cs *ConnectorStore) ListPublic() []PublicConnector {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]PublicConnector, 0, len(cs.items))
	for _, c := range cs.items {
		ep := c.Endpoint
		if c.Kind == "postgres" && strings.Contains(ep, "@") {
			// Redact password in Postgres DSN for public listing
			if idx := strings.Index(ep, "://"); idx > 0 {
				if at := strings.Index(ep, "@"); at > idx {
					ep = ep[:idx+3] + "***@" + ep[at+1:]
				}
			}
		}
		out = append(out, PublicConnector{
			ID:        c.ID,
			Name:      c.Name,
			Kind:      c.Kind,
			Endpoint:  ep,
			HasSecret: c.Secret != "",
			CreatedAt: c.CreatedAt,
			UpdatedAt: c.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var reConnSlug = regexp.MustCompile(`[^a-z0-9-]+`)

func (cs *ConnectorStore) Upsert(in DataConnector) (PublicConnector, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.Endpoint = strings.TrimSpace(in.Endpoint)
	if in.Name == "" || in.Endpoint == "" {
		return PublicConnector{}, fmt.Errorf("name and endpoint are required")
	}
	switch in.Kind {
	case "sqlite", "postgres", "rest", "hubspot", "stripe":
	default:
		return PublicConnector{}, fmt.Errorf("unsupported connector kind %q (want sqlite|postgres|rest|hubspot|stripe)", in.Kind)
	}
	if in.Kind == "sqlite" && strings.Contains(in.Endpoint, "..") {
		return PublicConnector{}, fmt.Errorf("sqlite path must not contain '..'")
	}
	if in.ID == "" {
		in.ID = strings.Trim(reConnSlug.ReplaceAllString(strings.ToLower(in.Name), "-"), "-")
		if in.ID == "" {
			in.ID = fmt.Sprintf("conn-%d", time.Now().Unix())
		}
	}
	now := time.Now().UTC()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if ex, ok := cs.items[in.ID]; ok {
		in.CreatedAt = ex.CreatedAt
		if in.Secret == "" {
			in.Secret = ex.Secret
		}
	} else {
		in.CreatedAt = now
	}
	in.UpdatedAt = now
	cs.items[in.ID] = in
	if err := cs.saveLocked(); err != nil {
		return PublicConnector{}, err
	}
	return PublicConnector{
		ID: in.ID, Name: in.Name, Kind: in.Kind, Endpoint: in.Endpoint,
		HasSecret: in.Secret != "", CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt,
	}, nil
}

func (cs *ConnectorStore) Get(id string) (DataConnector, bool) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	c, ok := cs.items[id]
	return c, ok
}

func (cs *ConnectorStore) Delete(id string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if _, ok := cs.items[id]; !ok {
		return false
	}
	delete(cs.items, id)
	_ = cs.saveLocked()
	return true
}

var reReadOnlySQL = regexp.MustCompile(`(?i)^\s*(select|with|pragma|explain)\b`)
var reWriteSQL = regexp.MustCompile(`(?i)\b(insert|update|delete|drop|alter|create|attach|detach|truncate|grant|revoke|copy)\b`)

func (s *Server) runConnectorQuery(ctx context.Context, conn DataConnector, query string) (QueryResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return QueryResult{}, fmt.Errorf("query is required")
	}
	switch conn.Kind {
	case "sqlite":
		if !reReadOnlySQL.MatchString(q) || reWriteSQL.MatchString(q) {
			return QueryResult{}, fmt.Errorf("only read-only SELECT / WITH queries are permitted on SQL connectors")
		}
		return querySQLiteReadOnly(ctx, conn.Name, conn.Endpoint, q)
	case "postgres":
		if !reReadOnlySQL.MatchString(q) || reWriteSQL.MatchString(q) {
			return QueryResult{}, fmt.Errorf("only read-only SELECT / WITH queries are permitted on SQL connectors")
		}
		return queryPostgresReadOnly(ctx, conn.Name, conn.Endpoint, q)
	case "rest", "hubspot", "stripe":
		return queryRESTJSON(ctx, conn, q)
	default:
		return QueryResult{}, fmt.Errorf("unsupported connector kind %q", conn.Kind)
	}
}

func querySQLiteReadOnly(ctx context.Context, name, dbPath, sqlStr string) (QueryResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	script := `
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.argv[1], { readOnly: true });
const stmt = db.prepare(process.argv[2]);
const rows = stmt.all().slice(0, 200);
db.close();
const cols = rows.length ? Object.keys(rows[0]) : [];
const out = rows.map(r => cols.map(c => r[c] == null ? "" : String(r[c])));
process.stdout.write(JSON.stringify({ columns: cols, rows: out }));
`
	cmd := exec.CommandContext(runCtx, "node", "-e", script, dbPath, sqlStr)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return QueryResult{}, fmt.Errorf("sqlite query failed: %v (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	var parsed struct {
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		return QueryResult{}, err
	}
	return QueryResult{OK: true, Connector: name, Columns: parsed.Columns, Rows: parsed.Rows, RowCount: len(parsed.Rows), RanAt: time.Now().UTC()}, nil
}

func queryPostgresReadOnly(ctx context.Context, name, dsn, sqlStr string) (QueryResult, error) {
	if _, err := exec.LookPath("psql"); err != nil {
		return QueryResult{}, fmt.Errorf("psql client not installed on host")
	}
	runCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	wrapped := fmt.Sprintf("SELECT coalesce(json_agg(t), '[]'::json) FROM (%s LIMIT 200) t;", strings.TrimRight(sqlStr, "; "))
	cmd := exec.CommandContext(runCtx, "psql", dsn, "-t", "-A", "-v", "ON_ERROR_STOP=1", "-c", "SET default_transaction_read_only = on; "+wrapped)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return QueryResult{}, fmt.Errorf("postgres query failed: %v (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	return jsonRecordsToTable(name, out.Bytes())
}

func queryRESTJSON(ctx context.Context, conn DataConnector, pathOrQuery string) (QueryResult, error) {
	base := strings.TrimRight(conn.Endpoint, "/")
	fullURL := base
	if !strings.HasPrefix(pathOrQuery, "http://") && !strings.HasPrefix(pathOrQuery, "https://") {
		if !strings.HasPrefix(pathOrQuery, "/") && !strings.HasPrefix(pathOrQuery, "?") {
			pathOrQuery = "/" + pathOrQuery
		}
		fullURL = base + pathOrQuery
	} else {
		// Prevent SSRF / host-prefix spoofing (e.g. https://api.acme.com.evil.com) —
		// enforce exact scheme + host match and path containment under the configured base URL.
		baseU, err1 := url.Parse(base)
		reqU, err2 := url.Parse(pathOrQuery)
		if err1 != nil || err2 != nil || !strings.EqualFold(baseU.Scheme, reqU.Scheme) || !strings.EqualFold(baseU.Host, reqU.Host) {
			return QueryResult{}, fmt.Errorf("query URL must remain on connector origin %s", base)
		}
		bp := strings.TrimRight(baseU.Path, "/")
		if bp != "" && reqU.Path != bp && !strings.HasPrefix(reqU.Path, bp+"/") {
			return QueryResult{}, fmt.Errorf("query URL must remain under connector path %s", base)
		}
		fullURL = pathOrQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return QueryResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range conn.Headers {
		req.Header.Set(k, v)
	}
	if conn.Secret != "" {
		hdr := conn.AuthHeader
		if hdr == "" {
			hdr = "Authorization"
		}
		val := conn.Secret
		if strings.EqualFold(hdr, "Authorization") && !strings.Contains(val, " ") {
			val = "Bearer " + val
		}
		req.Header.Set(hdr, val)
	}
	cli := newSafeBrandHTTPClient()
	if strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_ALLOW_PRIVATE_CONNECTORS")), "true") {
		cli = &http.Client{Timeout: 12 * time.Second}
	}
	res, err := cli.Do(req)
	if err != nil {
		return QueryResult{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if res.StatusCode >= 300 {
		return QueryResult{}, fmt.Errorf("connector HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body[:min(240, len(body))])))
	}
	return jsonRecordsToTable(conn.Name, body)
}

func jsonRecordsToTable(name string, raw []byte) (QueryResult, error) {
	var anyVal any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &anyVal); err != nil {
		return QueryResult{}, fmt.Errorf("invalid JSON response: %w", err)
	}
	var records []map[string]any
	switch v := anyVal.(type) {
	case []any:
		for _, it := range v {
			if m, ok := it.(map[string]any); ok {
				records = append(records, m)
			}
		}
	case map[string]any:
		// Support HubSpot ({results: [...]}), Stripe ({data: [...]}), or generic ({items/rows/records: [...]})
		found := false
		for _, k := range []string{"results", "data", "items", "rows", "records"} {
			if arr, ok := v[k].([]any); ok {
				for _, it := range arr {
					if m, ok := it.(map[string]any); ok {
						// HubSpot nests fields under properties
						if props, ok := m["properties"].(map[string]any); ok {
							flat := map[string]any{"id": m["id"]}
							for pk, pv := range props {
								flat[pk] = pv
							}
							records = append(records, flat)
						} else {
							records = append(records, m)
						}
					}
				}
				found = true
				break
			}
		}
		if !found {
			records = append(records, v)
		}
	}
	if len(records) > 200 {
		records = records[:200]
	}
	colSet := map[string]bool{}
	for _, r := range records {
		for k := range r {
			colSet[k] = true
		}
	}
	cols := make([]string, 0, len(colSet))
	for k := range colSet {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	if len(cols) > 12 {
		cols = cols[:12]
	}
	rows := make([][]string, 0, len(records))
	for _, r := range records {
		row := make([]string, len(cols))
		for i, c := range cols {
			val := r[c]
			if val == nil {
				row[i] = ""
			} else if s, ok := val.(string); ok {
				row[i] = s
			} else {
				b, _ := json.Marshal(val)
				row[i] = string(b)
			}
		}
		rows = append(rows, row)
	}
	return QueryResult{OK: true, Connector: name, Columns: cols, Rows: rows, RowCount: len(rows), RanAt: time.Now().UTC()}, nil
}

// handleConnectorsHTTP handles /api/connectors and /api/connectors/{id}[/query].
func (s *Server) handleConnectorsHTTP(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if path != "/api/connectors" && !strings.HasPrefix(path, "/api/connectors/") {
		return false
	}
	if s.connectors == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "connectors unavailable"})
		return true
	}
	if path == "/api/connectors" {
		switch r.Method {
		case http.MethodGet:
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "connectors": s.connectors.ListPublic()})
		case http.MethodPost:
			adm, ok := s.requireAdmin(w, r)
			if !ok {
				return true
			}
			var in DataConnector
			if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return true
			}
			pub, err := s.connectors.Upsert(in)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, adm, "connector.upsert", pub.ID, "", "kind="+pub.Kind, true)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "connector": pub})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		}
		return true
	}

	rest := strings.Trim(strings.TrimPrefix(path, "/api/connectors/"), "/")
	parts := strings.Split(rest, "/")
	cid := parts[0]
	if len(parts) == 1 && r.Method == http.MethodDelete {
		adm, ok := s.requireAdmin(w, r)
		if !ok {
			return true
		}
		if !s.connectors.Delete(cid) {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "connector not found"})
			return true
		}
		s.recordAudit(r, adm, "connector.delete", cid, "", "", true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": cid})
		return true
	}
	if len(parts) == 2 && parts[1] == "query" && r.Method == http.MethodPost {
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return true
		}
		conn, ok := s.connectors.Get(cid)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "connector not found"})
			return true
		}
		var body struct {
			Query      string `json:"query"`
			ArtifactID string `json:"artifact_id"`
			CalcName   string `json:"calc_name"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return true
		}
		qr, err := s.runConnectorQuery(r.Context(), conn, body.Query)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		if body.ArtifactID != "" {
			s.attachQueryToArtifact(body.ArtifactID, conn, body.CalcName, qr)
		}
		writeJSON(w, http.StatusOK, qr)
		return true
	}
	return false
}

func (s *Server) attachQueryToArtifact(artifactID string, conn DataConnector, calcName string, qr QueryResult) {
	a, err := s.store.Get(artifactID)
	if err != nil {
		return
	}
	sources := append([]store.DataSource(nil), a.Sources...)
	hasSrc := false
	for i := range sources {
		if sources[i].ID == "conn-"+conn.ID {
			sources[i].UpdatedAt = qr.RanAt
			hasSrc = true
		}
	}
	if !hasSrc {
		sources = append(sources, store.DataSource{
			ID:        "conn-" + conn.ID,
			Group:     "connector",
			Provider:  strings.ToUpper(conn.Kind[:1]) + conn.Kind[1:],
			Name:      conn.Name,
			Scope:     "each_viewer",
			UpdatedAt: qr.RanAt,
		})
	}
	if calcName == "" {
		calcName = conn.Name + " Query"
	}
	prev := [][]string{}
	if len(qr.Columns) > 0 {
		prev = append(prev, qr.Columns)
		for i := 0; i < len(qr.Rows) && i < 12; i++ {
			prev = append(prev, qr.Rows[i])
		}
	}
	calcs := append([]store.Calculation(nil), a.Calculations...)
	calcs = append(calcs, store.Calculation{
		ID:          fmt.Sprintf("q-%d", time.Now().UnixMilli()),
		Name:        calcName,
		Rows:        qr.RowCount,
		PreviewRows: prev,
	})
	_, _ = s.store.SetLineage(a.ID, sources, calcs)
}
