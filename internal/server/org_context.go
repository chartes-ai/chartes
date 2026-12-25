package server

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"chartes/internal/office"
	"chartes/internal/store"
)

// BrandKit defines an organization's (or client space's) visual & voice identity.
// It cascades into Slides, Docs, React apps, Diagrams, Whiteboards, OOXML exports, and AI prompts.
type BrandKit struct {
	CompanyName string    `json:"company_name"`
	Tagline     string    `json:"tagline,omitempty"`
	LogoDataURL string    `json:"logo_data_url,omitempty"`
	Primary     string    `json:"primary"`
	Secondary   string    `json:"secondary"`
	Accent      string    `json:"accent"`
	Surface     string    `json:"surface,omitempty"`
	ChartColors []string  `json:"chart_colors,omitempty"`
	HeadingFont string    `json:"heading_font,omitempty"`
	BodyFont    string    `json:"body_font,omitempty"`
	Footer      string    `json:"footer,omitempty"`
	Voice       string    `json:"voice,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Space models a company department, project, or client workspace mapped 1:1
// to a SharePoint Library / Google Shared Drive and Entra ID / Google security groups.
type Space struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	Color         string    `json:"color,omitempty"`
	Visibility     string    `json:"visibility"` // "org" | "restricted" | "private"
	AllowedGroups  []string  `json:"allowed_groups,omitempty"`
	AllowedUsers   []string  `json:"allowed_users,omitempty"`
	EditorGroups   []string  `json:"editor_groups,omitempty"`
	EditorUsers    []string  `json:"editor_users,omitempty"`
	ApproverGroups []string  `json:"approver_groups,omitempty"`
	ApproverUsers  []string  `json:"approver_users,omitempty"`
	DriveProvider  string    `json:"drive_provider,omitempty"` // "" | "sharepoint" | "onedrive" | "gdrive" | "local_mirror"
	DriveID        string    `json:"drive_id,omitempty"`
	DriveFolder    string    `json:"drive_folder,omitempty"`
	BrandOverride  *BrandKit `json:"brand_override,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// CallerIdentity captures the user, Entra/Google/OIDC groups, global RBAC role, and optional Space lock.
type CallerIdentity struct {
	User          string   `json:"user,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	Role          string   `json:"role,omitempty"` // owner | admin | editor | viewer
	IsAdmin       bool     `json:"is_admin"`
	AllowedSpaces []string `json:"allowed_spaces,omitempty"`
	Via           string   `json:"via,omitempty"` // web | mcp | api | oidc | proxy | key:<prefix> | root_token
	Disabled      bool     `json:"disabled,omitempty"`
}

func (c CallerIdentity) EffectiveRole() string {
	if c.Role != "" {
		return normalizeRole(c.Role)
	}
	if c.IsAdmin {
		return RoleAdmin
	}
	return RoleViewer
}

type orgState struct {
	Brand  BrandKit `json:"brand"`
	Spaces []Space  `json:"spaces"`
}

// OrgManager persists organization Brand Kit and Scoped Spaces in <dataDir>/.org.json.
type OrgManager struct {
	mu      sync.RWMutex
	path    string
	brand   BrandKit
	spaces  map[string]Space
}

var (
	reHexColor = regexp.MustCompile(`^#?[0-9a-fA-F]{6}$`)
	reSpaceID  = regexp.MustCompile(`[^a-z0-9-]+`)
)

func DefaultBrandKit(name, accent string) BrandKit {
	n := strings.TrimSpace(name)
	if n == "" || strings.EqualFold(n, "Workspace") || strings.EqualFold(n, "Space") {
		name = "Chartes"
	}
	acc := normalizeHex(accent, "#1E6F5C")
	return BrandKit{
		CompanyName: name,
		Tagline:     "Portable AI Deliverables & Living Context",
		Primary:     acc,
		Secondary:   "#132A24",
		Accent:      "#34B395",
		Surface:     "#F7F7F5",
		ChartColors: []string{acc, "#2563EB", "#D97706", "#059669"},
		HeadingFont: "Newsreader",
		BodyFont:    "Inter",
		Footer:      "",
		Voice:       "Clear, concise, executive-ready. Cite sources and avoid filler.",
		UpdatedAt:   time.Now().UTC(),
	}
}

func normalizeHex(v, fallback string) string {
	v = strings.TrimSpace(v)
	if !reHexColor.MatchString(v) {
		return fallback
	}
	if !strings.HasPrefix(v, "#") {
		v = "#" + v
	}
	return strings.ToUpper(v)
}

func sanitizeBrandKit(in BrandKit, base BrandKit) BrandKit {
	out := base
	if s := strings.TrimSpace(in.CompanyName); s != "" {
		out.CompanyName = s
	}
	out.Tagline = strings.TrimSpace(in.Tagline)
	if logo := strings.TrimSpace(in.LogoDataURL); logo == "" {
		out.LogoDataURL = ""
	} else if len(logo) <= 300_000 && (strings.HasPrefix(logo, "data:image/") || strings.HasPrefix(logo, "https://") || strings.HasPrefix(logo, "/")) {
		out.LogoDataURL = logo
	}
	if in.Primary != "" {
		out.Primary = normalizeHex(in.Primary, base.Primary)
	}
	if in.Secondary != "" {
		out.Secondary = normalizeHex(in.Secondary, base.Secondary)
	}
	if in.Accent != "" {
		out.Accent = normalizeHex(in.Accent, base.Accent)
	}
	if in.Surface != "" {
		out.Surface = normalizeHex(in.Surface, base.Surface)
	}
	if len(in.ChartColors) > 0 {
		cols := make([]string, 0, 6)
		for _, c := range in.ChartColors {
			if reHexColor.MatchString(strings.TrimSpace(c)) {
				cols = append(cols, normalizeHex(c, out.Primary))
				if len(cols) == 6 {
					break
				}
			}
		}
		if len(cols) > 0 {
			out.ChartColors = cols
		}
	}
	if f := strings.TrimSpace(in.HeadingFont); f != "" {
		out.HeadingFont = f
	}
	if f := strings.TrimSpace(in.BodyFont); f != "" {
		out.BodyFont = f
	}
	out.Footer = strings.TrimSpace(in.Footer)
	out.Voice = strings.TrimSpace(in.Voice)
	out.UpdatedAt = time.Now().UTC()
	return out
}

func spaceSlug(name string) string {
	s := strings.Trim(reSpaceID.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if s == "" {
		return "space"
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

func NewOrgManager(dataDir, defaultName, defaultAccent string, st *store.Store) *OrgManager {
	om := &OrgManager{
		brand:  DefaultBrandKit(defaultName, defaultAccent),
		spaces: map[string]Space{},
	}
	if dataDir != "" {
		om.path = filepath.Join(dataDir, ".org.json")
		if b, err := os.ReadFile(om.path); err == nil {
			var state orgState
			if json.Unmarshal(b, &state) == nil {
				if state.Brand.CompanyName != "" || state.Brand.Primary != "" {
					om.brand = sanitizeBrandKit(state.Brand, om.brand)
				}
				for _, sp := range state.Spaces {
					if sp.ID != "" {
						om.spaces[sp.ID] = sp
					}
				}
			}
		}
	}
	// Seed spaces automatically from existing artifact folders if none configured yet.
	if len(om.spaces) == 0 && st != nil {
		palette := []string{"#1E6F5C", "#2563EB", "#D97706", "#7C3AED", "#0891B2", "#DC2626"}
		seen := map[string]bool{}
		idx := 0
		for _, sm := range st.List("") {
			f := strings.TrimSpace(sm.Folder)
			if f == "" {
				continue
			}
			id := spaceSlug(f)
			if seen[id] {
				continue
			}
			seen[id] = true
			now := time.Now().UTC()
			om.spaces[id] = Space{
				ID:          id,
				Name:        f,
				Description: fmt.Sprintf("Team deliverables and certified context for %s", f),
				Color:       palette[idx%len(palette)],
				Visibility:  "org",
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			idx++
		}
		if len(om.spaces) > 0 {
			_ = om.saveLocked()
		}
	}
	return om
}

func (om *OrgManager) saveLocked() error {
	if om.path == "" {
		return nil
	}
	spaces := make([]Space, 0, len(om.spaces))
	for _, sp := range om.spaces {
		spaces = append(spaces, sp)
	}
	sort.Slice(spaces, func(i, j int) bool { return spaces[i].Name < spaces[j].Name })
	b, err := json.MarshalIndent(orgState{Brand: om.brand, Spaces: spaces}, "", "  ")
	if err != nil {
		return err
	}
	tmp := om.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, om.path)
}

func (om *OrgManager) Brand() BrandKit {
	om.mu.RLock()
	defer om.mu.RUnlock()
	return om.brand
}

func (om *OrgManager) SetBrand(in BrandKit) (BrandKit, error) {
	om.mu.Lock()
	defer om.mu.Unlock()
	om.brand = sanitizeBrandKit(in, om.brand)
	if err := om.saveLocked(); err != nil {
		return om.brand, err
	}
	return om.brand, nil
}

func (om *OrgManager) BrandForFolder(folder string) BrandKit {
	om.mu.RLock()
	defer om.mu.RUnlock()
	if sp, ok := om.findSpaceLocked(folder); ok && sp.BrandOverride != nil {
		return sanitizeBrandKit(*sp.BrandOverride, om.brand)
	}
	return om.brand
}

func (om *OrgManager) findSpaceLocked(folderOrID string) (Space, bool) {
	key := strings.TrimSpace(folderOrID)
	if key == "" {
		return Space{}, false
	}
	if sp, ok := om.spaces[key]; ok {
		return sp, true
	}
	sl := spaceSlug(key)
	if sp, ok := om.spaces[sl]; ok {
		return sp, true
	}
	for _, sp := range om.spaces {
		if strings.EqualFold(sp.Name, key) {
			return sp, true
		}
	}
	return Space{}, false
}

func (om *OrgManager) ListSpaces() []Space {
	om.mu.RLock()
	defer om.mu.RUnlock()
	out := make([]Space, 0, len(om.spaces))
	for _, sp := range om.spaces {
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (om *OrgManager) GetSpace(idOrName string) (Space, bool) {
	om.mu.RLock()
	defer om.mu.RUnlock()
	return om.findSpaceLocked(idOrName)
}

func (om *OrgManager) UpsertSpace(in Space) (Space, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Space{}, fmt.Errorf("space name is required")
	}
	id := spaceSlug(in.ID)
	if strings.TrimSpace(in.ID) == "" {
		id = spaceSlug(name)
	}
	vis := strings.ToLower(strings.TrimSpace(in.Visibility))
	switch vis {
	case "org", "restricted", "private":
	default:
		vis = "org"
	}
	prov := strings.ToLower(strings.TrimSpace(in.DriveProvider))
	switch prov {
	case "", "sharepoint", "onedrive", "gdrive", "local_mirror":
	default:
		prov = ""
	}
	om.mu.Lock()
	defer om.mu.Unlock()
	now := time.Now().UTC()
	createdAt := now
	if ex, ok := om.spaces[id]; ok {
		createdAt = ex.CreatedAt
	}
	sp := Space{
		ID:             id,
		Name:           name,
		Description:    strings.TrimSpace(in.Description),
		Color:          normalizeHex(in.Color, "#1E6F5C"),
		Visibility:     vis,
		AllowedGroups:  cleanStringList(in.AllowedGroups),
		AllowedUsers:   cleanStringList(in.AllowedUsers),
		EditorGroups:   cleanStringList(in.EditorGroups),
		EditorUsers:    cleanStringList(in.EditorUsers),
		ApproverGroups: cleanStringList(in.ApproverGroups),
		ApproverUsers:  cleanStringList(in.ApproverUsers),
		DriveProvider:  prov,
		DriveID:        strings.TrimSpace(in.DriveID),
		DriveFolder:    strings.Trim(strings.TrimSpace(in.DriveFolder), "/"),
		CreatedAt:      createdAt,
		UpdatedAt:      now,
	}
	if in.BrandOverride != nil {
		b := sanitizeBrandKit(*in.BrandOverride, om.brand)
		sp.BrandOverride = &b
	}
	om.spaces[id] = sp
	if err := om.saveLocked(); err != nil {
		return sp, err
	}
	return sp, nil
}

func (om *OrgManager) DeleteSpace(id string) error {
	om.mu.Lock()
	defer om.mu.Unlock()
	sp, ok := om.findSpaceLocked(id)
	if !ok {
		return fmt.Errorf("space not found")
	}
	delete(om.spaces, sp.ID)
	return om.saveLocked()
}

func cleanStringList(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			low := strings.ToLower(p)
			if seen[low] {
				continue
			}
			seen[low] = true
			out = append(out, p)
		}
	}
	return out
}

// callerIdentity resolves user email, Entra/Google/OIDC groups, RBAC role, scoped API keys, and admin status.
// Resolution priority:
//  1. Scoped API Key (ka_live_...) -> least-privilege role + optional Space lock
//  2. Verified OIDC/JWKS Bearer JWT (from Entra ID, Okta, Auth0, Keycloak, Google, or MCP Gateway)
//  3. Trusted Reverse Proxy / MCP Gateway headers (loopback, CIDR-matched, or X-Gateway-Secret) + session cookie
//  4. Root server admin token / built-in OAuth 2.1 token (owner/admin unless explicit SSO user headers scope it)
//  5. Anonymous / unauthenticated caller -> viewer (or owner if server has no token configured)
func (s *Server) callerIdentity(r *http.Request) CallerIdentity {
	rawTok := s.extractBearerOrHeaderToken(r)

	// 1. Scoped API / MCP Key (ka_live_...)
	if s.rbac != nil && strings.HasPrefix(rawTok, "ka_live_") {
		if k, ok := s.rbac.ValidateKey(rawTok); ok {
			return CallerIdentity{
				User:          "key:" + k.Name,
				Role:          normalizeRole(k.Role),
				IsAdmin:       roleRank(k.Role) >= roleRank(RoleAdmin),
				AllowedSpaces: k.Spaces,
				Via:           "key:" + k.Prefix,
			}
		}
	}

	// 2. OIDC / JWKS Verified Bearer JWT (from Entra ID / Okta / Auth0 / Keycloak / MCP Gateways)
	if s.rbac != nil && s.oidc != nil && strings.Count(rawTok, ".") == 2 {
		sso := s.rbac.SSO()
		if sso.Enabled && (sso.IssuerURL != "" || sso.JWKSURL != "") {
			if claims, err := s.oidc.VerifyBearer(r.Context(), sso, rawTok); err == nil && claims.Email != "" {
				effRole, disabled, mergedGroups := s.rbac.ResolveEffectiveRole(claims.Email, claims.Groups, RoleEditor)
				if !disabled {
					s.rbac.TouchUserSeen(claims.Email)
				}
				return CallerIdentity{
					User:     claims.Email,
					Groups:   mergedGroups,
					Role:     effRole,
					IsAdmin:  !disabled && roleRank(effRole) >= roleRank(RoleAdmin),
					Via:      "oidc",
					Disabled: disabled,
				}
			}
		}
	}

	// 3. Trusted Reverse Proxy / MCP Gateway headers + HMAC magic-link session
	trusted := s.trustProxyHeaders(r)
	user := strings.ToLower(strings.TrimSpace(s.requestUser(r)))
	var groups []string
	var roleHdr string
	if trusted {
		hdrs := []string{
			"X-Forwarded-Groups",
			"X-Auth-Request-Groups",
			"X-Entra-Groups",
			"X-Google-Groups",
			"X-Workspace-Groups",
		}
		if s.rbac != nil {
			if custom := s.rbac.SSO().GroupsHeader; custom != "" {
				hdrs = append([]string{custom}, hdrs...)
			}
			if rh := s.rbac.SSO().RoleHeader; rh != "" {
				roleHdr = strings.TrimSpace(r.Header.Get(rh))
			}
		}
		if roleHdr == "" {
			roleHdr = strings.TrimSpace(r.Header.Get("X-Workspace-Role"))
		}
		for _, h := range hdrs {
			if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
				groups = append(groups, cleanStringList([]string{v})...)
			}
		}
		groups = cleanStringList(groups)
	}

	// Merge verified groups from OIDC browser session cookie (Entra ID / OIDC)
	if _, _, sessGroups := s.sessionIdentity(r); len(sessGroups) > 0 {
		groups = cleanStringList(append(groups, sessGroups...))
	}

	// If explicit SSO user / groups / session present, compute RBAC role via directory + GroupRoleRules
	if user != "" || len(groups) > 0 {
		defaultRole := RoleEditor
		if roleHdr != "" {
			defaultRole = normalizeRole(roleHdr)
		}
		effRole := defaultRole
		disabled := false
		merged := groups
		if s.rbac != nil {
			effRole, disabled, merged = s.rbac.ResolveEffectiveRole(user, groups, defaultRole)
			if roleHdr != "" && roleRank(roleHdr) > roleRank(effRole) && !disabled {
				effRole = normalizeRole(roleHdr)
			}
			if !disabled && user != "" {
				s.rbac.TouchUserSeen(user)
			}
		}
		via := "web"
		if trusted && s.sessionEmail(r) == "" {
			via = "proxy"
		}
		return CallerIdentity{
			User:     user,
			Groups:   merged,
			Role:     effRole,
			IsAdmin:  !disabled && roleRank(effRole) >= roleRank(RoleAdmin),
			Via:      via,
			Disabled: disabled,
		}
	}

	// 4. Root server admin token / OAuth 2.1 token / open single-user dev server
	if trusted && strings.EqualFold(roleHdr, "admin") {
		return CallerIdentity{Role: RoleAdmin, IsAdmin: true, Via: "proxy"}
	}
	if s.hasValidAdminToken(r) {
		via := "root_token"
		if s.token == "" {
			via = "web"
		}
		return CallerIdentity{Role: RoleOwner, IsAdmin: true, Via: via}
	}
	if rawTok != "" && s.oauth != nil && s.oauth.ValidateToken(rawTok) {
		return CallerIdentity{User: "oauth-mcp", Role: RoleEditor, IsAdmin: false, Via: "mcp"}
	}
	if s.ai != nil && s.ai.BrowserWrites() && s.sameOriginBrowser(r) {
		return CallerIdentity{Role: RoleOwner, IsAdmin: true, Via: "web"}
	}

	return CallerIdentity{Role: RoleViewer, IsAdmin: false, Via: "web"}
}

func (s *Server) extractBearerOrHeaderToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Chartes-Token")); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Artifacts-Token")); tok != "" {
		return tok
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func (s *Server) hasValidAdminToken(r *http.Request) bool {
	if s.token == "" {
		// Open single-user server: anonymous is the owner, unless Private mode
		// is on or the request presents an API key that does not validate.
		return !s.PrivateMode() && !s.badKeyPresented(r)
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Artifacts-Token")); tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1 {
		return true
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		tok := strings.TrimSpace(auth[7:])
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1 {
			return true
		}
	}
	return false
}

// CanAccessSpace returns true iff caller has read permission on sp based on visibility + Entra/Google ACLs + scoped key lock.
func (om *OrgManager) CanAccessSpace(id CallerIdentity, sp Space) bool {
	if id.Disabled {
		return false
	}
	if len(id.AllowedSpaces) > 0 {
		for _, allowed := range id.AllowedSpaces {
			if strings.EqualFold(allowed, sp.ID) || strings.EqualFold(allowed, sp.Name) {
				return true
			}
		}
		return false
	}
	if id.IsAdmin || sp.Visibility == "" || sp.Visibility == "org" {
		return true
	}
	if matchesACL(id, sp.AllowedGroups, sp.AllowedUsers) ||
		matchesACL(id, sp.EditorGroups, sp.EditorUsers) ||
		matchesACL(id, sp.ApproverGroups, sp.ApproverUsers) {
		return true
	}
	return false
}

// CanAccessFolder enforces Space ACLs on any artifact by its Folder/Space name.
func (om *OrgManager) CanAccessFolder(id CallerIdentity, folder string) bool {
	if id.Disabled {
		return false
	}
	if len(id.AllowedSpaces) > 0 {
		f := strings.TrimSpace(folder)
		if f == "" {
			return false
		}
		spID := spaceSlug(f)
		spName := f
		if om != nil {
			om.mu.RLock()
			if sp, ok := om.findSpaceLocked(f); ok {
				spID = sp.ID
				spName = sp.Name
			}
			om.mu.RUnlock()
		}
		okSpace := false
		for _, allowed := range id.AllowedSpaces {
			if strings.EqualFold(allowed, spID) || strings.EqualFold(allowed, spName) || strings.EqualFold(allowed, f) {
				okSpace = true
				break
			}
		}
		if !okSpace {
			return false
		}
	}
	if om == nil || id.IsAdmin || strings.TrimSpace(folder) == "" {
		return true
	}
	om.mu.RLock()
	sp, ok := om.findSpaceLocked(folder)
	om.mu.RUnlock()
	if !ok {
		return true
	}
	return om.CanAccessSpace(id, sp)
}

func (b BrandKit) OfficeTheme() office.BrandTheme {
	return office.BrandTheme{
		CompanyName: b.CompanyName,
		Primary:     strings.TrimPrefix(normalizeHex(b.Primary, "#1E6F5C"), "#"),
		Secondary:   strings.TrimPrefix(normalizeHex(b.Secondary, "#132A24"), "#"),
		Accent:      strings.TrimPrefix(normalizeHex(b.Accent, "#34B395"), "#"),
		HeadingFont: b.HeadingFont,
		BodyFont:    b.BodyFont,
		Footer:      b.Footer,
	}
}

// PromptContext formats the Brand Kit into a crisp AI system addendum.
func (b BrandKit) PromptContext() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "ORGANIZATION BRAND KIT (%s): primary=%s, secondary=%s, accent=%s", b.CompanyName, b.Primary, b.Secondary, b.Accent)
	if len(b.ChartColors) > 0 {
		fmt.Fprintf(&sb, ", chart_palette=[%s]", strings.Join(b.ChartColors, ","))
	}
	if b.HeadingFont != "" || b.BodyFont != "" {
		fmt.Fprintf(&sb, ", fonts=(heading: %s, body: %s)", b.HeadingFont, b.BodyFont)
	}
	if b.Footer != "" {
		fmt.Fprintf(&sb, ", footer=%q", b.Footer)
	}
	if b.Voice != "" {
		fmt.Fprintf(&sb, ". Voice: %s", b.Voice)
	}
	return sb.String()
}

