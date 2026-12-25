package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Global RBAC role constants (ordered by privilege rank).
const (
	RoleViewer = "viewer"
	RoleEditor = "editor"
	RoleAdmin  = "admin"
	RoleOwner  = "owner"
)

func normalizeRole(r string) string {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case RoleOwner:
		return RoleOwner
	case RoleAdmin:
		return RoleAdmin
	case RoleEditor, "member", "writer":
		return RoleEditor
	default:
		return RoleViewer
	}
}

func roleRank(r string) int {
	switch normalizeRole(r) {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleEditor:
		return 2
	default:
		return 1
	}
}

// UserRecord represents a managed directory user with explicit global role & optional groups.
type UserRecord struct {
	Email      string     `json:"email"`
	Name       string     `json:"name,omitempty"`
	Role       string     `json:"role"` // owner | admin | editor | viewer
	Groups     []string   `json:"groups,omitempty"`
	Disabled   bool       `json:"disabled,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
}

// GroupRoleRule maps an external Microsoft Entra ID / Google Workspace group to either
// a global role (SpaceID == "") or a per-Space role ("approver" | "editor" | "viewer").
type GroupRoleRule struct {
	ID        string    `json:"id"`
	Group     string    `json:"group"`
	Role      string    `json:"role"` // admin | editor | viewer | approver
	SpaceID   string    `json:"space_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ScopedAPIKey is a revocable, least-privilege API / MCP token stored strictly by SHA-256 hash.
type ScopedAPIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Hash       string     `json:"hash,omitempty"` // omitted from API responses
	Role       string     `json:"role"`           // admin | editor | viewer
	Spaces     []string   `json:"spaces,omitempty"`
	CreatedBy  string     `json:"created_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Revoked    bool       `json:"revoked,omitempty"`
}

// GovernancePolicy controls organization-wide security, sharing, certification, and AI boundaries.
type GovernancePolicy struct {
	RequireAuth        bool      `json:"require_auth"`
	AllowPublicShares  bool      `json:"allow_public_shares"`
	AllowExternalAI    bool      `json:"allow_external_ai"`
	AllowedAIProviders []string  `json:"allowed_ai_providers,omitempty"`
	CertifyPolicy      string    `json:"certify_policy"` // admins_only | space_approvers | any_editor
	AllowedDomains     []string  `json:"allowed_domains,omitempty"`
	RetentionDays      int       `json:"retention_days"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// AuditEvent is an immutable append-only compliance record stored in <dataDir>/.audit.jsonl.
type AuditEvent struct {
	TS       time.Time `json:"ts"`
	Actor    string    `json:"actor"`
	Role     string    `json:"role"`
	Via      string    `json:"via"` // web | mcp | api | key:<prefix>
	Action   string    `json:"action"`
	TargetID string    `json:"target_id,omitempty"`
	Space    string    `json:"space,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	IP       string    `json:"ip,omitempty"`
	OK       bool      `json:"ok"`
}

type rbacDiskState struct {
	Users      []UserRecord     `json:"users"`
	GroupRules []GroupRoleRule  `json:"group_rules"`
	Keys       []ScopedAPIKey   `json:"keys"`
	Policy     GovernancePolicy `json:"policy"`
	SSO        SSOConfig        `json:"sso"`
}

// RBACManager owns users, IdP group-to-role mappings, scoped API keys, governance policies, SSO config, and audit logs.
type RBACManager struct {
	mu        sync.RWMutex
	path      string
	auditPath string
	users     map[string]UserRecord
	rules     map[string]GroupRoleRule
	keys      map[string]ScopedAPIKey // by key ID
	keyByHash map[string]string       // sha256 hex -> key ID
	policy    GovernancePolicy
	sso       SSOConfig
	auditMem  []AuditEvent // ring buffer of recent events (up to 1500)
}

func defaultGovernancePolicy() GovernancePolicy {
	return GovernancePolicy{
		RequireAuth:       false,
		AllowPublicShares: true,
		AllowExternalAI:   true,
		CertifyPolicy:     "any_editor",
		RetentionDays:     90,
		UpdatedAt:         time.Now().UTC(),
	}
}

func NewRBACManager(dataDir string) *RBACManager {
	rm := &RBACManager{
		users:     map[string]UserRecord{},
		rules:     map[string]GroupRoleRule{},
		keys:      map[string]ScopedAPIKey{},
		keyByHash: map[string]string{},
		policy:    defaultGovernancePolicy(),
		sso:       defaultSSOConfig(),
	}
	if dataDir != "" {
		rm.path = filepath.Join(dataDir, ".rbac.json")
		rm.auditPath = filepath.Join(dataDir, ".audit.jsonl")
		rm.load()
		rm.loadAuditTail()
	}
	return rm
}

func (rm *RBACManager) load() {
	b, err := os.ReadFile(rm.path)
	if err != nil {
		return
	}
	var st rbacDiskState
	if json.Unmarshal(b, &st) != nil {
		return
	}
	for _, u := range st.Users {
		em := strings.ToLower(strings.TrimSpace(u.Email))
		if em != "" {
			u.Email = em
			u.Role = normalizeRole(u.Role)
			rm.users[em] = u
		}
	}
	for _, r := range st.GroupRules {
		if r.ID != "" && r.Group != "" {
			rm.rules[r.ID] = r
		}
	}
	for _, k := range st.Keys {
		if k.ID != "" && k.Hash != "" {
			rm.keys[k.ID] = k
			rm.keyByHash[k.Hash] = k.ID
		}
	}
	if st.Policy.CertifyPolicy != "" {
		rm.policy = sanitizePolicy(st.Policy)
	}
	if !st.SSO.UpdatedAt.IsZero() || st.SSO.IssuerURL != "" || st.SSO.JWKSURL != "" || st.SSO.TrustProxyHeaders || st.SSO.GatewaySecretHash != "" {
		rm.sso = sanitizeSSOConfig(st.SSO, st.SSO, "", "")
	}
}

func (rm *RBACManager) loadAuditTail() {
	if rm.auditPath == "" {
		return
	}
	b, err := os.ReadFile(rm.auditPath)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 1500 {
		lines = lines[len(lines)-1500:]
	}
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var ev AuditEvent
		if json.Unmarshal([]byte(ln), &ev) == nil {
			rm.auditMem = append(rm.auditMem, ev)
		}
	}
}

func (rm *RBACManager) saveLocked() error {
	if rm.path == "" {
		return nil
	}
	st := rbacDiskState{
		Users:      make([]UserRecord, 0, len(rm.users)),
		GroupRules: make([]GroupRoleRule, 0, len(rm.rules)),
		Keys:       make([]ScopedAPIKey, 0, len(rm.keys)),
		Policy:     rm.policy,
		SSO:        rm.sso,
	}
	for _, u := range rm.users {
		st.Users = append(st.Users, u)
	}
	sort.Slice(st.Users, func(i, j int) bool { return st.Users[i].Email < st.Users[j].Email })
	for _, r := range rm.rules {
		st.GroupRules = append(st.GroupRules, r)
	}
	sort.Slice(st.GroupRules, func(i, j int) bool { return st.GroupRules[i].CreatedAt.Before(st.GroupRules[j].CreatedAt) })
	for _, k := range rm.keys {
		st.Keys = append(st.Keys, k)
	}
	sort.Slice(st.Keys, func(i, j int) bool { return st.Keys[i].CreatedAt.After(st.Keys[j].CreatedAt) })

	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := rm.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, rm.path)
}

func sanitizePolicy(in GovernancePolicy) GovernancePolicy {
	out := in
	switch strings.ToLower(strings.TrimSpace(out.CertifyPolicy)) {
	case "admins_only", "space_approvers", "any_editor":
		out.CertifyPolicy = strings.ToLower(strings.TrimSpace(out.CertifyPolicy))
	default:
		out.CertifyPolicy = "any_editor"
	}
	out.AllowedAIProviders = cleanStringList(out.AllowedAIProviders)
	doms := cleanStringList(out.AllowedDomains)
	for i := range doms {
		doms[i] = strings.ToLower(strings.TrimPrefix(doms[i], "@"))
	}
	out.AllowedDomains = doms
	if out.RetentionDays < 7 {
		out.RetentionDays = 90
	}
	if out.RetentionDays > 3650 {
		out.RetentionDays = 3650
	}
	out.UpdatedAt = time.Now().UTC()
	return out
}

func (rm *RBACManager) Policy() GovernancePolicy {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return rm.policy
}

func (rm *RBACManager) SetPolicy(in GovernancePolicy) (GovernancePolicy, error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.policy = sanitizePolicy(in)
	return rm.policy, rm.saveLocked()
}

func (rm *RBACManager) SSO() SSOConfig {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	out := rm.sso
	out.HasGatewaySecret = out.GatewaySecretHash != ""
	out.HasClientSecret = out.ClientSecret != ""
	out.BrowserLoginEnabled = out.Enabled && out.ClientID != "" && out.IssuerURL != ""
	return out
}

func (rm *RBACManager) SSOPublic() SSOConfig {
	out := rm.SSO()
	out.GatewaySecretHash = ""
	out.ClientSecret = ""
	return out
}

func (rm *RBACManager) SetSSO(in SSOConfig, newGatewaySecret, newClientSecret string) (SSOConfig, error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.sso = sanitizeSSOConfig(in, rm.sso, newGatewaySecret, newClientSecret)
	err := rm.saveLocked()
	out := rm.sso
	out.GatewaySecretHash = ""
	out.ClientSecret = ""
	return out, err
}

func (rm *RBACManager) DomainAllowed(email string) bool {
	rm.mu.RLock()
	doms := rm.policy.AllowedDomains
	rm.mu.RUnlock()
	if len(doms) == 0 {
		return true
	}
	em := strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(em, "@")
	if at < 0 {
		return false
	}
	dom := em[at+1:]
	for _, d := range doms {
		if strings.EqualFold(dom, d) {
			return true
		}
	}
	return false
}

func (rm *RBACManager) AIProviderAllowed(provider string) bool {
	rm.mu.RLock()
	pol := rm.policy
	rm.mu.RUnlock()
	p := strings.ToLower(strings.TrimSpace(provider))
	isExternal := func(name string) bool {
		return strings.Contains(name, "openai") || strings.Contains(name, "anthropic") ||
			strings.Contains(name, "claude") || strings.Contains(name, "gemini") ||
			strings.Contains(name, "xai") || strings.Contains(name, "grok")
	}
	if !pol.AllowExternalAI && p != "" && isExternal(p) {
		return false
	}
	if len(pol.AllowedAIProviders) > 0 && p != "" {
		for _, a := range pol.AllowedAIProviders {
			if strings.EqualFold(a, p) {
				return true
			}
		}
		return false
	}
	return true
}

func (rm *RBACManager) ListUsers() []UserRecord {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	out := make([]UserRecord, 0, len(rm.users))
	for _, u := range rm.users {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		if roleRank(out[i].Role) != roleRank(out[j].Role) {
			return roleRank(out[i].Role) > roleRank(out[j].Role)
		}
		return out[i].Email < out[j].Email
	})
	return out
}

func (rm *RBACManager) GetUser(email string) (UserRecord, bool) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	u, ok := rm.users[strings.ToLower(strings.TrimSpace(email))]
	return u, ok
}

func (rm *RBACManager) UpsertUser(in UserRecord) (UserRecord, error) {
	em := strings.ToLower(strings.TrimSpace(in.Email))
	if em == "" || !strings.Contains(em, "@") {
		return UserRecord{}, fmt.Errorf("valid email is required")
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	now := time.Now().UTC()
	rec := UserRecord{
		Email:     em,
		Name:      strings.TrimSpace(in.Name),
		Role:      normalizeRole(in.Role),
		Groups:    cleanStringList(in.Groups),
		Disabled:  in.Disabled,
		CreatedAt: now,
	}
	if ex, ok := rm.users[em]; ok {
		rec.CreatedAt = ex.CreatedAt
		rec.LastSeenAt = ex.LastSeenAt
		if rec.Name == "" {
			rec.Name = ex.Name
		}
	}
	rm.users[em] = rec
	return rec, rm.saveLocked()
}

func (rm *RBACManager) DeleteUser(email string) error {
	em := strings.ToLower(strings.TrimSpace(email))
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if _, ok := rm.users[em]; !ok {
		return fmt.Errorf("user not found")
	}
	delete(rm.users, em)
	return rm.saveLocked()
}

func (rm *RBACManager) TouchUserSeen(email string) {
	em := strings.ToLower(strings.TrimSpace(email))
	if em == "" {
		return
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if u, ok := rm.users[em]; ok {
		now := time.Now().UTC()
		if u.LastSeenAt == nil || now.Sub(*u.LastSeenAt) > 5*time.Minute {
			u.LastSeenAt = &now
			rm.users[em] = u
			_ = rm.saveLocked()
		}
	}
}

func (rm *RBACManager) ListGroupRules() []GroupRoleRule {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	out := make([]GroupRoleRule, 0, len(rm.rules))
	for _, r := range rm.rules {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (rm *RBACManager) AddGroupRule(group, role, spaceID string) (GroupRoleRule, error) {
	group = strings.TrimSpace(group)
	if group == "" {
		return GroupRoleRule{}, fmt.Errorf("group name is required")
	}
	r := strings.ToLower(strings.TrimSpace(role))
	spaceID = strings.TrimSpace(spaceID)
	if spaceID != "" {
		switch r {
		case "approver", "editor", "viewer":
		default:
			r = "viewer"
		}
	} else {
		r = normalizeRole(r)
		if r == RoleOwner {
			r = RoleAdmin // owners must be explicit users, never mapped implicitly from a group
		}
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	rule := GroupRoleRule{
		ID:        "gr_" + hex.EncodeToString(rnd[:]),
		Group:     group,
		Role:      r,
		SpaceID:   spaceID,
		CreatedAt: time.Now().UTC(),
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.rules[rule.ID] = rule
	return rule, rm.saveLocked()
}

func (rm *RBACManager) DeleteGroupRule(id string) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if _, ok := rm.rules[id]; !ok {
		return fmt.Errorf("rule not found")
	}
	delete(rm.rules, id)
	return rm.saveLocked()
}

// ResolveEffectiveRole computes a user's highest global role from UserRecord + global GroupRoleRules.
func (rm *RBACManager) ResolveEffectiveRole(email string, groups []string, defaultRole string) (role string, disabled bool, mergedGroups []string) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	role = normalizeRole(defaultRole)
	gAll := append([]string{}, groups...)
	if em := strings.ToLower(strings.TrimSpace(email)); em != "" {
		if u, ok := rm.users[em]; ok {
			if u.Disabled {
				return RoleViewer, true, nil
			}
			role = normalizeRole(u.Role)
			gAll = append(gAll, u.Groups...)
		}
	}
	mergedGroups = cleanStringList(gAll)
	if len(mergedGroups) > 0 {
		gset := map[string]bool{}
		for _, g := range mergedGroups {
			gset[strings.ToLower(g)] = true
		}
		for _, rule := range rm.rules {
			if rule.SpaceID != "" {
				continue
			}
			if gset[strings.ToLower(rule.Group)] && roleRank(rule.Role) > roleRank(role) {
				role = normalizeRole(rule.Role)
			}
		}
	}
	return role, false, mergedGroups
}

// SpaceRoleFromGroupRules returns the highest space-scoped role ("approver"|"editor"|"viewer"|"") granted by GroupRoleRules.
func (rm *RBACManager) SpaceRoleFromGroupRules(groups []string, spaceID, spaceName string) string {
	if len(groups) == 0 {
		return ""
	}
	gset := map[string]bool{}
	for _, g := range groups {
		gset[strings.ToLower(g)] = true
	}
	rank := func(r string) int {
		switch r {
		case "approver":
			return 3
		case "editor":
			return 2
		case "viewer":
			return 1
		default:
			return 0
		}
	}
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	best := ""
	for _, rule := range rm.rules {
		if rule.SpaceID == "" {
			continue
		}
		if !strings.EqualFold(rule.SpaceID, spaceID) && !strings.EqualFold(rule.SpaceID, spaceName) {
			continue
		}
		if gset[strings.ToLower(rule.Group)] && rank(rule.Role) > rank(best) {
			best = rule.Role
		}
	}
	return best
}

func hashKeySecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (rm *RBACManager) CreateKey(name, role string, spaces []string, expiresDays int, createdBy string) (ScopedAPIKey, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ScopedAPIKey{}, "", fmt.Errorf("key name is required")
	}
	r := normalizeRole(role)
	if r == RoleOwner {
		r = RoleAdmin // scoped keys cap at admin; root server token is owner
	}
	var rnd [24]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ScopedAPIKey{}, "", err
	}
	plaintext := "ka_live_" + hex.EncodeToString(rnd[:])
	var idRnd [4]byte
	_, _ = rand.Read(idRnd[:])
	now := time.Now().UTC()
	var exp *time.Time
	if expiresDays > 0 {
		t := now.Add(time.Duration(expiresDays) * 24 * time.Hour)
		exp = &t
	}
	k := ScopedAPIKey{
		ID:        "key_" + hex.EncodeToString(idRnd[:]),
		Name:      name,
		Prefix:    plaintext[:15] + "…",
		Hash:      hashKeySecret(plaintext),
		Role:      r,
		Spaces:    cleanStringList(spaces),
		CreatedBy: createdBy,
		CreatedAt: now,
		ExpiresAt: exp,
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.keys[k.ID] = k
	rm.keyByHash[k.Hash] = k.ID
	if err := rm.saveLocked(); err != nil {
		return ScopedAPIKey{}, "", err
	}
	san := k
	san.Hash = ""
	return san, plaintext, nil
}

func (rm *RBACManager) ListKeys() []ScopedAPIKey {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	out := make([]ScopedAPIKey, 0, len(rm.keys))
	for _, k := range rm.keys {
		k.Hash = ""
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func (rm *RBACManager) RevokeKey(id string) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	k, ok := rm.keys[id]
	if !ok {
		return fmt.Errorf("key not found")
	}
	k.Revoked = true
	rm.keys[id] = k
	return rm.saveLocked()
}

func (rm *RBACManager) ValidateKey(secret string) (ScopedAPIKey, bool) {
	secret = strings.TrimSpace(secret)
	if !strings.HasPrefix(secret, "ka_live_") {
		return ScopedAPIKey{}, false
	}
	h := hashKeySecret(secret)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	id, ok := rm.keyByHash[h]
	if !ok {
		return ScopedAPIKey{}, false
	}
	k, ok := rm.keys[id]
	if !ok || k.Revoked {
		return ScopedAPIKey{}, false
	}
	now := time.Now().UTC()
	if k.ExpiresAt != nil && now.After(*k.ExpiresAt) {
		return ScopedAPIKey{}, false
	}
	if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) > time.Minute {
		k.LastUsedAt = &now
		rm.keys[id] = k
		_ = rm.saveLocked()
	}
	k.Hash = ""
	return k, true
}

func (rm *RBACManager) AppendAudit(ev AuditEvent) {
	if ev.TS.IsZero() {
		ev.TS = time.Now().UTC()
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.auditMem = append(rm.auditMem, ev)
	if len(rm.auditMem) > 1500 {
		rm.auditMem = rm.auditMem[len(rm.auditMem)-1500:]
	}
	if rm.auditPath != "" {
		if b, err := json.Marshal(ev); err == nil {
			if f, err := os.OpenFile(rm.auditPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
	}
}

func (rm *RBACManager) QueryAudit(q, action, via string, limit int) []AuditEvent {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	if limit <= 0 || limit > 500 {
		limit = 120
	}
	ql := strings.ToLower(strings.TrimSpace(q))
	al := strings.ToLower(strings.TrimSpace(action))
	vl := strings.ToLower(strings.TrimSpace(via))
	out := make([]AuditEvent, 0, minInt(limit, len(rm.auditMem)))
	for i := len(rm.auditMem) - 1; i >= 0 && len(out) < limit; i-- {
		ev := rm.auditMem[i]
		if al != "" && !strings.Contains(strings.ToLower(ev.Action), al) {
			continue
		}
		if vl != "" && !strings.HasPrefix(strings.ToLower(ev.Via), vl) {
			continue
		}
		if ql != "" {
			hay := strings.ToLower(ev.Actor + " " + ev.Action + " " + ev.TargetID + " " + ev.Space + " " + ev.Detail + " " + ev.Via)
			if !strings.Contains(hay, ql) {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if h, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil {
		return h
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) recordAudit(r *http.Request, caller CallerIdentity, action, targetID, space, detail string, ok bool) {
	if s.rbac == nil {
		return
	}
	actor := caller.User
	if actor == "" {
		if caller.IsAdmin {
			actor = "admin-token"
		} else {
			actor = "anonymous"
		}
	}
	via := caller.Via
	if via == "" {
		via = "web"
	}
	s.rbac.AppendAudit(AuditEvent{
		TS:       time.Now().UTC(),
		Actor:    actor,
		Role:     caller.EffectiveRole(),
		Via:      via,
		Action:   action,
		TargetID: targetID,
		Space:    space,
		Detail:   detail,
		IP:       clientIP(r),
		OK:       ok,
	})
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (CallerIdentity, bool) {
	caller := s.callerIdentity(r)
	if !caller.IsAdmin {
		code := http.StatusForbidden
		if caller.User == "" && !s.tokenOK(r) {
			code = http.StatusUnauthorized
		}
		s.recordAudit(r, caller, "admin.denied", r.URL.Path, "", "admin role required", false)
		writeJSON(w, code, map[string]any{"ok": false, "error": "admin role required"})
		return caller, false
	}
	return caller, true
}

// canWriteFolder enforces global role + scoped key Space lock + Space-level Editor/Approver permissions.
func (s *Server) canWriteFolder(caller CallerIdentity, folder string) bool {
	if caller.Disabled {
		return false
	}
	if caller.IsAdmin && len(caller.AllowedSpaces) == 0 {
		return true
	}
	if !s.org.CanAccessFolder(caller, folder) {
		return false
	}
	// Check scoped key space lock (admin-minted key explicitly scoped to these spaces)
	if len(caller.AllowedSpaces) > 0 {
		if !s.folderInSpaceList(folder, caller.AllowedSpaces) {
			return false
		}
		return roleRank(caller.EffectiveRole()) >= roleRank(RoleEditor)
	}
	role := caller.EffectiveRole()
	if roleRank(role) < roleRank(RoleEditor) {
		// Check if a per-space group rule grants editor/approver on this specific space
		if s.rbac != nil && strings.TrimSpace(folder) != "" {
			sp, ok := s.org.GetSpace(folder)
			if ok {
				sr := s.rbac.SpaceRoleFromGroupRules(caller.Groups, sp.ID, sp.Name)
				if sr == "editor" || sr == "approver" {
					return true
				}
			}
		}
		return false
	}
	if s.org == nil || strings.TrimSpace(folder) == "" {
		return true
	}
	sp, ok := s.org.GetSpace(folder)
	if !ok {
		return true
	}
	// If explicit Editor/Approver ACLs are configured on this Space, require membership
	if len(sp.EditorGroups) > 0 || len(sp.EditorUsers) > 0 || len(sp.ApproverGroups) > 0 || len(sp.ApproverUsers) > 0 {
		if matchesACL(caller, sp.EditorGroups, sp.EditorUsers) || matchesACL(caller, sp.ApproverGroups, sp.ApproverUsers) {
			return true
		}
		if s.rbac != nil {
			sr := s.rbac.SpaceRoleFromGroupRules(caller.Groups, sp.ID, sp.Name)
			if sr == "editor" || sr == "approver" {
				return true
			}
		}
		return caller.IsAdmin
	}
	return true
}

// canCertifyFolder enforces GovernancePolicy.CertifyPolicy (admins_only | space_approvers | any_editor).
func (s *Server) canCertifyFolder(caller CallerIdentity, folder string) bool {
	if caller.Disabled {
		return false
	}
	if caller.IsAdmin && len(caller.AllowedSpaces) == 0 {
		return true
	}
	if len(caller.AllowedSpaces) > 0 && !s.folderInSpaceList(folder, caller.AllowedSpaces) {
		return false
	}
	pol := "any_editor"
	if s.rbac != nil {
		pol = s.rbac.Policy().CertifyPolicy
	}
	switch pol {
	case "admins_only":
		return caller.IsAdmin
	case "space_approvers":
		if caller.IsAdmin {
			return true
		}
		if sp, ok := s.org.GetSpace(folder); ok {
			if matchesACL(caller, sp.ApproverGroups, sp.ApproverUsers) {
				return true
			}
			if s.rbac != nil && s.rbac.SpaceRoleFromGroupRules(caller.Groups, sp.ID, sp.Name) == "approver" {
				return true
			}
		}
		return false
	default:
		return s.canWriteFolder(caller, folder)
	}
}

func (s *Server) folderInSpaceList(folder string, spaces []string) bool {
	if len(spaces) == 0 {
		return true
	}
	f := strings.TrimSpace(folder)
	if f == "" {
		return false
	}
	spID := spaceSlug(f)
	spName := f
	if s.org != nil {
		if sp, ok := s.org.GetSpace(f); ok {
			spID = sp.ID
			spName = sp.Name
		}
	}
	for _, allowed := range spaces {
		if strings.EqualFold(allowed, spID) || strings.EqualFold(allowed, spName) || strings.EqualFold(allowed, f) {
			return true
		}
	}
	return false
}

func matchesACL(id CallerIdentity, groups, users []string) bool {
	if id.User != "" {
		for _, u := range users {
			if strings.EqualFold(strings.TrimSpace(u), id.User) {
				return true
			}
		}
	}
	if len(id.Groups) > 0 && len(groups) > 0 {
		gset := map[string]bool{}
		for _, g := range id.Groups {
			gset[strings.ToLower(g)] = true
		}
		for _, ag := range groups {
			if gset[strings.ToLower(strings.TrimSpace(ag))] {
				return true
			}
		}
	}
	return false
}

// handleAdminHTTP routes all /api/admin/* Control Plane endpoints (strictly Admin/Owner gated).
func (s *Server) handleAdminHTTP(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if !strings.HasPrefix(path, "/api/admin/") {
		return false
	}
	if s.rbac == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "rbac unavailable"})
		return true
	}
	caller, ok := s.requireAdmin(w, r)
	if !ok {
		return true
	}

	switch {
	case path == "/api/admin/overview" && r.Method == http.MethodGet:
		allArts := s.store.List("")
		certCount := 0
		for _, a := range allArts {
			if a.Certified {
				certCount++
			}
		}
		keys := s.rbac.ListKeys()
		activeKeys := 0
		now := time.Now().UTC()
		for _, k := range keys {
			if !k.Revoked && (k.ExpiresAt == nil || now.Before(*k.ExpiresAt)) {
				activeKeys++
			}
		}
		users := s.rbac.ListUsers()
		activeUsers := 0
		for _, u := range users {
			if !u.Disabled {
				activeUsers++
			}
		}
		pol := s.rbac.Policy()
		conns := 0
		if s.connectors != nil {
			conns = len(s.connectors.ListPublic())
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"caller": caller,
			"stats": map[string]any{
				"artifacts":       len(allArts),
				"certified":       certCount,
				"spaces":          len(s.org.ListSpaces()),
				"users":           len(users),
				"active_users":    activeUsers,
				"group_rules":     len(s.rbac.ListGroupRules()),
				"active_keys":     activeKeys,
				"total_keys":      len(keys),
				"connectors":      conns,
				"audit_events":    len(s.rbac.QueryAudit("", "", "", 500)),
				"uptime_s":        int64(time.Since(s.startedAt).Seconds()),
				"private_mode":    pol.RequireAuth || strings.EqualFold(os.Getenv("CHARTES_PRIVATE_MODE"), "true"),
				"proxy_sso_trust": strings.EqualFold(os.Getenv("CHARTES_TRUST_PROXY_HEADERS"), "true"),
			},
			"version":     s.Version(),
			"commit":      s.commit,
			"token_set":   s.token != "",
			"policy":      pol,
			"sso":         s.rbac.SSOPublic(),
			"users":       users,
			"group_rules": s.rbac.ListGroupRules(),
			"keys":        keys,
			"spaces":      s.org.ListSpaces(),
		})
		return true

	case path == "/api/admin/sso":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sso": s.rbac.SSOPublic()})
			return true
		}
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			var body struct {
				SSOConfig
				GatewaySecret string `json:"gateway_secret"`
				NewClientSec  string `json:"new_client_secret"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			clientSec := body.NewClientSec
			if clientSec == "" {
				clientSec = body.ClientSecret
			}
			saved, err := s.rbac.SetSSO(body.SSOConfig, body.GatewaySecret, clientSec)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			if s.oauth != nil {
				ext := saved.ExternalAuthServerURL
				if ext == "" && saved.Enabled {
					ext = saved.IssuerURL
				}
				s.oauth.SetExternalAuthServer(ext)
			}
			s.recordAudit(r, caller, "admin.sso.update", saved.ProviderPreset, "", fmt.Sprintf("enabled=%v proxy_trust=%v issuer=%s", saved.Enabled, saved.TrustProxyHeaders, saved.IssuerURL), true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sso": saved})
			return true
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return true

	case path == "/api/admin/sso/test" && r.Method == http.MethodPost:
		var body struct {
			IssuerURL string   `json:"issuer_url"`
			JWKSURL   string   `json:"jwks_url"`
			Audience  string   `json:"audience"`
			SampleJWT string   `json:"sample_jwt"`
			Email     string   `json:"email"`
			Groups    []string `json:"groups"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body)
		cfg := s.rbac.SSO()
		if strings.TrimSpace(body.IssuerURL) != "" {
			cfg.IssuerURL = strings.TrimSpace(body.IssuerURL)
			cfg.Enabled = true
		}
		if strings.TrimSpace(body.JWKSURL) != "" {
			cfg.JWKSURL = strings.TrimSpace(body.JWKSURL)
			cfg.Enabled = true
		}
		if strings.TrimSpace(body.Audience) != "" {
			cfg.Audience = strings.TrimSpace(body.Audience)
		}
		res := map[string]any{"ok": true}
		if cfg.IssuerURL != "" || cfg.JWKSURL != "" {
			jwksURI, keys, err := s.oidc.discoverJWKS(r.Context(), cfg, true)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			algs := []string{}
			for _, k := range keys {
				algs = append(algs, k.Kty+":"+k.Alg)
			}
			res["jwks_uri"] = jwksURI
			res["key_count"] = len(keys)
			res["key_types"] = cleanStringList(algs)
		}
		if strings.TrimSpace(body.SampleJWT) != "" {
			claims, err := s.oidc.VerifyBearer(r.Context(), cfg, body.SampleJWT)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			effRole, disabled, merged := s.rbac.ResolveEffectiveRole(claims.Email, claims.Groups, RoleEditor)
			res["verified_jwt"] = map[string]any{
				"email": claims.Email, "groups": merged, "effective_role": effRole, "disabled": disabled, "issuer": claims.Issuer,
			}
		} else if strings.TrimSpace(body.Email) != "" || len(body.Groups) > 0 {
			effRole, disabled, merged := s.rbac.ResolveEffectiveRole(body.Email, body.Groups, RoleEditor)
			sim := CallerIdentity{User: strings.ToLower(strings.TrimSpace(body.Email)), Groups: merged, Role: effRole, IsAdmin: roleRank(effRole) >= roleRank(RoleAdmin), Disabled: disabled}
			visSpaces := []string{}
			for _, sp := range s.org.ListSpaces() {
				if s.org.CanAccessSpace(sim, sp) {
					visSpaces = append(visSpaces, sp.Name)
				}
			}
			res["simulated"] = map[string]any{
				"email": sim.User, "groups": merged, "effective_role": effRole, "is_admin": sim.IsAdmin, "disabled": disabled, "accessible_spaces": visSpaces,
			}
		}
		writeJSON(w, http.StatusOK, res)
		return true

	case path == "/api/admin/users":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "users": s.rbac.ListUsers()})
			return true
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
			var in UserRecord
			if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			// Only an Owner can promote/modify an Owner account
			targetRole := normalizeRole(in.Role)
			if existing, exists := s.rbac.GetUser(in.Email); exists && existing.Role == RoleOwner && caller.EffectiveRole() != RoleOwner {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "only an owner can modify another owner"})
				return true
			}
			if targetRole == RoleOwner && caller.EffectiveRole() != RoleOwner {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "only an owner can assign the owner role"})
				return true
			}
			u, err := s.rbac.UpsertUser(in)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, caller, "admin.user.upsert", u.Email, "", fmt.Sprintf("role=%s disabled=%v", u.Role, u.Disabled), true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": u})
			return true
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return true

	case strings.HasPrefix(path, "/api/admin/users/") && r.Method == http.MethodDelete:
		email := strings.TrimPrefix(path, "/api/admin/users/")
		if existing, exists := s.rbac.GetUser(email); exists && existing.Role == RoleOwner && caller.EffectiveRole() != RoleOwner {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "only an owner can remove an owner"})
			return true
		}
		if err := s.rbac.DeleteUser(email); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		s.recordAudit(r, caller, "admin.user.delete", email, "", "", true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": email})
		return true

	case path == "/api/admin/group-rules":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group_rules": s.rbac.ListGroupRules()})
			return true
		}
		if r.Method == http.MethodPost {
			var body struct {
				Group   string `json:"group"`
				Role    string `json:"role"`
				SpaceID string `json:"space_id"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			rule, err := s.rbac.AddGroupRule(body.Group, body.Role, body.SpaceID)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, caller, "admin.group_rule.add", rule.Group, rule.SpaceID, "role="+rule.Role, true)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "rule": rule})
			return true
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return true

	case strings.HasPrefix(path, "/api/admin/group-rules/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/api/admin/group-rules/")
		if err := s.rbac.DeleteGroupRule(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		s.recordAudit(r, caller, "admin.group_rule.delete", id, "", "", true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
		return true

	case path == "/api/admin/keys":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": s.rbac.ListKeys()})
			return true
		}
		if r.Method == http.MethodPost {
			var body struct {
				Name        string   `json:"name"`
				Role        string   `json:"role"`
				Spaces      []string `json:"spaces"`
				ExpiresDays int      `json:"expires_days"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			createdBy := caller.User
			if createdBy == "" {
				createdBy = "admin"
			}
			k, secret, err := s.rbac.CreateKey(body.Name, body.Role, body.Spaces, body.ExpiresDays, createdBy)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, caller, "admin.key.create", k.ID, strings.Join(k.Spaces, ","), fmt.Sprintf("name=%s role=%s", k.Name, k.Role), true)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "key": k, "secret": secret})
			return true
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return true

	case strings.HasPrefix(path, "/api/admin/keys/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/api/admin/keys/")
		if err := s.rbac.RevokeKey(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		s.recordAudit(r, caller, "admin.key.revoke", id, "", "", true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": id})
		return true

	case path == "/api/admin/policy":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": s.rbac.Policy()})
			return true
		}
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			var in GovernancePolicy
			if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			// Private mode needs a way to sign in. Turning it on from an open,
			// anonymous session on a server with no access token would lock
			// everyone out, including the person flipping the switch.
			if in.RequireAuth && !s.rbac.Policy().RequireAuth && s.token == "" && caller.User == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Private mode needs a way to sign in first. Restart the server with CHARTES_TOKEN set (or sign in through SSO), then turn it on."})
				return true
			}
			pol, err := s.rbac.SetPolicy(in)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, caller, "admin.policy.update", "governance", "", fmt.Sprintf("require_auth=%v public_shares=%v ext_ai=%v certify=%s", pol.RequireAuth, pol.AllowPublicShares, pol.AllowExternalAI, pol.CertifyPolicy), true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": pol})
			return true
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return true

	case path == "/api/admin/audit" && r.Method == http.MethodGet:
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		events := s.rbac.QueryAudit(r.URL.Query().Get("q"), r.URL.Query().Get("action"), r.URL.Query().Get("via"), lim)
		if strings.EqualFold(r.URL.Query().Get("format"), "csv") {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="workspace-audit-log.csv"`)
			cw := csv.NewWriter(w)
			_ = cw.Write([]string{"timestamp", "actor", "role", "via", "action", "target_id", "space", "detail", "ip", "ok"})
			for _, ev := range events {
				_ = cw.Write([]string{ev.TS.Format(time.RFC3339), ev.Actor, ev.Role, ev.Via, ev.Action, ev.TargetID, ev.Space, ev.Detail, ev.IP, strconv.FormatBool(ev.OK)})
			}
			cw.Flush()
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "events": events, "count": len(events)})
		return true
	}
	return false
}
