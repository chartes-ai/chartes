package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound   = errors.New("artifact not found")
	ErrBadRequest = errors.New("invalid artifact request")
)

type ArtifactType string

const (
	TypeReact   ArtifactType = "react"
	TypeHTML    ArtifactType = "html"
	TypeSVG     ArtifactType = "svg"
	TypeMermaid ArtifactType = "mermaid"
	TypeDoc        ArtifactType = "doc"
	TypeSheet      ArtifactType = "sheet"
	TypeSlides     ArtifactType = "slides"
	TypeWhiteboard ArtifactType = "whiteboard"
	Type3D         ArtifactType = "3d"
)

func ValidType(t ArtifactType) bool {
	switch t {
	case TypeReact, TypeHTML, TypeSVG, TypeMermaid, TypeDoc, TypeSheet, TypeSlides, TypeWhiteboard, Type3D:
		return true
	default:
		return false
	}
}

type Version struct {
	Number        int               `json:"number"`
	Content       string            `json:"content"`
	Files         map[string]string `json:"files,omitempty"` // optional multi-file bundle (e.g. App.tsx, components/*, package.json, server.mjs)
	CompiledHTML  string            `json:"compiled_html,omitempty"`
	BuildLog      []string          `json:"build_log,omitempty"`
	BuildError    string            `json:"build_error,omitempty"`
	Author        string            `json:"author"` // "agent", "human", or client name
	Summary       string            `json:"summary,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	CertifiedBy   string            `json:"certified_by,omitempty"`
	CertifiedNote string            `json:"certified_note,omitempty"`
	CertifiedAt   *time.Time        `json:"certified_at,omitempty"`
}

type StyleProperties struct {
	Preset       string `json:"preset,omitempty"`        // default | editorial | executive | minimal | midnight
	ChartPalette string `json:"chart_palette,omitempty"` // default | spruce | ocean | warm | mono
	PageColor    string `json:"page_color,omitempty"`    // default | paper | white | slate | dark
	Font         string `json:"font,omitempty"`          // sans | serif | editorial | mono
	Corners      int    `json:"corners,omitempty"`       // 0..20 px (default 8)
	TextSize     int    `json:"text_size,omitempty"`     // 13 | 14 | 16
	DocLayout    string `json:"doc_layout,omitempty"`    // brief | wiki | sop
	DiagramKind  string `json:"diagram_kind,omitempty"`  // auto | business | ops | technical | data | journey
}

type DataSource struct {
	ID         string    `json:"id"`
	Group      string    `json:"group"`              // "connector" | "file"
	Provider   string    `json:"provider,omitempty"` // e.g. "SharePoint", "OneDrive", "Excel", "Workspace"
	Name       string    `json:"name"`
	Scope      string    `json:"scope,omitempty"` // "each_viewer" | "snapshot"
	ArtifactID string    `json:"artifact_id,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Calculation struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Rows        int        `json:"rows"`
	Summary     string     `json:"summary,omitempty"`
	PreviewRows [][]string `json:"preview_rows,omitempty"`
}