// ---- Business Context Graph & Explore Engine ----

type GraphNode struct {
	ID              string             `json:"id"`
	Kind            string             `json:"kind"` // "artifact" | "source"
	Title           string             `json:"title"`
	Type            string             `json:"type"`
	Folder          string             `json:"folder,omitempty"`
	SpaceID         string             `json:"space_id,omitempty"`
	Provider        string             `json:"provider,omitempty"`
	Version         int                `json:"version,omitempty"`
	Certified       bool               `json:"certified,omitempty"`
	Stale           bool               `json:"stale,omitempty"`
	StaleReason     string             `json:"stale_reason,omitempty"`
	UpstreamCount   int                `json:"upstream_count"`
	DownstreamCount int                `json:"downstream_count"`
	UpdatedAt       time.Time          `json:"updated_at,omitempty"`
}

type GraphEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"` // "source" | "derived"
	Label string `json:"label,omitempty"`
}

type ContextGraph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

func (s *Server) buildContextGraph(id CallerIdentity) ContextGraph {
	summaries := s.store.List("")
	allowed := map[string]*store.Artifact{}
	for _, sm := range summaries {
		if !s.org.CanAccessFolder(id, sm.Folder) {
			continue
		}
		if a, err := s.store.Get(sm.ID); err == nil {
			allowed[a.ID] = a
		}
	}

	nodesByID := map[string]*GraphNode{}
	var edges []GraphEdge
	edgeSeen := map[string]bool{}
	addEdge := func(from, to, kind, label string) {
		if from == "" || to == "" || from == to {
			return
		}
		k := from + "->" + to
		if edgeSeen[k] {
			return
		}
		edgeSeen[k] = true
		edges = append(edges, GraphEdge{From: from, To: to, Kind: kind, Label: label})
	}

	for _, a := range allowed {
		cert := false
		if len(a.Versions) > 0 {
			cert = a.Versions[len(a.Versions)-1].CertifiedAt != nil
		}
		stale := a.Refresh != nil && a.Refresh.Stale
		staleReason := ""
		if a.Refresh != nil {
			staleReason = a.Refresh.StaleReason
		}
		spID := ""
		if sp, ok := s.org.GetSpace(a.Folder); ok {
			spID = sp.ID
		}
		nodesByID[a.ID] = &GraphNode{
			ID:          a.ID,
			Kind:        "artifact",
			Title:       a.Title,
			Type:        string(a.Type),
			Folder:      a.Folder,
			SpaceID:     spID,
			Version:     a.CurrentVersion,
			Certified:   cert,
			Stale:       stale,
			StaleReason: staleReason,
			UpdatedAt:   a.UpdatedAt,
		}
	}

	for _, a := range allowed {
		for _, src := range a.Sources {
			if src.ArtifactID != "" {
				if _, ok := allowed[src.ArtifactID]; ok {
					addEdge(src.ArtifactID, a.ID, "derived", "feeds")
					continue
				}
			}
			prov := strings.TrimSpace(src.Provider)
			if prov == "" {
				prov = "External"
			}
			name := strings.TrimSpace(src.Name)
			if name == "" {
				continue
			}
			// Smartly resolve references to existing Space artifacts (e.g. "Dashboard Title (artifact-id)")
			matchedArtID := ""
			nameLow := strings.ToLower(name)
			for candID, cand := range allowed {
				if candID == a.ID {
					continue
				}
				if strings.EqualFold(name, candID) || strings.EqualFold(name, cand.Title) ||
					strings.Contains(nameLow, "("+strings.ToLower(candID)+")") {
					matchedArtID = candID
					break
				}
			}
			if matchedArtID != "" {
				addEdge(matchedArtID, a.ID, "derived", "feeds")
				continue
			}
			sid := "src:" + spaceSlug(prov+"-"+name)
			if _, ok := nodesByID[sid]; !ok {
				nodesByID[sid] = &GraphNode{
					ID:        sid,
					Kind:      "source",
					Title:     name,
					Type:      src.Group,
					Provider:  prov,
					UpdatedAt: src.UpdatedAt,
				}
			}
			addEdge(sid, a.ID, "source", prov)
		}
	}

	for _, e := range edges {
		if n, ok := nodesByID[e.From]; ok {
			n.DownstreamCount++
		}
		if n, ok := nodesByID[e.To]; ok {
			n.UpstreamCount++
		}
	}

	nodes := make([]GraphNode, 0, len(nodesByID))
	for _, n := range nodesByID {
		nodes = append(nodes, *n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Kind != nodes[j].Kind {
			return nodes[i].Kind == "source"
		}
		if nodes[i].Certified != nodes[j].Certified {
			return nodes[i].Certified
		}
		return nodes[i].Title < nodes[j].Title
	})
	return ContextGraph{Nodes: nodes, Edges: edges}
}

