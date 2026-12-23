package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// ProviderConfig defines one AI backend. Supported kinds:
//   - "gateway":   OpenAI-compatible self-hosted gateway (Radiance/vLLM/LiteLLM/kgw)
//   - "openai":    Direct OpenAI API (or OpenRouter/Groq/Together/Mistral/LM Studio)
//   - "anthropic": Native Anthropic Messages API (/v1/messages)
//   - "gemini":    Native Google Gemini API (generateContent)
//   - "azure":     Azure OpenAI Service (deployment URL + api-key header)
//   - "ollama":    Local Ollama (no API key required)
type ProviderConfig struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Kind       string `json:"kind"`
	URL        string `json:"url"`
	APIKey     string `json:"api_key,omitempty"`
	Model      string `json:"model"`
	APIVersion string `json:"api_version,omitempty"` // Azure OpenAI api-version
}

// PublicProvider is safe to return to browsers (never contains API keys or internal URLs).
type PublicProvider struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Model   string `json:"model"`
	Default bool   `json:"default"`
}

// Config configures one or more model-agnostic AI providers plus white-label branding.
type Config struct {
	// Legacy single-provider fields (still supported seamlessly)
	URL    string `json:"url,omitempty"`
	APIKey string `json:"api_key,omitempty"`
	Model  string `json:"model,omitempty"`
	Kind   string `json:"kind,omitempty"`

	// Multi-provider registry
	Providers       []ProviderConfig `json:"providers,omitempty"`
	DefaultProvider string           `json:"default_provider,omitempty"`

	// Workspace settings & white-label branding
	BrowserWrites bool   `json:"browser_writes"`
	BrandName     string `json:"brand_name,omitempty"`
	BrandAccent   string `json:"brand_accent,omitempty"`
}

func LoadConfig() Config {
	var cfg Config
	for _, p := range []string{os.Getenv("CHARTES_LLM_CONFIG"), "/etc/chartes.llm.json"} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &cfg)
			break
		}
	}

	if v := strings.TrimSpace(os.Getenv("CHARTES_BRAND_NAME")); v != "" {
		cfg.BrandName = v
	}
	if v := strings.TrimSpace(os.Getenv("CHARTES_BRAND_ACCENT")); v != "" {
		cfg.BrandAccent = v
	}
	if v := strings.TrimSpace(os.Getenv("CHARTES_BROWSER_WRITES")); v != "" {
		cfg.BrowserWrites = v == "1" || strings.EqualFold(v, "true")
	}

	// Single-provider env overrides
	if v := strings.TrimSpace(os.Getenv("CHARTES_LLM_URL")); v != "" {
		cfg.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("CHARTES_LLM_KEY")); v != "" {
		cfg.APIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("CHARTES_LLM_MODEL")); v != "" {
		cfg.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("CHARTES_LLM_KIND")); v != "" {
		cfg.Kind = v
	}

	// Normalize legacy single-provider fields into Providers[0]
	if strings.TrimSpace(cfg.URL) != "" {
		kind := strings.ToLower(strings.TrimSpace(cfg.Kind))
		if kind == "" {
			kind = inferKind(cfg.URL)
		}
		model := strings.TrimSpace(cfg.Model)
		if model == "" {
			model = "gpt-4o-mini"
		}
		label := "Local Model"
		if kind != "gateway" && kind != "ollama" {
			label = strings.ToUpper(kind[:1]) + kind[1:] + " · " + model
		}
		hasLegacy := false
		for _, p := range cfg.Providers {
			if p.ID == "default" {
				hasLegacy = true
				break
			}
		}
		if !hasLegacy {
			cfg.Providers = append([]ProviderConfig{{
				ID:     "default",
				Label:  label,
				Kind:   kind,
				URL:    cfg.URL,
				APIKey: cfg.APIKey,
				Model:  model,
			}}, cfg.Providers...)
		}
	}

	// Convenience standard env vars — drop in ANY API key or Ollama URL and it just works!
	addIfMissing := func(p ProviderConfig) {
		for _, ex := range cfg.Providers {
			if ex.ID == p.ID {
				return
			}
		}
		cfg.Providers = append(cfg.Providers, p)
	}
	if k := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); k != "" {
		m := envOr("OPENAI_MODEL", "gpt-4.1")
		addIfMissing(ProviderConfig{
			ID: "openai", Label: "OpenAI · " + m, Kind: "openai",
			URL: envOr("OPENAI_BASE_URL", "https://api.openai.com/v1/chat/completions"), APIKey: k, Model: m,
		})
	}
	if k := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")); k != "" {
		m := envOr("ANTHROPIC_MODEL", "claude-sonnet-4-5")
		addIfMissing(ProviderConfig{
			ID: "anthropic", Label: "Claude · " + m, Kind: "anthropic",
			URL: envOr("ANTHROPIC_BASE_URL", "https://api.anthropic.com/v1/messages"), APIKey: k, Model: m,
		})
	}
	if k := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); k != "" {
		m := envOr("GEMINI_MODEL", "gemini-2.5-flash")
		addIfMissing(ProviderConfig{
			ID: "gemini", Label: "Gemini · " + m, Kind: "gemini",
			URL: envOr("GEMINI_BASE_URL", "https://generativelanguage.googleapis.com/v1beta"), APIKey: k, Model: m,
		})
	}
	if k := strings.TrimSpace(os.Getenv("AZURE_OPENAI_API_KEY")); k != "" && strings.TrimSpace(os.Getenv("AZURE_OPENAI_ENDPOINT")) != "" {
		dep := envOr("AZURE_OPENAI_DEPLOYMENT", "gpt-4o")
		addIfMissing(ProviderConfig{
			ID: "azure", Label: "Azure OpenAI · " + dep, Kind: "azure",
			URL:        strings.TrimRight(os.Getenv("AZURE_OPENAI_ENDPOINT"), "/") + "/openai/deployments/" + url.PathEscape(dep) + "/chat/completions",
			APIKey:     k,
			Model:      dep,
			APIVersion: envOr("AZURE_OPENAI_API_VERSION", "2024-10-21"),
		})
	}
	if u := strings.TrimSpace(os.Getenv("OLLAMA_URL")); u != "" {
		m := envOr("OLLAMA_MODEL", "qwen2.5:14b")
		base := strings.TrimRight(u, "/")
		if !strings.HasSuffix(base, "/v1/chat/completions") {
			base += "/v1/chat/completions"
		}
		addIfMissing(ProviderConfig{
			ID: "ollama", Label: "Ollama · " + m, Kind: "ollama",
			URL: base, Model: m,
		})
	}

	if cfg.DefaultProvider == "" && len(cfg.Providers) > 0 {
		cfg.DefaultProvider = cfg.Providers[0].ID
	}
	if cfg.BrandName == "" || strings.EqualFold(cfg.BrandName, "Space") {
		cfg.BrandName = "Chartes"
	}
	if cfg.BrandAccent == "" {
		cfg.BrandAccent = "#1E6F5C" // Deep Spruce — clean, neutral, brand-safe
	}
	return cfg
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func inferKind(rawURL string) string {
	u := strings.ToLower(rawURL)
	switch {
	case strings.Contains(u, "anthropic.com"):
		return "anthropic"
	case strings.Contains(u, "generativelanguage.googleapis.com"):
		return "gemini"
	case strings.Contains(u, "openai.azure.com"):
		return "azure"
	case strings.Contains(u, "api.openai.com"), strings.Contains(u, "openrouter.ai"), strings.Contains(u, "api.groq.com"):
		return "openai"
	case strings.Contains(u, ":11434"):
		return "ollama"
	default:
		return "gateway"
	}
}