type CommentReply struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type Comment struct {
	ID        string         `json:"id"`
	Version   int            `json:"version"`
	Anchor    string         `json:"anchor,omitempty"` // e.g. "B4", "slide:2", "pin:42,35"
	Quote     string         `json:"quote,omitempty"`  // highlighted text snippet
	X         *float64       `json:"x,omitempty"`      // 0..100 % horizontal pin coordinate
	Y         *float64       `json:"y,omitempty"`      // 0..100 % vertical pin coordinate
	Author    string         `json:"author"`
	Text      string         `json:"text"`
	Resolved  bool           `json:"resolved"`
	Replies   []CommentReply `json:"replies,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

type RefreshPolicy struct {
	Mode            string     `json:"mode,omitempty"`         // manual | on_source_change | hourly | daily | weekly
	Prompt          string     `json:"prompt,omitempty"`       // optional refresh instruction for AI
	AutoPublish     string     `json:"auto_publish,omitempty"` // "" | local_mirror | onedrive | sharepoint | gdrive | dropbox
	AutoFolder      string     `json:"auto_folder,omitempty"`
	Stale           bool       `json:"stale,omitempty"`
	StaleReason     string     `json:"stale_reason,omitempty"`
	LastRefreshedAt *time.Time `json:"last_refreshed_at,omitempty"`
	NextRefreshAt   *time.Time `json:"next_refresh_at,omitempty"`
}

type Artifact struct {
	ID             string            `json:"id"`
	Title          string            `json:"title"`
	Type           ArtifactType      `json:"type"`
	Folder         string            `json:"folder,omitempty"`
	Description    string            `json:"description,omitempty"`
	Tags           []string          `json:"tags,omitempty"`
	Properties     StyleProperties   `json:"properties,omitempty"`
	Sources        []DataSource      `json:"sources,omitempty"`
	Calculations   []Calculation     `json:"calculations,omitempty"`
	Refresh        *RefreshPolicy    `json:"refresh,omitempty"`
	CurrentVersion int                          `json:"current_version"`
	Pinned         bool                         `json:"pinned,omitempty"`
	Views          int                          `json:"views,omitempty"`
	CreatedAt      time.Time                    `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	Versions       []Version                    `json:"versions"`
	Comments       []Comment                    `json:"comments"`
	Storage        map[string]string            `json:"storage,omitempty"`      // shared app KV storage
	UserStorage    map[string]map[string]string `json:"user_storage,omitempty"` // per-user personal KV storage
}

