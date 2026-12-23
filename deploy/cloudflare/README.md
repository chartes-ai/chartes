# Landing page on Cloudflare Pages

The landing page in `site/` is static. The early-access form posts to a Pages Function
(`functions/api/waitlist.js`) that stores signups in Workers KV.

## Deploy

1. Cloudflare dashboard → Workers & Pages → Create → Pages → connect this repository.
2. Build settings: no framework, no build command, build output directory `site`.
   Leave the root directory as `/` so the `functions/` folder is picked up.
3. Storage & Databases → KV → create a namespace (for example `chartes-waitlist`).
4. Pages project → Settings → Bindings → add a KV namespace binding named `WAITLIST`
   pointing at that namespace, then redeploy.
5. Custom domains → add your domain, and add a redirect rule from `www` to the apex.

Until the binding exists the Function answers 503 and the form falls back to an email draft.

## Read the list

```sh
npx wrangler kv key list --binding WAITLIST --prefix email:
```

Each value is `{"email": "...", "joined_at": "..."}`. Only the address and signup time are stored.

## Abuse

The Function accepts same-origin JSON posts only and validates the address. For a public
launch, add a Cloudflare rate limiting rule on `POST /api/waitlist` (for example 5 per minute per IP).