// artifactLineage computes direct upstream sources and transitive downstream blast radius for an artifact.
func (s *Server) artifactLineage(id CallerIdentity, artID string) (map[string]any, error) {
	a, err := s.store.Get(artID)
	if err != nil {
		return nil, err
	}
	if !s.org.CanAccessFolder(id, a.Folder) {
		return nil, fmt.Errorf("forbidden: you do not have access to this space")
	}
	g := s.buildContextGraph(id)
	nodes := map[string]GraphNode{}
	for _, n := range g.Nodes {
		nodes[n.ID] = n
	}
	upstream := []GraphNode{}
	downstreamDirect := []GraphNode{}
	adj := map[string][]string{}
	for _, e := range g.Edges {
		adj[e.From] = append(adj[e.From], e.To)
		if e.To == artID {
			if n, ok := nodes[e.From]; ok {
				upstream = append(upstream, n)
			}
		}
		if e.From == artID {
			if n, ok := nodes[e.To]; ok {
				downstreamDirect = append(downstreamDirect, n)
			}
		}
	}
	// BFS transitive impact radius
	seen := map[string]bool{artID: true}
	q := []string{artID}
	impacted := []GraphNode{}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		for _, nxt := range adj[cur] {
			if seen[nxt] {
				continue
			}
			seen[nxt] = true
			if n, ok := nodes[nxt]; ok {
				impacted = append(impacted, n)
			}
			q = append(q, nxt)
		}
	}
	return map[string]any{
		"ok":                true,
		"artifact_id":       artID,
		"title":             a.Title,
		"upstream":          upstream,
		"downstream":        downstreamDirect,
		"impact_radius":     impacted,
		"impact_count":      len(impacted),
		"external_sources":  a.Sources,
	}, nil
}