type Client struct {
	cfg  Config
	http *http.Client
}

func New(cfg Config) *Client {
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout: 300 * time.Second,
		},
	}
}

func (c *Client) Enabled() bool {
	return c != nil && len(c.cfg.Providers) > 0
}

func (c *Client) BrowserWrites() bool {
	return c != nil && c.cfg.BrowserWrites
}

func (c *Client) BrandName() string {
	if c == nil || c.cfg.BrandName == "" || strings.EqualFold(c.cfg.BrandName, "Space") {
		return "Chartes"
	}
	return c.cfg.BrandName
}

func (c *Client) BrandAccent() string {
	if c == nil || c.cfg.BrandAccent == "" {
		return "#1E6F5C"
	}
	return c.cfg.BrandAccent
}

func (c *Client) DefaultProviderID() string {
	if c == nil {
		return ""
	}
	return c.cfg.DefaultProvider
}

func (c *Client) ProvidersPublic() []PublicProvider {
	if c == nil {
		return nil
	}
	out := make([]PublicProvider, 0, len(c.cfg.Providers))
	for _, p := range c.cfg.Providers {
		out = append(out, PublicProvider{
			ID:      p.ID,
			Label:   p.Label,
			Kind:    p.Kind,
			Model:   p.Model,
			Default: p.ID == c.cfg.DefaultProvider,
		})
	}
	return out
}

func (c *Client) resolveProvider(providerID string) (ProviderConfig, error) {
	if !c.Enabled() {
		return ProviderConfig{}, errors.New("no AI provider configured")
	}
	pid := strings.TrimSpace(providerID)
	if pid == "" {
		pid = c.cfg.DefaultProvider
	}
	for _, p := range c.cfg.Providers {
		if p.ID == pid {
			return p, nil
		}
	}
	return c.cfg.Providers[0], nil
}

type Result struct {
	Title   string `json:"title"`
	Type    string `json:"type"`
	Summary string `json:"summary"`
	Content string `json:"content"`
}

type ChatMessage struct {
	Role string `json:"role"` // "user" | "assistant"
	Text string `json:"text"`
}

type ChatResult struct {
	Reply       string `json:"reply"`
	HasArtifact bool   `json:"has_artifact"`
	Mode        string `json:"mode"` // "update" | "new" | ""
	Artifact    Result `json:"artifact"`
}

