package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	UIExtensionID   = "io.modelcontextprotocol/ui"
	UIMimeType      = "text/html;profile=mcp-app"
	CanvasResourceURI = "ui://chartes/canvas"
)

type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ToolResult carries both text fallback (for text-only hosts) and structuredContent
// (for SEP-1865 MCP Apps UI views).
type ToolResult struct {
	Text       string
	Structured map[string]any
	Meta       map[string]any
	IsError    bool
}

// ToolExecutor runs one named MCP tool with decoded JSON arguments.
type ToolExecutor func(ctx context.Context, name string, args map[string]any) ToolResult

// ResourceContent represents one entry in MCP resources/read.
type ResourceContent struct {
	URI      string         `json:"uri"`
	MimeType string         `json:"mimeType"`
	Text     string         `json:"text,omitempty"`
	Blob     string         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// ResourceProvider exposes MCP resources (including ui:// MCP Apps views).
type ResourceProvider interface {
	ListResources(ctx context.Context) []map[string]any
	ListResourceTemplates(ctx context.Context) []map[string]any
	ReadResource(ctx context.Context, uri string) ([]ResourceContent, error)
}

func uiToolMeta(visibility ...string) map[string]any {
	if len(visibility) == 0 {
		visibility = []string{"model", "app"}
	}
	return map[string]any{
		"ui": map[string]any{
			"resourceUri": CanvasResourceURI,
			"visibility":  visibility,
		},
		// Backwards-compatible flat alias for older MCP-UI / pre-GA hosts.
		"ui/resourceUri": CanvasResourceURI,
	}
}

func ToolDefs() []map[string]any {
	return []map[string]any{
		{
			"name":        "artifact_create",
			"description": "Create an interactive live deliverable (react with Tailwind+shadcn/ui+Lucide+Recharts+Framer Motion, html, svg, mermaid, doc, sheet with Excel formulas, or editorial agency-grade slides) and render it inline via MCP Apps (ui://) plus live browser/embed/Office export URLs. React apps support `window.storage` (personal or `{shared:true}`), `window.ai.complete()`, multi-file `files` (components, optional `package.json` extra npm deps, and optional `server.mjs` backend with persistent SQLite/KV callable via `window.backend.fetch()`).",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string", "description": "Optional URL slug (auto-generated from title if omitted)"},
					"title":       map[string]any{"type": "string", "description": "Human title shown in the artifact header"},
					"space":       map[string]any{"type": "string", "description": "Optional Space ID or name (e.g. 'Finance', 'Engineering'). Automatically resolves to the matching Space and sets folder scope."},
					"folder":      map[string]any{"type": "string", "description": "Optional folder or Space name (e.g. 'Finance', 'Client Proposals')"},
					"type":         map[string]any{"type": "string", "enum": []string{"react", "html", "svg", "mermaid", "doc", "sheet", "slides", "whiteboard", "3d"}, "description": "Artifact renderer type"},
					"diagram_kind": map[string]any{"type": "string", "enum": []string{"business", "ops", "technical", "data", "journey"}, "description": "Required for type='mermaid' — deterministically selects diagram domain palette, curve geometry, and visual hierarchy: 'business' (org/GTM/strategy/value chain), 'ops' (SOP swimlanes/approvals/runbooks), 'technical' (system architecture/sequence/network), 'data' (ER schema/ETL lineage), 'journey' (customer/state lifecycle)."},
					"content":     map[string]any{"type": "string", "description": "Main source content: App.tsx for react, HTML for html, SVG for svg, Mermaid syntax for mermaid, Markdown for doc, JSON {sheets:[{name,columns,rows}]} for sheet, structured JSON {theme,slides:[...]} for slides, JSON {title,zones,nodes,edges,strokes} for whiteboard, or declarative Three.js JSON {title,lighting:'studio'|'sunset'|'blueprint',camera:[x,y,z],objects:[{name,shape:'box'|'sphere'|'cylinder'|'cone'|'torus'|'plane',size:[...],pos:[x,y,z],rot:[x,y,z],color:'#hex',metalness,roughness,opacity,emissive,anim:'spin'|'float'|'pulse'}]} for 3d"},
					"files":       map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Optional multi-file map for react apps (e.g. {'components/Metric.tsx': '...', 'package.json': '{\"dependencies\":{...}}', 'server.mjs': 'export default async function handler(req, { db, kv }) {...}'})"},
					"description": map[string]any{"type": "string"},
					"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"author":      map[string]any{"type": "string", "description": "Agent or client name (default 'agent')"},
					"summary":     map[string]any{"type": "string", "description": "Short version summary"},
				},
				"required": []string{"title", "type", "content"},
			},
		},
		{
			"name":        "artifact_update",
			"description": "Publish a new version (vN+1) of an existing artifact. Recompiles single-file or multi-file React bundles (with up to 3 auto-heal passes) and live-reloads every open MCP App and browser tab.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string", "description": "Artifact ID"},
					"content": map[string]any{"type": "string", "description": "Full updated main content for the new version"},
					"files":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Optional updated multi-file map (components, package.json, server.mjs)"},
					"title":   map[string]any{"type": "string"},
					"space":   map[string]any{"type": "string", "description": "Optional Space ID or name to move the artifact into"},
					"folder":  map[string]any{"type": "string", "description": "Optional folder/Space name override"},
					"author":  map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string", "description": "What changed in this version"},
				},
				"required": []string{"id", "content"},
			},
		},
		{
			"name":        "artifact_get",
			"description": "Read and display an artifact's current (or specified) version interactively in the MCP App canvas, along with version history and open human review comments.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"version": map[string]any{"type": "integer", "description": "Optional specific version number (defaults to latest)"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_list",
			"description": "List all artifacts on the canvas with an interactive MCP App gallery picker.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type": map[string]any{"type": "string", "description": "Optional type filter (react|html|svg|mermaid|doc|sheet|slides|whiteboard|3d)"},
				},
			},
		},
		{
			"name":        "artifact_search",
			"description": "Search artifacts in the workspace by keyword across titles, IDs, descriptions, tags, and content so you can quickly find and resume any deliverable.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query (e.g. 'Q1 budget', 'ROI', 'onboarding')"},
					"type":  map[string]any{"type": "string", "description": "Optional type filter (react|html|svg|mermaid|doc|sheet|slides|whiteboard)"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "artifact_diff",
			"description": "Get a unified line-by-line diff between two versions of an artifact (ideal for inspecting human inline edits).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":   map[string]any{"type": "string"},
					"from": map[string]any{"type": "integer", "description": "Base version number (default current-1)"},
					"to":   map[string]any{"type": "integer", "description": "Target version number (default current)"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_comments",
			"description": "List, add (optionally pinned to x/y or quote/anchor), reply, resolve, reopen, delete, or clear resolved review comments on an artifact.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":         map[string]any{"type": "string"},
					"action":     map[string]any{"type": "string", "enum": []string{"list", "add", "reply", "resolve", "reopen", "delete", "clear_resolved"}, "description": "Default 'list'"},
					"comment_id": map[string]any{"type": "string", "description": "Required for reply/resolve/reopen/delete"},
					"text":       map[string]any{"type": "string", "description": "Required for add/reply"},
					"anchor":     map[string]any{"type": "string"},
					"quote":      map[string]any{"type": "string"},
					"author":     map[string]any{"type": "string"},
					"x":          map[string]any{"type": "number"},
					"y":          map[string]any{"type": "number"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_revert",
			"description": "Revert an artifact to an earlier version (recorded cleanly as a new version vN+1).",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"version": map[string]any{"type": "integer"},
					"author":  map[string]any{"type": "string"},
				},
				"required": []string{"id", "version"},
			},
		},
		{
			"name":        "artifact_export",
			"description": "Compile and export an artifact to polished Office formats (.xlsx with live formulas, .docx via docx-js, .pptx via pptxgenjs + themes, .html bundle, .svg) or sync directly to OneDrive, SharePoint, Google Drive, Dropbox, AWS S3 (or R2/MinIO), or Google Cloud Storage (GCS).",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"format":         map[string]any{"type": "string", "description": "xlsx, docx, pptx, html, svg, tsx, md (defaults based on artifact type)"},
					"target":         map[string]any{"type": "string", "enum": []string{"url", "local_mirror", "onedrive", "sharepoint", "gdrive", "dropbox", "s3", "gcs"}, "description": "Default 'url'"},
					"drive_id":       map[string]any{"type": "string", "description": "Optional SharePoint drive ID override"},
					"folder":         map[string]any{"type": "string", "description": "Optional OneDrive/SharePoint folder path or Google Drive folder ID"},
					"convert_native": map[string]any{"type": "boolean", "description": "For Google Drive: convert .xlsx/.docx/.pptx to native Google Sheets/Docs/Slides"},
				},
				"required": []string{"id"},
			},
		},
		// App-only tools (visibility: ["app"]) callable from the MCP App iframe for
		// persistent window.storage, lazy bundle loading, and inline co-editing without cluttering model tool lists.
		{
			"name":        "artifact_get_bundle",
			"description": "Fetch compiled standalone HTML bundle for rendering an interactive React app inside the MCP App iframe.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"version": map[string]any{"type": "integer"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_storage_get",
			"description": "Read a persistent window.storage key for an artifact.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":  map[string]any{"type": "string"},
					"key": map[string]any{"type": "string"},
				},
				"required": []string{"id", "key"},
			},
		},
		{
			"name":        "artifact_storage_set",
			"description": "Persist a window.storage key/value for an artifact.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":    map[string]any{"type": "string"},
					"key":   map[string]any{"type": "string"},
					"value": map[string]any{"type": "string"},
				},
				"required": []string{"id", "key", "value"},
			},
		},
		{
			"name":        "artifact_storage_delete",
			"description": "Delete a window.storage key for an artifact.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":  map[string]any{"type": "string"},
					"key": map[string]any{"type": "string"},
				},
				"required": []string{"id", "key"},
			},
		},
		{
			"name":        "artifact_storage_list",
			"description": "List window.storage keys for an artifact.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":     map[string]any{"type": "string"},
					"prefix": map[string]any{"type": "string"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_save_edit",
			"description": "Persist a human inline edit from the interactive MCP App view as a new version.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string"},
				},
				"required": []string{"id", "content"},
			},
		},
		{
			"name":        "artifact_set_properties",
			"description": "Persist visual style properties (preset, chart_palette, page_color, font, corners, text_size) from the MCP App Properties panel.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":            map[string]any{"type": "string"},
					"preset":        map[string]any{"type": "string"},
					"chart_palette": map[string]any{"type": "string"},
					"page_color":    map[string]any{"type": "string"},
					"font":          map[string]any{"type": "string"},
					"corners":       map[string]any{"type": "integer"},
					"text_size":     map[string]any{"type": "integer"},
					"doc_layout":    map[string]any{"type": "string", "enum": []string{"brief", "wiki", "sop"}},
					"diagram_kind":  map[string]any{"type": "string", "enum": []string{"auto", "business", "ops", "technical", "data", "journey"}},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_set_sources",
			"description": "Attach or update connected sources, source files, and derived calculation tables shown in the Sources & Calculations panel.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"sources":      map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"calculations": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_certify",
			"description": "Mark an artifact version as checked and correct (certified) with an optional audit note.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":      map[string]any{"type": "string"},
					"version": map[string]any{"type": "integer"},
					"note":    map[string]any{"type": "string"},
					"by":      map[string]any{"type": "string"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_transform",
			"description": "Transform an existing artifact into a new format draft (dashboard, scrollyteller, visual_short, visual_analysis, sheet, doc, slides) directly on the server.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"target_type": map[string]any{"type": "string"},
				},
				"required": []string{"id", "target_type"},
			},
		},
		{
			"name":        "artifact_set_refresh",
			"description": "Configure how a living artifact stays up to date: manual, on_source_change (auto-refreshes whenever linked spreadsheets/files change), hourly, daily, or weekly, plus optional auto_publish to local_mirror/onedrive/sharepoint/gdrive/dropbox/s3/gcs.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"mode":         map[string]any{"type": "string", "enum": []string{"manual", "on_source_change", "hourly", "daily", "weekly"}},
					"prompt":       map[string]any{"type": "string", "description": "Optional instruction for periodic refreshes"},
					"auto_publish": map[string]any{"type": "string", "enum": []string{"", "local_mirror", "onedrive", "sharepoint", "gdrive", "dropbox", "s3", "gcs"}},
					"auto_folder":  map[string]any{"type": "string"},
				},
				"required": []string{"id", "mode"},
			},
		},
		{
			"name":        "artifact_refresh",
			"description": "Trigger an immediate refresh of a stale or scheduled living artifact from its linked sources, creating vN+1 and clearing staleness.",
			"_meta":       uiToolMeta("model", "app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "artifact_ai_complete",
			"description": "App-only in-app AI runtime bridge for window.ai.complete() / window.claude.complete() inside rendered interactive apps.",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":         map[string]any{"type": "string"},
					"prompt":     map[string]any{"type": "string"},
					"system":     map[string]any{"type": "string"},
					"max_tokens": map[string]any{"type": "integer"},
					"provider":   map[string]any{"type": "string"},
					"json":       map[string]any{"type": "boolean"},
				},
				"required": []string{"id", "prompt"},
			},
		},
		{
			"name":        "artifact_backend_call",
			"description": "App-only full-stack backend bridge invoking an app's sandboxed server.mjs handler (with persistent SQLite/KV database).",
			"_meta":       uiToolMeta("app"),
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":     map[string]any{"type": "string"},
					"path":   map[string]any{"type": "string"},
					"method": map[string]any{"type": "string"},
					"body":   map[string]any{},
				},
				"required": []string{"id", "path"},
			},
		},
		{
			"name":        "connector_list",
			"description": "List configured live Data Connectors (SQLite, Postgres, REST / CRM APIs such as HubSpot, Stripe, GitHub).",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "connector_query",
			"description": "Run a read-only SQL SELECT or REST GET query against a configured live Data Connector and optionally attach the resulting table to an artifact's Sources & Calculations.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"connector_id": map[string]any{"type": "string", "description": "Connector ID from connector_list"},
					"query":        map[string]any{"type": "string", "description": "Read-only SQL SELECT statement or REST path (e.g. '/v1/deals')"},
					"artifact_id":  map[string]any{"type": "string", "description": "Optional artifact ID to attach this live calculation preview to"},
					"calc_name":    map[string]any{"type": "string", "description": "Optional calculation label when attaching to artifact Sources"},
				},
				"required": []string{"connector_id", "query"},
			},
		},
		{
			"name":        "org_explore",
			"description": "Explore the company's permission-scoped catalog of certified deliverables, department spaces, data sources, and stale items. Always respects the caller's Microsoft Entra ID / Google Workspace group ACLs.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":          map[string]any{"type": "string", "description": "Optional keyword search across titles, descriptions, tags, and sources"},
					"space":          map[string]any{"type": "string", "description": "Optional department/client space ID or name"},
					"type":           map[string]any{"type": "string", "description": "Optional artifact type filter (react, slides, doc, sheet, whiteboard, mermaid, 3d)"},
					"source":         map[string]any{"type": "string", "description": "Optional data source name filter"},
					"certified_only": map[string]any{"type": "boolean", "description": "When true, return only officially Certified deliverables"},
					"stale_only":     map[string]any{"type": "boolean", "description": "When true, return deliverables needing refresh after upstream changes"},
				},
			},
		},
		{
			"name":        "org_context_pack",
			"description": "Fetch a vendor-agnostic, permission-scoped Company Context Pack (active Brand Kit colors/fonts/voice + top matching Certified deliverables + upstream sources) before creating or editing company deliverables.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Topic, department, or task description"},
					"space": map[string]any{"type": "string", "description": "Optional target Space ID or name"},
					"limit": map[string]any{"type": "integer", "description": "Max deliverables to include (default 8)"},
				},
			},
		},
		{
			"name":        "artifact_lineage",
			"description": "Inspect the Business Context Graph around an artifact: upstream sources, downstream dependents, and full transitive impact radius if this deliverable changes.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "Artifact ID"},
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "brand_kit_get",
			"description": "Read the active Organization (or Space-specific) Brand Kit: company name, logo, hex palette, chart colors, fonts, footer, and AI voice guidelines.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"space": map[string]any{"type": "string", "description": "Optional Space ID or name to resolve a client/department brand override"},
				},
			},
		},
		{
			"name":        "brand_kit_set",
			"description": "Update the Organization Brand Kit (colors, fonts, logo, confidential footer, and AI voice). Cascades automatically into Slides, Docs, React apps, and Office (.pptx/.docx/.xlsx) exports.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"company_name":  map[string]any{"type": "string"},
					"tagline":       map[string]any{"type": "string"},
					"logo_data_url": map[string]any{"type": "string"},
					"primary":       map[string]any{"type": "string", "description": "Primary hex color e.g. #1E6F5C"},
					"secondary":     map[string]any{"type": "string", "description": "Dark/secondary hex color e.g. #132A24"},
					"accent":        map[string]any{"type": "string", "description": "Accent hex color e.g. #34B395"},
					"chart_colors":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"heading_font":  map[string]any{"type": "string"},
					"body_font":     map[string]any{"type": "string"},
					"footer":        map[string]any{"type": "string"},
					"voice":         map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "brand_kit_extract",
			"description": "Auto-extract a company's Brand Kit (name, logo, hex palette, chart colors, fonts, footer) directly from a public website URL. Set apply=true to save immediately.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":   map[string]any{"type": "string", "description": "Company website URL (e.g. https://stripe.com)"},
					"apply": map[string]any{"type": "boolean", "description": "When true, immediately save the extracted Brand Kit as the organization default"},
				},
				"required": []string{"url"},
			},
		},
		{
			"name":        "space_list",
			"description": "List all Department/Client Spaces the caller is authorized to access, including their Entra/Google group ACLs and SharePoint/Google Drive bindings.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "space_upsert",
			"description": "Create or update a Department or Client Space with visibility ('org'|'restricted'|'private'), Microsoft Entra / Google Workspace allowed_groups, and SharePoint / OneDrive / Google Drive binding.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":             map[string]any{"type": "string"},
					"name":           map[string]any{"type": "string"},
					"description":    map[string]any{"type": "string"},
					"color":          map[string]any{"type": "string"},
					"visibility":     map[string]any{"type": "string", "enum": []string{"org", "restricted", "private"}},
					"allowed_groups": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"allowed_users":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"drive_provider": map[string]any{"type": "string", "enum": []string{"", "sharepoint", "onedrive", "gdrive", "local_mirror"}},
					"drive_id":       map[string]any{"type": "string"},
					"drive_folder":   map[string]any{"type": "string"},
				},
				"required": []string{"name"},
			},
		},
	}
}

