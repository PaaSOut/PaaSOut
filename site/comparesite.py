"""Builds PaaSOut.com/compare/: the hub and three comparison pages (no dependencies).

- /compare/paas-platforms/   every platform PaaSOut reads apps from (leaving Heroku, Render, ...)
- /compare/self-hosted-paas/ every runtime (Compose + Caddy, Coolify, Dokploy, Kamal, Dokku)
- /compare/vps-providers/    every server option (six providers, or your own over SSH)

Nothing on these pages is typed twice. The lists of platforms, runtimes and providers, their
reference forms, tokens, regions and setup notes come from site/docs/sources.json and targets.json
(written from the CLI's registry by `go test ./internal/cmds -run TestSiteDocsJSON -update-site`,
which fails when they're stale); gotcha rules from site/docs/gotchas.json; prices from
site/prices.json (the calculator's file); per-runtime behaviour from the tables in
internal/docs/topics/*.md; and only what the code can't know (vendor facts, each with a source URL
and an as-of date, and our own "choose it if" wording) from site/compare.json.

check() fails the build when any of those disagree: an item the code supports that compare.json
or a docs table lacks (or the reverse), a gotcha rule nobody sorted, a fact without a source, the
landing page's logo grid, the guide template's lists or the savings figures in the copy no longer
matching the data.
"""
import datetime, html, json, os, re

import docsite

SITE = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.normpath(os.path.join(SITE, ".."))
TOPICS = os.path.join(REPO_ROOT, "internal", "docs", "topics")
REPO = docsite.REPO

PAGES = {
    "paas-platforms": "/compare/paas-platforms/",
    "self-hosted-paas": "/compare/self-hosted-paas/",
    "vps-providers": "/compare/vps-providers/",
}
NAV_LABELS = {  # short names for the footer, nav and cross-links
    "paas-platforms": "PaaS platforms compared",
    "self-hosted-paas": "Self-hosted PaaS compared",
    "vps-providers": "VPS providers compared",
}
# How the CLI's areas (internal/providers/geo.go) read on the page. check() fails on a new one.
AREAS = {"us-east": "US East", "us-central": "US Central", "us-west": "US West", "ca": "Canada",
         "sa": "South America", "eu-west": "Western Europe", "eu-central": "Central Europe",
         "eu-north": "Northern Europe", "in": "India", "ap-southeast": "Southeast Asia",
         "ap-northeast": "Northeast Asia", "au": "Australia", "af": "Africa"}
TRADEMARKS = ("Product names are trademarks of their owners. PaaSOut is an independent open-source project, "
              "not affiliated with or endorsed by them.")
SIZES = [2048, 4096, 8192, 16384]
# The words prose uses for each platform (prices.json platforms) and provider (the CLI's), for the
# check that a sentence listing most of them lists them all.
PLATFORM_WORDS = ["App Platform", "Heroku", "Render", "Railway", "Fly", "Vercel", "Netlify"]
PROVIDER_WORDS = ["DigitalOcean", "Hetzner", "Vultr", "Linode", "Lightsail", "Scaleway"]
# Sentences that name a deliberate subset (a substring of each is enough).
SUBSETS_OK = [
    "reads apps from DigitalOcean App Platform, Heroku, Render, Railway, Fly.io and Docker Compose files",  # Vercel and Netlify follow
    "joins a private network you choose (DigitalOcean, Hetzner, Vultr, Linode, Scaleway)",  # Lightsail has no VPC option
    "Heroku config vars, Render env vars, Railway variables, Vercel's encrypted variables, Netlify's variables",  # the APIs that return values
    "With an API source that returns variable values (Heroku, Render, Railway, Vercel, Netlify)",  # same
]
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")

esc = docsite.esc


def load(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


def load_json(*parts):
    return json.loads(load(os.path.join(SITE, *parts)))


def human_date(iso):
    d = datetime.date.fromisoformat(iso)
    return "%s %d, %d" % (d.strftime("%B"), d.day, d.year)


def money(n, cents=False):
    if cents and abs(n - round(n)) > 0.004:
        return "$%.2f" % n
    return "$%d" % int(n + 0.5)


def gb(mb):
    return ("%g GB" % (mb / 1024)) if mb >= 1024 else "%d MB" % mb


def pct(saving, current):
    return int(saving / current * 100 + 0.5) if current > 0 else 0  # Math.round, as the calculator


AFFILIATES = {k: v for k, v in json.load(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "affiliates.json"), encoding="utf-8")).items() if not k.startswith("_")}


def site_link(item):
    """A provider's own site; its affiliate link (site/affiliates.json) when there is one, labelled."""
    label = esc(re.sub(r"^https://(www\.)?", "", item["site"]).rstrip("/"))
    if (item.get("anchor") or "") in AFFILIATES:  # the build adds the code and rel="sponsored"
        return ext(item["site"], label) + " (affiliate link)"
    return ext(item["site"], label)


def ext(url, text):
    """A link to a site that isn't ours (see site/README.md, Outbound links)."""
    return '<a href="%s" rel="nofollow noopener noreferrer">%s</a>' % (esc(url), text)


def source_link(fact):
    """The fact's source: the vendor's page (nofollow), or the docs topic it comes from."""
    url = fact["url"]
    if url.startswith("internal/docs/topics/"):
        slug = os.path.basename(url)[:-3]
        return '<a class="src" href="/docs/%s/">docs: %s</a>' % (slug, esc(docsite.LABELS.get(slug, slug)))
    host = re.sub(r"^https?://(www\.)?", "", url).split("/")[0]
    return '<a class="src" href="%s" rel="nofollow noopener noreferrer">%s</a>' % (esc(url), esc(host))


def fact_li(fact):
    return '<li>%s <span class="asof">%s, checked %s</span></li>' % (
        esc(fact["text"]), source_link(fact), esc(human_date(fact["as_of"])))


# ---------- The calculator's arithmetic (Landing-Page.dc.html, calc()) ----------

def typical_app(landing):
    """The calculator's "typical small app", read from the landing page so both use the same one."""
    m = re.search(r"typical = \{([^}]*)\}", landing)
    if not m:
        raise SystemExit("Landing-Page.dc.html: no `typical = {...}` in the calculator; update comparesite.typical_app")
    t = {}
    for k, v in re.findall(r"(\w+): ('[^']*'|true|false|\d+)", m.group(1)):
        t[k] = v.strip("'") if v.startswith("'") else (v == "true" if v in ("true", "false") else int(v))
    need = {"web", "webSize", "workers", "workerSize", "dbs", "moveDb", "storage"}
    if not need <= set(t):
        raise SystemExit("Landing-Page.dc.html: the calculator's typical app lacks %s" % sorted(need - set(t)))
    return t