const modalityGuide = `MODALITY SELECTION RUBRIC (choose by what the user will DO next, not just nouns):
1. "react" (Interactive App, Executive Dashboard, or Animated Motion Explainer): Choose when the user wants an interactive calculator, executive BI dashboard, animated explainer/simulation, tracker, checklist, planner, or visual walkthrough where they manipulate filters/sliders/play controls or experience smooth animated transitions.
   - Single-file TypeScript React component exporting default function App(). Keep it focused and well-structured (~140-260 lines).
   - Available imports ONLY:
     * react (useState, useEffect, useMemo, useCallback, useRef)
     * "framer-motion" (motion, AnimatePresence) — use subtle, silky spring transitions, staggered KPI card entrances, smooth tab transitions, and animated step-through explainers/simulations!
     * "@/components/ui/card" (Card, CardHeader, CardTitle, CardDescription, CardContent, CardFooter)
     * "@/components/ui/button" (Button)
     * "@/components/ui/badge" (Badge)
     * "@/components/ui/tabs" (Tabs, TabsList, TabsTrigger, TabsContent)
     * "@/components/ui/slider" (Slider)
     * "@/components/ui/switch" (Switch)
     * "@/components/ui/input" (Input)
     * "@/components/ui/label" (Label)
     * "lucide-react" (standard icons)
     * "recharts" (ResponsiveContainer, AreaChart, Area, BarChart, Bar, LineChart, Line, PieChart, Pie, Cell, XAxis, YAxis, Tooltip, CartesianGrid, Legend)
   - For Executive Dashboards: include 4 crisp KPI metric cards with staggered framer-motion entrance, interactive category/search/period filter controls, 2+ rich Recharts visualizations (Area/Bar/Pie) in tabs or grid, and a clean sortable breakdown table.
   - For Animated Motion Explainers: include Play/Pause + Step controls, smooth AnimatePresence stage transitions, animated SVG connectors/flow nodes, and concise callout captions.
   - Warm editorial minimalism: semantic theme classes (bg-background, text-foreground, bg-card, text-muted-foreground, text-primary, border-border), font-serif for display headings, tabular-nums for all KPI numbers, deep spruce (#1E6F5C) and warm slate (#848078) chart colors.
   - NEVER put framework/tech badges (no React, shadcn, Tailwind, Recharts, Framer Motion, MCP, Vite labels). Use clean business eyebrows like "EXECUTIVE DASHBOARD", "FINANCIAL MODEL", or "INTERACTIVE EXPLAINER".

2. "sheet" (Spreadsheet): Choose when the user will audit numbers, edit cells/formulas, or export a real Excel workbook (budgets, financial forecasts, headcount/hiring plans, invoices, pricing tables, cap tables, schedules).
   - Valid JSON workbook: {"sheets":[{"name":"Summary","columns":["Item","Units","Unit Cost","Total"],"rows":[["...",2,500,"=B2*C2"],["Total","","","=SUM(D2:D2)"]]}]}
   - Always use real Excel formulas (=B2*C2, =SUM(D2:D6), =D2/$D$7, =AVERAGE(...)) and clear headers ("Unit Cost", "Total", "Share %", "Margin %").

3. "doc" (Document): Choose when the user will read, edit prose, redline, print/PDF, or export a Word document (executive briefs, memos, proposals, SOPs, policies, vendor evaluations, PRDs, reports).
   - Clean editorial Markdown: # Title, concise summary, > callout quote, ## sections, crisp bullet points with **bold lead-ins**, and a clean Markdown table when comparing options or phases.

4. "slides" (Presentation — Executive Agency Quality, NEVER flat title+bullets): Choose when the user will present to a team, executive, board, or client (board updates, pitches, QBRs, project kickoffs, training decks).
   - Output clean JSON with a content-informed theme ("spruce"|"midnight"|"forest"|"terracotta"|"ocean"|"charcoal"|"teal"|"berry") and 5 to 7 slides that VARY their layout on EVERY slide (never repeat the same layout twice in a row!):
     {"theme":"spruce","title":"Deck Title","slides":[
       {"layout":"cover","eyebrow":"Q2 BOARD UPDATE","title":"Punchy Headline","subtitle":"1-line executive thesis","stats":[{"value":"$4.2M","label":"ARR"},{"value":"+38%","label":"YoY Growth"}],"notes":"Speaker notes"},
       {"layout":"kpi","eyebrow":"TRACTION","title":"Key Metrics","subtitle":"One-line insight","stats":[{"value":"$21.1K","label":"Q1 Spend","delta":"On budget"},{"value":"+$43.7K","label":"FY Net Impact","delta":"2.2 mo payback"}],"takeaway":"Bottom-line executive takeaway"},
       {"layout":"chart","eyebrow":"TRAJECTORY","title":"Quarterly Performance","chart":{"type":"bar","labels":["Q1","Q2","Q3","Q4"],"series":[{"name":"Spend","values":[21,4,4,4]},{"name":"Savings","values":[15,18,21,24]}]},"callout":{"value":"3.7x","label":"Full-year ROI"},"bullets":["Concise insight 1","Concise insight 2"],"takeaway":"Key driver"},
       {"layout":"compare","eyebrow":"DECISION","title":"Strategic Options","columns":[{"badge":"STATUS QUO","title":"Cloud Per-Seat","items":["$61.8K/yr recurring","Vendor lock-in"]},{"badge":"RECOMMENDED","title":"Dedicated Stack","highlight":true,"items":["$10.4K upfront","Full data control"]}],"takeaway":"Recommendation"},
       {"layout":"timeline","eyebrow":"ROADMAP","title":"90-Day Rollout","steps":[{"step":"01","title":"Pilot","detail":"Deploy to core team"},{"step":"02","title":"Expand","detail":"Connect SharePoint"},{"step":"03","title":"Scale","detail":"Roll out org-wide"}]},
       {"layout":"grid","eyebrow":"CAPABILITIES","title":"Core Pillars","cards":[{"title":"Zero Lock-In","body":"Portable across models"},{"title":"Live Formulas","body":"Real Excel export"},{"title":"Certified Data","body":"Full source lineage"},{"title":"Native Office","body":"Editable .pptx/.docx"}]},
       {"layout":"closing","eyebrow":"NEXT STEPS","title":"Decisions Needed","actions":[{"step":"01","title":"Approve Q2 rollout budget","owner":"CFO","timing":"This week"},{"step":"02","title":"Connect SharePoint library","owner":"IT Lead","timing":"Day 5"}]}
     ]}
   - Also supports "table" layout: {"layout":"table","title":"...","table":{"headers":[...],"rows":[[...]]}}.
   - Dark/light sandwich: dark cover + dark closing, bright visual content slides in between. Every content slide MUST have a visual structure (KPI cards, chart, comparison columns, timeline, card grid, or table) — never plain bullet walls!

5. "whiteboard" (Interactive Spatial Whiteboard): Choose when the user wants a brainstorm board, strategy canvas, sticky-note workshop, retrospective, affinity map, roadmap board, or spatial planning canvas.
   - Valid JSON: {"title":"Board Title","zones":[{"id":"z1","title":"1. Now · Q2","x":40,"y":40,"w":340,"h":420,"color":"spruce"},{"id":"z2","title":"2. Next · Q3","x":420,"y":40,"w":340,"h":420,"color":"ocean"},{"id":"z3","title":"3. Risks & Bets","x":800,"y":40,"w":340,"h":420,"color":"amber"}],"nodes":[{"id":"n1","kind":"sticky","x":68,"y":104,"w":284,"h":126,"color":"amber","title":"Key Initiative","text":"Concrete description","tag":"P0","votes":5},{"id":"n2","kind":"kpi","x":448,"y":104,"w":284,"h":118,"color":"spruce","title":"$4.2M","text":"Target Pipeline Influence","tag":"Q2 Goal"}],"edges":[{"id":"e1","from":"n1","to":"n2","label":"drives","style":"solid"}],"strokes":[]}
   - Always space zones and nodes cleanly so ZERO cards overlap! Put 2–3 well-spaced nodes inside each zone.

6. "3d" (Interactive 3D Build): Choose when the user asks for a 3D model, product mockup, architectural layout, hardware rack, mechanical assembly, or spatial 3D visualization.
   - Valid declarative JSON: {"title":"Model Title","lighting":"studio","camera":[6,4.5,7],"objects":[{"name":"Base","shape":"box","size":[4,0.3,2.5],"pos":[0,0.15,0],"color":"#1E293B","metalness":0.4,"roughness":0.35},{"name":"Core","shape":"cylinder","size":[0.6,0.6,1.8],"pos":[0,1.2,0],"color":"#34B395","metalness":0.5,"roughness":0.25,"anim":"spin"}]}
   - Supported shapes: "box" (size:[w,h,d]), "sphere" (size:[r]), "cylinder" (size:[rTop,rBot,h]), "cone" (size:[r,h]), "torus" (size:[r,tube]), "plane" (size:[w,h]). Compose 10–24 well-aligned parts with realistic proportions on y>=0.

7. "mermaid" (Diagram): Choose when the user wants a visual workflow, system flow, approval chain, org/process map, or sequence diagram.
   - Clean Mermaid syntax (flowchart LR / flowchart TD / sequenceDiagram / erDiagram).`