type ExplorePreview struct {
	Heading      string      `json:"heading,omitempty"`
	Sub          string      `json:"sub,omitempty"`
	Lines        []string    `json:"lines,omitempty"`
	KPIs         []WidgetKPI `json:"kpis,omitempty"`
	Cols         []string    `json:"cols,omitempty"`
	Rows         [][]string  `json:"rows,omitempty"`
	Zones        []string    `json:"zones,omitempty"`
	Slides       int         `json:"slides,omitempty"`
	Theme        string      `json:"theme,omitempty"`
	PageColor    string      `json:"page_color,omitempty"`
	ChartPalette string      `json:"chart_palette,omitempty"`
	Raw          string      `json:"raw,omitempty"`
	HasHTML      bool        `json:"has_html,omitempty"`
}

type ExploreItem struct {
	ID              string             `json:"id"`
	Title           string             `json:"title"`
	Type            store.ArtifactType `json:"type"`
	Folder          string             `json:"folder,omitempty"`
	SpaceID         string             `json:"space_id,omitempty"`
	Description     string             `json:"description,omitempty"`
	Tags            []string           `json:"tags,omitempty"`
	CurrentVersion  int                `json:"current_version"`
	Pinned          bool               `json:"pinned"`
	Views           int                `json:"views"`
	Certified       bool               `json:"certified"`
	CertifiedBy     string             `json:"certified_by,omitempty"`
	CertifiedNote   string             `json:"certified_note,omitempty"`
	CertifiedAt     *time.Time         `json:"certified_at,omitempty"`
	Stale           bool               `json:"stale"`
	StaleReason     string             `json:"stale_reason,omitempty"`
	UpstreamCount   int                `json:"upstream_count"`
	DownstreamCount int                `json:"downstream_count"`
	Sources         []string           `json:"sources,omitempty"`
	OpenComments    int                `json:"open_comments"`
	LastAuthor      string             `json:"last_author"`
	UpdatedAt       time.Time          `json:"updated_at"`
	LiveURL         string             `json:"live_url"`
	Preview         ExplorePreview     `json:"preview"`
}

