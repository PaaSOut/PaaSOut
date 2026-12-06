#!/usr/bin/env python3
"""Build the static site for Cloudflare Pages into site/dist (no dependencies).

- index.html is the landing page; /migrate/<source>-to-<target>/ is one pre-rendered guide per
  pair, with the names baked into the HTML so search engines see real text, not {{ from }}.
- /docs/ is rendered from internal/docs/topics/*.md (what `paasout docs` prints) and
  site/docs/*.json (generated from the CLI's registry); see docsite.py.
- /compare/ (the hub) and /compare/paas-platforms/, /compare/self-hosted-paas/ and
  /compare/vps-providers/ are built from the CLI's registry, prices.json and compare.json, after
  checks that they all agree; see comparesite.py.
- sitemap.xml, robots.txt and _headers (cache rules) are generated.
Run: python3 site/build.py   (Cloudflare Pages: build command `python3 site/build.py`,
output directory `site/dist`)
"""
import hashlib, html, json, os, re, shutil, sys

sys.dont_write_bytecode = True  # keep site/ free of __pycache__
import docsite  # noqa: E402
import comparesite  # noqa: E402

SITE = os.path.dirname(os.path.abspath(__file__))
DIST = os.path.join(SITE, "dist")
ORIGIN = "https://paasout.com"

# URL slugs for each calculator id (the footer links use these).
SOURCE_SLUGS = {"app-platform": "digitalocean-app-platform", "heroku": "heroku", "render": "render",
                "railway": "railway", "fly": "fly", "vercel": "vercel", "netlify": "netlify"}
TARGET_SLUGS = {"hetzner": "hetzner", "digitalocean": "digitalocean", "vultr": "vultr", "linode": "linode",
                "lightsail": "lightsail", "scaleway": "scaleway", "own": "your-own-server"}


def read(name):
    with open(os.path.join(SITE, name), encoding="utf-8") as f:
        return f.read()


def write(rel, text):
    path = os.path.join(DIST, rel)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)


# Link previews (X, Facebook, LinkedIn, Slack) and search engines read the HTML as served,
# without running support.js, so these tags must be in the static <head>, not only in <helmet>.
HOIST = re.compile(r'[ \t]*(<title>.*?</title>|<meta (?:name|property)="[^"]+"[^>]*>|<link rel="(?:icon|apple-touch-icon|canonical)"[^>]*>)\n?', re.S)


def hoist(text):
    m = re.search(r"<helmet>(.*?)</helmet>", text, re.S)
    if not m:
        return text
    tags = [t.strip() for t in HOIST.findall(m.group(1))]
    helmet = HOIST.sub("", m.group(1))
    text = text[:m.start(1)] + helmet + text[m.end(1):]
    return text.replace("</head>", "".join(t + "\n" for t in tags) + "</head>", 1)


def social(title, description, url, kind):
    """The link-preview tags for one page (X falls back to og: for what twitter: leaves out)."""
    e = lambda v: html.escape(v, quote=True)
    return "\n".join([
        '<meta property="og:site_name" content="PaaSOut">',
        '<meta property="og:type" content="%s">' % kind,
        '<meta property="og:title" content="%s">' % e(title),
        '<meta property="og:description" content="%s">' % e(description),
        '<meta property="og:url" content="%s">' % e(url),
        '<meta property="og:image" content="%s/og.png">' % ORIGIN,
        '<meta property="og:image:width" content="1200">',
        '<meta property="og:image:height" content="630">',
        '<meta property="og:image:type" content="image/png">',
        '<meta property="og:image:alt" content="PaaSOut: Get off your PaaS. Keep the app, lose the bill. Free, open source.">',
        '<meta name="twitter:card" content="summary_large_image">',
        '<meta name="twitter:title" content="%s">' % e(title),
        '<meta name="twitter:description" content="%s">' % e(description),
        '<meta name="twitter:image" content="%s/og.png">' % ORIGIN,
        '<meta name="twitter:image:alt" content="PaaSOut: Get off your PaaS. Keep the app, lose the bill. Free, open source.">',
        '<link rel="canonical" href="%s">' % e(url),
    ])


SOCIAL_TAGS = re.compile(r'[ \t]*<(?:meta property="og:[^"]*"|meta name="twitter:[^"]*"|link rel="canonical")[^>]*>\n?')


def with_social(text, title, description, url, kind):
    """Replaces the template's own og:/twitter:/canonical tags with the full set for this page."""
    text = SOCIAL_TAGS.sub("", text)
    return text.replace("</helmet>", social(title, description, url, kind) + "\n</helmet>", 1)


