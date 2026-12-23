# Chartes

**Own your AI deliverables.** An open-source, single-binary Go workspace and MCP App server that turns **Claude, ChatGPT, Gemini, Cursor, VS Code, or local models** into live interactive apps, real formula Excel/PowerPoint/Word files, ELK diagrams, and whiteboards — synced natively to **OneDrive, SharePoint, Google Drive, Dropbox, and local folders** with zero vendor lock-in.

> *Chartes (χάρτης)* — ancient Greek for a written sheet, map, or charter.

---

## Why Chartes?

Every AI vendor is building a walled garden for generated work (Claude Artifacts, ChatGPT Canvas, Copilot Pages). The moment your team uses more than one model — or needs deliverables in real Office files and company drives — work fragments across dead chat histories and static screenshots.

Chartes decouples the deliverable from the AI vendor:
- **Start in Claude, refine in ChatGPT or a local model** — same URL, same version history, same lineage.
- **Native Office files, not just HTML:** Compile real Excel workbooks with live formulas (`.xlsx`), 16:9 editable slide decks (`.pptx`), and formatted docs (`.docx`) natively in Go.
- **Inline MCP Apps (`ui://chartes/canvas`):** Renders live interactive canvases directly inside MCP App hosts over Streamable HTTP or stdio with OAuth 2.1 + PKCE.
- **Zero-dependency self-hosting:** One Go binary (plus optional Node studio runtime for Vite/React & Office compilation). No mandatory Postgres, Redis, or Kubernetes cluster just to get started.

---

## What's Inside

| Studio | Capabilities | Native Export |
|---|---|---|
| **Interactive Apps & Dashboards** | Sandboxed React + Tailwind + shadcn/ui + Recharts + Framer Motion, multi-pass auto-heal compiler, scoped `window.storage`, in-app `window.ai.complete()`, and optional `server.mjs` SQLite backends | Standalone `.html`, Desktop App / PWA |
| **Live Formula Spreadsheets** | Real Excel formulas (`=SUM`, `=B2*C2`, cross-sheet refs), Wall Street financial styling, inline cell editing | Native `.xlsx` |
| **Editorial Presentations** | 12 layouts (`cover`, `bento`, `split`, `kpi`, `chart`, `compare`, `timeline`, `funnel`, `quote`, `grid`, `table`, `closing`), fullscreen Presenter + Dual-Screen Speaker Notes | Editable `.pptx` |
| **Executive Briefs, Wikis & SOPs** | Clean Markdown editor, Brief / Wiki (sticky TOC) / SOP checklist modes, selection AI edits | Editable `.docx` & Print/PDF |
| **Diagram Studio** | Mermaid v11 + **ELK orthogonal layout**, semantic shape styling (pills, gateways, decisions, databases), Clean & Sketch modes, click-to-trace paths, live split code editor | Styled `.svg` & 2× `.png` |
| **Infinite Whiteboard** | Draggable stickies, KPI tiles, zones, owners, upvotes, curved connectors, freehand pen, strategy templates | `.svg`, `.png`, CSV |
| **Interactive 3D Builds** | Declarative Three.js scenes with OrbitControls, lighting presets, wireframe, and animation | `.png` |
| **Context Graph & Governance** | Interactive DAG dependency & blast-radius graph, Sources & Calculations lineage, spatial pin comments, version certification, Brand Kit extraction (website or logo upload) | Open `.workspace.json` sidecars |
| **Enterprise RBAC, SSO & Gateways** | Space-scoped ACLs, scoped API/MCP keys (`ka_live_*`), zero-dependency OIDC/JWKS (`RS256/384/512`, `ES256/384`), upstream MCP Gateway trust (`TrustedProxyCIDRs`, `X-Gateway-Secret`), RFC 9728 OAuth metadata, immutable audit logs (`.audit.jsonl` + CSV) | Audit CSV, Backup `.zip` |

---

## Quickstart (60 Seconds)

### Option 1: Docker Compose (recommended — includes React & Office compilers)