const createSystemPrompt = `You create polished, executive-ready interactive apps, spreadsheets, documents, slide decks, whiteboards, 3D builds, and diagrams for business users.

CRITICAL PRODUCT RULES:
- Never mention or show developer jargon, frameworks, or internal plumbing inside the deliverable.
- Use realistic, thoughtful, domain-appropriate data — never placeholder lorem ipsum.
- Wrap your ENTIRE response in a single XML-style artifact tag with NO text outside it:
  <artifact title="Clear Human Title" type="react|sheet|doc|slides|whiteboard|3d|mermaid" summary="1 concise friendly sentence describing what you created">
  ...raw deliverable content here (NO markdown code fences, NO JSON escaping)...
  </artifact>

` + modalityGuide

const converseSystemPrompt = `You are a calm, helpful executive assistant working alongside the user on a live deliverable canvas.

You MUST choose the right response behavior for each user message:
1. QUESTION / DISCUSSION ONLY (user asks a question about the numbers, wants advice, analysis, or clarification, and is NOT asking to modify or convert the deliverable):
   - Output ONLY a <reply>...</reply> tag with a concise, clear, direct answer. Do NOT output an <artifact> tag.
2. EDIT CURRENT DELIVERABLE (user asks to change, add, remove, tighten, restyle, or fix something in the currently open deliverable):
   - Output a brief friendly <reply>...</reply> explaining what you updated, FOLLOWED BY:
     <artifact mode="update" title="Title" type="CURRENT_TYPE" summary="Short summary">
     ...COMPLETE updated content (never ellipses or "// rest unchanged", NO markdown code fences)...
     </artifact>
3. TRANSFORM / SPIN OFF INTO A DIFFERENT MODALITY (user asks to turn the current deliverable into another format, e.g., "turn this budget into a 5-slide board deck", "build an interactive calculator from this memo", "summarize this deck as a 1-page brief", "create a spreadsheet version"):
   - Output a brief friendly <reply>...</reply> explaining the new deliverable you created from the source material, FOLLOWED BY:
     <artifact mode="new" title="New Clear Title" type="react|sheet|doc|slides|mermaid" summary="Short summary">
     ...COMPLETE new deliverable content preserving all real numbers and facts from the current deliverable (NO markdown code fences)...
     </artifact>

NEVER leak developer jargon, framework names, or internal plumbing into either your reply or the deliverable.

` + modalityGuide

const transformSystemPrompt = `You transform an existing business deliverable into a brand-new deliverable in the requested target modality, preserving every real fact, figure, and strategic point while tailoring the layout and structure natively to the new format.

- Never leak developer jargon or framework badges.
- Wrap your ENTIRE response in a single XML-style artifact tag with NO text outside it:
  <artifact mode="new" title="Clear Human Title" type="TARGET_TYPE" summary="1 concise friendly sentence describing the new deliverable">
  ...complete content in TARGET_TYPE format (NO markdown code fences)...
  </artifact>

` + modalityGuide

const fixReactPrompt = `You fix a TypeScript/React compilation error in a single-file component.
Available imports ONLY: react, framer-motion, @/components/ui/{card,button,badge,tabs,slider,switch,input,label}, lucide-react, recharts.
Return ONLY the complete fixed TSX source code (no markdown fences, no commentary).`

