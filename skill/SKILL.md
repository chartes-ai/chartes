---
name: portable-artifacts
description: Create, refine, search, transform, and publish vendor-agnostic interactive apps, live Excel formula spreadsheets (.xlsx), executive documents (.docx), 16:9 presentations (.pptx), and diagrams in a portable workspace over MCP. Use whenever the user asks for a calculator, dashboard, budget/model, memo/brief, slide deck, diagram, or wants to resume/export an existing workspace deliverable.
---

# Portable Workspace Skill (MCP)

Whenever the user asks in **plain English** to create, model, visualize, draft, or update a dashboard, interactive app, visual explainer, spreadsheet/budget, document/brief, slide deck, or diagram, **automatically** use the connected workspace MCP tools (`artifact_list`, `artifact_search`, `artifact_get`, `artifact_create`, `artifact_update`, `artifact_set_sources`, `artifact_diff`, `artifact_comments`, `artifact_revert`, `artifact_export`) instead of built-in ephemeral artifacts. Never ask the user to pick a tool or format — infer the right modality silently so deliverables stay portable across every AI vendor and sync to **Local Disk, OneDrive, SharePoint, or Google Drive**.

## 1. Choose the Right Modality (Action-Based)
Pick the deliverable type by what the user will **do next**:
- **`react` (Interactive App / Dashboard / Motion Explainer):** Dashboards, calculators, ROI/pricing simulators, scrollytellers, animated visual explainers, trackers, scorecards, planners where the user manipulates inputs, toggles, or filters.
- **`sheet` (Spreadsheet):** Budgets, financial models, headcount plans, forecasts, invoices, pricing tables where the user audits numbers or exports to Excel (`.xlsx`).
- **`doc` (Document):** Executive briefs, memos, proposals, SOPs, vendor evaluations, PRDs, reports meant to be read, edited, printed/PDF, or exported to Word (`.docx`).
- **`slides` (Presentation):** Board updates, pitches, QBRs, project kickoffs meant to be presented or exported to PowerPoint (`.pptx`).
- **`whiteboard` (Whiteboard):** Spatial brainstorming, strategy boards, retros, affinity maps, sticky-note workshops, roadmaps, and freeform visual planning with draggable stickies, zones, connector arrows, and freehand sketching.
- **`3d` (3D Build):** Interactive Three.js 3D models, hardware/product mockups, architectural layouts, or spatial assemblies with orbit/zoom, lighting presets, wireframe, and animations.
- **`mermaid` (Diagram):** Workflows, org/process maps, approval chains, architecture flows.

## 2. Quality, Motion & Lineage Standards (Zero Dev Jargon)
Never put framework/stack badges or developer plumbing (`React`, `shadcn`, `Tailwind`, `Recharts`, `Framer`, `MCP`, `Vite`) inside a deliverable.
- **Interactive & Full-Stack Apps (`react`):** Export `default function App()`. Pre-installed: `react`, `framer-motion` (`motion`, `AnimatePresence`), `@/components/ui/{card,button,badge,tabs,slider,switch,input,label,table,select,progress,dialog}`, `lucide-react`, and `recharts`. Built-in runtime APIs:
  - **Persistent Scoped Storage:** `window.storage.get/set/delete/list(key, { shared: true })` for shared state or default personal per-user storage.
  - **In-App AI:** `await window.ai.complete(prompt, { system, json })` (alias `window.claude.complete`) runs against any configured provider (local or cloud).
  - **Multi-File, Custom npm & Full-Stack Backend:** Pass `files: { "components/X.tsx": "...", "package.json": "{\"dependencies\":{...}}", "server.mjs": "export default async function handler(req, { db, kv }) { ... }" }` and call the sandboxed SQLite/KV API from React via `await window.backend.json("/items", { method: "POST", body })`.
  - **Auto-Heal:** Build failures auto-repair up to 3 passes; runtime crashes offer 1-click **Fix with AI**.