def calc(prices, plat, prov, app, move_db):
    """What app costs on plat today and on prov afterwards: the calculator's calc() in services mode."""
    sizes = sorted(plat["sizes"], key=lambda s: s["ram_mb"])

    def price_of(ram):
        up = next((s for s in sizes if s["ram_mb"] >= ram), sizes[-1] if sizes else {"price": 0})
        return up["price"]

    def sized(ram):
        return max(ram + prices["sizing"]["overhead_mb"], prices["sizing"].get("min_mb") or 2048)

    db_cost = app["dbs"] * plat["managed_db_price"]
    storage = prices.get("storage_price", 0) if app["storage"] else 0
    current = app["web"] * price_of(app["webSize"]) + app["workers"] * price_of(app["workerSize"]) + db_cost + storage
    need = sized(app["web"] * app["webSize"] + app["workers"] * app["workerSize"] + (app["dbs"] * 512 if move_db else 0))
    kept = 0 if move_db else db_cost
    servers = sorted(prov["servers"], key=lambda s: s["ram_mb"])
    sv = next((s for s in servers if s["ram_mb"] >= need), None)
    n = 1
    if sv is None:
        sv = servers[-1]
        n = -(-need // sv["ram_mb"])
    after = sv["price"] * n + kept + storage
    return {"current": current, "after": after, "saving": current - after, "server": sv, "n": n, "need": need,
            "pct": pct(current - after, current)}


# ---------- Markdown tables in the docs topics ----------

def md_table(text, first_header_cell):
    """The pipe table whose header row starts with first_header_cell, as a list of rows of cells."""
    lines = text.split("\n")
    for i, l in enumerate(lines):
        cells = [c.strip() for c in l.strip().strip("|").split("|")] if l.lstrip().startswith("|") else None
        if cells and cells[0] == first_header_cell:
            rows = [cells]
            for l2 in lines[i + 2:]:
                if not l2.lstrip().startswith("|"):
                    break
                rows.append([c.strip() for c in l2.strip().strip("|").split("|")])
            return rows
    return None


def md_section(text, heading):
    """The Markdown under a heading, up to the next heading of the same or a higher level."""
    m = re.search(r"(?m)^(#+) %s\s*$" % re.escape(heading), text)
    if not m:
        return None
    level = len(m.group(1))
    rest = text[m.end():]
    nxt = re.search(r"(?m)^#{1,%d} " % level, rest)
    return rest[:nxt.start()] if nxt else rest


def inline(md):
    return docsite.Converter(set(), []).inline(md, link=True)


def md_html(md):
    return docsite.Converter(set(), []).convert(md)[1].replace(' class="lede"', "")


# ---------- Checks ----------

def walk_facts(node, where, out):
    """Every {text, url, as_of} fact in compare.json, with where it is."""
    if isinstance(node, dict):
        if "url" in node or "as_of" in node or ("text" in node and len(node) <= 3):
            out.append((where, node))
            return
        for k, v in node.items():
            walk_facts(v, where + "." + k, out)
    elif isinstance(node, list):
        for i, v in enumerate(node):
            walk_facts(v, "%s[%d]" % (where, i), out)


def sentences(text):
    text = re.sub(r"<(script|style)\b.*?</\1>", " ", text, flags=re.S)
    text = re.sub(r"</?(p|li|div|dt|dd|h\d|td|th|tr|summary|section|br)\b[^>]*>", "\n", text)
    text = html.unescape(re.sub(r"<[^>]+>", " ", text))
    out = []
    for para in re.split(r"\n\s*\n|\n(?=\s*[-|#])", text):
        out += re.split(r"(?<=[.!?:])\s+(?=[A-Z`(])", " ".join(para.split()))
    return out


def check(d):
    errs = []
    prices, cmp_, srcs, tg, rules = d["prices"], d["compare"], d["sources"], d["targets"], d["rules"]
    kinds = {s["kind"] for s in srcs}
    rts = {r["name"] for r in tg["runtimes"]}
    provs = {p["name"] for p in tg["providers"]}
    own = [p["id"] for p in prices["providers"] if p.get("own")]

    def same(label, want, got, fix):
        if set(want) != set(got):
            errs.append("%s: missing %s, extra %s (%s)" % (label, sorted(set(want) - set(got)) or "none",
                                                           sorted(set(got) - set(want)) or "none", fix))

    same("compare.json sources vs the CLI's sources (site/docs/sources.json)", kinds, cmp_["sources"], "add or remove the platform in site/compare.json")
    same("compare.json runtimes vs the CLI's runtimes (site/docs/targets.json)", rts, cmp_["runtimes"], "add or remove the runtime in site/compare.json")
    same("compare.json servers vs the CLI's providers plus prices.json's own server", provs | set(own), cmp_["servers"], "add or remove the provider in site/compare.json")
    same("prices.json providers vs the CLI's providers", provs | set(own), [p["id"] for p in prices["providers"]], "add or remove the provider in site/prices.json")
    price_ids = [s["price_id"] for s in cmp_["sources"].values() if s.get("price_id")]
    same("prices.json platforms vs compare.json sources' price_id", price_ids, [p["id"] for p in prices["platforms"]], "set price_id in site/compare.json or add the platform to prices.json")
    same("build.py SOURCE_SLUGS (guide URLs) vs prices.json platforms", [p["id"] for p in prices["platforms"]], d["source_slugs"], "update SOURCE_SLUGS in site/build.py")
    same("build.py TARGET_SLUGS (guide URLs) vs prices.json providers", [p["id"] for p in prices["providers"]], d["target_slugs"], "update TARGET_SLUGS in site/build.py")

    # Every fact has a source and a date; repo sources must exist.
    facts = []
    walk_facts(cmp_, "compare.json", facts)
    today = datetime.date.today().isoformat()
    for where, f in facts:
        if set(f) != {"text", "url", "as_of"}:
            errs.append("%s: a fact needs exactly text, url and as_of (has %s)" % (where, sorted(f)))
            continue
        if not f["text"].strip():
            errs.append("%s: empty fact" % where)
        u = f["url"]
        if not (u.startswith("https://") or (u.startswith("internal/docs/topics/") and os.path.exists(os.path.join(REPO_ROOT, u)))):
            errs.append("%s: url must be the vendor's https page or an existing internal/docs/topics file (%s)" % (where, u))
        if not DATE_RE.match(str(f["as_of"])) or f["as_of"] > today:
            errs.append("%s: as_of must be a past YYYY-MM-DD date (%s)" % (where, f["as_of"]))
    for group in ("runtimes",):
        for k, r in cmp_[group].items():
            for field in ("licence", "volumes"):
                if not isinstance(r.get(field), dict):
                    errs.append("compare.json %s.%s.%s must be a fact {text, url, as_of}" % (group, k, field))
    for k, s in cmp_["servers"].items():
        if k not in own and not isinstance(s.get("line"), dict):
            errs.append("compare.json servers.%s.line must be a fact {text, url, as_of}" % k)
    for group in ("sources", "runtimes", "servers"):
        for k, item in cmp_[group].items():
            if item.get("site") and not item["site"].startswith("https://"):
                errs.append("compare.json %s.%s.site must be https" % (group, k))
    # Volumes paths are the docs' own.
    rt_md = d["topics"]["runtimes"]
    for k, r in cmp_["runtimes"].items():
        path = r["volumes"]["text"].split(" ")[-1] if isinstance(r.get("volumes"), dict) else ""
        if path and path not in rt_md:
            errs.append("compare.json runtimes.%s.volumes: %s isn't in internal/docs/topics/runtimes.md" % (k, path))

    # Every gotcha rule is sorted into handled / noted / flagged, once, for the platform it's for.
    by_kind = {}
    for r in rules:
        for k in (r.get("sources") or [""]):
            by_kind.setdefault(k, set()).add(r["id"])
    buckets = dict((k, v) for k, v in cmp_["sources"].items())
    buckets[""] = cmp_["every_platform"]
    for k, item in buckets.items():
        listed = item.get("handled", []) + item.get("noted", []) + item.get("flagged", [])
        dup = sorted({x for x in listed if listed.count(x) > 1})
        if dup:
            errs.append("compare.json %s: rules listed twice: %s" % (k or "every_platform", dup))
        same("compare.json %s handled/noted/flagged vs the gotcha rules for it (site/docs/gotchas.json)" % (k or "every_platform"),
             by_kind.get(k, set()), listed, "sort the rule into one of the three lists")

    # The docs' runtime tables name every runtime.
    t = md_table(rt_md, "")
    if not t or set(t[0][1:]) != rts:
        errs.append("internal/docs/topics/runtimes.md: the first table's columns %s aren't the runtimes %s" % (t[0][1:] if t else None, sorted(rts)))
    t = md_table(d["topics"]["deploy-on-push"], "Runtime")
    if not t or {r[0] for r in t[1:]} != rts:
        errs.append("internal/docs/topics/deploy-on-push.md: the Runtime table's rows aren't the runtimes %s" % sorted(rts))
    if md_section(d["topics"]["servers"], "First boot") is None:
        errs.append("internal/docs/topics/servers.md: no '### First boot' section (the VPS page shows it)")
    for p in tg["providers"]:
        for r in p.get("regions") or []:
            for a in r["for"]:
                if a not in AREAS:
                    errs.append("targets.json: area %r has no label in comparesite.AREAS" % a)

    # The landing page's logo grid: one tile per platform, runtime and server, linking here.
    rows = re.findall(r'<ul class="wk-row( wk-(\d+))?"[^>]*>(.*?)</ul>', d["landing"], re.S)
    want = [
        ("From", PAGES["paas-platforms"], {s["anchor"] for s in cmp_["sources"].values()}),
        ("Runs on", PAGES["self-hosted-paas"], {r["anchor"] for r in cmp_["runtimes"].values()}),
        ("Onto", PAGES["vps-providers"], {s["anchor"] for s in cmp_["servers"].values()}),
    ]
    if len(rows) != len(want):
        errs.append("Landing-Page.dc.html: expected %d logo grid rows, found %d" % (len(want), len(rows)))
    for (label, page, anchors), (_, cols, row) in zip(want, rows):
        tiles = re.findall(r"<li>(.*?)</li>", row, re.S)
        if cols != str(len(tiles)):
            # The row's CSS (wk-8, wk-6, wk-7 in the landing page) lays out exactly that many tiles.
            errs.append("Landing-Page.dc.html logo grid %r: %d tiles in a wk-%s row; give it a layout for %d (see the .wk-row CSS)" % (label, len(tiles), cols or "?", len(tiles)))
        hrefs = [re.search(r'href="([^"]*)"', t_).group(1) if 'href="' in t_ else "" for t_ in tiles]
        if "target=" in row or "opens in a new tab" in row:
            errs.append("Landing-Page.dc.html logo grid %r: internal tiles shouldn't open a new tab or say so" % label)
        got = set()
        for h in hrefs:
            if not h.startswith(page + "#"):
                errs.append("Landing-Page.dc.html logo grid %r: tile links to %r, not %s#<anchor>" % (label, h, page))
            else:
                got.add(h.split("#", 1)[1])
        same("Landing-Page.dc.html logo grid %r tiles vs compare.json" % label, anchors, got, "add, remove or relink the tile")

    # The guide template lists every platform's quirks and offers every id.
    g = d["guide"]
    dts = re.findall(r"<dt[^>]*>(.*?)</dt>", g)
    same("Migration-Guide.dc.html quirks list (<dt>) vs prices.json platforms", [p["name"] for p in prices["platforms"]], dts, "add the platform's quirks to the guide template")
    for prop, ids in (("fromId", [p["id"] for p in prices["platforms"]]), ("toId", [p["id"] for p in prices["providers"]])):
        m = re.search(r"&quot;%s&quot;:\{[^}]*?&quot;options&quot;:\[(.*?)\]" % prop, g)
        got = re.findall(r"&quot;([^&]+)&quot;", m.group(1)) if m else []
        same("Migration-Guide.dc.html %s options vs prices.json" % prop, ids, got, "update the options in data-props")

    # Savings figures written in the copy match prices.json and the calculator's arithmetic.
    errs += savings_copy_errors(d)

    # Sentences that list most of the platforms or providers list them all, unless the subset is
    # deliberate (SUBSETS_OK). Runtimes aren't checked: "Coolify, Dokploy, Kamal or Dokku" (every
    # alternative to the default) is a natural subset.
    names = {"platforms": PLATFORM_WORDS, "providers": PROVIDER_WORDS}
    if len(PLATFORM_WORDS) != len(prices["platforms"]) or len(PROVIDER_WORDS) != len(provs):
        errs.append("comparesite.PLATFORM_WORDS / PROVIDER_WORDS are out of step with prices.json and the CLI's providers; update them")
    for label, text in d["prose"].items():
        for s in sentences(text):
            if any(ok in s for ok in SUBSETS_OK):
                continue
            for kind, group in names.items():
                hit = [w for w in group if re.search(r"\b%s\b" % re.escape(w), s)]
                if 4 <= len(hit) < len(group) and len(hit) >= len(group) - 2:
                    missing = [w for w in group if w not in hit]
                    errs.append("%s: a sentence lists %s but not %s (add them, or add the sentence to SUBSETS_OK "
                                "in site/comparesite.py if the subset is deliberate): %r" % (label, kind, ", ".join(missing), s[:200]))
    if errs:
        raise SystemExit("The site's data disagree:\n  - " + "\n  - ".join(errs))


def savings_copy_errors(d):
    """The guide template, the landing page's FAQ and llms.txt quote the typical App Platform app's
    savings. Recompute them and fail if the copy says something else."""
    prices, app = d["prices"], d["typical"]
    # The copy quotes the App Platform example, plus Heroku's figure for the same app; the hero card
    # starts on whichever platform `typical.from` names, and computes its own numbers live.
    plat = next(p for p in prices["platforms"] if p["id"] == "app-platform")
    hk = calc(prices, next(p for p in prices["platforms"] if p["id"] == "heroku"), next(p for p in prices["providers"] if p["id"] == "hetzner"), app, True)
    het = next(p for p in prices["providers"] if p["id"] == "hetzner")
    do = next(p for p in prices["providers"] if p["id"] == "digitalocean")
    h = calc(prices, plat, het, app, True)
    o = calc(prices, plat, do, app, True)
    want = {
        "guide": ["about %s a month" % money(h["current"]), "about %s a month on a Hetzner %s server" % (money(h["after"]), gb(h["server"]["ram_mb"])),
                  "about %d%% less, or %s a year" % (h["pct"], money(h["saving"] * 12)), "about %d%% less" % o["pct"],
                  "The same app on Heroku saves about %d%% (%s to %s a month)" % (hk["pct"], money(hk["current"]), money(hk["after"]))],
        "landing": ["about %s a month" % money(h["current"]), "about %s a month on a Hetzner %s server" % (money(h["after"]), gb(h["server"]["ram_mb"])),
                    "about %s a year saved" % money(h["saving"] * 12), "A typical App Platform app saves about %d%%." % h["pct"]],
        "llms": ["about %s/mo" % money(h["current"]), "about %s/mo on a Hetzner %s server" % (money(h["after"]), gb(h["server"]["ram_mb"])),
                 "about %d%% less, %s/yr" % (h["pct"], money(h["saving"] * 12)), "About %d%% less on a DigitalOcean Droplet" % o["pct"],
                 "The same app on Heroku saves about %d%% (about %s/mo to %s/mo)." % (hk["pct"], money(hk["current"]), money(hk["after"]))],
    }
    texts = {"guide": d["guide"], "landing": d["landing"], "llms": d["llms"]}
    errs = []
    for k, phrases in want.items():
        for ph in phrases:
            if ph not in texts[k]:
                errs.append("%s: expected the savings phrase %r (from prices.json); update the copy" % (
                    {"guide": "Migration-Guide.dc.html", "landing": "Landing-Page.dc.html", "llms": "llms.txt"}[k], ph))
    return errs


# ---------- Page shell ----------

def head(title, description, url, social, css_v, jsonld):
    h = docsite.head(title, description, url, social, {"css": css_v})
    ld = "".join('<script type="application/ld+json">%s</script>\n' % json.dumps(x, ensure_ascii=False, separators=(",", ":")).replace("</", "<\\/") for x in jsonld)
    return h.replace("</head>", '<link rel="stylesheet" href="/compare/compare.css?v=%s">\n%s</head>' % (css_v, ld), 1)


def header():
    return """<a class="skip" href="#content">Skip to content</a>
<header class="top"><div class="top-in">
  <a class="brand" href="/" aria-label="PaaSOut home"><span style="font-size:23px">%s</span></a>
  <nav aria-label="Main">
    <a href="/docs/">Docs</a>
    <a href="/compare/" aria-current="true">Compare</a>
    <a href="%s" class="hide-sm">GitHub</a>
    <button type="button" class="theme-btn" aria-label="Switch between light and dark mode">Dark</button>
  </nav>
</div></header>
""" % (docsite.WORDMARK, REPO)


THEME_JS = """<script>(function(){var r=document.documentElement,b=document.querySelector('.theme-btn');if(!b)return;
function d(){return getComputedStyle(r).colorScheme.indexOf('dark')>=0}function s(){b.textContent=d()?'Light':'Dark'}s();
b.addEventListener('click',function(){var t=d()?'light':'dark';r.dataset.theme=t;try{localStorage.setItem('paasout-theme',t)}catch(e){}s()})})();</script>"""


def footer():
    links = "".join('<a href="%s">%s</a>' % (PAGES[k], esc(NAV_LABELS[k])) for k in PAGES)
    return """<footer class="cfoot"><div class="cfoot-in">
  <nav aria-label="Compare"><strong>Compare</strong><a href="/compare/">All comparisons</a>%s</nav>
  <nav aria-label="Project"><strong>PaaSOut</strong><a href="/">PaaSOut.com</a><a href="/docs/">Documentation</a><a href="/docs/getting-started/">Getting started</a><a href="%s">GitHub</a></nav>
  <p>%s Prices are providers' list prices and change often; the plan always shows the current one before anything is created.</p>
</div></footer>
""" % (links, REPO, esc(TRADEMARKS))


def crumbs_html(items):
    parts = []
    for i, (name, path) in enumerate(items):
        if i == len(items) - 1:
            parts.append('<span aria-current="page">%s</span>' % esc(name))
        else:
            parts.append('<a href="%s">%s</a>' % (path, esc(name)))
    return '<nav class="crumbs" aria-label="Breadcrumb">%s</nav>' % "<span>/</span>".join(parts)


def breadcrumb_ld(items, origin):
    return {"@context": "https://schema.org", "@type": "BreadcrumbList", "itemListElement": [
        {"@type": "ListItem", "position": i + 1, "name": n, "item": origin + p} for i, (n, p) in enumerate(items)]}


def faq_ld(faqs):
    return {"@context": "https://schema.org", "@type": "FAQPage", "mainEntity": [
        {"@type": "Question", "name": q, "acceptedAnswer": {"@type": "Answer", "text": re.sub(r"<[^>]+>", "", a)}} for q, a in faqs]}


def faq_html(faqs):
    return '<h2 id="questions">Questions</h2><div class="faq">%s</div>' % "".join(
        "<details><summary>%s</summary><p>%s</p></details>" % (esc(q), a) for q, a in faqs)


def page(d, path, title, description, h1, lede, body, crumbs, faqs=None, toc=None):
    url = d["origin"] + path
    ld = [breadcrumb_ld(crumbs, d["origin"])]
    if faqs:
        ld.append(faq_ld(faqs))
    toc_html = ""
    if toc:
        toc_html = '<details class="mtoc ctoc" open><summary>On this page</summary><ul>%s</ul></details>' % "".join(
            '<li><a href="#%s">%s</a></li>' % (a, esc(t)) for a, t in toc)
    # A table's caption goes above its scrolling box, so it never scrolls out of view on a phone.
    body = re.sub(r'<div class="(tbl [^"]*)"><table><caption>(.*?)</caption>', r'<p class="tbl-cap">\2</p><div class="\1"><table>', body)
    main = '<main class="cmain" id="content"><article class="doc cdoc">%s<h1>%s</h1><p class="lede">%s</p>%s%s%s</article></main>' % (
        crumbs_html(crumbs), esc(h1), lede, toc_html, body, faq_html(faqs) if faqs else "")
    return "\n".join([head(title, description, url, d["social"], d["css_v"], ld), "<body>", "<!--email_off-->", header(), main,
                      footer(), THEME_JS, "<!--/email_off-->", "</body>", "</html>", ""])


# ---------- Shared pieces ----------

def guide_path(d, src_price_id, tgt_id):
    return "/migrate/%s-to-%s/" % (d["source_slugs"][src_price_id], d["target_slugs"][tgt_id])


def provider_label(d, pid):
    p = next(x for x in d["prices"]["providers"] if x["id"] == pid)
    return "your own server" if p.get("own") else p["name"]


def related(d, here):
    others = [k for k in PAGES if k != here]
    return '<div class="related"><div class="kicker">Compare next</div>%s<a class="card" href="/compare/"><strong>All comparisons</strong><span>The hub, with every migration guide.</span></a></div>' % "".join(
        '<a class="card" href="%s"><strong>%s</strong><span>%s</span></a>' % (PAGES[k], esc(NAV_LABELS[k]), esc(d["blurbs"][k])) for k in others)


def as_of_note(d):
    return '<p class="asof-note">Prices: list prices in USD a month, as of <time datetime="%s">%s</time>, from <a href="/prices.json">prices.json</a> (the calculator\'s file, with a source for every number).</p>' % (
        d["prices"]["as_of"], human_date(d["prices"]["as_of"]))


def rule_list(d, ids, cls):
    titles = {r["id"]: r["title"] for r in d["rules"]}
    return '<ul class="rules-%s">%s</ul>' % (cls, "".join(
        '<li><a href="/docs/gotchas/#rule-%s">%s</a></li>' % (esc(i), inline(titles[i])) for i in sorted(ids, key=lambda i: titles[i].lower())))


# ---------- /compare/paas-platforms/ ----------

def platform_rows(d):
    """Per platform: what the typical app costs today and on a server, from prices.json."""
    prices, app = d["prices"], d["typical"]
    provs = [p for p in prices["providers"] if not p.get("own")]
    out = {}
    for kind, item in d["compare"]["sources"].items():
        plat = next((p for p in prices["platforms"] if p["id"] == item.get("price_id")), None)
        row = {"plat": plat}
        if plat and plat["sizes"]:
            moved = [(p, calc(prices, plat, p, app, True)) for p in provs]
            kept = [(p, calc(prices, plat, p, app, False)) for p in provs]
            row["current"] = moved[0][1]["current"]
            row["moved"] = sorted(moved, key=lambda x: x[1]["after"])
            row["kept"] = sorted(kept, key=lambda x: x[1]["after"])
        out[kind] = row
    return out


def server_range(d, ram):
    rows = []
    for p in d["prices"]["providers"]:
        s = next((s for s in p["servers"] if s["ram_mb"] == ram), None)
        if s:
            rows.append((s["price"], p, s))
    rows.sort(key=lambda x: x[0])
    return rows


def platforms_page(d):
    cmp_, prices, app = d["compare"], d["prices"], d["typical"]
    rows = platform_rows(d)
    src_by_kind = {}
    for s in d["sources"]:
        src_by_kind.setdefault(s["kind"], []).append(s)
    order = [k for k in cmp_["sources"]]
    titles = {r["id"]: r["title"] for r in d["rules"]}
    typical_desc = "%d web service at %s, %d workers at %s each, %d managed Postgres database and %s of object storage" % (
        app["web"], gb(app["webSize"]), app["workers"], gb(app["workerSize"]), app["dbs"], money(prices["storage_price"]))
    two = server_range(d, 2048)

    # The table.
    trs = []
    for k in order:
        item, r = cmp_["sources"][k], rows[k]
        n_h, n_n, n_f = len(item["handled"]), len(item["noted"]), len(item["flagged"])
        if "current" in r:
            lo, hi = r["moved"][0], r["moved"][-1]
            today = "<strong>%s</strong>/mo" % money(r["current"])
            after = "%s to %s/mo" % (money(lo[1]["after"]), money(hi[1]["after"]))
            save = "%d%% to %d%%" % (hi[1]["pct"], lo[1]["pct"])
        elif r["plat"]:
            today = "Usage-billed"
            after = "from %s/mo (2 GB)" % money(two[0][0], True)
            save = "your bill decides"
        else:
            today = "Your server today"
            after = "from %s/mo (2 GB)" % money(two[0][0], True)
            save = "n/a"
        api = next((s for s in src_by_kind[k] if s.get("prefix")), None)
        start = "<code>%s:&lt;app&gt;</code>" % esc(api["prefix"]) if api else "<code>%s</code>" % esc(src_by_kind[k][0]["refs"][0])
        checks = '<span class="chk"><b>%d</b> handled</span> <span class="chk"><b>%d</b> worth knowing</span> <span class="chk"><b>%d</b> flagged</span>' % (n_h, n_n, n_f)
        trs.append('<tr><th scope="row"><a href="#%s">%s</a></th><td class="nw">%s</td><td class="nw">%s</td><td class="nw">%s</td><td>%s</td><td>%s</td></tr>' % (
            item["anchor"], esc(item["name"]), today, after, save, checks, start))
    table = ('<div class="tbl wide-tbl"><table><caption>The typical small app (%s), today and on a 4 GB server with the database moved; '
             'and the platform-specific checks <code>paasout analyze</code> runs. Every platform also gets the %d checks below.</caption>'
             '<thead><tr><th scope="col">Platform</th><th scope="col">Typical app today</th><th scope="col">Same app on a server</th><th scope="col">You save</th>'
             '<th scope="col">%s checks</th><th scope="col">Start with</th></tr></thead><tbody>%s</tbody></table></div>') % (
        esc(typical_desc), len(cmp_["every_platform"]["handled"]) + len(cmp_["every_platform"]["noted"]) + len(cmp_["every_platform"]["flagged"]), "Platform", "".join(trs))

    # Biggest and smallest savers, for the intro and the FAQ.
    sized = [(k, rows[k]) for k in order if "current" in rows[k]]
    best = max(sized, key=lambda x: x[1]["moved"][0][1]["pct"])
    worst = min(sized, key=lambda x: x[1]["moved"][0][1]["pct"])
    not_worth = [k for k, r in sized if r["kept"][0][1]["saving"] <= 0]

    body = [as_of_note(d), table]
    body.append('<p>How to read it: <strong>handled for you</strong> means PaaSOut sets up the equivalent on the server when the app uses it; '
                '<strong>worth knowing</strong> is a difference the plan points out with nothing to do; <strong>flagged for you</strong> means the plan '
                'shows a warning or a blocker with the fix, because a person has to decide or act. Each platform\'s list is below, and every rule is on '
                '<a href="/docs/gotchas/">the gotchas page</a>.</p>')

    ep = cmp_["every_platform"]
    body.append('<h2 id="every-platform">What every PaaS does for you, and what moves with PaaSOut</h2>')
    body.append('<p>Whichever platform you leave, the app\'s shape moves as it is: web services, workers, cron jobs, pre-deploy and release commands, '
                'static sites, environment variables (secret values go only to your server) and custom domains, which switch over when you change DNS. '
                'Databases stay attached by default, or move onto the server with <code>--databases move</code> and a verified copy '
                '(<a href="/docs/databases/">how</a>). Then PaaSOut checks for what the platform did quietly:</p>')
    body.append('<div class="cols3"><div><h3>Handled for you</h3>%s</div><div><h3>Worth knowing</h3>%s</div><div><h3>Flagged for you</h3>%s</div></div>' % (
        rule_list(d, ep["handled"], "h"), rule_list(d, ep["noted"], "n"), rule_list(d, ep["flagged"], "f")))
    body.append('<p>File storage (Spaces, S3, R2) and CDNs stay where they are, and you can keep any database or component on the old platform with '
                '<code>--keep</code> (<a href="/docs/keep-and-skip/">move only part of an app</a>).</p>')

    toc = [("every-platform", "Every platform")]
    for k in order:
        item, r = cmp_["sources"][k], rows[k]
        a = item["anchor"]
        toc.append((a, item["name"]))
        plat = r["plat"]
        verb = "Leaving" if plat else "Moving off"
        body.append('<section class="platform" aria-labelledby="%s"><h2 id="%s">%s %s</h2>' % (a, a, verb, esc(item["name"])))
        body.append("<p>%s</p>" % inline(item["intro"]))
        # Cost.
        if "current" in r:
            lo, hi = r["moved"][0], r["moved"][-1]
            klo, khi = r["kept"][0], r["kept"][-1]
            sv = lo[1]["server"]
            cost = ('<p>At list prices the typical small app costs about <strong>%s a month</strong> on %s. With the database moved onto it, it needs a %s server: '
                    '%s a month on %s (%s) up to %s on %s, storage included, so about %d%% to %d%% less. ') % (
                money(r["current"]), esc(item["name"]), gb(sv["ram_mb"]), money(lo[1]["after"]), esc(lo[0]["name"]), esc(sv["name"]),
                money(hi[1]["after"]), esc(hi[0]["name"]), hi[1]["pct"], lo[1]["pct"])
            if klo[1]["saving"] <= 0:
                cost += ('Keep the managed database attached instead and the same app costs %s to %s a month: <strong>more than today</strong>, '
                         'so for an app this size it\'s only worth moving if the database moves too.</p>') % (money(klo[1]["after"]), money(khi[1]["after"]))
            elif klo[1]["pct"] < 25:
                cost += ('Keep the managed database attached and it costs %s to %s a month, only %d%% less at best: the database is most of the saving.</p>') % (
                    money(klo[1]["after"]), money(khi[1]["after"]), klo[1]["pct"])
            else:
                cost += ('Keep the managed database attached and it still costs %s to %s a month, %d%% less at best.</p>') % (
                    money(klo[1]["after"]), money(khi[1]["after"]), klo[1]["pct"])
            cost += '<p class="calc-link"><a href="/?from=%s&amp;to=%s#calculator">Try your own numbers in the calculator</a></p>' % (plat["id"], lo[0]["id"])
        elif plat:
            cost = ('<p>%s bills by usage, so there\'s no typical figure to quote honestly. A 2 GB server costs %s to %s a month '
                    '(%s on %s, %s on %s); put your last bill in the calculator to see whether that\'s less. A small static site that fits '
                    'in a free or entry plan won\'t save anything by moving.</p><p class="calc-link"><a href="/?from=%s&amp;to=%s#calculator">Compare with your bill</a></p>') % (
                esc(item["name"]), money(two[0][0], True), money(two[-1][0], True), money(two[0][0], True), esc(two[0][1]["name"]),
                money(two[-1][0], True), esc(two[-1][1]["name"]), plat["id"], two[0][1]["id"])
        else:
            cost = ('<p>You already pay for wherever it runs now, so moving saves only if the new server costs less than the old one. A 2 GB server '
                    'starts at %s a month (%s); see the <a href="%s">VPS comparison</a> for every size.</p>') % (
                money(two[0][0], True), esc(two[0][1]["name"]), PAGES["vps-providers"])
        body.append('<h3 id="%s-cost">What it costs today, and on a server</h3>%s' % (a, cost))
        if item["facts"]:
            body.append('<ul class="facts-list">%s</ul>' % "".join(fact_li(f) for f in item["facts"]))
        # Gotchas.
        body.append('<h3 id="%s-checks">What %s does that you\'ll need to replace</h3>' % (a, esc(item["name"])))
        n = len(item["handled"]) + len(item["noted"]) + len(item["flagged"])
        body.append('<p>On top of the checks every platform gets, <code>paasout analyze</code> runs %d %s checks. Only the ones that apply to your app show up.</p>' % (n, esc(item["name"])))
        cols = []
        for lst, label, cls in ((item["handled"], "Handled for you", "h"), (item["noted"], "Worth knowing", "n"), (item["flagged"], "Flagged for you", "f")):
            if lst:
                cols.append("<div><h4>%s</h4>%s</div>" % (label, rule_list(d, lst, cls)))
        body.append('<div class="cols3">%s</div>' % "".join(cols))
        # Secrets, reading the app.
        srcs = src_by_kind[k]
        secrets = [s for s in srcs if s.get("secrets")]
        body.append('<h3 id="%s-start">How to start</h3>' % a)
        reads = "; ".join("%s: %s" % (esc(s["title"]), ", ".join("<code>%s</code>" % esc(x) for x in s["refs"])) for s in srcs)
        body.append("<p>PaaSOut reads %s from %s. Reading never changes anything on %s.</p>" % (
            esc(item["name"]), reads, esc(item["name"])))
        api = next((s for s in srcs if s.get("prefix")), None)
        if api:
            body.append("<p>Token: <code>%s</code>. %s</p>" % (esc(api["token_env"][0]), inline(api["token_help"])))
        if secrets:
            body.append("<p>Secrets: %s</p>" % inline(secrets[0]["secrets"]))
        ref = "%s:<app-name>" % api["prefix"] if api else srcs[0]["refs"][0]
        body.append(docsite.terminal(["# read-only: what the app runs, its secrets' names, the gotchas, the cost today",
                                      "paasout analyze %s" % ref], "cmd-" + a))
        # Guides.
        if plat:
            links = "".join('<li><a href="%s">%s to %s</a></li>' % (guide_path(d, plat["id"], p["id"]), esc(item["name"]), esc(provider_label(d, p["id"])))
                            for p in prices["providers"])
            body.append('<h3 id="%s-guides">Step-by-step guides from %s</h3><ul class="guides">%s</ul>' % (a, esc(item["name"]), links))
        if item.get("site"):
            body.append('<p class="vendor">%s\'s own site: %s</p>' % (esc(item["name"]), site_link(item)))
        body.append("</section>")

    body.append(related(d, "paas-platforms"))
    faqs = [
        ("Is moving off a PaaS worth it for a small app?",
         "Usually, if the database moves too. The typical small app (%s) saves the most leaving %s (about %d%% less on the cheapest 4 GB server) and the least leaving %s (about %d%%). "
         "Keep a managed database attached and a small app saves little%s. The calculator and <code>paasout plan</code> show your own numbers before anything changes." % (
             esc(typical_desc), esc(cmp_["sources"][best[0]]["name"]), best[1]["moved"][0][1]["pct"], esc(cmp_["sources"][worst[0]]["name"]),
             worst[1]["moved"][0][1]["pct"],
             (", and leaving %s it costs more than staying" % " or ".join(esc(cmp_["sources"][k]["name"]) for k in not_worth)) if not_worth else "")),
        ("Does PaaSOut change anything on my old platform?",
         "No. It only reads from the platform, with a read-only token where the platform offers one. Your app keeps running there while you test the new server on a preview URL, "
         "and you switch DNS yourself. Keep the old app paused, not deleted, until you're sure: pointing DNS back is the rollback."),
        ("What doesn't move automatically?",
         "Anything the platform runs that a server can't: serverless and edge functions, form handling, identity, platform add-ons, and jobs the platform's API can't show (such as Heroku Scheduler). "
         "<code>paasout analyze</code> flags each one your app uses, with the fix, before you plan anything."),
        ("Which platforms can PaaSOut read?",
         "%s, from the platform's API with a token or from the config file in your repo." % ", ".join(esc(cmp_["sources"][k]["name"]) for k in order)),
    ]
    names = [cmp_["sources"][k]["name"] for k in order if cmp_["sources"][k]["price_id"]]
    lede = ("%s compared side by side: what a typical small app costs on each today, what it costs on a server you control, and what each platform does for you that you'd need to replace. "
            "Prices come from each platform's list prices; the checks are the ones PaaSOut runs before it moves anything.") % (", ".join(names[:-1]) + " and " + names[-1])
    return page(d, PAGES["paas-platforms"],
                "PaaS platforms compared: Heroku alternatives and costs",
                "Heroku, Render, Railway, Fly.io, Vercel, Netlify and App Platform compared: what a small app costs, and what you'd replace on a server.",
                "PaaS platforms compared: what you pay, and what you'd replace", lede, "".join(body),
                [("PaaSOut", "/"), ("Compare", "/compare/"), ("PaaS platforms", PAGES["paas-platforms"])], faqs,
                toc + [("questions", "Questions")])


# ---------- /compare/self-hosted-paas/ ----------

def runtimes_page(d):
    cmp_ = d["compare"]
    rt_md, dop = d["topics"]["runtimes"], d["topics"]["deploy-on-push"]
    t = md_table(rt_md, "")
    names = t[0][1:]
    info = {r["name"]: r for r in d["targets"]["runtimes"]}
    order = names  # the docs' order
    dop_rows = {r[0]: r[1] for r in md_table(dop, "Runtime")[1:]}

    head_ = "".join('<th scope="col"><a href="#%s">%s</a></th>' % (cmp_["runtimes"][n]["anchor"], esc(cmp_["runtimes"][n]["name"])) for n in order)
    trs = []
    for row in t[1:]:
        trs.append('<tr><th scope="row">%s</th>%s</tr>' % (inline(row[0]), "".join("<td>%s</td>" % inline(c) for c in row[1:])))
    trs.append('<tr><th scope="row">Persistent volumes</th>%s</tr>' % "".join("<td>%s</td>" % inline("`%s`" % cmp_["runtimes"][n]["volumes"]["text"].split(" ")[-1]) for n in order))
    trs.append('<tr><th scope="row">Databases moved with a verified copy</th>%s</tr>' % "".join("<td>%s</td>" % ("yes" if info[n].get("data_move") else "no") for n in order))
    trs.append('<tr><th scope="row">Nightly database backups</th>%s</tr>' % "".join("<td>yes, 7 days kept</td>" for _ in order))
    trs.append('<tr><th scope="row">Licence</th>%s</tr>' % "".join("<td>%s</td>" % esc(cmp_["runtimes"][n]["licence"]["text"]) for n in order))
    trs.append('<tr><th scope="row">Suits</th>%s</tr>' % "".join("<td>%s</td>" % esc(cmp_["runtimes"][n]["suits"]) for n in order))
    table = ('<div class="tbl wide-tbl rt-tbl"><table><caption>What each runtime is, and what PaaSOut sets up on it. From the '
             '<a href="/docs/runtimes/">runtimes docs</a>; licences from each project\'s repository.</caption><thead><tr><th scope="col"></th>%s</tr></thead><tbody>%s</tbody></table></div>') % (head_, "".join(trs))
    body = [table]
    body.append('<p>Every runtime gets the same move: the app\'s services, workers and cron jobs, its variables and domains, databases recreated on the server '
                '(with <code>--databases move</code>), volumes mounted at the same paths, nightly backups of Postgres and MySQL, and '
                '<a href="/docs/remove/">a clean way to take the app off again</a>. Nothing is applied until a person approves the plan '
                '(<a href="/docs/approvals/">approvals</a>). One server runs one runtime, because it owns ports 80 and 443.</p>')
    pick = md_section(rt_md, "Which runtime to pick")
    if pick:
        body.append('<h2 id="which">Which runtime to pick, in one line each</h2>%s' % md_html(pick))
    toc = [("which", "Which to pick")]
    for n in order:
        item, i = cmp_["runtimes"][n], info[n]
        a = item["anchor"]
        toc.append((a, item["name"]))
        body.append('<section class="platform" aria-labelledby="%s"><h2 id="%s">%s: %s</h2>' % (a, a, esc(item["name"]), esc(item["suits"][0].lower() + item["suits"][1:])))
        body.append('<ul class="facts-list">%s</ul>' % "".join(fact_li(f) for f in [item["licence"]] + item["facts"]))
        body.append('<h3 id="%s-setup">What PaaSOut sets up on %s</h3><p>%s</p>' % (a, esc(item["name"]), inline(i["notes"])))
        body.append("<p><strong>Deploy on push:</strong> %s.</p>" % inline(dop_rows[n]))
        body.append("<p><strong>Volumes:</strong> %s.</p>" % inline(re.sub(r"(/\S+|<app>--<volume>)", lambda m: "`%s`" % m.group(1), item["volumes"]["text"])))
        if i.get("needs"):
            body.append('<p><strong>Settings it reads from your env file:</strong></p><ul>%s</ul>' % "".join("<li>%s</li>" % inline(re.sub(r"^([A-Z_][A-Z0-9_ /]*[A-Z0-9_])", lambda m: "`%s`" % m.group(1), x)) for x in i["needs"]))
        body.append('<div class="choose"><div><h3 id="%s-choose">Choose %s if</h3><ul>%s</ul></div><div><h3 id="%s-else">Look elsewhere if</h3><ul>%s</ul></div></div>' % (
            a, esc(item["name"]), "".join("<li>%s</li>" % inline(x) for x in item["choose_if"]), a, "".join("<li>%s</li>" % inline(x) for x in item["look_elsewhere_if"])))
        body.append(docsite.terminal(["# plan the move with %s on a new server" % item["name"],
                                      "paasout plan <source> --new --runtime %s --databases move --env-file app.env" % n], "cmd-" + a))
        body.append('<p class="vendor">More: <a href="/docs/runtimes/#%s">%s in the PaaSOut docs</a> · %s</p>' % (
            docsite.slugify(item["name"] if n != "compose" else "Compose (default)", set()), esc(item["name"]),
            ext(item["site"], "%s's own site" % esc(item["name"]))))
        body.append("</section>")
    sw = md_section(rt_md, "Switch runtimes later")
    if sw:
        body.append('<h2 id="switch">Switching runtimes later</h2>%s' % md_html(sw))
        toc.append(("switch", "Switching later"))
    body.append(related(d, "self-hosted-paas"))
    faqs = [
        ("Which runtime does PaaSOut use by default?",
         "Docker Compose with Caddy: plain files on the server, one Compose project per app and one shared Caddy for HTTPS. Pass <code>--runtime</code> to plan for Coolify, Dokploy, Kamal or Dokku instead."),
        ("Coolify or Dokploy?",
         "Both give you a web dashboard and their own deploy on push once GitHub can reach them. Coolify runs its dashboard on port 8000 and carries pre/post-deploy jobs as its post-deployment command; "
         "Dokploy runs on Docker Swarm with its dashboard on port 3000, and has no deploy hooks, so those jobs run only on deploys PaaSOut starts. Both are Apache-2.0 (Dokploy except its /proprietary folders)."),
        ("Kamal or Dokku?",
         "Neither has a dashboard or watches the repo; PaaSOut generates a GitHub Action for deploys. Kamal gives you a standard Kamal 2 project to run from your laptop or CI; Dokku gives you a Heroku-style CLI and buildpacks on the server. Both are MIT-licensed."),
        ("Can I run two runtimes on one server?",
         "No. One runtime owns ports 80 and 443, so a plan refuses to put one next to another. To switch, move the app to another server with the new runtime, then remove it from the old one."),
    ]
    rt_names = [cmp_["runtimes"][n]["name"] for n in order]
    lede = ("Five ways to run your apps on your own server once you leave a PaaS: %s. What each one is, what PaaSOut sets up on it, and who it suits. "
            "PaaSOut installs any of them for you, and nothing on the server depends on PaaSOut afterwards.") % (", ".join(rt_names[:-1]) + " and " + rt_names[-1])
    return page(d, PAGES["self-hosted-paas"],
                "Self-hosted PaaS compared: Coolify, Dokploy, Kamal, Dokku",
                "Coolify vs Dokploy vs Kamal vs Dokku vs plain Docker Compose: dashboards, deploys, databases, backups and licences, fairly compared.",
                "Self-hosted PaaS compared: Coolify, Dokploy, Kamal, Dokku and plain Docker Compose", lede, "".join(body),
                [("PaaSOut", "/"), ("Compare", "/compare/"), ("Self-hosted PaaS", PAGES["self-hosted-paas"])], faqs,
                toc + [("questions", "Questions")])


# ---------- /compare/vps-providers/ ----------

def providers_page(d):
    cmp_, prices = d["compare"], d["prices"]
    tg = {p["name"]: p for p in d["targets"]["providers"]}
    order = [p["id"] for p in prices["providers"]]
    cheapest = {}
    for ram in SIZES:
        r = server_range(d, ram)
        if r:
            cheapest[ram] = r[0][0]
    trs = []
    for pid in order:
        item = cmp_["servers"][pid]
        pp = next(p for p in prices["providers"] if p["id"] == pid)
        cells = []
        for ram in SIZES:
            s = next((s for s in pp["servers"] if s["ram_mb"] == ram), None)
            if pp.get("own"):
                cells = ['<td colspan="%d">what you pay for it now</td>' % len(SIZES)]
                break
            elif s:
                low = abs(s["price"] - cheapest[ram]) < 0.005
                cells.append('<td class="px%s">%s%s<small>%s</small><small>%d vCPU</small></td>' % (" low" if low else "", money(s["price"], True),
                                                                                          ' <span class="tag">lowest</span>' if low else "", esc(s["name"]), s["vcpu"]))
            else:
                cells.append("<td>none at this size</td>")
        if pid in tg:
            t = tg[pid]
            regions = "%d (default <code>%s</code>)" % (len(t["regions"]), esc(t["default_region"]))
            creds = (" and " if t.get("token_all_required") else " or ").join("<code>%s</code>" % esc(x) for x in t["token_env"])
        else:
            regions, creds = "wherever it is", "SSH access (root or passwordless sudo)"
        trs.append('<tr><th scope="row"><a href="#%s">%s</a></th>%s<td>%s</td><td>%s</td></tr>' % (item["anchor"], esc(item["name"]), "".join(cells), regions, creds))
    table = ('<div class="tbl wide-tbl"><table><caption>Shared-CPU x86 servers at each size, the regions PaaSOut picks from, and the credentials it needs. '
             'The lowest list price at each size is marked.</caption><thead><tr><th scope="col">Provider</th>%s<th scope="col">Regions PaaSOut picks</th><th scope="col">Credentials</th></tr></thead><tbody>%s</tbody></table></div>') % (
        "".join('<th scope="col">%s</th>' % gb(r) for r in SIZES), "".join(trs))
    body = [as_of_note(d), table]
    lows = []
    for ram in SIZES:
        r = server_range(d, ram)
        lows.append("%s at %s (%s %s)" % (money(r[0][0], True), gb(ram), esc(r[0][1]["name"]), esc(r[0][2]["name"])))
    body.append("<p>Lowest list price at each size: %s. A cheaper list price isn't the whole bill: some providers charge separately for the IPv4 address, "
                "block storage or traffic over an allowance, and a few regions cost more. Each section below says what the price covers.</p>" % "; ".join(lows))
    body.append('<h2 id="sizing">How PaaSOut picks a size and a region</h2>')
    body.append("<p>Unless you pass <code>--size</code>, the plan picks the cheapest shared-CPU x86 size in the region with enough memory for the app plus about %s for the system, "
                "and never less than %s, so image builds have room. Unless you pass <code>--region</code>, it picks the provider's region nearest to where the app runs today. "
                "The plan shows the size, region and monthly price before anything is created. <code>paasout targets sizes</code> lists a provider's sizes, cheapest first.</p>" % (
                    gb(prices["sizing"]["overhead_mb"]), gb(prices["sizing"]["min_mb"])))
    fb = md_section(d["topics"]["servers"], "First boot")
    body.append('<h2 id="first-boot">What PaaSOut sets up on a new server, at every provider</h2>%s' % md_html(fb))
    toc = [("sizing", "Size and region"), ("first-boot", "First boot")]
    for pid in order:
        item = cmp_["servers"][pid]
        pp = next(p for p in prices["providers"] if p["id"] == pid)
        a = item["anchor"]
        toc.append((a, item["name"]))
        title = tg[pid]["title"] if pid in tg else item["name"]
        body.append('<section class="platform" aria-labelledby="%s"><h2 id="%s">%s</h2>' % (a, a, esc(title) if pid in tg else "Your own server, over SSH"))
        if item.get("line"):
            body.append("<p><strong>What the prices are for:</strong> %s</p>" % fact_li(item["line"])[4:-5])
        if pp["servers"]:
            body.append('<div class="tbl"><table><thead><tr><th scope="col">Server</th><th scope="col">RAM</th><th scope="col">vCPU</th><th scope="col">A month</th></tr></thead><tbody>%s</tbody></table></div>' % "".join(
                "<tr><td>%s</td><td>%s</td><td>%d</td><td>%s</td></tr>" % (esc(s["name"]), gb(s["ram_mb"]), s["vcpu"], money(s["price"], True)) for s in sorted(pp["servers"], key=lambda s: s["ram_mb"])))
        if item["facts"]:
            body.append('<ul class="facts-list">%s</ul>' % "".join(fact_li(f) for f in item["facts"]))
        if pid in tg:
            t = tg[pid]
            regs = "".join("<li><code>%s</code>%s: picked for apps in %s</li>" % (
                esc(r["region"]), " (the default)" if r["region"] == t["default_region"] else "",
                ", ".join(AREAS[x] for x in r["for"]) or "no area but the default") for r in t["regions"])
            body.append('<h3 id="%s-regions">Regions PaaSOut picks on %s</h3><ul class="regions">%s</ul>' % (a, esc(item["name"]), regs))
            body.append('<p>Any other region the provider offers works with <code>--region</code>.</p>')
            body.append('<h3 id="%s-creds">Credentials</h3><p>%s The server\'s SSH user is <code>%s</code>.</p>' % (a, inline(t["token_help"]), esc(t["ssh_user"])))
            body.append(docsite.terminal(["# a new %s server for the app, the database moved onto it" % item["name"],
                                          "paasout plan <source> --new --provider %s --databases move --env-file app.env" % pid], "cmd-" + a))
        else:
            body.append(docsite.terminal(["# a server you already run", "paasout plan <source> --host root@<server-ip> --databases move --env-file app.env"], "cmd-" + a))
        body.append('<div class="choose"><div><h3 id="%s-choose">Choose it if</h3><ul>%s</ul></div><div><h3 id="%s-else">Look elsewhere if</h3><ul>%s</ul></div></div>' % (
            a, "".join("<li>%s</li>" % inline(x) for x in item["choose_if"]), a, "".join("<li>%s</li>" % inline(x) for x in item["look_elsewhere_if"])))
        links = "".join('<li><a href="%s">%s to %s</a></li>' % (guide_path(d, p["id"], pid), esc(p["name"]), esc(provider_label(d, pid))) for p in prices["platforms"])
        body.append('<h3 id="%s-guides">Guides that land on %s</h3><ul class="guides">%s</ul>' % (a, esc(provider_label(d, pid)), links))
        if item.get("site"):
            body.append('<p class="vendor">%s\'s own site: %s</p>' % (esc(item["name"]), site_link(item)))
        body.append("</section>")
    body.append(related(d, "vps-providers"))
    two = server_range(d, 2048)
    four = server_range(d, 4096)
    faqs = [
        ("Which VPS is cheapest for a small app?",
         "At list prices on %s, the cheapest 2 GB server here is %s %s at %s a month, and the cheapest 4 GB is %s %s at %s. PaaSOut never creates a server smaller than %s, "
         "and the typical small app with its database moved needs 4 GB. Check what the price leaves out (IPv4, storage, traffic) in each section above." % (
             human_date(prices["as_of"]), esc(two[0][1]["name"]), esc(two[0][2]["name"]), money(two[0][0], True), esc(four[0][1]["name"]), esc(four[0][2]["name"]),
             money(four[0][0], True), gb(prices["sizing"]["min_mb"]))),
        ("Can I use a server I already have?",
         "Yes: <code>--host user@address</code> uses any Linux server you reach over SSH as root or with passwordless sudo. The plan inspects it read-only first, and PaaSOut never changes its security settings; it reports them with the commands to change each."),
        ("Can several apps share one server?",
         "Yes. Each plan checks that the apps fit in the server's memory and that no domains clash, so the next app you move can go next to the first with <code>--server NAME</code>."),
    ]
    pnames = [cmp_["servers"][p]["name"] for p in order if p in tg]
    lede = ("Where your app can run once it leaves its PaaS: a new server at %s, or one you already have. Prices at 2, 4, 8 and 16 GB from each provider's list prices, "
            "the regions PaaSOut picks from, the credentials it needs, and what it sets up on a new server.") % (", ".join(pnames[:-1]) + " or " + pnames[-1])
    return page(d, PAGES["vps-providers"],
                "VPS providers compared: Hetzner vs DigitalOcean and more",
                "Hetzner, DigitalOcean, Vultr, Linode, Lightsail and Scaleway compared: 2 to 16 GB prices, regions and setup, or use your own server.",
                "VPS providers compared: Hetzner, DigitalOcean, Vultr, Linode, Lightsail and Scaleway", lede, "".join(body),
                [("PaaSOut", "/"), ("Compare", "/compare/"), ("VPS providers", PAGES["vps-providers"])], faqs,
                toc + [("questions", "Questions")])


# ---------- /compare/ ----------

def hub_page(d):
    cmp_, prices = d["compare"], d["prices"]
    cards = "".join('<a class="card big" href="%s"><span class="kicker">%s</span><strong>%s</strong><span>%s</span><span class="go" aria-hidden="true">Open the comparison \u2192</span></a>' % (
        PAGES[k], kick, esc(NAV_LABELS[k]), esc(d["blurbs"][k])) for k, kick in (
        ("paas-platforms", "Where you're leaving"), ("self-hosted-paas", "What runs your app"), ("vps-providers", "Where it runs")))
    groups = []
    for p in prices["platforms"]:
        links = "".join('<li><a href="%s">to %s</a></li>' % (guide_path(d, p["id"], t["id"]), esc(provider_label(d, t["id"]))) for t in prices["providers"])
        groups.append('<div><h3>From %s</h3><ul class="guides">%s</ul></div>' % (esc(p["name"]), links))
    n_guides = len(prices["platforms"]) * len(prices["providers"])
    body = ['<div class="cards3">%s</div>' % cards,
            '<h2 id="how">Three choices, in order</h2>'
            '<p>Moving an app off a PaaS comes down to three decisions. <strong>Where you\'re leaving</strong> sets what you\'ll need to replace: every platform does something quietly '
            '(release commands, cron, private networking, sleeping apps) that a plain server won\'t do until someone sets it up. <strong>What runs your app</strong> on the server '
            'decides how you deploy and look after it afterwards: plain files, a dashboard, or a CLI. <strong>Where it runs</strong> decides the bill, the regions and the credentials.</p>'
            '<p>Each page compares every option PaaSOut supports, with list prices from the same file as the <a href="/#calculator">savings calculator</a> (as of %s), '
            'and says where another option is the better fit. Nothing here is a ranking: the right answer depends on your app, and <code>paasout analyze</code> and '
            '<code>paasout plan</code> show the real figures for it before anything changes.</p>' % human_date(prices["as_of"]),
            '<h2 id="guides">Every migration guide</h2><p>%d step-by-step guides, one for each platform and server. Each opens the calculator with that pair chosen.</p><div class="guide-grid">%s</div>' % (n_guides, "".join(groups)),
            '<h2 id="docs">In the docs</h2><ul><li><a href="/docs/sources/">Sources</a>: every reference form and token.</li><li><a href="/docs/runtimes/">Runtimes</a>: what each one sets up, in detail.</li>'
            '<li><a href="/docs/servers/">Servers and providers</a>: credentials, sizes and first boot.</li><li><a href="/docs/gotchas/">Gotchas</a>: every rule PaaSOut checks.</li></ul>']
    lede = "Leaving a PaaS means three choices: what you're leaving, what will run your app, and where. Each is compared here, side by side, from the data PaaSOut itself uses."
    return page(d, "/compare/", "Compare PaaS platforms, self-hosted PaaS and VPS",
                "Compare PaaS platforms, self-hosted PaaS (Coolify, Dokploy, Kamal, Dokku) and VPS providers, with list prices and every migration guide.",
                "Compare your options before you move", lede, "".join(body), [("PaaSOut", "/"), ("Compare", "/compare/")])


# ---------- Build ----------

def build(write, origin, social, source_slugs, target_slugs):
    """Checks the data, then writes /compare/ and its pages through write(rel, text). Returns the URL paths."""
    topics = {f[:-3]: load(os.path.join(TOPICS, f)) for f in os.listdir(TOPICS) if f.endswith(".md")}
    landing = load(os.path.join(SITE, "Landing-Page.dc.html"))
    guide = load(os.path.join(SITE, "Migration-Guide.dc.html"))
    d = {
        "origin": origin, "social": social,
        "prices": load_json("prices.json"), "compare": load_json("compare.json"),
        "sources": load_json("docs", "sources.json"), "targets": load_json("docs", "targets.json"), "rules": load_json("docs", "gotchas.json"),
        "topics": topics, "landing": landing, "guide": guide, "llms": load(os.path.join(SITE, "llms.txt")),
        "source_slugs": source_slugs, "target_slugs": target_slugs,
    }
    d["typical"] = typical_app(landing)
    d["prose"] = {"Landing-Page.dc.html": landing, "Migration-Guide.dc.html": guide, "llms.txt": d["llms"]}
    d["prose"].update({"internal/docs/topics/%s.md" % k: v for k, v in topics.items()})
    check(d)
    css = load(os.path.join(SITE, "compare.css"))
    d["css_v"] = docsite.asset_hash(load(os.path.join(SITE, "docs", "docs.css")) + css)
    write("compare/compare.css", css)
    nsrc, nrt, nprov = len(d["compare"]["sources"]), len(d["compare"]["runtimes"]), len(d["compare"]["servers"])
    d["blurbs"] = {
        "paas-platforms": "%d platforms: what a small app costs on each, and what each does that you'd replace." % nsrc,
        "self-hosted-paas": "%d runtimes: dashboards, deploys, databases, backups and licences." % nrt,
        "vps-providers": "%d server options: prices at 2 to 16 GB, regions and credentials." % nprov,
    }
    pages = [("compare/", hub_page(d)), (PAGES["paas-platforms"][1:], platforms_page(d)),
             (PAGES["self-hosted-paas"][1:], runtimes_page(d)), (PAGES["vps-providers"][1:], providers_page(d))]
    for rel, text in pages:
        write(rel + "index.html", text)
    return ["/" + rel for rel, _ in pages]