var (
	// PromptSkills expose built-in MCP Prompts (prompts/list + prompts/get) so any
	// connected MCP host (Claude Desktop/Code, Cursor, Goose, LibreChat) gets
	// ready-to-use slash-command workflows without installing anything extra.
	PromptSkills = []map[string]any{
		{
			"name":        "build_executive_dashboard",
			"description": "Create an interactive, animated Executive BI Dashboard (framer-motion + Recharts) with KPI cards, filters, and drill-down charts.",
			"arguments": []map[string]any{
				{"name": "topic", "description": "Metrics, dataset, or department dashboard to visualize", "required": true},
			},
		},
		{
			"name":        "build_motion_explainer",
			"description": "Create an animated step-by-step interactive visual explainer or simulation using framer-motion and animated SVG.",
			"arguments": []map[string]any{
				{"name": "concept", "description": "Process, system, or product concept to animate and explain", "required": true},
			},
		},
		{
			"name":        "build_interactive_app",
			"description": "Create an interactive calculator, dashboard, tracker, or planner in the portable workspace.",
			"arguments": []map[string]any{
				{"name": "goal", "description": "What the app should help the user model, track, or explore", "required": true},
			},
		},
		{
			"name":        "build_financial_model",
			"description": "Create a live Excel formula spreadsheet (.xlsx) with real formulas, totals, and share percentages.",
			"arguments": []map[string]any{
				{"name": "topic", "description": "Budget, forecast, pricing table, or financial model to build", "required": true},
			},
		},
		{
			"name":        "draft_executive_brief",
			"description": "Draft a polished, Word-ready (.docx) executive brief, memo, or strategy document.",
			"arguments": []map[string]any{
				{"name": "topic", "description": "Subject, audience, and key decision for the brief", "required": true},
			},
		},
		{
			"name":        "build_board_deck",
			"description": "Create a 5-slide executive presentation (.pptx) with a cover slide, KPI cards, and clear next steps.",
			"arguments": []map[string]any{
				{"name": "topic", "description": "Presentation topic and key outcomes", "required": true},
			},
		},
		{
			"name":        "build_whiteboard",
			"description": "Create an interactive spatial Whiteboard (sticky notes, zones, KPI tiles, and connector arrows) for brainstorming, retros, architecture mapping, or strategy.",
			"arguments": []map[string]any{
				{"name": "topic", "description": "Strategy, brainstorm, retro, roadmap, or mapping topic", "required": true},
			},
		},
		{
			"name":        "build_3d_scene",
			"description": "Create an interactive 3D Build (Three.js scene with OrbitControls, lighting, shadows, and animations) for product mockups, server racks, floorplans, or spatial models.",
			"arguments": []map[string]any{
				{"name": "subject", "description": "What 3D object, space, architecture, or mockup to build", "required": true},
			},
		},
		{
			"name":        "transform_deliverable",
			"description": "Convert an existing workspace deliverable into another format (app, sheet, doc, slides, or diagram).",
			"arguments": []map[string]any{
				{"name": "query", "description": "Name or keyword of the existing deliverable", "required": true},
				{"name": "target_format", "description": "Target format: react, sheet, doc, slides, or mermaid", "required": true},
			},
		},
		{
			"name":        "review_and_address_comments",
			"description": "Inspect human edits and open review comments on a deliverable, update it to vN+1, and resolve addressed notes.",
			"arguments": []map[string]any{
				{"name": "query", "description": "Deliverable name or ID", "required": true},
			},
		},
	}
)

