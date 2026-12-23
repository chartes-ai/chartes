// Cloudflare Pages Function: POST /api/waitlist
// Stores Chartes Cloud early-access signups in a KV namespace bound as WAITLIST.
// Setup: deploy/cloudflare/README.md

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]{2,}$/;
const MAX_BODY_BYTES = 1024;

function json(status, body) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' },
  });
}

export async function onRequestPost({ request, env }) {
  // Same-origin only: the form posts from the page this Function is served with.
  const origin = request.headers.get('Origin');
  if (origin && new URL(origin).host !== new URL(request.url).host) {
    return json(403, { ok: false, error: 'forbidden' });
  }
  if (!env.WAITLIST) {
    // Not bound yet: the page falls back to its mailto link on any non-2xx.
    return json(503, { ok: false, error: 'waitlist_unavailable' });
  }

  const raw = await request.text();
  if (raw.length > MAX_BODY_BYTES) return json(413, { ok: false, error: 'too_large' });

  let email = '';
  try {
    email = String(JSON.parse(raw).email || '').trim().toLowerCase();
  } catch (_) {
    return json(400, { ok: false, error: 'invalid_json' });
  }
  if (email.length > 254 || !EMAIL_RE.test(email)) {
    return json(400, { ok: false, error: 'invalid_email' });
  }

  // Keyed by address, so a repeat signup is a no-op and keeps the first date.
  const key = 'email:' + email;
  if (!(await env.WAITLIST.get(key))) {
    await env.WAITLIST.put(key, JSON.stringify({ email, joined_at: new Date().toISOString() }));
  }
  return json(200, { ok: true });
}

export function onRequest() {
  return json(405, { ok: false, error: 'method_not_allowed' });
}