def links(text):
    text = text.replace('href="Landing-Page.dc.html"', 'href="/"')
    text = text.replace("'Landing-Page.dc.html?", "'/?")
    return text


PLAN_NEW = ('<span style="color:var(--term-mut)"># a new server, with the database moved onto it (paasout targets lists providers)</span>\n'
            '$ paasout plan &lt;source&gt; --new --provider &lt;provider&gt; ')
PLAN_HOST = re.compile(r'(<pre[^>]*>)' + re.escape(PLAN_NEW) + r'.*?\n<span[^>]*># or a server you already have</span>\n(\$ paasout plan [^\n]*?)</pre>', re.S)


def plan_commands(out, tgt):
    """The plan step's commands for the guide's target: --new --provider <id> for a provider, only
    --host for your own server."""
    if PLAN_NEW not in out or not PLAN_HOST.search(out):
        raise SystemExit("Migration-Guide.dc.html: the plan step's commands changed; update plan_commands in build.py")
    if tgt["id"] == "own":
        return PLAN_HOST.sub(lambda m: m.group(1) + '<span style="color:var(--term-mut)"># your server, with the database moved onto it</span>\n' + m.group(2) + "</pre>", out, count=1)
    return out.replace(PLAN_NEW, '<span style="color:var(--term-mut)"># a new %s server, with the database moved onto it</span>\n'
                       '$ paasout plan &lt;source&gt; --new --provider %s ' % (html.escape(tgt["name"]), tgt["id"]), 1)


def guide(template, src, tgt):
    # Bake the pair into the visible text and the component's defaults.
    out = plan_commands(template, tgt)
    out = out.replace("{{ from }}", html.escape(src["name"])).replace("{{ to }}", html.escape(tgt["name"]))
    out = out.replace("&quot;default&quot;:&quot;DigitalOcean App Platform&quot;", "&quot;default&quot;:&quot;%s&quot;" % html.escape(src["name"]))
    out = out.replace("&quot;default&quot;:&quot;Hetzner&quot;", "&quot;default&quot;:&quot;%s&quot;" % html.escape(tgt["name"]))
    out = out.replace("&quot;default&quot;:&quot;app-platform&quot;", "&quot;default&quot;:&quot;%s&quot;" % src["id"])
    out = out.replace("&quot;default&quot;:&quot;hetzner&quot;", "&quot;default&quot;:&quot;%s&quot;" % tgt["id"])
    title = "Migrate from %s to %s, step by step | PaaSOut" % (src["name"], tgt["name"])
    out = re.sub(r"<title>.*?</title>", "<title>%s</title>" % html.escape(title), out, count=1, flags=re.S)
    desc = re.search(r'<meta name="description" content="([^"]*)"', out).group(1)
    url = "%s/migrate/%s-to-%s/" % (ORIGIN, SOURCE_SLUGS[src["id"]], TARGET_SLUGS[tgt["id"]])
    out = with_social(out, "Migrate from %s to %s, step by step" % (src["name"], tgt["name"]), html.unescape(desc), url, "article")
    out = out.replace('src="./support.js"', 'src="/support.js"')  # guides live two levels down
    return hoist(links(out))


# In running text the name is written PaaS<i>Out</i>: an italic "Out" shows the pun (PaaS out)
# without shouting in every paragraph; the wordmark keeps its green "Out".
# Only text people read as prose: never inside tags or attributes (titles, meta, alt text,
# links' hrefs), code, terminal blocks, scripts, styles, SVGs, the wordmark or headings.
NAME_SKIP = {"head", "title", "script", "style", "code", "pre", "kbd", "samp", "textarea", "svg",
             "h1", "h2", "h3", "h4", "h5", "h6", "button", "select", "option"}
TAG = re.compile(r"<(/?)([a-zA-Z][a-zA-Z0-9-]*)\b[^>]*?(/?)>|<!--.*?-->", re.S)


def bold_name(text):
    out, stack, pos = [], [], 0
    for m in TAG.finditer(text):
        chunk = text[pos:m.start()]
        if chunk and not any(t in NAME_SKIP for t in stack) and "{{" not in chunk:
            chunk = re.sub(r"\bPaaSOut\b(?!\.com)", "PaaS<i>Out</i>", chunk)
            chunk = chunk.replace("PaaSOut.com", "PaaS<i>Out</i>.com")
        out.append(chunk)
        out.append(m.group(0))
        pos = m.end()
        if m.group(0).startswith("<!--"):
            continue
        closing, name, selfclose = m.group(1), m.group(2).lower(), m.group(3)
        if name in ("br", "img", "meta", "link", "input", "hr", "source", "wbr") or selfclose:
            continue
        if closing:
            if name in stack:
                while stack and stack.pop() != name:
                    pass
        else:
            stack.append(name)
    out.append(text[pos:])
    return "".join(out)