func extractExplorePreview(a *store.Artifact, v store.Version) ExplorePreview {
	p := ExplorePreview{
		Heading:      a.Title,
		PageColor:    a.Properties.PageColor,
		ChartPalette: a.Properties.ChartPalette,
	}
	content := strings.TrimSpace(v.Content)
	switch a.Type {
	case store.TypeDoc:
		for _, ln := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "---") {
				continue
			}
			clean := strings.TrimSpace(strings.TrimLeft(t, "#-*•> "))
			clean = strings.ReplaceAll(strings.ReplaceAll(clean, "**", ""), "`", "")
			if clean == "" {
				continue
			}
			if strings.HasPrefix(t, "# ") && p.Heading == a.Title {
				p.Heading = clean
			} else if strings.HasPrefix(t, "## ") && p.Sub == "" {
				p.Sub = clean
			} else if len(p.Lines) < 4 {
				if len(clean) > 110 {
					clean = clean[:107] + "…"
				}
				p.Lines = append(p.Lines, clean)
			}
		}
		if len(content) > 3600 {
			cut := strings.LastIndex(content[:3600], "\n")
			if cut < 400 {
				cut = 3600
			}
			p.Raw = content[:cut]
		} else {
			p.Raw = content
		}
	case store.TypeSlides:
		if strings.HasPrefix(content, "{") {
			var rawDeck map[string]any
			if json.Unmarshal([]byte(content), &rawDeck) == nil {
				if slArr, ok := rawDeck["slides"].([]any); ok && len(slArr) > 0 {
					miniDeck := map[string]any{
						"theme":  rawDeck["theme"],
						"title":  rawDeck["title"],
						"slides": []any{slArr[0]},
					}
					if b, err := json.Marshal(miniDeck); err == nil {
						p.Raw = string(b)
					}
				}
			}
			var deck struct {
				Theme  string `json:"theme"`
				Slides []struct {
					Title    string   `json:"title"`
					Subtitle string   `json:"subtitle"`
					Eyebrow  string   `json:"eyebrow"`
					Bullets  []string `json:"bullets"`
				} `json:"slides"`
			}
			if json.Unmarshal([]byte(content), &deck) == nil && len(deck.Slides) > 0 {
				p.Slides = len(deck.Slides)
				p.Theme = deck.Theme
				if deck.Slides[0].Title != "" {
					p.Heading = deck.Slides[0].Title
				}
				p.Sub = deck.Slides[0].Subtitle
				for _, b := range deck.Slides[0].Bullets {
					if len(p.Lines) < 3 {
						p.Lines = append(p.Lines, b)
					}
				}
			}
		} else {
			parts := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n---\n")
			p.Slides = len(parts)
			p.Raw = parts[0]
			for _, ln := range strings.Split(parts[0], "\n") {
				t := strings.TrimSpace(ln)
				if strings.HasPrefix(t, "# ") {
					p.Heading = strings.TrimSpace(t[2:])
				} else if t != "" && !strings.HasPrefix(t, "notes:") && len(p.Lines) < 3 {
					p.Lines = append(p.Lines, strings.TrimLeft(t, "-* "))
				}
			}
		}
		p.KPIs = extractWidgetKPIs(a, v)
	case store.TypeSheet:
		var wb struct {
			Sheets []struct {
				Name    string   `json:"name"`
				Columns []string `json:"columns"`
				Rows    [][]any  `json:"rows"`
			} `json:"sheets"`
		}
		if json.Unmarshal([]byte(content), &wb) == nil && len(wb.Sheets) > 0 {
			sh := wb.Sheets[0]
			p.Sub = sh.Name
			maxCols := len(sh.Columns)
			if maxCols > 6 {
				maxCols = 6
			}
			maxRows := len(sh.Rows)
			if maxRows > 10 {
				maxRows = 10
			}
			trimRows := make([][]any, 0, maxRows)
			for rIdx := 0; rIdx < maxRows; rIdx++ {
				row := sh.Rows[rIdx]
				cLim := len(row)
				if cLim > 6 {
					cLim = 6
				}
				trimRows = append(trimRows, row[:cLim])
			}
			miniWB := map[string]any{
				"sheets": []any{map[string]any{
					"name":    sh.Name,
					"columns": sh.Columns[:maxCols],
					"rows":    trimRows,
				}},
			}
			if b, err := json.Marshal(miniWB); err == nil {
				p.Raw = string(b)
			}
			for i, c := range sh.Columns {
				if i >= 4 {
					break
				}
				p.Cols = append(p.Cols, c)
			}
			for rIdx, row := range sh.Rows {
				if rIdx >= 4 {
					break
				}
				var cells []string
				for cIdx, cell := range row {
					if cIdx >= 4 {
						break
					}
					s := fmt.Sprint(cell)
					if len(s) > 16 {
						s = s[:15] + "…"
					}
					cells = append(cells, s)
				}
				p.Rows = append(p.Rows, cells)
			}
		}
	case store.TypeWhiteboard:
		var wb struct {
			Zones []struct {
				Title string `json:"title"`
			} `json:"zones"`
			Nodes []struct {
				Title string `json:"title"`
			} `json:"nodes"`
		}
		if json.Unmarshal([]byte(content), &wb) == nil {
			for i, z := range wb.Zones {
				if i >= 3 {
					break
				}
				p.Zones = append(p.Zones, z.Title)
			}
			for i, n := range wb.Nodes {
				if i >= 4 {
					break
				}
				p.Lines = append(p.Lines, n.Title)
			}
		}
	case store.Type3D:
		if len(content) <= 16384 {
			p.Raw = content
		}
		var sc struct {
			Lighting string `json:"lighting"`
			Objects  []struct {
				Name string `json:"name"`
			} `json:"objects"`
		}
		if json.Unmarshal([]byte(content), &sc) == nil {
			p.Sub = fmt.Sprintf("%d 3D objects · %s lighting", len(sc.Objects), sc.Lighting)
			for i, o := range sc.Objects {
				if i >= 4 {
					break
				}
				p.Lines = append(p.Lines, o.Name)
			}
		}
	case store.TypeMermaid, store.TypeSVG:
		if a.Type == store.TypeMermaid && len(content) <= 8192 {
			p.Raw = content
		}
		p.Sub = a.Properties.DiagramKind
		for _, ln := range strings.Split(content, "\n") {
			t := strings.TrimSpace(ln)
			if t == "" || strings.HasPrefix(t, "%%") || strings.HasPrefix(t, "classDef") || strings.HasPrefix(t, "style ") {
				continue
			}
			if len(p.Lines) < 4 {
				if len(t) > 54 {
					t = t[:51] + "…"
				}
				p.Lines = append(p.Lines, t)
			}
		}
	default:
		// React / HTML interactive apps: extract real KPIs & mark whether live preview HTML is ready
		p.HasHTML = v.CompiledHTML != "" || a.Type == store.TypeHTML
		p.KPIs = extractWidgetKPIs(a, v)
		p.Sub = a.Description
		if p.Sub == "" && len(a.Calculations) > 0 {
			p.Sub = fmt.Sprintf("%d live calculations", len(a.Calculations))
		}
	}
	return p
}