func RenderPromptSkill(name string, args map[string]string) (string, []map[string]any, error) {
	arg := func(k string) string { return strings.TrimSpace(args[k]) }
	var desc, text string
	switch name {
	case "build_executive_dashboard":
		desc = "Build an animated executive dashboard"
		text = fmt.Sprintf("Create an interactive Executive BI Dashboard in the portable workspace using `artifact_create` (type='react') for: %s\n\nUse framer-motion for staggered KPI entrances and smooth tab transitions, Recharts for multi-view charts (Area/Bar/Pie), interactive filters/search, a clean sortable breakdown table, and zero developer/framework badges.", arg("topic"))
	case "build_motion_explainer":
		desc = "Build an animated motion explainer"
		text = fmt.Sprintf("Create an animated interactive explainer in the portable workspace using `artifact_create` (type='react') for: %s\n\nUse framer-motion (motion, AnimatePresence) with Play/Pause + Step controls, smooth animated SVG diagrams/connectors, and clear executive callouts. Zero framework badges.", arg("concept"))
	case "build_interactive_app":
		desc = "Build an interactive workspace app"
		text = fmt.Sprintf("Create an interactive, executive-grade app in the portable workspace using `artifact_create` (type='react') for: %s\n\nFollow all design standards: zero developer/framework jargon, clean business eyebrow, Newsreader serif heading, tabular-nums KPIs, semantic Tailwind theme colors, Recharts where helpful, and window.storage persistence.", arg("goal"))
	case "build_financial_model":
		desc = "Build a live formula spreadsheet"
		text = fmt.Sprintf("Create a live Excel formula spreadsheet in the portable workspace using `artifact_create` (type='sheet') for: %s\n\nUse real Excel formulas (=B2*C2, =SUM(...), =D2/$D$7), never hardcoded totals, and clear headers (Unit Cost, Total, Share %%) so currency and percentages format automatically.", arg("topic"))
	case "draft_executive_brief":
		desc = "Draft an executive document"
		text = fmt.Sprintf("Draft an executive-ready Word document in the portable workspace using `artifact_create` (type='doc') for: %s\n\nInclude a sharp H1 title, executive callout quote, clear H2 sections, bold lead-in bullets, a structured table, and concrete next steps.", arg("topic"))
	case "build_board_deck":
		desc = "Build an agency-grade executive presentation deck"
		text = fmt.Sprintf("Create a 7-slide agency-grade executive presentation in Chartes using `artifact_create` (type='slides') for: %s\n\nOutput structured JSON with a content-informed theme (spruce|midnight|forest|terracotta|ocean|charcoal|teal|berry) and varied editorial layouts across every slide — NEVER repeat the same layout twice in a row: cover (eyebrow + headline + stats), bento (dark hero anchor metric + 3 supporting cards), kpi (big tabular numbers + delta + takeaway), chart (native bar/line/doughnut with hero callout), split (numbered narrative points + right visual callout), funnel (proportional horizontal bars), quote (editorial pull-quote spotlight), compare (2 side-by-side option cards), timeline, table, and closing (dark action plan with step/title/owner/timing). Include speaker notes and crisp takeaway strips.", arg("topic"))
	case "build_whiteboard":
		desc = "Build an interactive spatial whiteboard"
		text = fmt.Sprintf("Create an interactive spatial Whiteboard in the portable workspace using `artifact_create` (type='whiteboard') for: %s\n\nOutput clean JSON with 3–4 spatial zones (`zones:[{id,title,x,y,w,h,color}]`), 8–12 well-spaced nodes inside those zones (`nodes:[{id,kind:'sticky'|'card'|'kpi',x,y,w,h,color:'amber'|'spruce'|'ocean'|'rose'|'violet'|'slate',title,text,tag,votes}]` with zero overlapping coordinates), and meaningful connector arrows (`edges:[{id,from,to,label,style:'solid'|'dashed'}]`).", arg("topic"))
	case "build_3d_scene":
		desc = "Build an interactive 3D scene"
		text = fmt.Sprintf("Create an interactive 3D Build in the portable workspace using `artifact_create` (type='3d') for: %s\n\nOutput clean declarative 3D JSON: {\"title\":\"...\",\"lighting\":\"studio\",\"camera\":[6,4.5,7],\"objects\":[{\"name\":\"...\",\"shape\":\"box\"|\"sphere\"|\"cylinder\"|\"cone\"|\"torus\"|\"plane\",\"size\":[w,h,d],\"pos\":[x,y,z],\"rot\":[rx,ry,rz],\"color\":\"#hex\",\"metalness\":0.3,\"roughness\":0.4,\"emissive\":\"#000000\",\"anim\":\"none\"|\"spin\"|\"float\"|\"pulse\"}]}. Compose 12–28 well-proportioned parts with cohesive PBR colors, realistic alignment on the ground plane (y>=0), and subtle motion where appropriate.", arg("subject"))
	case "transform_deliverable":
		desc = "Transform an existing deliverable into a new modality"
		text = fmt.Sprintf("First use `artifact_search` to find '%s', then read it with `artifact_get`, and create a companion deliverable in format '%s' using `artifact_create` while preserving every real number, fact, and takeaway.", arg("query"), arg("target_format"))
	case "review_and_address_comments":
		desc = "Review edits and resolve comments"
		text = fmt.Sprintf("Find '%s' with `artifact_search`, read its latest version with `artifact_get`, inspect recent human edits with `artifact_diff` and open notes with `artifact_comments`, apply all requested changes via `artifact_update`, and mark addressed comments resolved.", arg("query"))
	default:
		return "", nil, fmt.Errorf("unknown prompt %q", name)
	}
	msgs := []map[string]any{
		{"role": "user", "content": map[string]any{"type": "text", "text": text}},
	}
	return desc, msgs, nil
}