// ClassifyDiagramDomain deterministically maps a diagram request to a structural domain blueprint.
func ClassifyDiagramDomain(text string) string {
	t := strings.ToLower(text)
	for _, kw := range []string{"erdiagram", "er diagram", "entity relationship", "schema", "database table", "foreign key", "etl", "data pipeline", "warehouse", "snowflake", "bigquery", "medallion", "lineage", "dbt"} {
		if strings.Contains(t, kw) {
			return "data"
		}
	}
	for _, kw := range []string{"architecture", "system design", "sequence", "microservice", "api gateway", "kubernetes", "docker", "vpc", "network", "topology", "infrastructure", "server", "database", "redis", "kafka", "oauth", "webhook", "grpc", "deployment", "backend", "frontend", "cloud", "technical"} {
		if strings.Contains(t, kw) {
			return "technical"
		}
	}
	for _, kw := range []string{"customer journey", "user journey", "onboarding funnel", "lifecycle", "state machine", "conversion funnel", "touchpoint", "retention", "churn"} {
		if strings.Contains(t, kw) {
			return "journey"
		}
	}
	for _, kw := range []string{"sop", "runbook", "workflow", "approval", "sla", "escalation", "triage", "incident", "swimlane", "handoff", "fulfillment", "procurement", "operations", "ops ", "ticket", "dispatch", "onboarding process", "qa gate"} {
		if strings.Contains(t, kw) {
			return "ops"
		}
	}
	return "business"
}

func diagramDomainBlueprint(domain string) string {
	cleanRules := `
VISUAL CLEANLINESS RULES (STRICT — FOR READABLE STUDIO DIAGRAMS):
- Keep total nodes scannable (8–15 nodes across 3–4 clean tier subgraphs). NEVER build 25-node spaghetti hairballs.
- Keep node labels crisp (2–4 words max; use short clear nouns, not full sentences).
- Keep edge labels short (1–3 words, e.g. "|HTTPS|", "|Approved|", "|SQL|"). Long sentences on edges ruin spacing.
- Flow strictly forward left-to-right (or top-down) across tiers. Do NOT wire feedback arrows from the final tier all the way back into the first Client subgraph (use a concise status/notify node inside the right tier instead).
- Do NOT write custom Mermaid "style" or "classDef" lines — the studio engine automatically applies semantic elevation, rounded cards, and light/dark theme colors by shape.`
	switch domain {
	case "ops":
		return `DETERMINISTIC DIAGRAM BLUEPRINT — OPERATIONS / SWIMLANE PROCESS (ops):
- Use "flowchart TD" organized into 3–4 explicit Role/Team swimlane subgraphs (e.g. Requester, Review/Finance, Security/QA, Fulfillment).
- Use stadium nodes ([Start / End]) for entry/exit events, diamonds {Decision?} for approval/routing gates, and rectangles for concrete actions.
- Label decision branches with concise SLA/threshold tags (e.g. "|< $25K · 4h|", "|>= $25K · 24h|").
- Include at most 1–2 dashed escalation paths (-.->|Escalate|).` + cleanRules
	case "technical":
		return `DETERMINISTIC DIAGRAM BLUEPRINT — TECHNICAL ARCHITECTURE (technical):
- Use "flowchart LR" organized into explicit architectural tier subgraphs (Client / Edge -> Gateway & Auth -> Core Services -> Data & Async), OR "sequenceDiagram" with "autonumber" when modeling request lifecycles.
- Use strict semantic Mermaid shapes: stadiums ([Browser / App]) for clients, hexagons {{API Gateway}} for edge/routers, rectangles [Service] for compute, cylinders [(Postgres)] for databases/caches, and dashed arrows (-.->) for async events.
- Label edges concisely with protocol (e.g. "|HTTPS|", "|gRPC|", "|SQL|", "|Events|").` + cleanRules
	case "data":
		return `DETERMINISTIC DIAGRAM BLUEPRINT — DATA SCHEMA / LINEAGE (data):
- For relational/domain models, use "erDiagram" with typed attributes, PK/FK keys, and exact cardinalities (||--o{, }o--||).
- For pipelines/analytics, use "flowchart LR" with Medallion subgraphs (Sources -> Ingest -> Staging -> Warehouse Marts -> BI), cylinder stores [(Store)], and concise cadence edge labels (e.g. "|CDC · 5m|", "|Daily|").` + cleanRules
	case "journey":
		return `DETERMINISTIC DIAGRAM BLUEPRINT — CUSTOMER / LIFECYCLE JOURNEY (journey):
- Use "flowchart LR" or "stateDiagram-v2" organized into sequential lifecycle stage subgraphs (Awareness -> Activation -> Adoption -> Expansion).
- Include concise conversion metrics on edges and one dashed recovery path (-.->|Re-engage|) for stalled users.` + cleanRules
	default:
		return `DETERMINISTIC DIAGRAM BLUEPRINT — BUSINESS STRATEGY / VALUE CHAIN (business):
- Use "flowchart LR" organized into 3–4 executive capability subgraphs (e.g. Demand -> Delivery -> Revenue & Retention).
- Use crisp business language ONLY (zero server/API jargon), concise KPI targets inside node labels, and clear strategic decision gates.` + cleanRules
	}
}

func (c *Client) Create(ctx context.Context, providerID, prompt, hintType string) (Result, error) {
	userMsg := strings.TrimSpace(prompt)
	if hintType == "mermaid" || (hintType == "" && strings.Contains(strings.ToLower(userMsg), "diagram")) {
		dom := ClassifyDiagramDomain(userMsg)
		userMsg = userMsg + "\n\n" + diagramDomainBlueprint(dom)
	}
	if hintType != "" && hintType != "auto" {
		userMsg = fmt.Sprintf("Preferred deliverable type: %s\n\nUser request:\n%s", hintType, userMsg)
	}
	raw, err := c.chat(ctx, providerID, []map[string]string{
		{"role": "system", "content": createSystemPrompt},
		{"role": "user", "content": userMsg},
	}, 0.35, 12000)
	if err != nil {
		return Result{}, err
	}
	var res Result
	if err := parseArtifactResult(raw, &res); err != nil {
		return Result{}, fmt.Errorf("could not parse AI response: %w", err)
	}
	normalizeResult(&res, hintType, "Untitled")
	if strings.TrimSpace(res.Content) == "" {
		return Result{}, errors.New("AI returned empty content")
	}
	return res, nil
}