type Summary struct {
	ID             string       `json:"id"`
	Title          string       `json:"title"`
	Type           ArtifactType `json:"type"`
	Folder         string       `json:"folder,omitempty"`
	Description    string       `json:"description,omitempty"`
	Tags           []string     `json:"tags,omitempty"`
	CurrentVersion int          `json:"current_version"`
	Pinned         bool         `json:"pinned,omitempty"`
	Views          int          `json:"views,omitempty"`
	Certified      bool         `json:"certified,omitempty"`
	SourcesCount   int          `json:"sources_count,omitempty"`
	Stale          bool         `json:"stale,omitempty"`
	RefreshMode    string       `json:"refresh_mode,omitempty"`
	OpenComments   int          `json:"open_comments"`
	LastAuthor     string       `json:"last_author"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

type Event struct {
	Kind       string    `json:"kind"` // "created", "updated", "commented", "deleted", "build.progress"
	ArtifactID string    `json:"artifact_id"`
	Version    int       `json:"version"`
	Detail     string    `json:"detail,omitempty"`
	Stage      string    `json:"stage,omitempty"`
	At         time.Time `json:"at"`
}

type CreateInput struct {
	ID          string            `json:"id,omitempty"`
	Title       string            `json:"title"`
	Type        ArtifactType      `json:"type"`
	Folder      string            `json:"folder,omitempty"`
	Content     string            `json:"content"`
	Files       map[string]string `json:"files,omitempty"`
	Description string            `json:"description,omitempty"`
	Tags        []string          `json:"tags,omitempty"`
	Author      string            `json:"author,omitempty"`
	Summary     string            `json:"summary,omitempty"`
}

type UpdateInput struct {
	Title       string            `json:"title,omitempty"`
	Folder      *string           `json:"folder,omitempty"`
	Description string            `json:"description,omitempty"`
	Tags        []string          `json:"tags,omitempty"`
	Content     string            `json:"content"`
	Files       map[string]string `json:"files,omitempty"`
	Author      string            `json:"author,omitempty"`
	Summary     string            `json:"summary,omitempty"`
}

type Store struct {
	dataDir string
	mu      sync.RWMutex
	items   map[string]*Artifact

	subMu sync.Mutex
	subs  map[chan Event]string // channel -> artifactID filter ("" = all)
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func New(dataDir string) (*Store, error) {
	if dataDir == "" {
		dataDir = "/var/lib/chartes"
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", dataDir, err)
	}
	s := &Store{
		dataDir: dataDir,
		items:   map[string]*Artifact{},
		subs:    map[chan Event]string{},
	}
	if err := s.loadAll(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) DataDir() string {
	return s.dataDir
}

func (s *Store) loadAll() error {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dataDir, e.Name()))
		if err != nil {
			continue
		}
		var a Artifact
		if json.Unmarshal(b, &a) == nil && a.ID != "" {
			if a.Comments == nil {
				a.Comments = []Comment{}
			}
			s.items[a.ID] = &a
		}
	}
	return nil
}

func (s *Store) persistLocked(a *Artifact) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(s.dataDir, a.ID+".json")
	tmp := dst + ".tmp." + randHex(4)
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func (s *Store) publish(ev Event) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for ch, filter := range s.subs {
		if filter == "" || filter == ev.ArtifactID {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

func (s *Store) Subscribe(artifactID string) (<-chan Event, func()) {
	ch := make(chan Event, 16)
	s.subMu.Lock()
	s.subs[ch] = artifactID
	s.subMu.Unlock()
	unsub := func() {
		s.subMu.Lock()
		delete(s.subs, ch)
		s.subMu.Unlock()
	}
	return ch, unsub
}

func cloneArtifact(a *Artifact) *Artifact {
	cp := *a
	cp.Tags = append([]string(nil), a.Tags...)
	cp.Sources = append([]DataSource(nil), a.Sources...)
	cp.Calculations = append([]Calculation(nil), a.Calculations...)
	cp.Versions = make([]Version, len(a.Versions))
	for i, v := range a.Versions {
		vc := v
		if v.Files != nil {
			vc.Files = make(map[string]string, len(v.Files))
			for fk, fv := range v.Files {
				vc.Files[fk] = fv
			}
		}
		if v.BuildLog != nil {
			vc.BuildLog = append([]string(nil), v.BuildLog...)
		}
		cp.Versions[i] = vc
	}
	cp.Comments = append([]Comment(nil), a.Comments...)
	if a.Storage != nil {
		cp.Storage = make(map[string]string, len(a.Storage))
		for k, v := range a.Storage {
			cp.Storage[k] = v
		}
	}
	if a.UserStorage != nil {
		cp.UserStorage = make(map[string]map[string]string, len(a.UserStorage))
		for u, kv := range a.UserStorage {
			m := make(map[string]string, len(kv))
			for k, v := range kv {
				m[k] = v
			}
			cp.UserStorage[u] = m
		}
	}
	return &cp
}

func (s *Store) PublishEvent(ev Event) {
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	s.publish(ev)
}

func (s *Store) Create(in CreateInput) (*Artifact, error) {
	if !ValidType(in.Type) {
		return nil, fmt.Errorf("%w: unsupported type %q (want react|html|svg|mermaid|doc|sheet|slides|whiteboard|3d)", ErrBadRequest, in.Type)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrBadRequest)
	}
	author := strings.TrimSpace(in.Author)
	if author == "" {
		author = "agent"
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		summary = "Initial version"
	}

	id := slugify(in.ID)
	if id == "" {
		id = slugify(title)
	}
	if id == "" {
		id = "artifact"
	}

	now := time.Now().UTC()

	s.mu.Lock()
	if _, exists := s.items[id]; exists {
		id = id + "-" + randHex(3)
	}
	a := &Artifact{
		ID:             id,
		Title:          title,
		Type:           in.Type,
		Folder:         strings.Trim(strings.TrimSpace(in.Folder), "/"),
		Description:    strings.TrimSpace(in.Description),
		Tags:           append([]string(nil), in.Tags...),
		CurrentVersion: 1,
		CreatedAt:      now,
		UpdatedAt:      now,
		Versions: []Version{
			{
				Number:    1,
				Content:   in.Content,
				Files:     cloneFilesMap(in.Files),
				Author:    author,
				Summary:   summary,
				CreatedAt: now,
			},
		},
		Comments: []Comment{},
	}
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.items[id] = a
	out := cloneArtifact(a)
	s.mu.Unlock()

	s.publish(Event{Kind: "created", ArtifactID: id, Version: 1, At: now})
	return out, nil
}

func (s *Store) Update(id string, in UpdateInput) (*Artifact, error) {
	author := strings.TrimSpace(in.Author)
	if author == "" {
		author = "agent"
	}
	now := time.Now().UTC()

	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if strings.TrimSpace(in.Title) != "" {
		a.Title = strings.TrimSpace(in.Title)
	}
	if in.Folder != nil {
		a.Folder = strings.Trim(strings.TrimSpace(*in.Folder), "/")
	}
	if in.Description != "" {
		a.Description = strings.TrimSpace(in.Description)
	}
	if in.Tags != nil {
		a.Tags = append([]string(nil), in.Tags...)
	}
	nextNum := a.CurrentVersion + 1
	sum := strings.TrimSpace(in.Summary)
	if sum == "" {
		sum = fmt.Sprintf("Update v%d by %s", nextNum, author)
	}
	var nextFiles map[string]string
	if in.Files != nil {
		nextFiles = cloneFilesMap(in.Files)
	} else if len(a.Versions) > 0 && len(a.Versions[len(a.Versions)-1].Files) > 0 {
		nextFiles = cloneFilesMap(a.Versions[len(a.Versions)-1].Files)
	}
	a.Versions = append(a.Versions, Version{
		Number:    nextNum,
		Content:   in.Content,
		Files:     nextFiles,
		Author:    author,
		Summary:   sum,
		CreatedAt: now,
	})
	a.CurrentVersion = nextNum
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()

	s.publish(Event{Kind: "updated", ArtifactID: id, Version: nextNum, At: now})
	return out, nil
}

func (s *Store) Rename(id, title string) (*Artifact, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrBadRequest)
	}
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	a.Title = title
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()

	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

func (s *Store) SetProperties(id string, props StyleProperties) (*Artifact, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	a.Properties = props
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

func (s *Store) SetLineage(id string, sources []DataSource, calcs []Calculation) (*Artifact, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if sources != nil {
		a.Sources = append([]DataSource(nil), sources...)
	}
	if calcs != nil {
		a.Calculations = append([]Calculation(nil), calcs...)
	}
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

func (s *Store) CertifyVersion(id string, version int, author, note string) (*Artifact, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(author) == "" {
		author = "human"
	}
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if version <= 0 {
		version = a.CurrentVersion
	}
	found := false
	for i := range a.Versions {
		if a.Versions[i].Number == version {
			a.Versions[i].CertifiedBy = strings.TrimSpace(author)
			a.Versions[i].CertifiedNote = strings.TrimSpace(note)
			ts := now
			a.Versions[i].CertifiedAt = &ts
			found = true
			break
		}
	}
	if !found {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: version %d not found", ErrNotFound, version)
	}
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

// SetPinned toggles or sets the pinned status of an artifact in the gallery.
func (s *Store) SetPinned(id string, pinned bool) (*Artifact, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	a.Pinned = pinned
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

// IncrementViews bumps the view counter for an artifact and persists it asynchronously.
func (s *Store) IncrementViews(id string) {
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	a.Views++
	_ = s.persistLocked(a)
	s.mu.Unlock()
}

func (s *Store) MoveFolder(id, folder string) (*Artifact, error) {
	folder = strings.Trim(strings.TrimSpace(folder), "/")
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	a.Folder = folder
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()

	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

func (s *Store) Revert(id string, targetVersion int, author string) (*Artifact, error) {
	s.mu.RLock()
	a, ok := s.items[id]
	if !ok {
		s.mu.RUnlock()
		return nil, ErrNotFound
	}
	var content string
	found := false
	for _, v := range a.Versions {
		if v.Number == targetVersion {
			content = v.Content
			found = true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return nil, fmt.Errorf("%w: version %d not found", ErrBadRequest, targetVersion)
	}
	if author == "" {
		author = "human"
	}
	return s.Update(id, UpdateInput{
		Content: content,
		Author:  author,
		Summary: fmt.Sprintf("Reverted to v%d", targetVersion),
	})
}

func (s *Store) Get(id string) (*Artifact, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.items[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneArtifact(a), nil
}

func (s *Store) GetVersion(id string, version int) (*Artifact, Version, error) {
	a, err := s.Get(id)
	if err != nil {
		return nil, Version{}, err
	}
	if version <= 0 {
		version = a.CurrentVersion
	}
	for _, v := range a.Versions {
		if v.Number == version {
			return a, v, nil
		}
	}
	return nil, Version{}, fmt.Errorf("%w: version %d not found", ErrNotFound, version)
}

func (s *Store) List(typeFilter ArtifactType) []Summary {
	s.mu.RLock()
	out := make([]Summary, 0, len(s.items))
	for _, a := range s.items {
		if typeFilter != "" && a.Type != typeFilter {
			continue
		}
		openC := 0
		for _, c := range a.Comments {
			if !c.Resolved {
				openC++
			}
		}
		lastAuthor := ""
		certified := false
		if len(a.Versions) > 0 {
			last := a.Versions[len(a.Versions)-1]
			lastAuthor = last.Author
			certified = last.CertifiedAt != nil
		}
		stale := false
		refreshMode := ""
		if a.Refresh != nil {
			stale = a.Refresh.Stale
			refreshMode = a.Refresh.Mode
		}
		out = append(out, Summary{
			ID:             a.ID,
			Title:          a.Title,
			Type:           a.Type,
			Folder:         a.Folder,
			Description:    a.Description,
			Tags:           append([]string(nil), a.Tags...),
			CurrentVersion: a.CurrentVersion,
			Pinned:         a.Pinned,
			Views:          a.Views,
			Certified:      certified,
			SourcesCount:   len(a.Sources),
			Stale:          stale,
			RefreshMode:    refreshMode,
			OpenComments:   openC,
			LastAuthor:     lastAuthor,
			CreatedAt:      a.CreatedAt,
			UpdatedAt:      a.UpdatedAt,
		})
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

func computeNextRefresh(mode string, from time.Time) *time.Time {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "hourly":
		t := from.Add(time.Hour)
		return &t
	case "daily":
		t := from.Add(24 * time.Hour)
		return &t
	case "weekly":
		t := from.Add(7 * 24 * time.Hour)
		return &t
	default:
		return nil
	}
}

func (s *Store) SetRefreshPolicy(id string, p RefreshPolicy) (*Artifact, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	switch mode {
	case "", "manual", "on_source_change", "hourly", "daily", "weekly":
	default:
		return nil, fmt.Errorf("%w: unsupported refresh mode %q", ErrBadRequest, p.Mode)
	}
	if mode == "" {
		mode = "manual"
	}
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	cur := RefreshPolicy{}
	if a.Refresh != nil {
		cur = *a.Refresh
	}
	cur.Mode = mode
	cur.Prompt = strings.TrimSpace(p.Prompt)
	cur.AutoPublish = strings.ToLower(strings.TrimSpace(p.AutoPublish))
	cur.AutoFolder = strings.Trim(strings.TrimSpace(p.AutoFolder), "/")
	cur.NextRefreshAt = computeNextRefresh(mode, now)
	a.Refresh = &cur
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

// MarkStaleDependents flags every artifact whose Sources link sourceID as stale,
// returning IDs configured for automatic "on_source_change" refresh.
func (s *Store) MarkStaleDependents(sourceID, sourceTitle string) []string {
	now := time.Now().UTC()
	var autoIDs []string
	var staleEvents []Event
	s.mu.Lock()
	for id, a := range s.items {
		if id == sourceID {
			continue
		}
		linked := false
		for _, src := range a.Sources {
			if src.ArtifactID == sourceID {
				linked = true
				break
			}
		}
		if !linked {
			continue
		}
		if a.Refresh == nil {
			a.Refresh = &RefreshPolicy{Mode: "manual"}
		}
		a.Refresh.Stale = true
		a.Refresh.StaleReason = fmt.Sprintf("Source %q updated", sourceTitle)
		_ = s.persistLocked(a)
		staleEvents = append(staleEvents, Event{Kind: "updated", ArtifactID: id, Version: a.CurrentVersion, At: now})
		if a.Refresh.Mode == "on_source_change" {
			autoIDs = append(autoIDs, id)
		}
	}
	s.mu.Unlock()
	for _, ev := range staleEvents {
		s.publish(ev)
	}
	return autoIDs
}

// MarkStale flags an individual artifact as stale (e.g., when an upstream Drive/SharePoint file changed).
func (s *Store) MarkStale(id, reason string) (*Artifact, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if a.Refresh == nil {
		a.Refresh = &RefreshPolicy{Mode: "manual"}
	}
	a.Refresh.Stale = true
	a.Refresh.StaleReason = strings.TrimSpace(reason)
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	cp := cloneArtifact(a)
	ver := a.CurrentVersion
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: ver, At: now})
	return cp, nil
}

func (s *Store) MarkRefreshed(id string) (*Artifact, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	if a.Refresh == nil {
		a.Refresh = &RefreshPolicy{Mode: "manual"}
	}
	a.Refresh.Stale = false
	a.Refresh.StaleReason = ""
	a.Refresh.LastRefreshedAt = &now
	a.Refresh.NextRefreshAt = computeNextRefresh(a.Refresh.Mode, now)
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	out := cloneArtifact(a)
	s.mu.Unlock()
	s.publish(Event{Kind: "updated", ArtifactID: id, Version: out.CurrentVersion, At: now})
	return out, nil
}

func (s *Store) DueForRefresh(now time.Time) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var ids []string
	for id, a := range s.items {
		if a.Refresh != nil && a.Refresh.NextRefreshAt != nil && !a.Refresh.NextRefreshAt.After(now) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	if _, ok := s.items[id]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	delete(s.items, id)
	err := os.Remove(filepath.Join(s.dataDir, id+".json"))
	s.mu.Unlock()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	s.publish(Event{Kind: "deleted", ArtifactID: id, At: time.Now().UTC()})
	return nil
}

func (s *Store) AddComment(id string, version int, anchor, author, text string) (Comment, error) {
	return s.AddCommentPinned(id, version, anchor, "", author, text, nil, nil)
}

func (s *Store) AddCommentPinned(id string, version int, anchor, quote, author, text string, x, y *float64) (Comment, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Comment{}, fmt.Errorf("%w: comment text is required", ErrBadRequest)
	}
	if strings.TrimSpace(author) == "" {
		author = "human"
	}
	now := time.Now().UTC()

	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return Comment{}, ErrNotFound
	}
	if version <= 0 {
		version = a.CurrentVersion
	}
	c := Comment{
		ID:        "c-" + randHex(4),
		Version:   version,
		Anchor:    strings.TrimSpace(anchor),
		Quote:     strings.TrimSpace(quote),
		X:         x,
		Y:         y,
		Author:    strings.TrimSpace(author),
		Text:      text,
		Resolved:  false,
		CreatedAt: now,
	}
	a.Comments = append(a.Comments, c)
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return Comment{}, err
	}
	ver := a.CurrentVersion
	s.mu.Unlock()

	s.publish(Event{Kind: "commented", ArtifactID: id, Version: ver, At: now})
	return c, nil
}

func (s *Store) ReplyComment(id, commentID, author, text string) (Comment, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Comment{}, fmt.Errorf("%w: reply text is required", ErrBadRequest)
	}
	if strings.TrimSpace(author) == "" {
		author = "human"
	}
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return Comment{}, ErrNotFound
	}
	for i := range a.Comments {
		if a.Comments[i].ID == commentID {
			a.Comments[i].Replies = append(a.Comments[i].Replies, CommentReply{
				ID:        "r-" + randHex(3),
				Author:    strings.TrimSpace(author),
				Text:      text,
				CreatedAt: now,
			})
			a.UpdatedAt = now
			if err := s.persistLocked(a); err != nil {
				s.mu.Unlock()
				return Comment{}, err
			}
			cp := a.Comments[i]
			ver := a.CurrentVersion
			s.mu.Unlock()
			s.publish(Event{Kind: "commented", ArtifactID: id, Version: ver, At: now})
			return cp, nil
		}
	}
	s.mu.Unlock()
	return Comment{}, ErrNotFound
}

func (s *Store) DeleteComment(id, commentID string) error {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	idx := -1
	for i := range a.Comments {
		if a.Comments[i].ID == commentID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return ErrNotFound
	}
	a.Comments = append(a.Comments[:idx], a.Comments[idx+1:]...)
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return err
	}
	ver := a.CurrentVersion
	s.mu.Unlock()
	s.publish(Event{Kind: "commented", ArtifactID: id, Version: ver, At: now})
	return nil
}

func (s *Store) ClearResolvedComments(id string) (int, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return 0, ErrNotFound
	}
	kept := make([]Comment, 0, len(a.Comments))
	removed := 0
	for _, c := range a.Comments {
		if c.Resolved {
			removed++
			continue
		}
		kept = append(kept, c)
	}
	a.Comments = kept
	a.UpdatedAt = now
	if err := s.persistLocked(a); err != nil {
		s.mu.Unlock()
		return 0, err
	}
	ver := a.CurrentVersion
	s.mu.Unlock()
	s.publish(Event{Kind: "commented", ArtifactID: id, Version: ver, At: now})
	return removed, nil
}

func (s *Store) ResolveComment(id, commentID string, resolved bool) (Comment, error) {
	now := time.Now().UTC()
	s.mu.Lock()
	a, ok := s.items[id]
	if !ok {
		s.mu.Unlock()
		return Comment{}, ErrNotFound
	}
	for i := range a.Comments {
		if a.Comments[i].ID == commentID {
			a.Comments[i].Resolved = resolved
			a.UpdatedAt = now
			if err := s.persistLocked(a); err != nil {
				s.mu.Unlock()
				return Comment{}, err
			}
			cp := a.Comments[i]
			ver := a.CurrentVersion
			s.mu.Unlock()
			s.publish(Event{Kind: "commented", ArtifactID: id, Version: ver, At: now})
			return cp, nil
		}
	}
	s.mu.Unlock()
	return Comment{}, ErrNotFound
}

// SetCompiledHTML attaches a single-file compiled HTML bundle (e.g. Vite+shadcn) to a specific version.
func (s *Store) SetCompiledHTML(id string, version int, html string) error {
	return s.SetBuildResult(id, version, html, nil, "")
}

// SetBuildResult attaches compiled HTML, build log lines, and optional build error to a version.
func (s *Store) SetBuildResult(id string, version int, html string, buildLog []string, buildErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.items[id]
	if !ok {
		return ErrNotFound
	}
	for i := range a.Versions {
		if a.Versions[i].Number == version {
			if html != "" {
				a.Versions[i].CompiledHTML = html
			}
			if buildLog != nil {
				a.Versions[i].BuildLog = append([]string(nil), buildLog...)
			}
			a.Versions[i].BuildError = buildErr
			return s.persistLocked(a)
		}
	}
	return ErrNotFound
}

func cloneFilesMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(k))), "./")
		if k == "" || k == "." || strings.HasPrefix(k, "/") || strings.HasPrefix(k, "..") {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Store) StorageGet(id, key string) (string, bool, error) {
	return s.StorageGetScoped(id, "", key)
}

func (s *Store) StorageGetScoped(id, userScope, key string) (string, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.items[id]
	if !ok {
		return "", false, ErrNotFound
	}
	if userScope != "" {
		if a.UserStorage == nil || a.UserStorage[userScope] == nil {
			return "", false, nil
		}
		v, exists := a.UserStorage[userScope][key]
		return v, exists, nil
	}
	if a.Storage == nil {
		return "", false, nil
	}
	v, exists := a.Storage[key]
	return v, exists, nil
}

func (s *Store) StorageSet(id, key, val string) error {
	return s.StorageSetScoped(id, "", key, val)
}

func (s *Store) StorageSetScoped(id, userScope, key, val string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: storage key is required", ErrBadRequest)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.items[id]
	if !ok {
		return ErrNotFound
	}
	if userScope != "" {
		if a.UserStorage == nil {
			a.UserStorage = map[string]map[string]string{}
		}
		if a.UserStorage[userScope] == nil {
			a.UserStorage[userScope] = map[string]string{}
		}
		a.UserStorage[userScope][key] = val
	} else {
		if a.Storage == nil {
			a.Storage = map[string]string{}
		}
		a.Storage[key] = val
	}
	a.UpdatedAt = time.Now().UTC()
	return s.persistLocked(a)
}

func (s *Store) StorageDelete(id, key string) error {
	return s.StorageDeleteScoped(id, "", key)
}

func (s *Store) StorageDeleteScoped(id, userScope, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.items[id]
	if !ok {
		return ErrNotFound
	}
	if userScope != "" {
		if a.UserStorage != nil && a.UserStorage[userScope] != nil {
			delete(a.UserStorage[userScope], key)
			a.UpdatedAt = time.Now().UTC()
			return s.persistLocked(a)
		}
		return nil
	}
	if a.Storage != nil {
		delete(a.Storage, key)
		a.UpdatedAt = time.Now().UTC()
		return s.persistLocked(a)
	}
	return nil
}

func (s *Store) StorageList(id, prefix string) (map[string]string, error) {
	return s.StorageListScoped(id, "", prefix)
}

func (s *Store) StorageListScoped(id, userScope, prefix string) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.items[id]
	if !ok {
		return nil, ErrNotFound
	}
	src := a.Storage
	if userScope != "" {
		if a.UserStorage != nil {
			src = a.UserStorage[userScope]
		} else {
			src = nil
		}
	}
	out := map[string]string{}
	for k, v := range src {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

func (s *Store) Stats() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byType := map[ArtifactType]int{}
	totalVersions := 0
	openComments := 0
	for _, a := range s.items {
		byType[a.Type]++
		totalVersions += len(a.Versions)
		for _, c := range a.Comments {
			if !c.Resolved {
				openComments++
			}
		}
	}
	return map[string]any{
		"artifacts":      len(s.items),
		"total_versions": totalVersions,
		"open_comments":  openComments,
		"by_type":        byType,
	}
}

// UnifiedDiff computes a clean line-by-line LCS diff between two versions so agents
// and humans can inspect exact changes.
func UnifiedDiff(fromVer int, oldText string, toVer int, newText string) string {
	a := strings.Split(strings.ReplaceAll(oldText, "\r\n", "\n"), "\n")
	b := strings.Split(strings.ReplaceAll(newText, "\r\n", "\n"), "\n")
	if oldText == newText {
		return fmt.Sprintf("--- v%d\n+++ v%d\n(no changes)\n", fromVer, toVer)
	}
	// Cap DP size for huge files with a simple fallback
	if len(a)*len(b) > 4_000_000 {
		var sb strings.Builder
		fmt.Fprintf(&sb, "--- v%d (%d lines)\n+++ v%d (%d lines)\n", fromVer, len(a), toVer, len(b))
		for _, l := range a {
			sb.WriteString("-" + l + "\n")
		}
		for _, l := range b {
			sb.WriteString("+" + l + "\n")
		}
		return sb.String()
	}
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- v%d\n+++ v%d\n", fromVer, toVer)
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			sb.WriteString(" " + a[i] + "\n")
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			sb.WriteString("-" + a[i] + "\n")
			i++
		} else {
			sb.WriteString("+" + b[j] + "\n")
			j++
		}
	}
	for i < m {
		sb.WriteString("-" + a[i] + "\n")
		i++
	}
	for j < n {
		sb.WriteString("+" + b[j] + "\n")
		j++
	}
	return sb.String()
}