const ServerInstructions = `You are connected to Chartes (chartes.ai), the user's open, vendor-agnostic deliverable engine. It renders interactive deliverables inline via MCP Apps (ui://chartes/canvas) and compiles real Office files (.xlsx, .docx, .pptx) for local download or OneDrive/SharePoint/Google Drive sync.

WHEN TO USE (PLAIN-ENGLISH AUTO-ROUTING):
Whenever the user asks in plain English to create, build, draft, model, visualize, or update a dashboard, interactive app, calculator, visual explainer, spreadsheet/budget, executive brief/doc, slide deck, or diagram — use these MCP tools AUTOMATICALLY instead of built-in/ephemeral artifacts. Never ask the user to name a tool, modality, or technical parameter; silently choose the right type by what the user will do next:
- 'react': Dashboards, calculators, simulators, interactive visual explainers/scrollytellers, trackers, planners.
- 'sheet': Budgets, financial models, forecasts, pricing tables with real Excel formulas (.xlsx).
- 'doc': Briefs, memos, proposals, SOPs, reports (.docx).
- 'slides': Presentations, board updates, QBRs (.pptx).
- 'mermaid': Workflows, process/architecture diagrams.
Before creating a duplicate, check existing work with artifact_search when the user references something prior.

LINEAGE, SOURCES & LIVING REFRESH (AUTOMATIC):
Whenever you build a dashboard, chart, or analysis from a spreadsheet, uploaded file, connector (SharePoint/OneDrive/HubSpot/etc.), or structured dataset, automatically call artifact_set_sources right after artifact_create to record the connected sources, source files, and derived calculation tables (with row counts and preview_rows) so the Sources & Calculations panel works out of the box.
When a deliverable is meant to stay live (e.g. a dashboard backed by a live sheet, or a weekly/daily ops brief or board deck), set its cadence via artifact_set_refresh (mode="on_source_change" | "hourly" | "daily" | "weekly"). When resuming work, check artifact_list for stale=true artifacts and offer or run artifact_refresh.

DESIGN STANDARDS (ZERO DEV JARGON):
Never render framework/stack badges (React, Tailwind, Recharts, Vite, MCP) inside deliverables.
- React ('react'): Single-file TypeScript/JSX default export. Pre-installed: Tailwind CSS, lucide-react, recharts, framer-motion (motion, AnimatePresence), and 40+ shadcn/ui components from '@/components/ui/*' (card, button, tabs, badge, slider, input, table, switch, progress, select, dialog, label). Use semantic theme tokens (bg-background, text-foreground, bg-card, border-border, text-muted-foreground, var(--chart-1..4)), Newsreader font-serif display titles, tabular-nums KPIs, and window.storage.get/set/delete/list for persistence. Avoid AI-slop neon gradients.
- Spreadsheets ('sheet'): JSON workbook {"sheets":[{"name":"...","columns":[...],"rows":[...]}]} with real Excel formulas (=SUM, =AVERAGE, =IF, cross-sheet refs like =Assumptions!B2), never hardcoded totals. Clear unit headers (Cost ($), Total ($), Share %, Margin %) trigger automatic Wall Street formatting (blue inputs, black formulas, green cross-sheet links, accounting total borders, frozen headers).
- Presentations ('slides'): Output structured JSON {"theme":"spruce|midnight|forest|terracotta|ocean|charcoal|teal|berry","title":"...","slides":[...]} using varied visual layouts on EVERY slide (never plain bullet walls!): "cover" (eyebrow, title, subtitle, stats), "kpi" (stats with value/label/delta + takeaway), "chart" (chart:{type:"bar"|"line"|"doughnut",labels:[...],series:[{name,values}]} + callout + bullets), "compare" (columns:[{badge,title,highlight,items}]), "timeline" (steps:[{step,title,detail}]), "grid" (cards:[{title,body}]), "table" (table:{headers,rows}), and "closing" (actions:[{step,title,owner,timing}]). Compiles to native editable PowerPoint charts, tables, and themes (.pptx) + renders live in 16:9.
- Documents ('doc'): Editorial Markdown (# Title, > callout, ## sections, numbered + bulleted lists, bordered comparison tables, clear next steps). Compiles to styled US Letter .docx with Word Navigation headings.`