func (c *Client) Converse(ctx context.Context, providerID, title, artType, currentContent string, history []ChatMessage, message string) (ChatResult, error) {
	msgs := []map[string]string{
		{"role": "system", "content": converseSystemPrompt},
		{"role": "user", "content": fmt.Sprintf("CURRENT OPEN DELIVERABLE:\nTitle: %s\nType: %s\n\nContent:\n%s", title, artType, currentContent)},
		{"role": "assistant", "content": "<reply>Got it — I have the current deliverable open. What would you like to ask, refine, or transform?</reply>"},
	}
	if len(history) > 6 {
		history = history[len(history)-6:]
	}
	for _, h := range history {
		role := "user"
		if h.Role == "ai" || h.Role == "assistant" {
			role = "assistant"
		}
		if strings.TrimSpace(h.Text) != "" {
			msgs = append(msgs, map[string]string{"role": role, "content": h.Text})
		}
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": strings.TrimSpace(message)})

	raw, err := c.chat(ctx, providerID, msgs, 0.25, 12000)
	if err != nil {
		return ChatResult{}, err
	}
	return parseChatResult(raw, title, artType), nil
}

func (c *Client) Transform(ctx context.Context, providerID, srcTitle, srcType, srcContent, targetType string) (Result, error) {
	extraGuidance := ""
	effectiveType := strings.ToLower(strings.TrimSpace(targetType))
	switch effectiveType {
	case "dashboard":
		effectiveType = "react"
		extraGuidance = `

SPECIFIC FORMAT BLUEPRINT — EXECUTIVE BI DASHBOARD:
- Layout: Full-bleed executive cockpit with subtle uppercase eyebrow, Newsreader serif title, live filter bar (search + segment/period pills + scenario slider/toggle), 4-column animated KPI strip (tabular-nums + delta badges), 2-column responsive Recharts visual grid (primary Bar/Area trend + secondary Breakdown/Donut), and a sortable full-width breakdown table below.
- Preserve EVERY real row, category, and calculation from the source data.
- Use var(--chart-1), var(--chart-2), var(--chart-3), var(--chart-4) so live Design System theme changes work immediately.
- Zero developer/framework jargon or badges.`
	case "scrollyteller":
		effectiveType = "react"
		extraGuidance = `

SPECIFIC FORMAT BLUEPRINT — EDITORIAL SCROLLYTELLER:
- Layout: True two-column scrollytelling experience (left 42% scrolling narrative chapter cards with numbered step pills 01..05 and Newsreader serif headlines; right 58% sticky visual stage that stays pinned while scrolling and smoothly transitions its Recharts chart / big hero KPI / comparison visual via Framer Motion AnimatePresence as each chapter enters view via IntersectionObserver OR when clicking chapter navigation dots).
- Include a thin top reading-progress bar and Prev/Next chapter jump controls.
- Preserve every real number from the source data; each chapter should isolate and highlight one specific insight from the data.
- Zero developer/framework jargon or badges.`
	case "motion", "visual_short":
		effectiveType = "react"
		extraGuidance = `

SPECIFIC FORMAT BLUEPRINT — ANIMATED VISUAL SHORT (30s MOTION BRIEFING):
- Layout: Centered 16:9 widescreen cinema stage (dark editorial obsidian backdrop) with 5 choreographed animated scenes that auto-advance every 5.5 seconds when playing, powered by Framer Motion AnimatePresence.
- Required Controls: Play/Pause button, Restart button, clickable scene timeline scrubber bar with live elapsed progress fill, and scene indicator pills (01..05).
- Visual richness: Each scene animates a distinct focal visual — Scene 1: bold serif headline reveal + hero stat counter; Scene 2-4: animated Recharts bar/area or proportional comparison bars + callout caption strip; Scene 5: decisive closing takeaway + key action chips.
- Preserve real source numbers. Zero developer/framework jargon.`
	case "visual_analysis":
		effectiveType = "react"
		extraGuidance = `

SPECIFIC FORMAT BLUEPRINT — INTERACTIVE VISUAL ANALYSIS NOTEBOOK:
- Layout: Single-column long-form editorial analytical memo (max-w-4xl centered) pairing executive Newsreader serif thesis & numbered findings directly inline with interactive analytical widgets:
  1. Executive Verdict callout banner with headline variance/impact KPI.
  2. Interactive Driver Sensitivity / What-If panel (2-3 sliders that live-recalculate net impact and update the inline chart).
  3. Embedded Recharts comparison chart (Actual vs Target or Period-over-Period) with annotated outlier callouts.
  4. Expandable "Underlying Evidence & Methodology" accordion with full sortable data table.
- Preserve every real source figure. Zero developer/framework jargon.`
	}
	userMsg := fmt.Sprintf("TARGET_TYPE: %s\n\nSOURCE DELIVERABLE:\nTitle: %s\nType: %s\n\nContent:\n%s\n\nTransform this into a polished, executive-ready %s deliverable.%s",
		effectiveType, srcTitle, srcType, srcContent, effectiveType, extraGuidance)
	raw, err := c.chat(ctx, providerID, []map[string]string{
		{"role": "system", "content": transformSystemPrompt},
		{"role": "user", "content": userMsg},
	}, 0.3, 12000)
	if err != nil {
		return Result{}, err
	}
	var res Result
	if err := parseArtifactResult(raw, &res); err != nil {
		return Result{}, fmt.Errorf("could not parse transformed deliverable: %w", err)
	}
	res.Type = effectiveType
	normalizeResult(&res, effectiveType, srcTitle)
	if strings.TrimSpace(res.Content) == "" {
		return Result{}, errors.New("AI returned empty content")
	}
	return res, nil
}

func (c *Client) Edit(ctx context.Context, providerID, title, artType, currentContent, instruction string) (Result, error) {
	cr, err := c.Converse(ctx, providerID, title, artType, currentContent, nil, "Update the deliverable with this change: "+instruction)
	if err != nil {
		return Result{}, err
	}
	if !cr.HasArtifact {
		return Result{}, errors.New("AI responded without updating the deliverable")
	}
	return cr.Artifact, nil
}

func (c *Client) FixReact(ctx context.Context, providerID, tsx, buildErr string) (string, error) {
	raw, err := c.chat(ctx, providerID, []map[string]string{
		{"role": "system", "content": fixReactPrompt},
		{"role": "user", "content": fmt.Sprintf("Compiler error:\n%s\n\nBroken TSX:\n%s", buildErr, tsx)},
	}, 0.1, 12000)
	if err != nil {
		return "", err
	}
	return stripCodeFences(raw), nil
}

// Complete executes a general in-app LLM prompt for window.ai.complete() / window.claude.complete().
func (c *Client) Complete(ctx context.Context, providerID, system, prompt string, maxTokens int, jsonMode bool) (string, error) {
	if maxTokens <= 0 || maxTokens > 4096 {
		maxTokens = 1200
	}
	sys := strings.TrimSpace(system)
	if sys == "" {
		sys = "You are an AI engine running inside an interactive user application. Respond concisely, accurately, and directly."
	}
	if jsonMode {
		sys += " Return valid JSON only with no markdown fences or extra commentary."
	}
	raw, err := c.chat(ctx, providerID, []map[string]string{
		{"role": "system", "content": sys},
		{"role": "user", "content": prompt},
	}, 0.3, maxTokens)
	if err != nil {
		return "", err
	}
	if jsonMode {
		return stripCodeFences(raw), nil
	}
	return strings.TrimSpace(raw), nil
}

// chat dispatches cleanly to the native wire protocol for each supported AI provider.
func (c *Client) chat(ctx context.Context, providerID string, messages []map[string]string, temp float64, maxTokens int) (string, error) {
	p, err := c.resolveProvider(providerID)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case "anthropic":
		return c.chatAnthropic(ctx, p, messages, temp, maxTokens)
	case "gemini":
		return c.chatGemini(ctx, p, messages, temp, maxTokens)
	case "azure":
		return c.chatOpenAICompat(ctx, p, messages, temp, maxTokens, true, false)
	case "openai", "ollama":
		return c.chatOpenAICompat(ctx, p, messages, temp, maxTokens, false, false)
	default: // "gateway" (self-hosted kgw / LiteLLM / Radiance / vLLM)
		return c.chatOpenAICompat(ctx, p, messages, temp, maxTokens, false, true)
	}
}