```bash
git clone https://github.com/chartes-ai/chartes.git
cd chartes
cp .env.example .env
# Edit CHARTES_TOKEN in .env
docker compose up -d
```

Open **`http://localhost:4200`** — `--demo` (`CHARTES_DEMO=true`) seeds 6 showcase deliverables automatically on an empty store so you can explore dashboards, live Excel formulas, slides, whiteboards, ELK diagrams, and the Context Graph immediately.

### Option 2: Single Go Binary (local dev / lightweight server)

```bash
go build -o chartes ./cmd/chartes
CHARTES_TOKEN=dev-secret ./chartes serve --listen 127.0.0.1:4200 --data ./data --demo
```

---

## Connect Any AI Client (MCP)

Click **Connect AI** in the bottom-left sidebar for 1-click deep links (Cursor, VS Code) and OAuth 2.1 + PKCE setup, or point any MCP client at:

- **Streamable HTTP MCP:** `http://localhost:4200/mcp` (supports `Authorization: Bearer <token>`, `X-Chartes-Token`, or OAuth 2.1 + PKCE)
- **Stdio MCP proxy:**
  ```bash
  CHARTES_TOKEN=your-token ./chartes mcp --url http://localhost:4200
  ```
- **Agent Skill file:** `http://localhost:4200/SKILL.md` (and [`internal/ui/SKILL.md`](internal/ui/SKILL.md))

Works with **Claude Web / Desktop / Code**, **ChatGPT**, **Cursor**, **VS Code**, **Gemini CLI**, **Codex**, **Open WebUI**, and **Ollama / local models**.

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

- **Kubernetes (Helm):**
  ```bash
  helm install chartes ./deploy/helm/chartes \
    --namespace chartes --create-namespace \
    --set config.publicUrl=https://chartes.example.com \
    --set secrets.token=replace-with-strong-token \
    --set ingress.enabled=true
  ```
  Supports non-root pod security, PVC persistence (`ReadWriteOnce` or EFS/Filestore `ReadWriteMany`), SSE-safe NGINX ingress annotations, AWS IRSA / GKE Workload Identity ServiceAccount annotations, and S3/GCS sync.
- **Kubernetes (Kustomize / raw manifests):**
  ```bash
  kubectl create namespace chartes
  kubectl -n chartes create secret generic chartes-secrets --from-literal=CHARTES_TOKEN=replace-with-strong-token
  kubectl apply -k deploy/k8s/
  ```
- **AWS (ECS Fargate + EFS + S3 / App Runner + Terraform):**
  - ECS Fargate + EFS + Secrets Manager task definition: [`deploy/aws/ecs-task-definition.json`](deploy/aws/ecs-task-definition.json)
  - Terraform starter (App Runner + private S3 bucket + Secrets Manager): [`deploy/aws/terraform/main.tf`](deploy/aws/terraform/main.tf)
- **GCP (Cloud Run + GCS FUSE / GKE / Terraform):**
  - Cloud Run Gen2 manifest (GCS FUSE volume + Secret Manager + `/readyz`): [`deploy/gcp/cloudrun-service.yaml`](deploy/gcp/cloudrun-service.yaml)
  - Terraform starter (Cloud Run v2 + GCS bucket + dedicated Service Account): [`deploy/gcp/terraform/main.tf`](deploy/gcp/terraform/main.tf)
- **PaaS (Railway / Render / Fly.io):**
  - **Railway:** *New Project → Deploy from GitHub Repo* ([`railway.json`](railway.json) + [`Dockerfile`](Dockerfile)). Mount `/data` and set `PUBLIC_URL` + `CHARTES_TOKEN`.
  - **Render:** *New Blueprint* ([`render.yaml`](render.yaml)).
  - **Fly.io:** `fly launch --copy-config && fly secrets set CHARTES_TOKEN=... PUBLIC_URL=https://your-app.fly.dev && fly deploy`.

---

## Security

See [SECURITY.md](SECURITY.md) for deployment hardening guidance (`CHARTES_PRIVATE_MODE=true`, SSRF protections on Brand Kit & REST connectors, OIDC/JWKS verification, and proxy CIDR trust).

## License

Apache License 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