# "How it works": a real recorded run, one site/cli/<n>-<step>.txt per step. "$ " starts a command;
# "… (n lines)" marks lines trimmed from the recording. The page's terminal reads the JSON this
# writes (lines as HTML) and types and reveals it.
SGR = {"1": "t-b", "2": "t-dim", "31": "t-err", "32": "t-ok", "33": "t-warn", "36": "t-cmd", "90": "t-dim"}
ANSI = re.compile(r"\x1b\[([0-9;]*)m")


def ansi_html(line):
    """ANSI colours to spans (the CLI prints none today; a future recording may)."""
    out, open_ = [], 0
    for i, part in enumerate(ANSI.split(line)):
        if i % 2 == 0:
            out.append(html.escape(part, quote=False))
            continue
        out.append("</span>" * open_)
        open_ = 0
        cls = " ".join(SGR[c] for c in part.split(";") if c in SGR)
        if cls:
            out.append('<span class="%s">' % cls)
            open_ = 1
    return "".join(out) + "</span>" * open_


def cli_line(line, in_next):
    """One output line as HTML, styled by what kind of line it is (the words stay as printed)."""
    h = ansi_html(line)
    if re.fullmatch(r"\s*… \(\d+ lines\)", line):
        return '<span class="t-trim">%s</span>' % h
    if line.startswith("• "):
        return '<span class="t-ok">•</span>' + h[1:]
    if in_next and line.startswith("    paasout "):
        return '<span class="t-cmd">%s</span>' % h
    if in_next and line.startswith("  "):
        return '<span class="t-dim">%s</span>' % h
    if line == "Next:":
        return '<span class="t-b">%s</span>' % h
    if re.match(r"\s{4,}", line):
        return '<span class="t-dim">%s</span>' % h
    h = re.sub(r"^(\s+)(200)\b", r'\1<span class="t-ok">\2</span>', h)
    h = re.sub(r"^(\s+)(FAIL)\b", r'\1<span class="t-err">\2</span>', h)
    h = re.sub(r"\[(warning|blocker)\]", lambda m: '<span class="%s">[%s]</span>' % ("t-warn" if m.group(1) == "warning" else "t-err", m.group(1)), h)
    h = re.sub(r"(\[y/N\]) (y)$", r'\1 <span class="t-b">\2</span>', h)
    return h


def cli_steps():
    steps = []
    folder = os.path.join(SITE, "cli")
    for f in sorted(os.listdir(folder)):
        if not f.endswith(".txt"):
            continue
        cmds, in_next = [], False
        with open(os.path.join(folder, f), encoding="utf-8") as fh:
            for line in fh.read().rstrip("\n").split("\n"):
                if line.startswith("$ "):
                    cmds.append({"cmd": line[2:], "lines": []})
                    in_next = False
                    continue
                in_next = in_next or line == "Next:"
                cmds[-1]["lines"].append(cli_line(line, in_next and line != "Next:"))
        for c in cmds:  # a blank line between two commands is the terminal's, not the output's
            while c["lines"] and c["lines"][-1] == "":
                c["lines"].pop()
        steps.append({"name": f[:-4].split("-", 1)[1], "cmds": cmds})
    data = json.dumps(steps, ensure_ascii=False, separators=(",", ":")).replace("</", "<\\/")
    return '<!--email_off--><script type="application/json" id="cli-steps">%s</script><!--/email_off-->' % data


