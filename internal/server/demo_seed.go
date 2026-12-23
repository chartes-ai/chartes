package server

import (
	"log"
	"time"

	"chartes/internal/store"
)

// SeedDemoIfEmpty populates a clean, vendor-neutral set of showcase deliverables
// (Interactive Dashboard, Formula Spreadsheet, Editorial Deck, Brief, Whiteboard,
// and ELK Architecture Diagram) with lineage edges for the Context Graph when the
// store is empty.
func (s *Server) SeedDemoIfEmpty() {
	if s == nil || s.store == nil {
		return
	}
	if len(s.store.List("")) > 0 {
		return
	}
	now := time.Now().UTC()

	// 1. Live Formula Spreadsheet (Source of truth for Finance lineage)
	sheetContent := `{
  "sheets": [
    {
      "name": "Operating Budget",
      "columns": ["Line Item", "Units", "Unit Cost ($)", "Quarterly Total ($)", "Share %"],
      "rows": [
        ["Dedicated Inference Compute", 4, 3200, "=B2*C2", "=D2/$D$7"],
        ["Security & Compliance Audit", 1, 4500, "=B3*C3", "=D3/$D$7"],
        ["Cloud Storage & Sync", 12, 240, "=B4*C4", "=D4/$D$7"],
        ["Developer Docs & Community", 2, 1800, "=B5*C5", "=D5/$D$7"],
        ["Team Enablement & Workshops", 3, 950, "=B6*C6", "=D6/$D$7"],
        ["Total Q2 Operating Plan", "", "", "=SUM(D2:D6)", "=SUM(E2:E6)"]
      ]
    },
    {
      "name": "Assumptions",
      "columns": ["Driver", "Value", "Notes"],
      "rows": [
        ["Target Gross Margin", 0.82, "Hosted team workspace tier"],
        ["Paid Team Seats (Day 60)", 120, "Open-core self-hosted to cloud conversion"],
        ["ARPU ($/seat/mo)", 20, "Team tier with SSO + Drive sync"]
      ]
    }
  ]
}`
	sheetArt, err := s.store.Create(store.CreateInput{
		ID:      "q2-operating-budget-model",
		Title:   "Q2 Operating Budget & Unit Model",
		Type:    store.TypeSheet,
		Folder:  "Finance",
		Content: sheetContent,
		Author:  "demo",
		Summary: "Live Excel formula budget & unit economics model",
	})
	if err == nil {
		_, _ = s.store.CertifyVersion(sheetArt.ID, 1, "finance@acme.example", "Verified formulas and Q2 unit assumptions")
	}

	// 2. Interactive Self-Contained Dashboard (derived from the Finance Sheet)
	dashHTML := `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width,initial-scale=1.0">
<title>Q2 Operations & Margin Dashboard</title>
<style>
  :root{--bg:#F7F7F5;--card:#FFFFFF;--ink:#111827;--muted:#64748B;--bdr:#E2E8F0;--acc:#1E6F5C;--acc2:#34B395;--soft:#EAF4F0}
  html.dark{--bg:#0E0E10;--card:#16181D;--ink:#F4F4F5;--muted:#94A3B8;--bdr:#272A33;--acc:#34B395;--acc2:#1E6F5C;--soft:rgba(52,179,149,.12)}
  *{box-sizing:border-box;margin:0;padding:0}
  body{font-family:Inter,-apple-system,BlinkMacSystemFont,sans-serif;background:var(--bg);color:var(--ink);padding:26px 28px;line-height:1.45}
  .wrap{max-width:1040px;margin:0 auto;display:flex;flex-direction:column;gap:18px}
  .hdr{display:flex;align-items:flex-end;justify-content:space-between;gap:16px;flex-wrap:wrap}
  .eyebrow{font-size:11px;font-weight:600;letter-spacing:.08em;text-transform:uppercase;color:var(--acc)}
  h1{font-size:26px;font-weight:600;letter-spacing:-.02em;margin-top:4px}
  .sub{font-size:13px;color:var(--muted);margin-top:4px}
  .ctrl{display:flex;align-items:center;gap:12px;background:var(--card);border:1px solid var(--bdr);padding:10px 14px;border-radius:12px;font-size:12.5px}
  .ctrl input{accent-color:var(--acc);cursor:pointer}
  .kpis{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px}
  .kpi{background:var(--card);border:1px solid var(--bdr);border-radius:12px;padding:16px;display:flex;flex-direction:column;gap:6px}
  .kpi .lbl{font-size:11.5px;color:var(--muted);font-weight:500}
  .kpi .val{font-size:24px;font-weight:600;font-variant-numeric:tabular-nums;letter-spacing:-.02em}
  .kpi .tag{font-size:11.5px;color:var(--acc);font-weight:500}
  .grid{display:grid;grid-template-columns:1.35fr 1fr;gap:14px}
  .card{background:var(--card);border:1px solid var(--bdr);border-radius:12px;padding:18px;display:flex;flex-direction:column;gap:14px}
  .card h2{font-size:14.5px;font-weight:600}
  .bars{display:flex;flex-direction:column;gap:10px}
  .brow{display:grid;grid-template-columns:170px 1fr 78px;align-items:center;gap:10px;font-size:12.5px}
  .track{height:10px;background:var(--soft);border-radius:99px;overflow:hidden}
  .fill{height:100%;background:linear-gradient(90deg,var(--acc),var(--acc2));border-radius:99px;transition:width .25s ease}
  .num{text-align:right;font-variant-numeric:tabular-nums;font-weight:500}
  table{width:100%;border-collapse:collapse;font-size:12.5px}
  th,td{padding:8px 6px;border-bottom:1px solid var(--bdr);text-align:left}
  th{color:var(--muted);font-weight:500;font-size:11.5px}
  @media(max-width:760px){.kpis{grid-template-columns:repeat(2,1fr)}.grid{grid-template-columns:1fr}.brow{grid-template-columns:120px 1fr 68px}}
</style>
</head>
<body>
<div class="wrap">
  <div class="hdr">
    <div>
      <div class="eyebrow">Q2 Financial Model · Live Interactive</div>
      <h1>Q2 Operating Plan &amp; Runway Explorer</h1>
      <div class="sub">Adjust projected paid seats to model quarterly net contribution against the certified operating budget.</div>
    </div>
    <label class="ctrl">
      <span>Paid Seats: <b id="seatLbl">180</b></span>
      <input id="seats" type="range" min="40" max="500" step="10" value="180">
    </label>
  </div>
  <div class="kpis">
    <div class="kpi"><span class="lbl">Q2 Operating Spend</span><span class="val" id="kSpend">$26,630</span><span class="tag">5 certified line items</span></div>
    <div class="kpi"><span class="lbl">Projected Q2 Revenue</span><span class="val" id="kRev">$10,800</span><span class="tag">$20 / seat / mo</span></div>
    <div class="kpi"><span class="lbl">Annualized Run Rate</span><span class="val" id="kArr">$43,200</span><span class="tag">82% gross margin</span></div>
    <div class="kpi"><span class="lbl">Net Quarterly Delta</span><span class="val" id="kNet">-$15,830</span><span class="tag" id="kStatus">Growth investment</span></div>
  </div>
  <div class="grid">
    <div class="card">
      <h2>Spend Allocation by Category</h2>
      <div class="bars" id="bars"></div>
    </div>
    <div class="card">
      <h2>Quarterly Scenarios</h2>
      <table>
        <thead><tr><th>Scenario</th><th>Seats</th><th class="num">Q2 ARR</th><th class="num">Net / Qtr</th></tr></thead>
        <tbody id="scen"></tbody>
      </table>
    </div>
  </div>
</div>
<script>
const ITEMS=[
  {name:'Dedicated Compute',amt:12800},
  {name:'Security & Audit',amt:4500},
  {name:'Docs & Community',amt:3600},
  {name:'Cloud Storage & Sync',amt:2880},
  {name:'Team Enablement',amt:2850}
];
const TOTAL=ITEMS.reduce((a,b)=>a+b.amt,0);
const fmt=n=>(n<0?'-':'')+'$'+Math.abs(Math.round(n)).toLocaleString();
document.getElementById('bars').innerHTML=ITEMS.map(it=>
  '<div class="brow"><span>'+it.name+'</span><div class="track"><div class="fill" style="width:'+Math.round(it.amt/TOTAL*100)+'%"></div></div><span class="num">'+fmt(it.amt)+'</span></div>'
).join('');
function upd(){
  const s=+document.getElementById('seats').value;
  document.getElementById('seatLbl').textContent=s;
  const qRev=s*20*3, arr=s*20*12, net=qRev*0.82-TOTAL;
  document.getElementById('kRev').textContent=fmt(qRev);
  document.getElementById('kArr').textContent=fmt(arr);
  document.getElementById('kNet').textContent=fmt(net);
  document.getElementById('kStatus').textContent=net>=0?'Cash-flow positive':'Growth investment';
  document.getElementById('scen').innerHTML=[
    ['Conservative',80],['Base Case',180],['Target',320],['Breakout',500]
  ].map(([lbl,n])=>{
    const r=n*20*3, d=r*0.82-TOTAL;
    return '<tr><td><b>'+lbl+'</b></td><td>'+n+'</td><td class="num">'+fmt(n*20*12)+'</td><td class="num" style="color:'+(d>=0?'var(--acc)':'var(--muted)')+'">'+fmt(d)+'</td></tr>';
  }).join('');
}
document.getElementById('seats').addEventListener('input',upd);
window.addEventListener('message',e=>{if(e.data&&e.data.type==='chartes:theme'){document.documentElement.classList.toggle('dark',e.data.theme==='dark');}});
upd();
</script>
</body>
</html>`
	dashArt, err := s.store.Create(store.CreateInput{
		ID:      "q2-operations-margin-dashboard",
		Title:   "Q2 Operations & Margin Dashboard",
		Type:    store.TypeHTML,
		Folder:  "Finance",
		Content: dashHTML,
		Author:  "demo",
		Summary: "Interactive operating plan & seat revenue explorer",
	})
	if err == nil {
		_, _ = s.store.SetLineage(dashArt.ID, []store.DataSource{
			{ID: "src-budget", Group: "file", Provider: "Chartes", Name: "Q2 Operating Budget & Unit Model", ArtifactID: "q2-operating-budget-model", UpdatedAt: now},
		}, []store.Calculation{
			{ID: "c1", Name: "Quarterly Spend Rollup", Rows: 5},
			{ID: "c2", Name: "Seat Revenue Sensitivity", Rows: 4},
		})
		_, _ = s.store.CertifyVersion(dashArt.ID, 1, "finance@acme.example", "Matches certified Q2 operating budget")
	}

	// 3. Editorial 16:9 Slide Deck
	deckJSON := `{
  "theme": "spruce",
  "title": "Chartes — Portable AI Deliverables",
  "slides": [
    {
      "layout": "cover",
      "eyebrow": "OPEN-CORE ARCHITECTURE",
      "title": "Own Your AI Deliverables",
      "subtitle": "One vendor-neutral MCP workspace turning Claude, ChatGPT, Gemini, and local models into live apps and native Office files.",
      "stats": [
        {"value": "Single", "label": "Go binary deploy"},
        {"value": "7", "label": "Live studio modalities"},
        {"value": "0", "label": "Vendor lock-in"}
      ],
      "notes": "Open with the core problem: every AI lab is locking deliverables inside its own chat sidebar. Chartes decouples the deliverable from the model."
    },
    {
      "layout": "bento",
      "eyebrow": "THE GAP",
      "title": "Why Teams Outgrow Native Chat Artifacts",
      "hero": {"value": "4+", "label": "Disjoint AI tools per team", "detail": "Strategy in Claude, engineering in Cursor/Codex, finance in Excel, governance in SharePoint & Google Drive."},
      "cards": [
        {"title": "Multi-Model Continuity", "body": "Start a model in Claude, refine it in ChatGPT or a local LLM — same URL, same version history."},
        {"title": "Real Office Exports", "body": "Compile formula-backed .xlsx workbooks, editable .pptx decks, and .docx briefs natively in Go."},
        {"title": "Drive-Native Governance", "body": "Map Team Spaces 1:1 to SharePoint Libraries and Google Shared Drives with Entra/OIDC RBAC."}
      ],
      "notes": "Highlight that real business stakeholders live in Excel, PowerPoint, and SharePoint — not chat sidebars."
    },
    {
      "layout": "compare",
      "eyebrow": "BEFORE VS AFTER",
      "title": "Ephemeral Chat Outputs vs. Living Deliverables",
      "left": {
        "title": "Siloed Chat Artifacts",
        "items": [
          "Trapped inside one AI vendor's subscription",
          "Static screenshots pasted into slides & email",
          "No Excel formulas, no SharePoint/Drive sync",
          "Zero audit trail or version certification"
        ]
      },
      "right": {
        "title": "Chartes Open Workspace",
        "items": [
          "Connected to any AI via Streamable MCP & MCP Apps",
          "Live versioned web links + native .xlsx / .pptx / .docx",
          "Interactive ELK diagrams, whiteboards & context lineage",
          "OIDC SSO, scoped API keys, and immutable audit logs"
        ]
      },
      "notes": "Keep the contrast concrete and practical for both engineers and IT/ops leads."
    },
    {
      "layout": "closing",
      "eyebrow": "GETTING STARTED",
      "title": "Deploy in 60 Seconds",
      "actions": [
        {"step": "01", "title": "Run locally or via Docker", "owner": "Single Go binary", "timing": "1 min"},
        {"step": "02", "title": "Connect Claude, ChatGPT or Cursor", "owner": "1-click MCP + OAuth 2.1", "timing": "2 min"},
        {"step": "03", "title": "Bind Drive, OneDrive & OIDC", "owner": "Team Spaces & RBAC", "timing": "Day 1"}
      ],
      "notes": "End with the fastest path from clone to first live artifact."
    }
  ]
}`
	deckArt, err := s.store.Create(store.CreateInput{
		ID:      "chartes-strategy-deck",
		Title:   "Chartes — Portable AI Deliverables Deck",
		Type:    store.TypeSlides,
		Folder:  "Strategy",
		Content: deckJSON,
		Author:  "demo",
		Summary: "Editorial 16:9 strategy deck with speaker notes & .pptx export",
	})
	if err == nil {
		_, _ = s.store.SetLineage(deckArt.ID, []store.DataSource{
			{ID: "src-budget-deck", Group: "file", Provider: "Chartes", Name: "Q2 Operating Budget & Unit Model", ArtifactID: "q2-operating-budget-model", UpdatedAt: now},
		}, nil)
	}

	// 4. Executive Brief Document
	docMD := `# Q2 Open-Core Launch Brief

> **Core Thesis:** Give teams one open, vendor-neutral home where every AI model produces living apps, real Office files, and governed organizational context — synced directly to their existing cloud storage.

## 1. Launch Pillars

1. **Zero-Dependency Self-Hosting:** Single Go binary + Docker image running cleanly on a laptop, homelab, or company VPC.
2. **Universal MCP & MCP Apps:** Streamable HTTP + stdio MCP with OAuth 2.1/PKCE and inline ` + "`ui://chartes/canvas`" + ` rendering across Claude, ChatGPT, Cursor, VS Code, and local models.
3. **Enterprise Governance Ready:** OIDC/JWKS SSO, upstream MCP gateway trust, Space-level ACLs, scoped API keys, and immutable audit trails.

## 2. 60-Day Milestones

| Milestone | Deliverable | Target |
|---|---|---|
| Open-Source Core Release | Public GitHub repo, Docker image, ` + "`--demo`" + ` showcase | Week 1 |
| MCP Ecosystem Integrations | 1-click Cursor, VS Code, Claude, ChatGPT connectors | Week 2 |
| Managed Cloud Beta | Hosted Team Spaces on ` + "`chartes.ai`" + ` with OIDC + Drive sync | Week 6 |
`
	docArt, err := s.store.Create(store.CreateInput{
		ID:      "q2-launch-brief",
		Title:   "Q2 Open-Core Launch Brief",
		Type:    store.TypeDoc,
		Folder:  "Product",
		Content: docMD,
		Author:  "demo",
		Summary: "Executive launch brief with milestones table & .docx export",
	})
	if err == nil {
		_, _ = s.store.SetLineage(docArt.ID, []store.DataSource{
			{ID: "src-deck-doc", Group: "file", Provider: "Chartes", Name: "Chartes — Portable AI Deliverables Deck", ArtifactID: "chartes-strategy-deck", UpdatedAt: now},
		}, nil)
	}

	// 5. Infinite Whiteboard
	wbJSON := `{
  "title": "Q2 Launch Roadmap Whiteboard",
  "zones": [
    {"id": "z1", "title": "1. Core Wedge", "x": 40, "y": 40, "w": 300, "h": 340, "color": "amber"},
    {"id": "z2", "title": "2. Launch Milestones", "x": 380, "y": 40, "w": 320, "h": 340, "color": "blue"},
    {"id": "z3", "title": "3. Target Outcomes", "x": 740, "y": 40, "w": 300, "h": 340, "color": "green"}
  ],
  "nodes": [
    {"id": "n1", "kind": "sticky", "x": 64, "y": 96, "w": 252, "h": 112, "color": "amber", "title": "Zero Vendor Lock-In", "text": "Switch seamlessly across Claude, ChatGPT, Gemini, and local models on the same artifact.", "owner": "Product", "status": "Ready"},
    {"id": "n2", "kind": "sticky", "x": 64, "y": 228, "w": 252, "h": 118, "color": "teal", "title": "Native Office + Drive", "text": "Formula .xlsx, editable .pptx, and .docx synced straight to OneDrive, SharePoint & Drive.", "owner": "Core", "status": "Shipped"},
    {"id": "n3", "kind": "sticky", "x": 404, "y": 96, "w": 272, "h": 112, "color": "blue", "title": "Open-Source Release", "text": "Single Go binary + Docker Compose + 60-second demo across r/mcp and Show HN.", "owner": "Launch", "status": "Next"},
    {"id": "n4", "kind": "sticky", "x": 404, "y": 228, "w": 272, "h": 118, "color": "violet", "title": "Hosted Team Cloud", "text": "chartes.ai managed workspaces with Entra/Google SSO, RBAC, and audit logs.", "owner": "Cloud", "status": "Planned"},
    {"id": "n5", "kind": "kpi", "x": 764, "y": 96, "w": 252, "h": 112, "color": "green", "title": "100+ Self-Hosted Teams", "text": "Active weekly workspaces connected over MCP in the first 60 days.", "owner": "Growth", "status": "Goal"},
    {"id": "n6", "kind": "kpi", "x": 764, "y": 228, "w": 252, "h": 118, "color": "rose", "title": "< 60s First Artifact", "text": "From docker compose up to a live interactive deliverable via MCP.", "owner": "DX", "status": "Target"}
  ],
  "edges": [
    {"id": "e1", "from": "n1", "to": "n3", "label": "drives"},
    {"id": "e2", "from": "n2", "to": "n4", "label": "powers"},
    {"id": "e3", "from": "n3", "to": "n5", "label": "adoption"},
    {"id": "e4", "from": "n4", "to": "n6", "label": "speed"}
  ],
  "strokes": []
}`
	wbArt, err := s.store.Create(store.CreateInput{
		ID:      "q2-launch-roadmap-whiteboard",
		Title:   "Q2 Launch Roadmap Whiteboard",
		Type:    store.TypeWhiteboard,
		Folder:  "Product",
		Content: wbJSON,
		Author:  "demo",
		Summary: "Interactive roadmap whiteboard with zones, owners, and connector arrows",
	})
	if err == nil {
		_, _ = s.store.SetLineage(wbArt.ID, []store.DataSource{
			{ID: "src-brief-wb", Group: "file", Provider: "Chartes", Name: "Q2 Open-Core Launch Brief", ArtifactID: "q2-launch-brief", UpdatedAt: now},
		}, nil)
	}

	// 6. Clean ELK Technical Architecture Diagram
	diagMMD := `flowchart LR
  subgraph Clients["1. AI Clients & Browsers"]
    C1([Claude / ChatGPT])
    C2([Cursor / VS Code])
    C3([Browser Studio])
  end
  subgraph Edge["2. Auth & MCP Gateway"]
    GW{{OAuth 2.1 + OIDC + MCP}}
  end
  subgraph Core["3. Chartes Engine"]
    API[Go Server & RBAC]
    BLD[React & Office Compilers]
    SBX[Sandboxed App Runner]
  end
  subgraph Data["4. Persistence & Cloud Sync"]
    FS[(Versioned Store)]
    SQL[(Per-App SQLite)]
    CLD[(OneDrive / GDrive / S3)]
  end
  C1 -->|Streamable MCP| GW
  C2 -->|MCP HTTP| GW
  C3 -->|HTTPS| GW
  GW -->|Bearer / PKCE| API
  API -->|Compile TSX| BLD
  API -->|server.mjs| SBX
  API -->|Revisions| FS
  SBX -->|SQL| SQL
  API -.->|Async Sync| CLD`
	diagArt, err := s.store.Create(store.CreateInput{
		ID:      "chartes-system-architecture",
		Title:   "Chartes Multi-Model System Architecture",
		Type:    store.TypeMermaid,
		Folder:  "Architecture",
		Content: diagMMD,
		Author:  "demo",
		Summary: "ELK orthogonal architecture diagram of Chartes MCP & storage tiers",
	})
	if err == nil {
		_, _ = s.store.SetProperties(diagArt.ID, store.StyleProperties{DiagramKind: "technical"})
	}

	log.Printf("chartes: seeded 6 demo showcase deliverables")
}