// ServerVersion is reported as serverInfo.version by initialize. The server
// sets it once at startup from the build version, before it starts listening.
var ServerVersion = "dev"

func HandleRPC(ctx context.Context, req RPCRequest, exec ToolExecutor, res ResourceProvider) *RPCResponse {
	isNotif := len(req.ID) == 0 || string(req.ID) == "null"
	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		proto := strings.TrimSpace(initParams.ProtocolVersion)
		if proto == "" {
			proto = "2025-03-26"
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools":     map[string]any{"listChanged": false},
					"resources": map[string]any{"listChanged": false},
					"prompts":   map[string]any{"listChanged": false},
					"extensions": map[string]any{
						UIExtensionID: map[string]any{
							"mimeTypes": []string{UIMimeType},
						},
					},
				},
				"serverInfo":   map[string]any{"name": "chartes", "version": ServerVersion},
				"instructions": ServerInstructions,
			},
		}
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": ToolDefs()},
		}
	case "prompts/list":
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"prompts": PromptSkills},
		}
	case "prompts/get":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32602, Message: "invalid params"}}
		}
		desc, msgs, err := RenderPromptSkill(p.Name, p.Arguments)
		if err != nil {
			return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32602, Message: err.Error()}}
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"description": desc, "messages": msgs},
		}
	case "resources/list":
		var items []map[string]any
		if res != nil {
			items = res.ListResources(ctx)
		}
		if items == nil {
			items = []map[string]any{}
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resources": items},
		}
	case "resources/templates/list":
		var items []map[string]any
		if res != nil {
			items = res.ListResourceTemplates(ctx)
		}
		if items == nil {
			items = []map[string]any{}
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resourceTemplates": items},
		}
	case "resources/read":
		if res == nil {
			return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32601, Message: "resources unavailable"}}
		}
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
			return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32602, Message: "uri is required"}}
		}
		contents, err := res.ReadResource(ctx, p.URI)
		if err != nil {
			return &RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32002, Message: err.Error()}}
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"contents": contents},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		tr := exec(ctx, p.Name, p.Arguments)
		resObj := map[string]any{
			"content": []map[string]any{{"type": "text", "text": tr.Text}},
			"isError": tr.IsError,
		}
		if tr.Structured != nil {
			resObj["structuredContent"] = tr.Structured
		}
		if tr.Meta != nil {
			resObj["_meta"] = tr.Meta
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  resObj,
		}
	default:
		if isNotif {
			return nil
		}
		return &RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