# The landing page's "What the install script does" modal explains install.sh step by step and
# shows each step's real lines. The build fills <pre data-install-lines="a-b"> from install.sh, and
# fails if the script's length or any line changes (every line is covered below, the comments
# included), so the modal's words can never describe an old script. When install.sh changes:
# update the modal's steps and "never does" list in Landing-Page.dc.html, then the hashes here.
INSTALL_SH_LINES = 56
INSTALL_SH_RANGES = [  # (first line, last line, first 16 hex of sha256 of those lines joined by "\n")
    (1, 4, "4edc11da8b365227"),  # header comment (shown above the steps)
    (5, 20, "723920025d4bca72"),  # set -eu, repo; 1. check OS and CPU
    (21, 29, "e0e6ea91e8550b7b"),  # 2. ask GitHub for the latest release
    (30, 38, "6b1bd7e8c99f6a60"),  # 3. download the release and checksums
    (39, 43, "e27e99a48d0cd3e4"),  # 4. verify the SHA-256 checksum
    (44, 52, "088a9d7107a50761"),  # 5. install the binary
    (53, 56, "6884218ae89f30a1"),  # 6. say where, PATH tip, run paasout version
]
INSTALL_PRE = re.compile(r'<pre([^>]*?) data-install-lines="(\d+)-(\d+)"([^>]*)></pre>')


def install_script(page):
    with open(os.path.join(SITE, "..", "install.sh"), encoding="utf-8") as f:
        lines = f.read().rstrip("\n").split("\n")
    fix = "; update the install script modal in site/Landing-Page.dc.html and INSTALL_SH_* in site/build.py"
    if len(lines) != INSTALL_SH_LINES:
        raise SystemExit("install.sh has %d lines, the landing page explains %d%s" % (len(lines), INSTALL_SH_LINES, fix))
    nxt = 1
    for a, b, want in INSTALL_SH_RANGES:
        if a != nxt:
            raise SystemExit("INSTALL_SH_RANGES must cover install.sh line by line (expected a range from line %d)" % nxt)
        got = hashlib.sha256("\n".join(lines[a - 1:b]).encode()).hexdigest()[:16]
        if got != want:
            raise SystemExit("install.sh lines %d-%d changed (sha256 %s, expected %s)%s" % (a, b, got, want, fix))
        nxt = b + 1
    if nxt != len(lines) + 1:
        raise SystemExit("INSTALL_SH_RANGES stops at line %d of %d" % (nxt - 1, len(lines)))
    shown = []

    def fill(m):
        a, b = int(m.group(2)), int(m.group(3))
        shown.append((a, b))
        rows = "".join('<span class="isx-l"><span class="isx-n" aria-hidden="true">%d</span><span>%s\n</span></span>'
                       % (n, html.escape(lines[n - 1], quote=False)) for n in range(a, b + 1))
        return "<pre%s%s><code>%s</code></pre>" % (m.group(1), m.group(4), rows)

    page = INSTALL_PRE.sub(fill, page)
    want = [(a, b) for a, b, _ in INSTALL_SH_RANGES]  # every line, the header included
    if shown != want:
        raise SystemExit("Landing-Page.dc.html: the install script modal shows lines %s, expected %s" % (shown, want))
    return page


# Every link to another site opens in a new tab, keeping its own rel values (nofollow, me, sponsored)
# and adding noopener. Links to PaaSOut.com itself, and in-page or relative links, stay in the tab.
A_TAG = re.compile(r"<a\b[^>]*>", re.I)
AFFILIATES = {k: v for k, v in json.load(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "affiliates.json"), encoding="utf-8")).items() if not k.startswith("_")}


def affiliate_of(href):
    """The affiliates.json entry whose site href points at, or None (machine APIs excepted)."""
    m = re.match(r"https?://([^/?#]+)", href, re.I)
    if not m:
        return None
    host = m.group(1).lower()
    for a in AFFILIATES.values():
        if host in a.get("except_hosts", []):
            continue
        if any(host == d or host.endswith("." + d) for d in a["domains"]):
            return a
    return None


def with_affiliate(href, a):
    """href with the programme's code added (once), before any #fragment."""
    if a["param"] in href:
        return href
    base, hashpart = (href.split("#", 1) + [""])[:2]
    base += ("&" if "?" in base else "?") + a["param"]
    return base + ("#" + hashpart if hashpart else "")


def affiliate_note(names):
    return ('<p class="aff-note" style="margin:10px 0 0;font-size:12.5px;line-height:1.5;opacity:.85">Links to %s are '
            'affiliate links: PaaSOut may earn a referral fee if you sign up through them. They never change a '
            'recommendation.</p>' % " and ".join(names))
EXTERNAL = re.compile(r'\shref="https?://(?!(?:www\.)?paasout\.com(?:[/?#"]|$))[^"]*"', re.I)


