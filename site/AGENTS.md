# Chartes — Guide for AI Agents

This document is written for AI coding agents, assistants, and orchestrators (Claude, ChatGPT, Cursor, Codex, Gemini CLI, OpenClaw, Hermes, Open WebUI) that want to deploy, connect to, or author deliverables in **Chartes**.

## 1. What Chartes Is
Chartes is an Apache 2.0, vendor-neutral deliverable workspace and MCP App server:
- **Repository:** `https://github.com/chartes-ai/chartes`
- **Container image:** `ghcr.io/chartes-ai/chartes:latest` (`linux/amd64`, `linux/arm64`)
- **Live public read-only demo:** `https://demo.chartes.ai`
- **Deliverable authoring skill:** `https://chartes.ai/SKILL.md`

## 2. Spin Up a Local or Self-Hosted Instance
Fastest ephemeral test (6 seeded showcase deliverables):
```bash
docker run --rm -p 4200:4200 \
  -e CHARTES_DEMO=true \
  ghcr.io/chartes-ai/chartes:latest
```

Persistent instance with authentication:
```bash
docker run -d --name chartes -p 4200:4200 \
  -v chartes_data:/data \
  -e PUBLIC_URL=http://localhost:4200 \
  -e CHARTES_TOKEN=replace-with-strong-token \
  -e CHARTES_DEMO=true \
  ghcr.io/chartes-ai/chartes:latest
```

Public read-only demo mode (auto-seeds showcase, blocks anonymous writes with HTTP 403):
```bash
docker run -d --name chartes-demo -p 4200:4200 \
  -e PUBLIC_URL=https://demo.chartes.ai \
  -e CHARTES_DEMO_READONLY=true \
  -e CHARTES_TOKEN=admin-only-secret \
  ghcr.io/chartes-ai/chartes:latest
```

## 3. Connect Your MCP Client

### Streamable HTTP MCP (Claude Web / Desktop, Cursor, VS Code, ChatGPT)
- **URL:** `https://<your-chartes-host>/mcp`
- **Auth:** OAuth 2.1 + PKCE (auto-discovered via `/.well-known/oauth-protected-resource`), OR header `Authorization: Bearer <token>` / `X-Chartes-Token: <token>`, where the token is `CHARTES_TOKEN` or a scoped `ka_live_` API key created in Settings > Keys & Audit. The OAuth sign-in page takes `CHARTES_TOKEN` only.

### Claude Code
```bash
claude mcp add --transport http chartes http://localhost:4200/mcp --header "Authorization: Bearer <CHARTES_TOKEN or ka_live_ API key>"
```
Keep the name and URL before `--header`. Leave `--header` off when the server has no token.

### JSON config (Claude Code `.mcp.json`, Cursor `.cursor/mcp.json`)
```json
{
  "mcpServers": {
    "chartes": {
      "type": "http",
      "url": "http://localhost:4200/mcp",
      "headers": {
        "Authorization": "Bearer <CHARTES_TOKEN or ka_live_ API key>"
      }
    }
  }
}
```
VS Code (`.vscode/mcp.json`): the same entry under a top-level `"servers"` key.

### Stdio Proxy (Codex / stdio-only agents)
```bash
CHARTES_TOKEN=your-token chartes mcp --url http://localhost:4200
```

## 4. Authoring Deliverables
Fetch and follow `https://chartes.ai/SKILL.md` for modality selection (`react`, `sheet`, `doc`, `slides`, `mermaid`, `whiteboard`, `3d`), Excel cross-sheet formula syntax (`=SUM(Costs!D2:D6)`, `=Assumptions!B4`), editorial deck layouts, and lineage wiring via `artifact_set_sources`.

Key conventions:
- Pass `space` (e.g. `"Finance"`, `"Product"`, `"Architecture"`) on `artifact_create` / `artifact_update` so deliverables land in the intended Team Space with RBAC applied.
- Always call `artifact_set_sources` after creating a dashboard or analysis backed by a spreadsheet or dataset so the Context Graph tracks dependencies and blast radius.
- Never embed framework names (`React`, `Tailwind`, `MCP`, `Vite`) in end-user deliverable copy.

## 5. Office Compilation & Storage Sync
- **`.xlsx`:** Compiled natively in pure Go (single-sheet and cross-sheet Excel formulas).
- **`.pptx` / `.docx`:** Compiled via the bundled Node studio runtime (`pptxgenjs` / `docx`) in Docker, with automatic pure-Go OOXML fallbacks in standalone single-binary mode.
- **Sync targets:** OneDrive, SharePoint, Google Drive, Dropbox, AWS S3 / R2 / MinIO (pure-Go SigV4), Google Cloud Storage (Workload Identity / pure-Go RS256 JWT), and local folder mirror.

## 6. Enterprise SSO & Security
- `CHARTES_PRIVATE_MODE=true` requires authentication for all browse/export routes while keeping `/health`, `/livez`, `/readyz`, `/auth/oidc/*`, and OAuth discovery open.
- **Microsoft Entra ID:** `CHARTES_OIDC_ISSUER=https://login.microsoftonline.com/common/v2.0`, `CHARTES_OIDC_ALLOWED_TENANT_IDS=<tenant-guid>`, `CHARTES_OIDC_CLIENT_ID`, `CHARTES_OIDC_CLIENT_SECRET`.
- **Google Workspace:** `CHARTES_OIDC_ISSUER=https://accounts.google.com`, `CHARTES_OIDC_ALLOWED_HOSTED_DOMAINS=company.com` (blocks consumer `@gmail.com`).
- **Browser SSO callback URI:** `${PUBLIC_URL}/auth/oidc/callback`.