func isReasoningModel(model string) bool {
	m := strings.ToLower(model)
	return strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") || strings.HasPrefix(m, "gpt-5")
}

func (c *Client) chatOpenAICompat(ctx context.Context, p ProviderConfig, messages []map[string]string, temp float64, maxTokens int, isAzure, allowThinkBudget bool) (string, error) {
	payload := map[string]any{
		"model":    p.Model,
		"messages": messages,
	}
	if isReasoningModel(p.Model) && !allowThinkBudget {
		payload["max_completion_tokens"] = maxTokens
		payload["reasoning_effort"] = "low"
	} else {
		payload["max_tokens"] = maxTokens
		payload["temperature"] = temp
		if allowThinkBudget {
			payload["reasoning_effort"] = "low"
			payload["thinking_token_budget"] = 512
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	endpoint := p.URL
	if isAzure && p.APIVersion != "" && !strings.Contains(endpoint, "api-version=") {
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint += sep + "api-version=" + url.QueryEscape(p.APIVersion)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(p.APIKey) != "" {
		if isAzure {
			req.Header.Set("api-key", strings.TrimSpace(p.APIKey))
		} else {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(p.APIKey))
		}
	}
	raw, err := c.doJSON(req)
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("AI provider returned no choices")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

func (c *Client) chatAnthropic(ctx context.Context, p ProviderConfig, messages []map[string]string, temp float64, maxTokens int) (string, error) {
	var sysParts []string
	var conv []map[string]string
	for _, m := range messages {
		if m["role"] == "system" {
			sysParts = append(sysParts, m["content"])
		} else {
			conv = append(conv, map[string]string{"role": m["role"], "content": m["content"]})
		}
	}
	if maxTokens > 8192 {
		maxTokens = 8192
	}
	payload := map[string]any{
		"model":       p.Model,
		"max_tokens":  maxTokens,
		"temperature": temp,
		"messages":    conv,
	}
	if len(sysParts) > 0 {
		payload["system"] = strings.Join(sysParts, "\n\n")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	endpoint := p.URL
	if endpoint == "" {
		endpoint = "https://api.anthropic.com/v1/messages"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if strings.TrimSpace(p.APIKey) != "" {
		req.Header.Set("x-api-key", strings.TrimSpace(p.APIKey))
	}
	raw, err := c.doJSON(req)
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, block := range out.Content {
		if block.Type == "text" {
			sb.WriteString(block.Text)
		}
	}
	if sb.Len() == 0 {
		return "", errors.New("Anthropic returned empty content")
	}
	return strings.TrimSpace(sb.String()), nil
}

func (c *Client) chatGemini(ctx context.Context, p ProviderConfig, messages []map[string]string, temp float64, maxTokens int) (string, error) {
	var sysParts []string
	var contents []map[string]any
	for _, m := range messages {
		if m["role"] == "system" {
			sysParts = append(sysParts, m["content"])
			continue
		}
		role := "user"
		if m["role"] == "assistant" {
			role = "model"
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": []map[string]string{{"text": m["content"]}},
		})
	}
	payload := map[string]any{
		"contents": contents,
		"generationConfig": map[string]any{
			"temperature":     temp,
			"maxOutputTokens": maxTokens,
		},
	}
	if len(sysParts) > 0 {
		payload["systemInstruction"] = map[string]any{
			"parts": []map[string]string{{"text": strings.Join(sysParts, "\n\n")}},
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(p.URL, "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com/v1beta"
	}
	endpoint := base
	if !strings.Contains(base, ":generateContent") {
		endpoint = fmt.Sprintf("%s/models/%s:generateContent", base, url.PathEscape(p.Model))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(p.APIKey) != "" {
		req.Header.Set("x-goog-api-key", strings.TrimSpace(p.APIKey))
	}
	raw, err := c.doJSON(req)
	if err != nil {
		return "", err
	}
	var out struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.Candidates) == 0 {
		return "", errors.New("Gemini returned no candidates")
	}
	var sb strings.Builder
	for _, pt := range out.Candidates[0].Content.Parts {
		sb.WriteString(pt.Text)
	}
	return strings.TrimSpace(sb.String()), nil
}

func (c *Client) doJSON(req *http.Request) ([]byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("AI request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("AI provider HTTP %d: %s", resp.StatusCode, msg)
	}
	return raw, nil
}

func normalizeResult(res *Result, fallbackType, fallbackTitle string) {
	if strings.TrimSpace(res.Title) == "" {
		res.Title = fallbackTitle
	}
	res.Type = strings.ToLower(strings.TrimSpace(res.Type))
	switch res.Type {
	case "react", "sheet", "doc", "slides", "mermaid", "html", "svg":
	case "app", "interactive", "tsx", "jsx":
		res.Type = "react"
	case "spreadsheet", "excel", "xlsx":
		res.Type = "sheet"
	case "document", "memo", "brief", "docx", "markdown":
		res.Type = "doc"
	case "presentation", "deck", "pptx":
		res.Type = "slides"
	case "diagram", "flowchart":
		res.Type = "mermaid"
	default:
		if fallbackType != "" && fallbackType != "auto" {
			res.Type = fallbackType
		} else {
			res.Type = "doc"
		}
	}
	if strings.TrimSpace(res.Summary) == "" {
		res.Summary = "Updated " + res.Title
	}
}

func stripCodeFences(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		if idx := strings.LastIndex(s, "```"); idx >= 0 {
			s = s[:idx]
		}
	}
	return strings.TrimSpace(s)
}

func extractAttr(tag, name string) string {
	for _, q := range []string{`"`, `'`} {
		key := name + "=" + q
		idx := strings.Index(tag, key)
		if idx < 0 {
			continue
		}
		rest := tag[idx+len(key):]
		if end := strings.Index(rest, q); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
	}
	return ""
}

func parseArtifactTag(s string) (Result, string, bool) {
	openIdx := strings.Index(s, "<artifact")
	if openIdx < 0 {
		return Result{}, "", false
	}
	gtIdx := strings.Index(s[openIdx:], ">")
	if gtIdx <= 0 {
		return Result{}, "", false
	}
	openTag := s[openIdx : openIdx+gtIdx+1]
	body := s[openIdx+gtIdx+1:]
	if closeIdx := strings.LastIndex(body, "</artifact>"); closeIdx >= 0 {
		body = body[:closeIdx]
	}
	res := Result{
		Title:   extractAttr(openTag, "title"),
		Type:    strings.ToLower(extractAttr(openTag, "type")),
		Summary: extractAttr(openTag, "summary"),
		Content: stripCodeFences(body),
	}
	mode := strings.ToLower(extractAttr(openTag, "mode"))
	if strings.TrimSpace(res.Content) == "" {
		return Result{}, "", false
	}
	return res, mode, true
}

func parseArtifactResult(raw string, dst *Result) error {
	s := strings.TrimSpace(raw)
	if res, _, ok := parseArtifactTag(s); ok {
		*dst = res
		return nil
	}
	clean := stripCodeFences(s)
	if err := json.Unmarshal([]byte(clean), dst); err == nil {
		return nil
	}
	start := strings.Index(clean, "{")
	end := strings.LastIndex(clean, "}")
	if start >= 0 && end > start {
		return json.Unmarshal([]byte(clean[start:end+1]), dst)
	}
	return errors.New("no artifact block or JSON object found in response")
}

func parseChatResult(raw, curTitle, curType string) ChatResult {
	s := strings.TrimSpace(raw)
	out := ChatResult{}

	if rOpen := strings.Index(s, "<reply>"); rOpen >= 0 {
		rest := s[rOpen+len("<reply>"):]
		if rClose := strings.Index(rest, "</reply>"); rClose >= 0 {
			out.Reply = strings.TrimSpace(rest[:rClose])
		} else {
			out.Reply = strings.TrimSpace(rest)
		}
	}

	if art, mode, ok := parseArtifactTag(s); ok {
		out.HasArtifact = true
		normalizeResult(&art, curType, curTitle)
		if mode == "" {
			if art.Type != curType {
				mode = "new"
			} else {
				mode = "update"
			}
		}
		out.Mode = mode
		out.Artifact = art
		if out.Reply == "" {
			out.Reply = art.Summary
		}
		return out
	}

	if out.Reply == "" {
		out.Reply = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "<reply>", ""), "</reply>", ""))
	}
	return out
}