def external_new_tab(text):
    linked = []

    def fix(m):
        tag = m.group(0)
        if not EXTERNAL.search(tag):
            return tag
        if not re.search(r'\starget=', tag, re.I):
            tag = tag[:-1] + ' target="_blank">'
        rel = re.search(r'\srel="([^"]*)"', tag, re.I)
        href = re.search(r'\shref="([^"]*)"', tag, re.I).group(1)
        aff = affiliate_of(href)
        if aff:
            tag = tag.replace('href="%s"' % href, 'href="%s"' % with_affiliate(href, aff), 1)
            if aff["name"] not in linked:
                linked.append(aff["name"])
            rel = re.search(r'\srel="([^"]*)"', tag, re.I)  # positions moved with the longer href
            if rel is None:
                tag = tag[:-1] + ' rel="sponsored">'
            elif "sponsored" not in rel.group(1).split():
                tag = tag[:rel.start(1)] + "sponsored " + rel.group(1) + tag[rel.end(1):]
            rel = re.search(r'\srel="([^"]*)"', tag, re.I)
        if rel is None:
            tag = tag[:-1] + ' rel="noopener">'
        elif "noopener" not in rel.group(1).split():
            tag = tag[:rel.start(1)] + (rel.group(1) + " noopener").strip() + tag[rel.end(1):]
        return tag
    text = A_TAG.sub(fix, text)
    # Disclose on every page that carries one, in its footer (the landing page says it in its own words).
    if linked and "aff-note" not in text and 'Links marked "affiliate"' not in text:
        i = text.rfind("</footer>")
        if i < 0:
            raise SystemExit("a page with affiliate links has no <footer> for the disclosure")
        text = text[:i] + affiliate_note(sorted(linked)) + text[i:]
    return text


# Launch-day banner on the landing page, shown while today <= until (the build checks the date, so it
# goes away with the first deploy after that day). Feedback, never votes: Product Hunt's rules.
LAUNCH_BANNER = {"until": "2026-12-08", "url": "https://www.producthunt.com/posts/paasout",
                 "text": "PaaSOut is on Product Hunt today. Feedback welcome"}


def launch_banner(text):
    import datetime
    b = LAUNCH_BANNER
    if datetime.date.today().isoformat() > b["until"]:
        return text.replace("<!--launch-banner-->\n", "")
    bar = ('<div class="launch-bar" style="background:var(--band);color:var(--band-ink);font-size:14px;line-height:1.4;'
           'text-align:center;padding:9px 16px"><a href="%s" style="color:inherit;text-decoration:underline;'
           'text-underline-offset:3px">%s \u2192</a></div>\n' % (b["url"], html.escape(b["text"])))
    return text.replace("<!--launch-banner-->\n", bar)


def external_new_tab_everywhere():
    for root, _, files in os.walk(DIST):
        for f in files:
            if f.endswith(".html"):
                p = os.path.join(root, f)
                with open(p, encoding="utf-8") as fh:
                    text = fh.read()
                new = external_new_tab(text)
                if new != text:
                    with open(p, "w", encoding="utf-8") as fh:
                        fh.write(new)


def bold_name_everywhere():
    for root, _, files in os.walk(DIST):
        for f in files:
            if f.endswith(".html"):
                p = os.path.join(root, f)
                with open(p, encoding="utf-8") as fh:
                    text = fh.read()
                new = bold_name(text)
                if new != text:
                    with open(p, "w", encoding="utf-8") as fh:
                        fh.write(new)


def check_gotcha_count():
    """The landing page and README quote how many gotcha rules there are ("95 gotchas"); that must
    be the number of rules in docs/gotchas.json, so the claim can't go stale when a rule is added."""
    want = len(json.loads(read("docs/gotchas.json")))
    for name in ["Landing-Page.dc.html", "../README.md"]:
        for n in re.findall(r"\b(\d+) gotcha", read(name)):
            if int(n) != want:
                raise SystemExit("%s says %s gotchas, docs/gotchas.json has %d rules: update the number" % (name, n, want))


