# Chartes

**Own your AI deliverables.** An open-source, Apache 2.0, single-binary Go workspace and MCP App server that turns **Claude, ChatGPT, Gemini, Cursor, VS Code, or local models** into live interactive apps, real formula Excel/PowerPoint/Word files, ELK diagrams, and whiteboards — synced natively to **OneDrive, SharePoint, Google Drive, Dropbox, AWS S3/R2, and GCS** with zero vendor lock-in.

> *Chartes (χάρτης)* — ancient Greek for a written sheet, map, or charter.

[![Live Demo](https://img.shields.io/badge/Live%20Demo-demo.chartes.ai-1E6F5C?style=flat-square)](https://demo.chartes.ai)
[![Website](https://img.shields.io/badge/Website-chartes.ai-18181B?style=flat-square)](https://chartes.ai)
[![License](https://img.shields.io/badge/License-Apache%202.0-2563EB?style=flat-square)](LICENSE)
[![GHCR](https://img.shields.io/badge/GHCR-ghcr.io%2Fchartes--ai%2Fchartes-0F172A?style=flat-square)](https://github.com/chartes-ai/chartes/pkgs/container/chartes)

---

<p align="center">
  <img src="docs/media/gallery.png" alt="Chartes Explorer Gallery — interactive apps, spreadsheets, decks, briefs, whiteboards, and ELK diagrams" width="100%" />
</p>

### Try in 10 Seconds

```bash
docker run --rm -p 4200:4200 \
  -e CHARTES_DEMO=true \
  ghcr.io/chartes-ai/chartes:latest
```

Open **`http://localhost:4200`** — `--demo` seeds 6 showcase deliverables (interactive dashboard, formula spreadsheet, slide deck, brief, whiteboard, and ELK architecture diagram) with Context Graph lineage ready to explore, or visit the **[live read-only demo](https://demo.chartes.ai)**.

---

## Visual Tour

| Interactive App & Margin Explorer | Live Formula Spreadsheet (`.xlsx`) |
|---|---|
| ![Interactive Dashboard](docs/media/dashboard.png) | ![Live Formula Spreadsheet](docs/media/spreadsheet.png) |

| ELK Orthogonal Diagram Studio | Business Context & Blast-Radius Graph |
|---|---|
| ![ELK Architecture Diagram](docs/media/diagram.png) | ![Context Graph](docs/media/context-graph.png) |

<details>
<summary><b>Enterprise SSO & Gateways (Entra ID tenant allowlist, Google Workspace <code>hd</code>, native OIDC PKCE)</b></summary>
<br/>
<img src="docs/media/sso-enterprise.png" alt="Chartes Enterprise OIDC SSO settings" width="100%" />
</details>

---

## Why Chartes?

Every AI vendor is building a walled garden for generated work (Claude Artifacts, ChatGPT Canvas, Copilot Pages). The moment your team uses more than one model — or needs deliverables in real Office files and company drives — work fragments across dead chat histories and static screenshots.

Chartes decouples the deliverable from the AI vendor:
- **Start in Claude, refine in ChatGPT or a local model** — same URL, same version history, same lineage.
- **Native Office files, not just HTML:** Compile real Excel workbooks with live single-sheet and cross-sheet formulas (`.xlsx`) natively in pure Go, plus editable 16:9 slide decks (`.pptx`) and formatted docs (`.docx`) using the bundled Node studio runtime (`pptxgenjs`/`docx`) in Docker with built-in pure-Go OOXML fallbacks in standalone binary mode.
- **Inline MCP Apps (`ui://chartes/canvas`):** Renders live interactive canvases directly inside MCP App hosts over Streamable HTTP or stdio with OAuth 2.1 + PKCE and compact payloads.
- **Enterprise-ready from day one:** Microsoft Entra ID (`tid` tenant allowlist + `/common/v2.0`), Google Workspace (`hd` org allowlist blocking consumer `@gmail.com`), native browser OIDC Authorization Code + PKCE sign-in, Space-level RBAC, scoped MCP keys (`ka_live_*`), and immutable audit logs.
- **Zero-dependency self-hosting:** One Go binary (plus optional Node studio runtime for Vite/React & Office compilation). No mandatory Postgres, Redis, or Kubernetes cluster just to get started.

---

## What's Inside

| Studio | Capabilities | Native Export |
|---|---|---|
| **Interactive Apps & Dashboards** | Sandboxed React + Tailwind + shadcn/ui + Recharts + Framer Motion, multi-pass auto-heal compiler, scoped `window.storage`, in-app `window.ai.complete()`, and optional `server.mjs` SQLite backends | Standalone `.html`, Desktop App / PWA |
| **Live Formula Spreadsheets** | Real Excel formulas (`=SUM`, `=B2*C2`, cross-sheet `Assumptions!B4`, `SUM(Costs!D2:D6)`), financial styling, inline cell editing | Native `.xlsx` |
| **Editorial Presentations** | 12 layouts (`cover`, `bento`, `split`, `kpi`, `chart`, `compare`, `timeline`, `funnel`, `quote`, `grid`, `table`, `closing`), fullscreen Presenter + Dual-Screen Speaker Notes | Editable `.pptx` |
| **Executive Briefs, Wikis & SOPs** | Clean Markdown editor, Brief / Wiki (sticky TOC) / SOP checklist modes, selection AI edits | Editable `.docx` & Print/PDF |
| **Diagram Studio** | Mermaid v11 + **ELK orthogonal layout**, semantic shape styling (pills, gateways, decisions, databases), Clean & Sketch modes, click-to-trace paths, live split code editor | Styled `.svg` & 2× `.png` |
| **Infinite Whiteboard** | Draggable stickies, KPI tiles, zones, owners, upvotes, curved connectors, freehand pen, strategy templates | `.svg`, `.png`, CSV |
| **Interactive 3D Builds** | Declarative Three.js scenes with OrbitControls, lighting presets, wireframe, and animation | `.png` |
| **Context Graph & Governance** | Interactive DAG dependency & blast-radius graph, Sources & Calculations lineage, spatial pin comments, version certification, Brand Kit extraction (website or logo upload) | Open `.workspace.json` sidecars |
| **Enterprise RBAC, SSO & Gateways** | Space-scoped ACLs, scoped API/MCP keys (`ka_live_*`), zero-dependency OIDC/JWKS (`RS256/384/512`, `ES256/384`), Entra `tid` & Google `hd` enforcement, native browser OIDC PKCE (`/auth/oidc/login`), upstream MCP Gateway trust (`TrustedProxyCIDRs`, `X-Gateway-Secret`), RFC 9728 OAuth metadata, immutable audit logs (`.audit.jsonl` + CSV) | Audit CSV, Backup `.zip` |

---

## Quickstart & Deployment

### 1. Pre-Built Docker Image (Multi-Arch `linux/amd64` & `linux/arm64`)

```bash
export CHARTES_TOKEN=$(openssl rand -hex 24); echo "CHARTES_TOKEN=$CHARTES_TOKEN"   # save this
docker run -d --name chartes -p 4200:4200 \
  -v chartes_data:/data \
  -e CHARTES_TOKEN="$CHARTES_TOKEN" \
  -e CHARTES_DEMO=true \
  ghcr.io/chartes-ai/chartes:latest
```

`CHARTES_TOKEN` is the server access token: the app and the MCP sign-in page ask for it. The server refuses to start with a placeholder value such as `changeme` (check `docker logs chartes` if the container exits). Set `PUBLIC_URL` (for example `-e PUBLIC_URL=https://chartes.example.com`) when the server is reached through a domain or reverse proxy; without it, links follow the address each request arrives on.

To host a safe **public read-only demo** (auto-seeds showcase, blocks all anonymous writes unless the master `CHARTES_TOKEN` is sent):

```bash
docker run -d --name chartes-demo -p 4200:4200 \
  -e PUBLIC_URL=https://demo.chartes.ai \
  -e CHARTES_DEMO_READONLY=true \
  -e CHARTES_TOKEN="$(openssl rand -hex 24)" \
  ghcr.io/chartes-ai/chartes:latest
```

### 2. Docker Compose

```bash
git clone https://github.com/chartes-ai/chartes.git
cd chartes
cp .env.example .env
# Edit CHARTES_TOKEN in .env
docker compose up -d
```

### 3. Single Go Binary (Pre-built Releases or Source)

Download the latest release binary from [GitHub Releases](https://github.com/chartes-ai/chartes/releases), or build from source:

```bash
go build -o chartes ./cmd/chartes
CHARTES_TOKEN=dev-secret ./chartes serve --listen 127.0.0.1:4200 --data ./data --demo
```

> **Office exports in binary mode:** the standalone binary builds `.xlsx`, `.docx` and `.pptx` natively in Go: live formulas, real tables, heading styles, themed slide layouts and editable charts. The Docker image builds `.docx` and `.pptx` with its bundled Node runtime.

---

## Connect Any AI Client (MCP)

Click **Connect AI** in the bottom-left sidebar for 1-click deep links (Cursor, VS Code) and OAuth 2.1 + PKCE setup, or point any MCP client at:

- **Streamable HTTP MCP:** `https://your-host/mcp` (supports `Authorization: Bearer <token>`, `X-Chartes-Token`, OIDC JWT, or OAuth 2.1 + PKCE). `<token>` is the server's `CHARTES_TOKEN` or a scoped `ka_live_` API key created in Settings > Keys & Audit. The OAuth sign-in page takes `CHARTES_TOKEN` only.
- **Claude Code:**
  ```bash
  # Server started without CHARTES_TOKEN
  claude mcp add --transport http chartes http://localhost:4200/mcp
  # Server started with CHARTES_TOKEN: send an API key (or the token itself) as a header
  claude mcp add --transport http chartes http://localhost:4200/mcp --header "Authorization: Bearer <your-api-key>"
  ```
  Keep the name and URL before `--header`.
- **JSON config** (Claude Code `.mcp.json`, Cursor `.cursor/mcp.json`; in VS Code `.vscode/mcp.json` the top-level key is `servers`):
  ```json
  {"mcpServers":{"chartes":{"type":"http","url":"http://localhost:4200/mcp","headers":{"Authorization":"Bearer <your-api-key>"}}}}
  ```
- **Stdio MCP proxy:**
  ```bash
  CHARTES_TOKEN=your-token ./chartes mcp --url http://localhost:4200
  ```
- **Agent Skill file:** `https://your-host/SKILL.md` (and [`internal/ui/SKILL.md`](internal/ui/SKILL.md))

Works with **Claude Web / Desktop / Code**, **ChatGPT**, **Cursor**, **VS Code**, **Gemini CLI**, **Codex**, **Open WebUI**, and **Ollama / local models**.

---

## Enterprise SSO (Microsoft Entra ID, Google Workspace, Okta, Auth0, Keycloak)

Configure in **Settings → SSO & Gateways** (`/admin/sso`) or via environment variables in [`.env.example`](.env.example):

- **Microsoft Entra ID:** Set Issuer `https://login.microsoftonline.com/<tenant-id>/v2.0` (or `/common/v2.0` + `CHARTES_OIDC_ALLOWED_TENANT_IDS=<tenant-guid>`), Client ID + Client Secret, and redirect URI `${PUBLIC_URL}/auth/oidc/callback`.
- **Google Workspace:** Set Issuer `https://accounts.google.com`, `CHARTES_OIDC_ALLOWED_HOSTED_DOMAINS=yourcompany.com` (strictly blocks consumer `@gmail.com` and foreign orgs), Client ID + Client Secret, and redirect URI `${PUBLIC_URL}/auth/oidc/callback`.
- **Browser Login & API/MCP Tokens:** Users click **Sign in with SSO** (`/auth/oidc/login`) for Authorization Code + PKCE sign-in with group-to-role RBAC mapping; MCP gateways and scripts can present signed OIDC Bearer JWTs directly.

---

## Cloud Storage Sync (OneDrive, SharePoint, Google Drive, Dropbox, AWS S3, GCS)

Map Team Spaces to cloud folders or object buckets so every deliverable syncs natively alongside an open `.workspace.json` lineage sidecar:

1. **Microsoft OneDrive / SharePoint:** Register an Entra ID web app with redirect URI `${PUBLIC_URL}/auth/storage/microsoft/callback` (`Files.ReadWrite`, `Sites.ReadWrite.All`, `offline_access`) and set `MS_OAUTH_CLIENT_ID` & `MS_OAUTH_CLIENT_SECRET`.
2. **Google Drive:** Create a Web OAuth client with redirect URI `${PUBLIC_URL}/auth/storage/google/callback` and set `GOOGLE_OAUTH_CLIENT_ID` & `GOOGLE_OAUTH_CLIENT_SECRET`.
3. **Dropbox:** Create a Scoped Access app with redirect URI `${PUBLIC_URL}/auth/storage/dropbox/callback` and set `DROPBOX_OAUTH_CLIENT_ID` & `DROPBOX_OAUTH_CLIENT_SECRET`.
4. **AWS S3 & S3-Compatible (Cloudflare R2, MinIO, DigitalOcean Spaces, Backblaze B2):** Built-in pure-Go SigV4 signer — set `CHARTES_S3_BUCKET`, `CHARTES_S3_REGION`, `CHARTES_S3_ACCESS_KEY_ID`, `CHARTES_S3_SECRET_ACCESS_KEY` (and optional `CHARTES_S3_ENDPOINT` + `CHARTES_S3_FORCE_PATH_STYLE=true` for R2/MinIO).
5. **Google Cloud Storage (GCS):** Set `CHARTES_GCS_BUCKET` — authenticates automatically via **GKE Workload Identity / Cloud Run Metadata Server**, or via `GOOGLE_APPLICATION_CREDENTIALS` / `CHARTES_GCS_CREDENTIALS_JSON` (pure-Go RS256 JWT).

---

## Cloud & Kubernetes Deployment

Chartes exposes `/livez`, `/readyz`, and `/health` probes (always open even with `CHARTES_PRIVATE_MODE=true`) and ships turnkey templates in [`deploy/`](deploy/):

- **Railway:** See [`deploy/railway/README.md`](deploy/railway/README.md) (deploy directly from `ghcr.io/chartes-ai/chartes:latest` or from GitHub via [`railway.json`](railway.json)).
- **Kubernetes (Helm):**
  ```bash
  helm install chartes ./deploy/helm/chartes \
    --namespace chartes --create-namespace \
    --set config.publicUrl=https://chartes.example.com \
    --set secrets.token=replace-with-strong-token \
    --set ingress.enabled=true
  ```
- **Kubernetes (Kustomize / raw manifests):** `kubectl apply -k deploy/k8s/`
- **AWS (ECS Fargate + EFS + S3 / App Runner + Terraform):** [`deploy/aws/`](deploy/aws/)
- **GCP (Cloud Run + GCS FUSE / Terraform):** [`deploy/gcp/`](deploy/gcp/)
- **Render & Fly.io:** [`render.yaml`](render.yaml) & [`fly.toml`](fly.toml)

---

## Security

See [SECURITY.md](SECURITY.md) for deployment hardening guidance (`CHARTES_PRIVATE_MODE=true`, `CHARTES_DEMO_READONLY=true`, SSRF protections on Brand Kit & REST connectors, OIDC/JWKS verification, and proxy CIDR trust).

## License

Apache License 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
