# Deploying Chartes on Railway

You can run both your **live public demo (`demo.chartes.ai`)** and your **private team workspace (`app.chartes.ai`)** on Railway in under 2 minutes using the pre-built multi-arch GHCR image (`ghcr.io/chartes-ai/chartes:latest`) — no build minutes required.

## 1. Public Read-Only Demo (`demo.chartes.ai`)

1. In Railway: **New Project → Deploy a Docker Image**
2. Image:
   ```text
   ghcr.io/chartes-ai/chartes:latest
   ```
3. Add Environment Variables:
   ```env
   PORT=4200
   PUBLIC_URL=https://demo.chartes.ai
   CHARTES_DEMO=true
   CHARTES_DEMO_READONLY=true
   CHARTES_TOKEN=<generate-a-strong-admin-token>
   ```
4. **Settings → Networking → Custom Domain:** add `demo.chartes.ai` and point your DNS `CNAME` to the Railway target.
5. Healthcheck path: `/health` (configured automatically if deploying from GitHub via [`railway.json`](../../railway.json)).

Visitors can browse all 6 showcase deliverables, interact with the live dashboard slider and Excel formulas, inspect the Context Graph and ELK diagrams, and export real `.xlsx`, `.pptx`, and `.docx` files — while every anonymous mutation returns HTTP `403 demo_readonly`.

## 2. Writable Team Workspace (`app.chartes.ai`)

Same image (`ghcr.io/chartes-ai/chartes:latest`), plus a **Railway Volume** mounted at `/data`:

```env
PORT=4200
PUBLIC_URL=https://app.chartes.ai
CHARTES_DEMO=true
CHARTES_PRIVATE_MODE=true
CHARTES_TOKEN=<strong-random-token>
CHARTES_CORS_ORIGIN=https://app.chartes.ai
```

Optional: add Entra ID (`CHARTES_OIDC_ISSUER`, `CHARTES_OIDC_CLIENT_ID`, `CHARTES_OIDC_CLIENT_SECRET`, `CHARTES_OIDC_ALLOWED_TENANT_IDS`), Google Workspace (`CHARTES_OIDC_ALLOWED_HOSTED_DOMAINS`), or AWS S3 / GCS / OneDrive / Google Drive env vars from [`.env.example`](../../.env.example).

## 3. Marketing Landing Page & Waitlist (`chartes.ai`)

The landing page ([`site/index.html`](../../site/index.html)) and its `/api/waitlist` backend ([`site/server/`](../../site/server/)) run as a lightweight, zero-dependency Go service (`chartes-site`) in the same Railway project using [`site/Dockerfile`](../../site/Dockerfile) and [`site/railway.json`](../../site/railway.json) — completely independent from the root Chartes app `Dockerfile` and `railway.json`.

### Setup
1. Add a new service named `chartes-site` in your Railway project and attach a **Railway Volume** mounted at `/data` (signups are stored as append-only JSONL in `/data/waitlist.jsonl` — zero extra database service cost and zero external Go dependencies).
2. Set environment variables:
   ```env
   PORT=8080
   PUBLIC_URL=https://chartes.ai
   WAITLIST_FILE=/data/waitlist.jsonl
   WAITLIST_ADMIN_TOKEN=<generate-a-strong-random-token>
   # Optional double opt-in confirmation & owner notification emails (Resend or SMTP):
   # RESEND_API_KEY=<re_...>
   # MAIL_FROM=Chartes <hello@chartes.ai>
   # WAITLIST_NOTIFY_TO=hello@chartes.ai
   ```
3. Deploy the `site/` directory (`railway up ./site --path-as-root --service chartes-site`, or link the GitHub repo with **Root Directory** = `site`).
4. Attach custom domains `chartes.ai` and `www.chartes.ai` on port `8080`. Requests to `www.chartes.ai` automatically `301` redirect to `https://chartes.ai`.

### Waitlist protections
- Same-origin `Origin` check (`403` on cross-origin posts), `POST`-only (`405` on other methods), 1 KB body cap (`413`), email normalization/validation (`400`), idempotent repeat signups preserving the original `joined_at` timestamp, and a built-in per-IP sliding-window rate limit (**5 requests/minute**, `429`).

### Reading the waitlist (owner-only)
- **Token-protected export endpoint** (returns `404` if `WAITLIST_ADMIN_TOKEN` is unset, `401` without a valid bearer token):
  ```bash
  # JSON
  curl -H "Authorization: Bearer $WAITLIST_ADMIN_TOKEN" https://chartes.ai/api/waitlist/export
  # CSV
  curl -H "Authorization: Bearer $WAITLIST_ADMIN_TOKEN" "https://chartes.ai/api/waitlist/export?format=csv" -o waitlist.csv
  ```
- **Or directly from the Railway volume:**
  ```bash
  railway ssh --service chartes-site -- cat /data/waitlist.jsonl
  # or download the file locally:
  railway volume files download /waitlist.jsonl ./waitlist.jsonl --service chartes-site
  ```