def main():
    check_gotcha_count()
    shutil.rmtree(DIST, ignore_errors=True)
    os.makedirs(DIST)
    prices = json.loads(read("prices.json"))
    landing = install_script(links(read("Landing-Page.dc.html")).replace("<!--cli-steps-->", cli_steps(), 1))
    landing = landing.replace('href="Migration-Guide.dc.html">App Platform to Hetzner', 'href="/migrate/digitalocean-app-platform-to-hetzner/">App Platform to Hetzner')
    landing = landing.replace('href="Migration-Guide.dc.html">Heroku to Hetzner', 'href="/migrate/heroku-to-hetzner/">Heroku to Hetzner')
    landing = landing.replace('href="Migration-Guide.dc.html">Render to DigitalOcean', 'href="/migrate/render-to-digitalocean/">Render to DigitalOcean')
    landing = landing.replace('href="Migration-Guide.dc.html">Railway to Vultr', 'href="/migrate/railway-to-vultr/">Railway to Vultr')
    landing = landing.replace('href="Migration-Guide.dc.html"', 'href="/migrate/digitalocean-app-platform-to-hetzner/"')
    og_title = re.search(r'<meta property="og:title" content="([^"]*)"', landing).group(1)
    og_desc = re.search(r'<meta property="og:description" content="([^"]*)"', landing).group(1)
    landing = with_social(landing, html.unescape(og_title), html.unescape(og_desc), ORIGIN + "/", "website")
    # Who made it, for search engines: an author tag and SoftwareApplication data naming the developer.
    # No ratings or reviews: only facts.
    ld = {"@context": "https://schema.org", "@type": "SoftwareApplication", "name": "PaaSOut", "url": ORIGIN + "/",
          "description": html.unescape(og_desc), "applicationCategory": "DeveloperApplication",
          "operatingSystem": "macOS, Linux, Windows", "license": "https://www.apache.org/licenses/LICENSE-2.0",
          "offers": {"@type": "Offer", "price": "0", "priceCurrency": "USD"},
          "author": {"@type": "Person", "name": "Hillel Coren", "url": "https://hillel.dev",
                     "sameAs": ["https://github.com/hillelcoren", "https://x.com/hillelcoren", "https://bsky.app/profile/hillel.dev", "https://hillel.dev"]}}
    head = ('<meta name="author" content="Hillel Coren">\n<script type="application/ld+json">%s</script>\n'
            % json.dumps(ld, separators=(",", ":")).replace("</", "<\\/"))
    write("index.html", launch_banner(hoist(landing).replace("</head>", head + "</head>", 1)))
    for f in ["support.js", "llms.txt", "icon.svg", "og.png"]:
        shutil.copy(os.path.join(SITE, f), os.path.join(DIST, f))
    served = json.loads(read("prices.json"))
    for prov in served["providers"]:
        if prov["id"] in AFFILIATES:
            prov["affiliate_url"] = with_affiliate(prov["url"], AFFILIATES[prov["id"]])
    with open(os.path.join(DIST, "prices.json"), "w", encoding="utf-8") as fh:
        json.dump(served, fh, separators=(",", ":"))
    shutil.copytree(os.path.join(SITE, "brand"), os.path.join(DIST, "brand"))
    shutil.copy(os.path.join(SITE, "..", "install.sh"), os.path.join(DIST, "install.sh"))  # curl -fsSL PaaSOut.com/install.sh | sh

    template = read("Migration-Guide.dc.html")
    sources = [p for p in prices["platforms"] if p["id"] in SOURCE_SLUGS]
    targets = [p for p in prices["providers"] if p["id"] in TARGET_SLUGS]
    urls = ["/"]
    for s in sources:
        for t in targets:
            name = t["name"] if t["id"] != "own" else "your own server"
            path = "migrate/%s-to-%s/" % (SOURCE_SLUGS[s["id"]], TARGET_SLUGS[t["id"]])
            write(path + "index.html", guide(template, s, dict(t, name=name)))
            urls.append("/" + path)
    urls += docsite.build(write, ORIGIN, social)
    urls += comparesite.build(write, ORIGIN, social, SOURCE_SLUGS, TARGET_SLUGS)
    write("sitemap.xml", '<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n'
          + "".join("  <url><loc>%s%s</loc></url>\n" % (ORIGIN, u) for u in urls) + "</urlset>\n")
    write("robots.txt", "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\n" % ORIGIN)
    write("_headers", "/install.sh\n  Content-Type: text/plain; charset=utf-8\n  Cache-Control: public, max-age=300\n/prices.json\n  Cache-Control: public, max-age=3600\n/*.js\n  Cache-Control: public, max-age=86400\n/*\n  X-Content-Type-Options: nosniff\n  Referrer-Policy: strict-origin-when-cross-origin\n")
    write("_redirects", "/Landing-Page.dc.html / 301\n/Migration-Guide.dc.html /migrate/digitalocean-app-platform-to-hetzner/ 301\n")
    external_new_tab_everywhere()  # first: it adds the affiliate disclosure, whose name the next pass styles
    bold_name_everywhere()
    print("built %d pages into %s" % (len(urls), DIST))


if __name__ == "__main__":
    main()
