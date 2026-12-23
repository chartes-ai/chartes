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

## 3. Marketing Landing Page (`chartes.ai`)

[`site/index.html`](../../site/index.html) is a single zero-dependency static HTML file. Deploy it free on:
- **Cloudflare Pages:** Connect `chartes-ai/chartes`, Root / Build output directory = `site`, Build command = *(empty)*, Custom domain = `chartes.ai`.
- **Vercel:** Import `chartes-ai/chartes`, Root Directory = `site`, Framework = Other.
- **GitHub Pages:** Publish `/site` and bind `chartes.ai`.