- **Automatic Sources & Calculations:** Right after creating a dashboard or analysis backed by a sheet, file, or dataset, call `artifact_set_sources` with the connected sources, source files, and derived calculation tables (`name`, `rows`, `preview_rows`) so the Sources panel populates automatically.
- **Spreadsheets (`sheet`):** JSON workbook `{"sheets":[{"name":"...","columns":[...],"rows":[...]}]}` using **real Excel formulas** (`=B2*C2`, `=SUM(D2:D6)`, `=D2/$D$7`, `=AVERAGE(...)`, cross-sheet `=Assumptions!B2`) — never hardcode totals. Use clear unit headers (`Unit Cost ($)`, `Total ($)`, `Share %`, `Margin %`) for automatic Wall Street styling (blue hardcoded inputs, black formulas, green cross-sheet links, accounting total borders, frozen headers).
- **Documents (`doc`):** Clean editorial Markdown: `# Title`, concise summary, `>` callout quote, `##` sections, numbered & bulleted lists, structured comparison tables, and `---` page breaks where needed.
- **Presentations (`slides`):** NEVER create plain bullet walls. Output structured JSON `{"theme":"spruce|midnight|forest|terracotta|ocean|charcoal|teal|berry","title":"...","slides":[...]}` varying Claude Design editorial layouts on every slide: `cover`, `bento` (asymmetric dark hero tile + supporting cards), `split` (numbered narrative + right spotlight), `kpi` (big numbers + delta), `chart` (`bar` | `line` | `doughnut` + callout), `funnel` (proportional horizontal bars), `quote` (magazine pull-quote), `compare` (side-by-side option cards), `timeline`, `grid`, `table`, and `closing` (action plan with owner/timing). Renders interactively in 16:9 with click-to-edit + live theme/layout switching AND exports to native editable PowerPoint (`.pptx`).
- **Whiteboards (`whiteboard`):** Spatial canvas JSON `{"title":"...","zones":[{"id","title","x","y","w","h","color"}],"nodes":[{"id","kind":"sticky"|"card"|"kpi"|"text","x","y","w","h","color":"amber"|"spruce"|"ocean"|"rose"|"violet"|"slate","title","text","tag","owner","due","votes"}],"edges":[{"id","from","to","label","style":"solid"|"dashed"}],"strokes":[]}`. Always space zones (`w:340`, `gap:40`) and nodes cleanly with zero overlap, and include `owner` + `due` on action/milestone cards. Supports dragging, inline editing, voting, structured layout templates (Roadmap / 2×2 Matrix / SWOT / Retro), freehand sketching, and SVG/PNG/Miro CSV export.
- **Diagrams (`mermaid`):** ALWAYS pass `diagram_kind` deterministically on `artifact_create` (`business` | `ops` | `technical` | `data` | `journey`) and match the exact diagram syntax to the domain:
  - **`business` (Org, Strategy, GTM, Value Chain):** `flowchart LR` or `quadrantChart` with crisp `subgraph` pillars and KPI figures in node labels (zero tech jargon).
  - **`ops` (SOPs, Approvals, Incident Runbooks, Workflows):** `flowchart TD` with role/team `subgraph` swimlanes, decision diamonds `{...}`, explicit SLA/handoff edge labels, and pass vs. escalation paths.
  - **`technical` (Architecture, Services, Sequence, Network):** `flowchart LR` with C4-style tier subgraphs (`Client` → `Edge/Gateway` → `Services` → `Data Stores`) or `sequenceDiagram` with `autonumber` + protocol/port labels.
  - **`data` (Schemas, ETL, Lineage):** `erDiagram` with cardinalities + PK/FK keys, or `flowchart LR` (`Source` → `Ingest` → `Transform` → `Warehouse` → `BI`).
  - **`journey` (Customer / Product Lifecycle):** `stateDiagram-v2`, `journey`, or `gantt` with clear stages and conversion/timing labels.
- **Format Drafts (`Dashboard` | `Scrollyteller` | `Visual short` | `Visual analysis`):** When asked for a specific format, follow its exact structure: `Dashboard` = cockpit with KPIs + filters + Recharts + sortable table; `Scrollyteller` = 2-column sticky visual stage + scrolling narrative chapters; `Visual short` = 16:9 dark 5-scene auto-playing Framer Motion briefing with Play/Pause + timeline scrubber; `Visual analysis` = long-form analytical memo with What-If sensitivity sliders + inline comparison charts + evidence accordion.

## 3. Resuming, Living Refreshes & Publishing
1. **Find existing work & stale alerts:** Call `artifact_search` or `artifact_list` before creating a duplicate. If any deliverable shows `stale: true` (its linked source sheet/file was updated), offer or run `artifact_refresh` to sync it to `vN+1`.
2. **Make recurring deliverables live:** When creating a dashboard backed by a live sheet or a recurring weekly/daily report, call `artifact_set_refresh` (`mode="on_source_change"` | `"hourly"` | `"daily"` | `"weekly"`, plus optional `auto_publish`).
3. **Respect human edits & comments:** Call `artifact_get` + `artifact_diff` + `artifact_comments` to see what the user changed in the canvas, address open notes, push `vN+1` via `artifact_update`, and mark resolved comments with `artifact_comments(action="resolve")`.
4. **Transform across formats:** To turn a budget into a board deck or a brief into a calculator, read the source with `artifact_get` and create a companion deliverable in the new type preserving every real number.
5. **Publish:** Call `artifact_export` with `target="url"` (download), `"local_mirror"`, `"onedrive"`, `"sharepoint"`, `"gdrive"`, or `"dropbox"`.