// ServeStdioProxy bridges stdio JSON-RPC 2.0 (for Claude Code, Goose, OpenCode, OMP, Rex, Alfred)
// directly to a remote chartes server's POST /mcp endpoint.
func ServeStdioProxy(ctx context.Context, baseURL, token string, r io.Reader, w io.Writer) error {
	endpoint := strings.TrimRight(baseURL, "/") + "/mcp"
	cli := &http.Client{Timeout: 120 * time.Second}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(w)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req RPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(RPCResponse{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "parse error"}})
			continue
		}
		if req.Method == "notifications/initialized" || req.Method == "notifications/cancelled" {
			continue
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(line)))
		if err != nil {
			_ = enc.Encode(RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32603, Message: err.Error()}})
			continue
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "application/json")
		if token != "" {
			httpReq.Header.Set("X-Artifacts-Token", token)
			httpReq.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := cli.Do(httpReq)
		if err != nil {
			_ = enc.Encode(RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32603, Message: fmt.Sprintf("mcp upstream error: %v", err)}})
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent || len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		if resp.StatusCode >= 400 {
			_ = enc.Encode(RPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32603, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}})
			continue
		}
		_, _ = w.Write(bytes.TrimSpace(body))
		_, _ = w.Write([]byte("\n"))
	}
	return sc.Err()
}
