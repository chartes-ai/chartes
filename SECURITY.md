# Security Policy

## Deployment Hardening Checklist

When deploying **Chartes** on a public network or shared organization environment:

1. **Always set a strong `CHARTES_TOKEN`** (at least 32 random bytes) or enable **OIDC SSO** in Settings → SSO & Gateways.
2. **Enable `CHARTES_PRIVATE_MODE=true`** if your workspace should require authentication for all browse/read endpoints (`/health` remains accessible for load balancers).
3. **Terminate TLS** in front of Chartes and set `PUBLIC_URL=https://your-domain` so session cookies are marked `Secure` and HSTS headers apply cleanly.
4. **Proxy header trust is fail-closed by default:** Do not set `CHARTES_TRUST_PROXY_HEADERS=true` unless Chartes is strictly unreachable directly from the internet and sits behind an authenticating proxy or MCP Gateway. Prefer configuring explicit `TrustedProxyCIDRs` + `X-Gateway-Secret` in **Settings → SSO & Gateways**.
5. **Keep `CHARTES_DEV_MAGIC_LINKS=false`** in production.
6. **SSRF Protections:** Outbound fetches in Brand Kit website extraction and REST data connectors resolve DNS and block loopback, RFC 1918 private networks, link-local / cloud metadata (`169.254.169.254`), and CGNAT (`100.64.0.0/10`) by default, and enforce exact scheme/host origin matching on connector queries.

## Reporting a Vulnerability

Please report security issues privately rather than opening a public issue. Include reproduction steps, affected version, and impact so we can verify and patch promptly.
