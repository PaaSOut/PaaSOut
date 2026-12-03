// Pre-launch gate (Cloudflare Pages Functions). While the PREVIEW_KEY secret is set on the
// Pages project, the site is shown only to visitors who opened it once with ?preview=<key>
// (remembered in a cookie for 30 days); everyone else gets a "coming soon" page, and nothing
// is indexed. To launch, delete PREVIEW_KEY in the project's settings and redeploy: the gate
// then lets everything through.
const COOKIE = "paasout_preview";

export async function onRequest({ request, env, next }) {
  const key = env.PREVIEW_KEY;
  if (!key) return next();

  const url = new URL(request.url);
  const given = url.searchParams.get("preview");
  if (given !== null) {
    if (given === key) {
      url.searchParams.delete("preview");
      return new Response(null, {
        status: 302,
        headers: {
          Location: url.pathname + (url.search || "") + url.hash,
          "Set-Cookie": `${COOKIE}=${encodeURIComponent(key)}; Path=/; Max-Age=2592000; HttpOnly; Secure; SameSite=Lax`,
          "Cache-Control": "no-store",
        },
      });
    }
    return comingSoon();
  }

  const cookies = request.headers.get("Cookie") || "";
  const has = cookies.split(";").some((c) => {
    const [k, ...v] = c.trim().split("=");
    return k === COOKIE && decodeURIComponent(v.join("=")) === key;
  });
  if (!has) return comingSoon();

  const res = await next();
  const out = new Response(res.body, res);
  out.headers.set("X-Robots-Tag", "noindex, nofollow");
  out.headers.set("Cache-Control", "private, no-store");
  return out;
}

function comingSoon() {
  const html = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>PaaSOut: coming soon</title>
<style>
:root{color-scheme:light dark}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:#FBFCF8;color:#1A1F17;font:17px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}
@media (prefers-color-scheme:dark){body{background:#101410;color:#F1F3EE}.o{color:#75F269}}
main{text-align:center;padding:24px}
.w{display:inline-flex;align-items:center;font-weight:700;font-size:30px;letter-spacing:-.01em}
.w svg{width:1em;height:1em;margin-right:.28em}.o{color:#2E7D32}
p{margin:14px 0 0;opacity:.75}
</style></head><body><main>
<div class="w"><svg viewBox="0 0 64 64" aria-hidden="true"><rect width="64" height="64" rx="14" fill="#75F269"/><path d="M19 45 L44 20 M24 20 H44 V40" fill="none" stroke="#110C09" stroke-width="8"/></svg>PaaS<span class="o">Out</span></div>
<p>Get off your PaaS. Keep the app, lose the bill.<br>Coming soon.</p>
</main></body></html>`;
  return new Response(html, {
    status: 200,
    headers: {
      "Content-Type": "text/html; charset=utf-8",
      "X-Robots-Tag": "noindex, nofollow",
      "Cache-Control": "no-store",
    },
  });
}