type ExploreSpaceSummary struct {
	Space
	ArtifactCount  int `json:"artifact_count"`
	CertifiedCount int `json:"certified_count"`
	StaleCount     int `json:"stale_count"`
}

type ExploreSourceSummary struct {
	Key      string `json:"key"`
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Count    int    `json:"count"`
}

func (s *Server) buildExplore(id CallerIdentity, query, spaceFilter, typeFilter, sourceFilter string, certifiedOnly, staleOnly bool) map[string]any {
	return s.buildExploreScoped(id, query, spaceFilter, typeFilter, sourceFilter, "", certifiedOnly, staleOnly)
}

func (s *Server) buildExploreScoped(id CallerIdentity, query, spaceFilter, typeFilter, sourceFilter, viewScope string, certifiedOnly, staleOnly bool) map[string]any {
	g := s.buildContextGraph(id)
	nodeMap := map[string]GraphNode{}
	for _, n := range g.Nodes {
		nodeMap[n.ID] = n
	}

	// Accessible spaces with counts (store slice indices, never element pointers, to avoid append reallocation)
	allSpaces := s.org.ListSpaces()
	spaceIdx := make(map[string]int, len(allSpaces))
	spacesOut := make([]ExploreSpaceSummary, 0, len(allSpaces))
	for _, sp := range allSpaces {
		if !s.org.CanAccessSpace(id, sp) {
			continue
		}
		spaceIdx[sp.ID] = len(spacesOut)
		spacesOut = append(spacesOut, ExploreSpaceSummary{Space: sp})
	}

	qLow := strings.ToLower(strings.TrimSpace(query))
	spFilterLow := strings.ToLower(strings.TrimSpace(spaceFilter))
	tFilter := store.ArtifactType(strings.ToLower(strings.TrimSpace(typeFilter)))
	srcFilterLow := strings.ToLower(strings.TrimSpace(sourceFilter))

	srcAgg := map[string]*ExploreSourceSummary{}
	var certifiedShelf []ExploreItem
	var items []ExploreItem
	totalAccessible, totalCert, totalStale := 0, 0, 0

	for _, sm := range s.store.List("") {
		if !s.org.CanAccessFolder(id, sm.Folder) {
			continue
		}
		a, err := s.store.Get(sm.ID)
		if err != nil {
			continue
		}
		totalAccessible++
		var latest store.Version
		if len(a.Versions) > 0 {
			latest = a.Versions[len(a.Versions)-1]
		}
		cert := latest.CertifiedAt != nil
		stale := a.Refresh != nil && a.Refresh.Stale
		staleReason := ""
		if a.Refresh != nil {
			staleReason = a.Refresh.StaleReason
		}
		if cert {
			totalCert++
		}
		if stale {
			totalStale++
		}
		spID := ""
		if sp, ok := s.org.GetSpace(a.Folder); ok {
			spID = sp.ID
			if idx, exists := spaceIdx[sp.ID]; exists {
				spacesOut[idx].ArtifactCount++
				if cert {
					spacesOut[idx].CertifiedCount++
				}
				if stale {
					spacesOut[idx].StaleCount++
				}
			}
		}

		var srcNames []string
		for _, ds := range a.Sources {
			prov := strings.TrimSpace(ds.Provider)
			if prov == "" {
				prov = "Workspace"
			}
			label := strings.TrimSpace(ds.Name)
			if label == "" {
				continue
			}
			srcNames = append(srcNames, label)
			k := strings.ToLower(prov + ":" + label)
			if ex, ok := srcAgg[k]; ok {
				ex.Count++
			} else {
				srcAgg[k] = &ExploreSourceSummary{Key: k, Provider: prov, Name: label, Count: 1}
			}
		}

		n := nodeMap[a.ID]
		item := ExploreItem{
			ID:              a.ID,
			Title:           a.Title,
			Type:            a.Type,
			Folder:          a.Folder,
			SpaceID:         spID,
			Description:     a.Description,
			Tags:            a.Tags,
			CurrentVersion:  a.CurrentVersion,
			Pinned:          a.Pinned,
			Views:           a.Views,
			Certified:       cert,
			CertifiedBy:     latest.CertifiedBy,
			CertifiedNote:   latest.CertifiedNote,
			CertifiedAt:     latest.CertifiedAt,
			Stale:           stale,
			StaleReason:     staleReason,
			UpstreamCount:   n.UpstreamCount,
			DownstreamCount: n.DownstreamCount,
			Sources:         srcNames,
			OpenComments:    sm.OpenComments,
			LastAuthor:      sm.LastAuthor,
			UpdatedAt:       a.UpdatedAt,
			LiveURL:         fmt.Sprintf("%s/a/%s", s.publicURL, a.ID),
			Preview:         extractExplorePreview(a, latest),
		}
		if cert {
			certifiedShelf = append(certifiedShelf, item)
		}

		scLow := strings.ToLower(strings.TrimSpace(viewScope))
		if scLow == "yours" {
			mine := (id.User != "" && strings.EqualFold(sm.LastAuthor, id.User)) ||
				(id.User == "" && (strings.EqualFold(sm.LastAuthor, "human") || strings.EqualFold(sm.LastAuthor, "mike") || strings.EqualFold(sm.LastAuthor, "agent") || strings.EqualFold(sm.LastAuthor, "assistant")))
			if !mine {
				continue
			}
		} else if scLow == "shared" {
			shared := a.Folder != "" || cert || len(a.Comments) > 0 || (id.User != "" && !strings.EqualFold(sm.LastAuthor, id.User))
			if !shared {
				continue
			}
		}

		if spFilterLow != "" && strings.ToLower(spID) != spFilterLow && strings.ToLower(a.Folder) != spFilterLow {
			continue
		}
		if tFilter != "" && a.Type != tFilter {
			continue
		}
		if certifiedOnly && !cert {
			continue
		}
		if staleOnly && !stale {
			continue
		}
		if srcFilterLow != "" {
			matched := false
			for _, ds := range a.Sources {
				prov := strings.TrimSpace(ds.Provider)
				if prov == "" {
					prov = "Workspace"
				}
				k := strings.ToLower(prov + ":" + strings.TrimSpace(ds.Name))
				if k == srcFilterLow || strings.Contains(strings.ToLower(ds.Name), srcFilterLow) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if qLow != "" {
			hay := strings.ToLower(a.Title + " " + a.Folder + " " + a.Description + " " + strings.Join(a.Tags, " ") + " " + strings.Join(srcNames, " "))
			if !strings.Contains(hay, qLow) {
				continue
			}
		}
		items = append(items, item)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Pinned != items[j].Pinned {
			return items[i].Pinned
		}
		if items[i].Certified != items[j].Certified {
			return items[i].Certified
		}
		return items[i].UpdatedAt.After(items[j].UpdatedAt)
	})
	sort.Slice(certifiedShelf, func(i, j int) bool {
		return certifiedShelf[i].UpdatedAt.After(certifiedShelf[j].UpdatedAt)
	})
	sourcesOut := make([]ExploreSourceSummary, 0, len(srcAgg))
	for _, v := range srcAgg {
		sourcesOut = append(sourcesOut, *v)
	}
	sort.Slice(sourcesOut, func(i, j int) bool {
		if sourcesOut[i].Count != sourcesOut[j].Count {
			return sourcesOut[i].Count > sourcesOut[j].Count
		}
		return sourcesOut[i].Name < sourcesOut[j].Name
	})

	return map[string]any{
		"ok":        true,
		"brand_kit": s.org.Brand(),
		"caller":    id,
		"spaces":    spacesOut,
		"certified": certifiedShelf,
		"sources":   sourcesOut,
		"items":     items,
		"stats": map[string]int{
			"total":     totalAccessible,
			"certified": totalCert,
			"stale":     totalStale,
			"spaces":    len(spacesOut),
			"sources":   len(sourcesOut),
		},
	}
}

// buildContextPack assembles a vendor-agnostic, permission-scoped Markdown + JSON context bundle
// so Claude, ChatGPT, Gemini, Cursor, or local models immediately share the company's Brand Kit
// and canonical Certified artifacts without vendor lock-in.
func (s *Server) buildContextPack(id CallerIdentity, query, spaceFilter string, limit int) map[string]any {
	if limit <= 0 || limit > 25 {
		limit = 8
	}
	exp := s.buildExplore(id, query, spaceFilter, "", "", false, false)
	items, _ := exp["items"].([]ExploreItem)
	if len(items) > limit {
		items = items[:limit]
	}
	brand := s.org.Brand()
	if spaceFilter != "" {
		brand = s.org.BrandForFolder(spaceFilter)
	}

	var md strings.Builder
	fmt.Fprintf(&md, "# Company Context Pack — %s\n\n", brand.CompanyName)
	if id.User != "" {
		fmt.Fprintf(&md, "_Scoped to user `%s` (groups: %s)_\n\n", id.User, strings.Join(id.Groups, ", "))
	}
	fmt.Fprintf(&md, "## Active Brand Kit\n- **Primary**: `%s` · **Secondary**: `%s` · **Accent**: `%s`\n", brand.Primary, brand.Secondary, brand.Accent)
	if len(brand.ChartColors) > 0 {
		fmt.Fprintf(&md, "- **Chart Palette**: `%s`\n", strings.Join(brand.ChartColors, "`, `"))
	}
	if brand.HeadingFont != "" || brand.BodyFont != "" {
		fmt.Fprintf(&md, "- **Fonts**: Heading `%s`, Body `%s`\n", brand.HeadingFont, brand.BodyFont)
	}
	if brand.Footer != "" {
		fmt.Fprintf(&md, "- **Required Footer**: %s\n", brand.Footer)
	}
	if brand.Voice != "" {
		fmt.Fprintf(&md, "- **Voice**: %s\n", brand.Voice)
	}
	md.WriteString("\n## Relevant Company Deliverables\n")
	if len(items) == 0 {
		md.WriteString("_No matching deliverables in your accessible spaces._\n")
	}
	for _, it := range items {
		badge := "Draft"
		if it.Certified {
			badge = "CERTIFIED"
		}
		if it.Stale {
			badge += " · STALE"
		}
		fmt.Fprintf(&md, "- **%s** (`%s`, `%s`, v%d, %s)", it.Title, it.ID, it.Type, it.CurrentVersion, badge)
		if it.Folder != "" {
			fmt.Fprintf(&md, " — Space: `%s`", it.Folder)
		}
		if it.CertifiedNote != "" {
			fmt.Fprintf(&md, " · Note: %s", it.CertifiedNote)
		}
		if len(it.Sources) > 0 {
			fmt.Fprintf(&md, " · Sources: %s", strings.Join(it.Sources, ", "))
		}
		md.WriteString("\n")
	}

	return map[string]any{
		"ok":           true,
		"brand_kit":    brand,
		"caller":       id,
		"deliverables": items,
		"markdown":     md.String(),
	}
}

// BuildSidecarManifest creates the portable open `.workspace.json` sidecar stored beside
// native Office/HTML files in SharePoint, OneDrive, Google Drive, or a Local Mirror so
// companies never lose institutional lineage even if they turn off the server.
func (s *Server) BuildSidecarManifest(a *store.Artifact, v store.Version) []byte {
	brand := s.org.BrandForFolder(a.Folder)
	manifest := map[string]any{
		"schema":          "chartes/v1",
		"exported_at":     time.Now().UTC(),
		"artifact_id":     a.ID,
		"title":           a.Title,
		"type":            a.Type,
		"space":           a.Folder,
		"version":         v.Number,
		"author":          v.Author,
		"summary":         v.Summary,
		"certified":       v.CertifiedAt != nil,
		"certified_by":    v.CertifiedBy,
		"certified_note":  v.CertifiedNote,
		"certified_at":    v.CertifiedAt,
		"tags":            a.Tags,
		"properties":      a.Properties,
		"sources":         a.Sources,
		"calculations":    a.Calculations,
		"brand_kit":       brand.CompanyName,
		"live_url":        fmt.Sprintf("%s/a/%s", s.publicURL, a.ID),
		"open_comments":   len(a.Comments),
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	return b
}

// markArtifactsBySourceStale flags every artifact citing a modified external Drive file as stale.
func (s *Server) markArtifactsBySourceStale(provider, filename, folder string) []string {
	fnameLow := strings.ToLower(strings.TrimSpace(filepath.Base(filename)))
	stemLow := strings.TrimSuffix(fnameLow, filepath.Ext(fnameLow))
	folderLow := strings.ToLower(strings.TrimSpace(folder))
	var marked []string
	for _, sm := range s.store.List("") {
		a, err := s.store.Get(sm.ID)
		if err != nil {
			continue
		}
		match := false
		for _, src := range a.Sources {
			sn := strings.ToLower(strings.TrimSpace(src.Name))
			if fnameLow != "" && (strings.Contains(sn, fnameLow) || (stemLow != "" && strings.Contains(sn, stemLow))) {
				match = true
				break
			}
		}
		if !match && folderLow != "" && strings.EqualFold(a.Folder, folderLow) && fnameLow == "" {
			match = true
		}
		if match {
			reason := fmt.Sprintf("Drive file %q updated in %s", filename, provider)
			if filename == "" {
				reason = fmt.Sprintf("Shared drive updated in %s", provider)
			}
			if _, err := s.store.MarkStale(a.ID, reason); err == nil {
				marked = append(marked, a.ID)
			}
		}
	}
	return marked
}

// handleOrgContextHTTP routes:
//   - GET/PUT  /api/brand-kit
//   - GET/POST /api/spaces
//   - GET/PUT/DELETE /api/spaces/{id}
//   - POST     /api/spaces/{id}/webhook   (SharePoint / Google Drive change notification -> staleness)
//   - GET      /api/explore
//   - GET      /api/context/graph
//   - GET      /api/context/pack
//   - GET      /api/artifacts/{id}/lineage
func (s *Server) handleOrgContextHTTP(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	caller := s.callerIdentity(r)

	switch {
	case path == "/api/brand-kit/extract-url" && r.Method == http.MethodPost:
		if _, ok := s.requireAdmin(w, r); !ok {
			return true
		}
		var body struct {
			URL   string `json:"url"`
			Apply bool   `json:"apply"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
			return true
		}
		res, err := s.ExtractBrandFromWebsite(r.Context(), body.URL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		if body.Apply {
			if saved, serr := s.org.SetBrand(res.BrandKit); serr == nil {
				res.BrandKit = saved
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "brand_kit": res.BrandKit, "extraction": res})
		return true

	case path == "/api/brand-kit/extract-file" && r.Method == http.MethodPost:
		if _, ok := s.requireAdmin(w, r); !ok {
			return true
		}
		var (
			filename    string
			contentType string
			rawBytes    []byte
			applyFlag   bool
		)
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
			if err := r.ParseMultipartForm(6 << 20); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid multipart upload"})
				return true
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "missing file field"})
				return true
			}
			defer f.Close()
			filename = hdr.Filename
			contentType = hdr.Header.Get("Content-Type")
			rawBytes, _ = io.ReadAll(io.LimitReader(f, 4<<20))
			applyFlag = r.FormValue("apply") == "true" || r.FormValue("apply") == "1"
		} else {
			var body struct {
				Filename    string `json:"filename"`
				ContentType string `json:"content_type"`
				DataBase64  string `json:"data_base64"`
				Content     string `json:"content"`
				Apply       bool   `json:"apply"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 6<<20)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json"})
				return true
			}
			filename = body.Filename
			contentType = body.ContentType
			applyFlag = body.Apply
			if body.DataBase64 != "" {
				b64 := body.DataBase64
				if idx := strings.Index(b64, ","); idx > 0 && strings.HasPrefix(b64, "data:") {
					if contentType == "" {
						meta := b64[5:idx]
						contentType = strings.Split(meta, ";")[0]
					}
					b64 = b64[idx+1:]
				}
				dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid base64 data"})
					return true
				}
				rawBytes = dec
			} else {
				rawBytes = []byte(body.Content)
			}
		}
		res, err := s.ExtractBrandFromUpload(filename, contentType, rawBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		if applyFlag {
			if saved, serr := s.org.SetBrand(res.BrandKit); serr == nil {
				res.BrandKit = saved
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "brand_kit": res.BrandKit, "extraction": res})
		return true

	case path == "/api/brand-kit":
		switch r.Method {
		case http.MethodGet:
			folder := r.URL.Query().Get("space")
			bk := s.org.Brand()
			if folder != "" {
				bk = s.org.BrandForFolder(folder)
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "brand_kit": bk})
		case http.MethodPut, http.MethodPost:
			adm, ok := s.requireAdmin(w, r)
			if !ok {
				return true
			}
			var in BrandKit
			if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid brand kit json"})
				return true
			}
			bk, err := s.org.SetBrand(in)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, adm, "brand_kit.update", bk.CompanyName, "", "primary="+bk.Primary, true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "brand_kit": bk})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		}
		return true

	case path == "/api/spaces":
		switch r.Method {
		case http.MethodGet:
			all := s.org.ListSpaces()
			vis := make([]Space, 0, len(all))
			for _, sp := range all {
				if s.org.CanAccessSpace(caller, sp) {
					vis = append(vis, sp)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "spaces": vis, "caller": caller})
		case http.MethodPost:
			adm, ok := s.requireAdmin(w, r)
			if !ok {
				return true
			}
			var in Space
			if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid space json"})
				return true
			}
			sp, err := s.org.UpsertSpace(in)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, adm, "space.upsert", sp.ID, sp.Name, "visibility="+sp.Visibility, true)
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "space": sp})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		}
		return true

	case strings.HasPrefix(path, "/api/spaces/"):
		rest := strings.Trim(strings.TrimPrefix(path, "/api/spaces/"), "/")
		parts := strings.Split(rest, "/")
		spID := parts[0]
		if len(parts) == 2 && parts[1] == "webhook" {
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
				return true
			}
			if !s.tokenOK(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
				return true
			}
			sp, ok := s.org.GetSpace(spID)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "space not found"})
				return true
			}
			var body struct {
				Provider string `json:"provider"`
				Filename string `json:"filename"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body)
			prov := body.Provider
			if prov == "" {
				prov = sp.DriveProvider
			}
			if prov == "" {
				prov = "Drive"
			}
			marked := s.markArtifactsBySourceStale(prov, body.Filename, sp.Name)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "space_id": sp.ID, "marked_stale": marked, "count": len(marked)})
			return true
		}
		switch r.Method {
		case http.MethodGet:
			sp, ok := s.org.GetSpace(spID)
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "space not found"})
				return true
			}
			if !s.org.CanAccessSpace(caller, sp) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "space": sp})
		case http.MethodPut, http.MethodPatch:
			adm, ok := s.requireAdmin(w, r)
			if !ok {
				return true
			}
			var in Space
			if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid space json"})
				return true
			}
			if in.ID == "" {
				in.ID = spID
			}
			sp, err := s.org.UpsertSpace(in)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, adm, "space.upsert", sp.ID, sp.Name, "visibility="+sp.Visibility, true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "space": sp})
		case http.MethodDelete:
			adm, ok := s.requireAdmin(w, r)
			if !ok {
				return true
			}
			if err := s.org.DeleteSpace(spID); err != nil {
				writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			s.recordAudit(r, adm, "space.delete", spID, "", "", true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": spID})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false})
		}
		return true

	case path == "/api/explore" && r.Method == http.MethodGet:
		q := r.URL.Query()
		res := s.buildExploreScoped(
			caller,
			q.Get("q"),
			q.Get("space"),
			q.Get("type"),
			q.Get("source"),
			q.Get("scope"),
			q.Get("certified") == "1" || q.Get("certified") == "true",
			q.Get("stale") == "1" || q.Get("stale") == "true",
		)
		writeJSON(w, http.StatusOK, res)
		return true

	case strings.HasPrefix(path, "/api/artifacts/") && strings.HasSuffix(path, "/pin") && r.Method == http.MethodPost:
		if !s.tokenOK(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return true
		}
		artID := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(path, "/api/artifacts/"), "/pin"), "/")
		cur, err := s.store.Get(artID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		if !s.org.CanAccessFolder(caller, cur.Folder) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden: restricted space"})
			return true
		}
		var body struct {
			Pinned *bool `json:"pinned"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body)
		nextPin := !cur.Pinned
		if body.Pinned != nil {
			nextPin = *body.Pinned
		}
		updated, err := s.store.SetPinned(artID, nextPin)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": updated.ID, "pinned": updated.Pinned})
		return true

	case path == "/api/context/graph" && r.Method == http.MethodGet:
		g := s.buildContextGraph(caller)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nodes": g.Nodes, "edges": g.Edges, "caller": caller})
		return true

	case path == "/api/context/pack" && r.Method == http.MethodGet:
		q := r.URL.Query()
		pack := s.buildContextPack(caller, q.Get("q"), q.Get("space"), 10)
		writeJSON(w, http.StatusOK, pack)
		return true

	case strings.HasPrefix(path, "/api/artifacts/") && strings.HasSuffix(path, "/lineage") && r.Method == http.MethodGet:
		artID := strings.TrimSuffix(strings.TrimPrefix(path, "/api/artifacts/"), "/lineage")
		artID = strings.Trim(artID, "/")
		res, err := s.artifactLineage(caller, artID)
		if err != nil {
			code := http.StatusNotFound
			if strings.HasPrefix(err.Error(), "forbidden:") {
				code = http.StatusForbidden
			}
			writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		writeJSON(w, http.StatusOK, res)
		return true
	}
	return false
}
