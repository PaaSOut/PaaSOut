"""Builds PaaSOut.com/docs from the CLI's own docs (no dependencies).

- /docs/<topic>/ renders internal/docs/topics/<topic>.md, the same files `paasout docs <topic>`
  prints offline, so the site and the CLI never drift.
- /docs/commands/ and the rule list on /docs/gotchas/ come from site/docs/commands.json and
  site/docs/gotchas.json, written from the command registry by
  `go test ./internal/cmds -run TestSiteDocsJSON -update-site` (the test fails when they're stale).

The Markdown converter handles exactly what the topics use: # headings, paragraphs, - and 1.
lists (nested, with indented continuation), 4-space indented code blocks, pipe tables, `code`,
**bold**, [links](https://...) and images on a line of their own, ![alt](path). Everything else is
escaped text.

Images: a topic points at the repo's screenshots with a path relative to the .md file
(../../../docs/screenshots/05-plan.png), so it shows on GitHub and reads as text offline. On the
site, docs/screenshots/NN-<step>.png becomes the light and dark pair site/brand/ui/<step>-light.png
and -dark.png, and docs.css shows the one that matches the page's theme. A runtime's own dashboard
works the same way: docs/screenshots/coolify-<page>.png becomes site/brand/coolify/<page>-light.png
and -dark.png.
"""
import hashlib, html, json, os, re

SITE = os.path.dirname(os.path.abspath(__file__))
TOPICS_DIR = os.path.join(SITE, "..", "internal", "docs", "topics")
REPO = "https://github.com/hillelcoren/paasout"

# Sidebar order. "commands" is the generated reference; topics not listed here go under Reference.
GROUPS = [
    ("Start", ["install", "getting-started", "ui", "troubleshooting"]),
    ("Moving an app", ["sources", "servers", "runtimes", "keep-and-skip", "databases", "volumes", "cutover"]),
    ("On the server", ["backups", "deploy-on-push", "server-layout", "remove"]),
    ("Safety", ["approvals", "secrets", "gotchas"]),
    ("Reference", ["commands", "agents", "writing-an-adapter"]),
]
LABELS = {
    "install": "Install", "getting-started": "Getting started", "ui": "The browser UI", "troubleshooting": "Troubleshooting",
    "sources": "Sources", "servers": "Servers and providers", "runtimes": "Runtimes",
    "keep-and-skip": "Move only part of an app", "databases": "Databases", "volumes": "Persistent volumes",
    "cutover": "Cutover and rollback", "backups": "Backups", "deploy-on-push": "Deploy on push",
    "server-layout": "Files on the server", "remove": "Remove an app", "approvals": "Approvals",
    "secrets": "Secrets and the env file", "gotchas": "Gotchas", "agents": "Agents (MCP)",
    "commands": "Commands", "writing-an-adapter": "Writing an adapter",
}
BLURBS = {
    "install": "One command on macOS or Linux: the install script, Homebrew or go install.",
    "getting-started": "Move one app from start to finish: analyze, plan, approve, apply, verify, cut over.",
    "ui": "The same steps in your browser, on this machine only: paasout ui.",
    "troubleshooting": "Every error code, what it means and what to do next.",
    "sources": "Heroku, Render, Railway, Fly.io, Vercel, Netlify, App Platform or Compose: how PaaSOut reads the app, and the tokens.",
    "servers": "Create a server at a cloud provider or use your own. Many apps per server.",
    "runtimes": "Compose, Coolify, Dokploy, Dokku or Kamal: what each one sets up, and how to pick.",
    "keep-and-skip": "Leave a component or database where it is. Leave out backups or deploy on push.",
    "databases": "Keep a managed database attached, or move it with a verified copy.",
    "volumes": "Disks and volumes become volumes on the server. How to copy the files over.",
    "cutover": "The final copy and the DNS switch, what you save, and how to roll back.",
    "backups": "Nightly dumps on the server, an optional bucket copy, and how to restore.",
    "deploy-on-push": "Keep deploying on every push, per runtime.",
    "server-layout": "Every file PaaSOut puts on a server, in plain sight.",
    "remove": "Take an app off a server: what goes and what stays.",
    "approvals": "Plans, plan ids, and what a person's approval covers.",
    "secrets": "Values go from your env file to the server and nowhere else.",
    "gotchas": "What a platform did for you silently, checked before you move.",
    "agents": "Every step as an MCP tool, with the same approvals, and the Claude Code plugin.",
    "commands": "Every command with its flags, effect and examples.",
    "writing-an-adapter": "Add a source, runtime or provider.",
}
EFFECTS = {
    "read": ("read", "Reads only: local files, provider APIs, servers."),
    "plan": ("plan", "Reads, and writes a plan file locally."),
    "local": ("local files", "Writes local files only."),
    "create": ("creates", "Changes a server."),
    "costs-money": ("costs money", "May create billable resources."),
    "destructive": ("destructive", "Removes or replaces things."),
    "approve": ("approval", "A person's approval. CLI only, never an MCP tool."),
}
NEEDS_APPROVAL = {"create", "costs-money", "destructive"}
COMMAND_GROUPS = [
    ("The migration flow", ["analyze", "plan", "approve", "apply", "verify", "cutover", "savings"]),
    ("Guided runs, in the terminal or the browser", ["migrate", "ui"]),
    ("Servers and apps", ["servers list", "servers add", "servers inspect", "servers remove", "backup", "remove"]),
    ("Discover and export", ["sources", "sources apps", "targets", "gotchas", "export"]),
    ("Help and machine-readable output", ["docs", "commands", "schema", "version"]),
]
GOTCHA_SOURCES = {"": "Every platform", "digitalocean-app-platform": "DigitalOcean App Platform",
                  "heroku": "Heroku", "render": "Render", "railway": "Railway", "fly-io": "Fly.io",
                  "vercel": "Vercel", "netlify": "Netlify", "docker-compose": "Docker Compose"}

WORDMARK = ('<span style="font-family:\'IBM Plex Sans\',var(--disp);font-weight:700;letter-spacing:-0.01em;display:inline-flex;align-items:center;line-height:1">'
            '<svg viewBox="0 0 64 64" aria-hidden="true" style="width:1em;height:1em;margin-right:.28em;flex:none"><rect width="64" height="64" rx="14" fill="#75F269"/>'
            '<path d="M19 45 L44 20 M24 20 H44 V40" fill="none" stroke="#110C09" stroke-width="8"/></svg>PaaS<span style="color:var(--acc-ink)">Out</span></span>')


def esc(s):
    return html.escape(s, quote=True)


def slugify(text, seen):
    base = re.sub(r"[^a-z0-9]+", "-", text.lower()).strip("-") or "section"
    slug, n = base, 2
    while slug in seen:
        slug, n = "%s-%d" % (base, n), n + 1
    seen.add(slug)
    return slug


def plain(md):
    """Markdown inline text as plain text (for titles, ids, descriptions)."""
    md = IMAGE_RE.sub("", md)
    md = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", md)
    return md.replace("`", "").replace("**", "")


# ---------- Markdown ----------

LIST_RE = re.compile(r"^( {0,3})([-*]|\d{1,3}[.)])( +)(.*)$")
HEAD_RE = re.compile(r"^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$")
IMAGE_RE = re.compile(r"!\[([^\]]*)\]\(([^)\s]+)\)")
IMAGE_LINE = re.compile(r"^ {0,3}!\[([^\]]*)\]\(([^)\s]+)\)\s*$")
SCREENSHOT = re.compile(r"^(?:\.\./)*docs/screenshots/(?:\d+-)?([a-z0-9-]+)\.png$")
RUNTIME_SHOT = re.compile(r"^(coolify)-([a-z0-9-]+)$")  # a runtime's dashboard: /brand/<runtime>/<page>


def shot_size(path):
    """A 2x screenshot's size in CSS pixels, from its PNG header (site/<path>)."""
    with open(os.path.join(SITE, path.lstrip("/")), "rb") as f:
        head = f.read(24)
    if head[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError("%s isn't a PNG" % path)
    return int.from_bytes(head[16:20], "big") // 2, int.from_bytes(head[20:24], "big") // 2


def image(alt, src):
    """An image on a line of its own. A screenshot from docs/screenshots becomes the site's light
    and dark pair; docs.css shows the one that matches the theme (and the Light/Dark button)."""
    m = SCREENSHOT.match(src)
    if m:
        r = RUNTIME_SHOT.match(m.group(1))
        base = "/brand/%s/%s" % r.groups() if r else "/brand/ui/%s" % m.group(1)
        w, h = shot_size(base + "-light.png")
        img = '<img class="shot-%%s" src="%%s-%%s.png" alt="%%s" width="%d" height="%d" loading="lazy" decoding="async">' % (w, h)
        return '<figure class="shot">%s%s</figure>' % (img % ("light", base, "light", esc(alt)), img % ("dark", base, "dark", esc(alt)))
    if not re.match(r"^(https://|/)", src):
        raise ValueError("image %s: use a docs/screenshots path, a /site path or an https URL" % src)
    return '<figure class="shot"><img src="%s" alt="%s" loading="lazy" decoding="async"></figure>' % (esc(src), esc(alt))


def indent(line):
    return len(line) - len(line.lstrip(" "))


class Converter:
    def __init__(self, topics, commands, codes=()):
        self.topics = topics          # topic slugs that have pages
        self.commands = commands      # command names, longest first
        self.codes = set(codes)       # error codes with a row on the troubleshooting page
        self.seen_ids = set()
        self.headings = []            # (level, id, text)
        self.linked_cmds = set()
        self.code_n = 0

    # Inline: code spans first (kept verbatim), then escaping, links and bold.
    def inline(self, s, link=True):
        spans = []

        def code(m):
            body = m.group(1).strip() if m.group(1).strip() else m.group(1)
            # A short span such as `--events` stays on one line (a browser would break it after
            # the dashes); longer ones may wrap so they never overflow a phone screen.
            nw = ' class="nw"' if len(body) <= 24 and " " not in body else ""
            h = "<code%s>%s</code>" % (nw, esc(body))
            target = self.ref(body) if link else None
            if target and target.startswith("/docs/") and "#" not in target:
                # `paasout docs X` is how the CLI reader opens a topic; on the web it reads as
                # a plain link to that page, under its sidebar name.
                slug = target[len("/docs/"):-1]
                h = '<a class="ref doc" href="%s">%s</a>' % (target, esc(LABELS.get(slug, slug)))
            elif target:
                h = '<a class="ref" href="%s">%s</a>' % (target, h)
            spans.append(h)
            return "\x00%d\x00" % (len(spans) - 1)

        s = re.sub(r"`([^`]+)`", code, s)
        s = esc(s)

        def a(m):
            text, url = m.group(1), html.unescape(m.group(2))
            if not re.match(r"^(https?://|/|#|mailto:)", url):
                return text
            ours = not re.match(r"^https?://", url) or re.match(r"^https?://(www\.)?(paasout\.com|github\.com/hillelcoren/paasout)([/?#]|$)", url, re.I)
            rel = "" if ours else ' rel="nofollow noopener noreferrer"'  # not ours: see site/README.md
            return '<a href="%s"%s>%s</a>' % (esc(url), rel, text)

        s = re.sub(r"\[([^\]]+)\]\(([^)\s]+)\)", a, s) if link else re.sub(r"\[([^\]]+)\]\(([^)\s]+)\)", r"\1", s)
        s = re.sub(r"\*\*(.+?)\*\*", r"<strong>\1</strong>", s)
        return re.sub(r"\x00(\d+)\x00", lambda m: spans[int(m.group(1))], s)

    def ref(self, code):
        """Cross-references: `paasout docs X` links to that topic; the first `paasout <command>`
        on a page links to the command reference."""
        if code in self.codes:
            # An error code (`PLAN_STALE`) links to its row on the troubleshooting page.
            return "/docs/troubleshooting/#" + code.lower().replace("_", "-")
        m = re.match(r"^paasout docs ([a-z0-9-]+)$", code)
        if m and m.group(1) in self.topics:
            return "/docs/%s/" % m.group(1)
        if code.startswith("paasout "):
            rest = code[len("paasout "):]
            for name in self.commands:
                if rest == name or rest.startswith(name + " "):
                    if name in self.linked_cmds or name == "docs":
                        return None
                    self.linked_cmds.add(name)
                    return "/docs/commands/#" + name.replace(" ", "-")
        return None

    def heading(self, level, text):
        if level == 1:
            return ("h1", "<h1>%s</h1>" % self.inline(text, link=False))
        hid = slugify(plain(text), self.seen_ids)
        if level in (2, 3):
            self.headings.append((level, hid, plain(text)))
        return ("h", '<h%d id="%s"><a class="anchor" href="#%s" aria-label="Link to this section">#</a>%s</h%d>'
                % (level, hid, hid, self.inline(text, link=False), level))

    def table(self, rows):
        def cells(row):
            row = row.strip()
            if row.startswith("|"):
                row = row[1:]
            if row.endswith("|") and not row.endswith("\\|"):
                row = row[:-1]
            out, cur, tick = [], "", False
            for ch in row:
                if ch == "`":
                    tick = not tick
                if ch == "|" and not tick:
                    out.append(cur.strip())
                    cur = ""
                else:
                    cur += ch
            out.append(cur.strip())
            return out

        head = cells(rows[0])
        body = [cells(r) for r in rows[2:]] if len(rows) > 1 and re.match(r"^\s*\|?[\s:|-]+\|?\s*$", rows[1]) else [cells(r) for r in rows[1:]]
        h = "<thead><tr>%s</tr></thead>" % "".join("<th>%s</th>" % self.inline(c) for c in head)
        def cell(i, c):
            # A row that starts with error codes (`PLAN_STALE`) gets an anchor per code, so
            # other pages can link to /docs/troubleshooting/#plan-stale.
            anchors = ""
            if i == 0 and re.match(r"^`[A-Z][A-Z_]*`(, `[A-Z][A-Z_]*`)*$", c):
                for code in re.findall(r"`([A-Z][A-Z_]*)`", c):
                    cid = code.lower().replace("_", "-")
                    if cid not in self.seen_ids:
                        self.seen_ids.add(cid)
                        anchors += '<span class="code-anchor" id="%s"></span>' % cid
            return "<td>%s%s</td>" % (anchors, self.inline(c))

        b = "".join("<tr>%s</tr>" % "".join(cell(i, c) for i, c in enumerate(r)) for r in body)
        return '<div class="tbl"><table>%s<tbody>%s</tbody></table></div>' % (h, b)

    def code(self, lines):
        return terminal(lines, self.next_id())

    def next_id(self):
        self.code_n += 1
        return "code-%d" % self.code_n

    def blocks(self, lines):
        """Returns [(kind, html)] for a list of lines (already dedented for their container)."""
        out, i, n = [], 0, len(lines)
        while i < n:
            line = lines[i]
            if not line.strip():
                i += 1
                continue
            if indent(line) >= 4:
                buf, j = [], i
                while j < n and (not lines[j].strip() or indent(lines[j]) >= 4):
                    buf.append(lines[j][4:] if lines[j].strip() else "")
                    j += 1
                while buf and not buf[-1]:
                    buf.pop()
                out.append(("code", self.code(buf)))
                i = j
                continue
            m = HEAD_RE.match(line)
            if m:
                out.append(self.heading(len(m.group(1)), m.group(2)))
                i += 1
                continue
            m = IMAGE_LINE.match(line)
            if m:
                out.append(("figure", image(m.group(1), m.group(2))))
                i += 1
                continue
            if line.lstrip().startswith("|"):
                j = i
                while j < n and lines[j].lstrip().startswith("|"):
                    j += 1
                out.append(("table", self.table(lines[i:j])))
                i = j
                continue
            m = LIST_RE.match(line)
            if m:
                html_, i = self.list_(lines, i)
                out.append(("list", html_))
                continue
            buf = [line.strip()]
            i += 1
            while i < n and lines[i].strip() and not HEAD_RE.match(lines[i]) and not LIST_RE.match(lines[i]) \
                    and not lines[i].lstrip().startswith("|") and not IMAGE_LINE.match(lines[i]):
                buf.append(lines[i].strip())
                i += 1
            out.append(("p", "<p>%s</p>" % self.inline(" ".join(buf))))
        return out

    def list_(self, lines, i):
        n = len(lines)
        first = LIST_RE.match(lines[i])
        ordered = first.group(2)[0].isdigit()
        start = int(first.group(2)[:-1]) if ordered else 1
        items, loose = [], False
        while i < n:
            m = LIST_RE.match(lines[i])
            if not m or m.group(2)[0].isdigit() != ordered:
                break
            ci = len(m.group(1)) + len(m.group(2)) + len(m.group(3))
            body, j = [m.group(4)], i + 1
            while j < n:
                l = lines[j]
                if not l.strip():
                    k = j
                    while k < n and not lines[k].strip():
                        k += 1
                    if k < n and indent(lines[k]) >= ci:
                        body.extend([""] * (k - j))
                        loose = True
                        j = k
                        continue
                    break
                if indent(l) >= ci:
                    body.append(l[ci:])
                elif LIST_RE.match(l) or HEAD_RE.match(l) or l.lstrip().startswith("|"):
                    break
                else:
                    body.append(l.strip())  # lazy continuation
                j += 1
            items.append(body)
            # Next sibling, possibly after blank lines.
            k = j
            while k < n and not lines[k].strip():
                k += 1
            nm = LIST_RE.match(lines[k]) if k < n else None
            if nm and nm.group(2)[0].isdigit() == ordered and len(nm.group(1)) < ci:
                if k > j:
                    loose = True
                i = k
                continue
            i = j
            break
        parts = []
        for body in items:
            bl = self.blocks(body)
            if not loose and bl and bl[0][0] == "p":
                bl[0] = ("p", bl[0][1][3:-4])
            parts.append("<li>%s</li>" % "".join(h for _, h in bl))
        tag = "ol" if ordered else "ul"
        attr = ' start="%d"' % start if ordered and start != 1 else ""
        return "<%s%s>%s</%s>" % (tag, attr, "".join(parts), tag), i

    def convert(self, text):
        lines = text.replace("\r\n", "\n").replace("\t", "    ").split("\n")
        title = ""
        if lines and lines[0].startswith("# "):
            title = lines[0][2:].strip()
            lines = lines[1:]
        bl = self.blocks(lines)
        # The first paragraph is the lede.
        for idx, (kind, h) in enumerate(bl):
            if kind == "p":
                if idx == 0:
                    bl[idx] = (kind, '<p class="lede">' + h[3:])
                break
            break
        return title, "\n".join(h for _, h in bl)


# ---------- Code blocks ----------

SHELL_WORDS = set("""paasout curl brew go claude docker cd ssh gunzip read env export sudo git doctl cat ls sh
bash kamal bin/kamal dokku fly flyctl railway heroku render tar scp rsync systemctl journalctl crontab tail
mkdir chmod chown psql mysql pg_dump mysqldump rm cp mv echo aws apt ufw which source set""".split())


def code_kind(lines):
    body = [l for l in lines if l.strip()]
    if not body:
        return "text"
    if all(re.match(r"^[A-Z][A-Z0-9_]*=", l) for l in body):
        return "env"
    first = body[0].strip()
    if first.startswith("$ "):
        return "shell"
    if first.startswith("/") or first.startswith("~/"):
        return "files"
    word = first.split()[0]
    if word in SHELL_WORDS or first.startswith("#") or re.match(r"^[a-z_]+=\S", first):
        return "shell"
    if all(re.match(r"^\s*(- |[\w.\"'-]+:(\s|$)|#)", l) for l in body):
        return "yaml"
    return "text"


LABELS_CODE = {"shell": "shell", "env": "env file", "files": "server", "yaml": "yaml", "text": "output"}


def terminal(lines, cid, label=None):
    kind = code_kind(lines)
    out, prev_cont = [], False
    for l in lines:
        if kind == "shell":
            if l.startswith("$ "):
                l = l[2:]
            cont = prev_cont or l[:1] in (" ", "|") or not l.strip()
            if l.lstrip().startswith("#"):
                out.append('<span class="ln cm">%s</span>' % esc(l))
            else:
                m = re.match(r"^(.*?\S)(\s{2,}#\s.*)$", l)
                body = esc(m.group(1)) + '<span class="cm">%s</span>' % esc(m.group(2)) if m else (esc(l) or "\u200b")
                out.append('<span class="ln%s">%s</span>' % ("" if cont else " pr", body))
            prev_cont = l.rstrip().endswith("\\")
        elif kind in ("files", "env", "yaml"):
            m = re.match(r"^(\s*\S.*?)(\s{3,})(\S.*)$", l) if kind != "yaml" else None
            if kind == "yaml" and l.lstrip().startswith("#"):
                out.append('<span class="ln cm">%s</span>' % esc(l))
            elif m:
                out.append('<span class="ln">%s%s<span class="cm">%s</span></span>' % (esc(m.group(1)), m.group(2), esc(m.group(3))))
            else:
                out.append('<span class="ln">%s</span>' % (esc(l) if l else "​"))
        else:
            out.append('<span class="ln">%s</span>' % (esc(l) if l else "​"))
    return ('<div class="term"><div class="term-bar"><span class="dots" aria-hidden="true"><i></i><i></i><i></i></span>'
            '<span class="lbl">%s</span><button type="button" class="copy" data-copy="%s" hidden>Copy</button></div>'
            '<pre><code id="%s">%s</code></pre></div>') % (esc(label or LABELS_CODE[kind]), cid, cid, "".join(out))


# ---------- Pages ----------

def head(title, description, url, social, assets):
    return """<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<meta name="description" content="%s">
<script>try{var t=localStorage.getItem('paasout-theme');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch(e){}</script>
<link rel="icon" href="/icon.svg" type="image/svg+xml">
<link rel="icon" href="/brand/icon-32.png" sizes="32x32" type="image/png">
<link rel="apple-touch-icon" href="/brand/icon-180.png">
<meta name="theme-color" content="#75F269">
%s
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=IBM+Plex+Sans:wght@700&text=PaaSOut&display=swap" rel="stylesheet">
<link href="https://fonts.googleapis.com/css2?family=Inter:wght@400..800&family=JetBrains+Mono:wght@400;600&display=swap" rel="stylesheet">
<link rel="stylesheet" href="/docs/docs.css?v=%s">
</head>
""" % (esc(title), esc(description), social(title, description, url, "article" if url.rstrip("/").count("/") > 3 else "website"), assets["css"])


SEARCH_ICON = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg>'


def header():
    return """<a class="skip" href="#content">Skip to content</a>
<header class="top"><div class="top-in">
  <button type="button" class="menu-btn" aria-expanded="false" aria-controls="side">Menu</button>
  <a class="brand" href="/" aria-label="PaaSOut home"><span style="font-size:23px">%s</span></a>
  <a class="brand-sep" href="/docs/" style="text-decoration:none">docs</a>
  <nav aria-label="Main">
    <button type="button" class="search-btn" aria-label="Search the docs">%s<span>Search docs</span><kbd>/</kbd></button>
    <a href="/docs/" aria-current="true" class="hide-sm">Docs</a>
    <a href="/docs/commands/" class="hide-sm">Commands</a>
    <a href="/compare/">Compare</a>
    <a href="%s" class="hide-sm">GitHub</a>
    <button type="button" class="theme-btn" aria-label="Switch between light and dark mode">Dark</button>
  </nav>
</div></header>
""" % (WORDMARK, SEARCH_ICON, REPO)


def sidebar(order, current):
    out = ['<aside class="side" id="side" aria-label="Docs">', '<nav>']
    for group, slugs in order:
        out.append("<h2>%s</h2><ul>" % esc(group))
        for s in slugs:
            cur = ' aria-current="page"' if s == current else ""
            out.append('<li><a href="/docs/%s/"%s>%s</a></li>' % (s, cur, esc(LABELS.get(s, s))))
        out.append("</ul>")
    out.append("</nav></aside>")
    return "\n".join(out)


def toc(headings, extra=""):
    if not headings and not extra:
        return '<aside class="toc"></aside>'
    items = "".join('<li%s><a href="#%s">%s</a></li>' % (' class="sub"' if lvl == 3 else "", hid, esc(t)) for lvl, hid, t in headings)
    return ('<aside class="toc" aria-label="On this page"><h2>On this page</h2><ul>%s</ul>%s</aside>'
            % (items, '<div class="toc-extra">%s</div>' % extra if extra else ""))


def mobile_toc(headings):
    hs = [h for h in headings if h[0] == 2]
    if len(hs) < 2:
        return ""
    return ('<details class="mtoc"><summary>On this page</summary><ul>%s</ul></details>'
            % "".join('<li><a href="#%s">%s</a></li>' % (hid, esc(t)) for _, hid, t in hs))


def pager(flat, slug):
    if slug not in flat:
        return ""
    i = flat.index(slug)
    out = ['<nav class="pager" aria-label="Previous and next">']
    if i > 0:
        p = flat[i - 1]
        out.append('<a class="prev" href="/docs/%s/"><small>Previous</small>%s</a>' % (p, esc(LABELS.get(p, p))))
    if i < len(flat) - 1:
        nx = flat[i + 1]
        out.append('<a class="next" href="/docs/%s/"><small>Next</small>%s</a>' % (nx, esc(LABELS.get(nx, nx))))
    out.append("</nav>")
    return "".join(out)


def footer():
    return """<footer class="foot"><div>
  <span>PaaSOut: Get off your PaaS. Keep the app, lose the bill. Free and open source (Apache-2.0).</span>
  <span>Compare: <a href="/compare/paas-platforms/">PaaS platforms</a> &nbsp; <a href="/compare/self-hosted-paas/">Self-hosted PaaS</a> &nbsp; <a href="/compare/vps-providers/">VPS providers</a></span>
  <span><a href="/">PaaSOut.com</a> &nbsp; <a href="%s">GitHub</a> &nbsp; <a href="/llms.txt">llms.txt</a></span>
</div></footer>
""" % REPO


def search_dialog():
    return """<dialog class="sdlg" aria-label="Search the docs">
  <form method="dialog" role="search">%s<input type="search" placeholder="Search the docs: a command, a platform, a task" aria-label="Search the docs" role="combobox" aria-expanded="true" aria-controls="sres" aria-autocomplete="list" autocomplete="off" spellcheck="false"><kbd>esc</kbd></form>
  <ul role="listbox" id="sres" aria-label="Results"></ul>
  <div class="hint"><span><kbd>↑</kbd> <kbd>↓</kbd> to move</span><span><kbd>↵</kbd> to open</span><span><kbd>/</kbd> or <kbd>⌘K</kbd> to search</span></div>
</dialog>
""" % SEARCH_ICON


def page(title, description, url, slug, order, main, toc_html, social, assets, home=False):
    body = [head(title, description, url, social, assets), "<body>", "<!--email_off-->", header(), '<div class="shell">', sidebar(order, slug)]
    if home:
        body.append('<main class="main home" id="content">%s</main>' % main)
    else:
        body.append('<main class="main" id="content">%s</main>' % main)
        body.append(toc_html)
    body.append("</div>")
    body.append(footer())
    body.append(search_dialog())
    body.append('<div class="sr-only" role="status" aria-live="polite" id="live"></div>')  # announces "Copied"
    body.append('<script src="/docs/search-index.js?v=%s" defer></script>\n<script src="/docs/docs.js?v=%s" defer></script>' % (assets["index"], assets["js"]))
    body.append("<!--/email_off-->\n</body>\n</html>\n")
    return "\n".join(body)


def describe(md_body):
    """The first paragraph as a meta description (about 155 characters)."""
    para = []
    for line in md_body.split("\n"):
        if line.startswith("#"):
            continue
        if not line.strip():
            if para:
                break
            continue
        if line.startswith("    ") or line.lstrip().startswith(("|", "- ")) or IMAGE_LINE.match(line):
            if para:
                break
            continue
        para.append(line.strip())
    text = re.sub(r"\s+", " ", plain(" ".join(para))).strip()
    if len(text) > 158:
        text = text[:155].rsplit(" ", 1)[0].rstrip(",;:") + "..."
    return text


def article(slug, label, title_html, body_html, headings, edit_url, offline):
    crumbs = '<div class="crumbs"><a href="/docs/">docs</a><span>/</span><span>%s</span></div>' % esc(slug)
    meta = '<div class="page-meta"><a href="%s">Edit on GitHub</a><span>Offline: <code>%s</code></span></div>' % (esc(edit_url), esc(offline))
    mt = mobile_toc(headings)
    if body_html.startswith('<p class="lede">'):  # what the page is for comes first, then its contents
        end = body_html.index("</p>") + 4
        body_html = body_html[:end] + mt + body_html[end:]
    else:
        body_html = mt + body_html
    return '<article class="doc%s">%s%s%s%s</article>' % (" wide" if slug == "commands" else "", crumbs, title_html, body_html, meta)


# ---------- Commands reference ----------

def flag_rows(cmd, conv):
    rows = []
    for f in cmd.get("fields") or []:
        name = "<%s>" % f["name"] if f["positional"] else "--" + f["flag"]
        typ = {"bool": "bool", "string": "string", "int": "int", "[]string": "string, repeat"}.get(f["type"], f["type"])
        if f["positional"]:
            typ = "argument"
        req = '<span class="req">required</span>' if f["required"] else ""
        rows.append("<tr><td><code>%s</code>%s</td><td class=\"ty\">%s</td><td>%s</td></tr>" % (esc(name), req, esc(typ), conv.inline(f["doc"])))
    return rows


def badges(effect, cli_only=False):
    label, _ = EFFECTS.get(effect, (effect, ""))
    out = ['<span class="badge b-%s">%s</span>' % (esc(effect), esc(label))]
    if effect in NEEDS_APPROVAL:
        out.append('<span class="badge b-needs">needs approval</span>')
    if cli_only:
        out.append('<span class="badge b-plain">CLI only</span>')
    return "".join(out)


def commands_page(cmds, conv):
    by = {c["name"]: c for c in cmds}
    groups = [(g, [n for n in names if n in by]) for g, names in COMMAND_GROUPS]
    listed = {n for _, names in groups for n in names}
    rest = [c["name"] for c in cmds if c["name"] not in listed]
    if rest:
        groups[-1][1].extend(rest)
    seen = conv.seen_ids
    cli_only = [c["name"] for c in cmds if c.get("cli_only")]
    cli_only_html = ", ".join("<code>%s</code>" % esc(n) for n in cli_only[:-1]) + (" and " if len(cli_only) > 1 else "") + \
        ("<code>%s</code>" % esc(cli_only[-1]) if cli_only else "")
    parts = ['<p class="lede">Every command PaaSOut has, generated from its command registry. '
             'Each one is a CLI command (add <code>--json</code> for one machine-readable result) and, '
             'except %s (a person\'s steps, which record an approval), an MCP tool with the same inputs.</p>' % cli_only_html]
    parts.append('<div class="legend">%s</div>' % "".join(
        '<span>%s %s</span>' % (badges(e).split("</span>")[0] + "</span>", esc(d)) for e, (_, d) in EFFECTS.items()))
    parts.append('<div class="note"><p><span class="badge b-needs">needs approval</span> Commands that create, cost money or '
                 'destroy run only from a plan a person approved: <code>paasout approve</code> in a terminal, a yes at the prompt, '
                 'the Approve step of <code>paasout ui</code>, or <code>--yes</code>. An agent can never approve. See <a href="/docs/approvals/">Approvals</a>.</p></div>')
    # Index table.
    rows = []
    for _, names in groups:
        for n in names:
            c = by[n]
            rows.append('<tr><td><a href="#%s">paasout %s</a></td><td>%s</td><td>%s</td></tr>'
                        % (n.replace(" ", "-"), esc(n), badges(c["effect"], c.get("cli_only")), conv.inline(c["summary"], link=False)))
    parts.append('<div class="tbl cmd-index"><table><thead><tr><th>Command</th><th>Effect</th><th>What it does</th></tr></thead><tbody>%s</tbody></table></div>' % "".join(rows))
    for g, names in groups:
        gid = slugify(g, seen)
        conv.headings.append((2, gid, g))
        parts.append('<section class="cmd-group"><h2 id="%s"><a class="anchor" href="#%s" aria-label="Link to this section">#</a>%s</h2>' % (gid, gid, esc(g)))
        for n in names:
            c = by[n]
            cid = n.replace(" ", "-")
            seen.add(cid)
            conv.headings.append((3, cid, "paasout " + n))
            usage = "paasout <b>%s</b>" % esc(n) + "".join(" &lt;%s&gt;" % esc(f["name"]) for f in (c.get("fields") or []) if f["positional"])
            if any(not f["positional"] for f in (c.get("fields") or [])):
                usage += " [flags]"
            body = ["<p>%s</p>" % conv.inline(c["summary"], link=False)]
            if c.get("description"):
                body.append('<p class="desc">%s</p>' % conv.inline(c["description"], link=False))
            body.append('<div class="usage">%s</div>' % usage)
            fr = flag_rows(c, conv)
            if fr:
                body.append('<div class="sub-kicker">Arguments and flags</div><div class="tbl flags"><table><thead><tr><th>Flag</th><th>Type</th><th>Description</th></tr></thead><tbody>%s</tbody></table></div>' % "".join(fr))
            if c.get("examples"):
                lines = []
                for ex in c["examples"]:
                    if lines:
                        lines.append("")
                    lines.append("# " + ex["description"])
                    lines.append(ex["cli"])
                body.append('<div class="sub-kicker">Examples</div>' + terminal(lines, conv.next_id()))
            mcp = '<span class="badge b-plain">MCP: %s</span>' % esc(c["tool"]) if c.get("tool") else ""
            parts.append('<div class="cmd" id="%s"><div class="cmd-head"><h3>paasout %s<a class="anchor" href="#%s" aria-label="Link to this command">#</a></h3>%s%s</div><div class="cmd-body">%s</div></div>'
                         % (cid, esc(n), cid, badges(c["effect"], c.get("cli_only")), mcp, "".join(body)))
        parts.append("</section>")
    # Not in the registry: the MCP server itself and the global flags (internal/cli overview()).
    gid = slugify("MCP server and global flags", seen)
    conv.headings.append((2, gid, "MCP server and global flags"))
    parts.append('<section class="cmd-group"><h2 id="%s"><a class="anchor" href="#%s" aria-label="Link to this section">#</a>MCP server and global flags</h2>' % (gid, gid))
    parts.append('<div class="cmd" id="mcp"><div class="cmd-head"><h3>paasout mcp<a class="anchor" href="#mcp" aria-label="Link to this command">#</a></h3>%s</div><div class="cmd-body">'
                 '<p>Serve every command as an MCP tool over stdio, for Claude and other agents.</p>'
                 '<p class="desc">With <code>--approve=plan-file</code> (the default), <code>apply</code> runs only plans a person approved with <code>paasout approve</code>. '
                 'With <code>--approve=auto</code>, the agent may apply any plan it made. See <a href="/docs/agents/">Agents (MCP)</a>.</p>'
                 '<div class="usage">paasout <b>mcp</b> [--approve=plan-file|auto]</div>%s</div></div>'
                 % (badges("read"), terminal(["# Add PaaSOut to Claude Code", "claude mcp add paasout -- paasout mcp"], conv.next_id())))
    gl = [("--json", "Print one JSON result (or error) on stdout. Never prompts."),
          ("--events", "Stream NDJSON progress events and the result on stdout. Never prompts."),
          ("--non-interactive", "Never prompt. A missing answer is an error naming the flag."),
          ("--approve=MODE", "<code>terminal</code> (default), <code>plan-file</code> or <code>auto</code>.")]
    parts.append('<div class="cmd" id="global-flags"><div class="cmd-head"><h3>Global flags<a class="anchor" href="#global-flags" aria-label="Link to this section">#</a></h3></div><div class="cmd-body">'
                 '<p>Every command accepts these.</p><div class="tbl flags"><table><thead><tr><th>Flag</th><th>Description</th></tr></thead><tbody>%s</tbody></table></div></div></div></section>'
                 % "".join('<tr><td><code>%s</code></td><td>%s</td></tr>' % (esc(f), d) for f, d in gl))
    return "".join(parts)


def gotcha_rules(rules, conv):
    groups = {}
    for r in rules:
        srcs = r.get("sources") or [""]
        for s in srcs:
            groups.setdefault(s, []).append(r)
    order = [k for k in GOTCHA_SOURCES if k in groups] + sorted(k for k in groups if k not in GOTCHA_SOURCES)
    out = []
    if "every-rule" not in conv.seen_ids:  # the topic usually ends with its own "Every rule" section
        conv.seen_ids.add("every-rule")
        conv.headings.append((2, "every-rule", "Every rule"))
        out.append('<h2 id="every-rule"><a class="anchor" href="#every-rule" aria-label="Link to this section">#</a>Every rule</h2>')
    out.append('<p>The %d rules, generated from the gotcha catalog (<code>paasout gotchas</code> prints the same list):</p>' % len(rules))
    for k in order:
        name = GOTCHA_SOURCES.get(k, k)
        sid = slugify(name, conv.seen_ids)
        conv.headings.append((3, sid, name))
        out.append('<h3 id="%s"><a class="anchor" href="#%s" aria-label="Link to this section">#</a>%s</h3>' % (sid, sid, esc(name)))
        out.append('<ul class="rules">%s</ul>' % "".join(
            '<li id="rule-%s"><span>%s</span><code>%s</code></li>' % (esc(r["id"]), conv.inline(r["title"], link=False), esc(r["id"]))
            for r in sorted(groups[k], key=lambda r: r["title"].lower())))
    return "\n".join(out)


# ---------- Docs home ----------

def install_tabs():
    tabs = [("curl", "Script", "curl -fsSL https://PaaSOut.com/install.sh | sh"),
            ("brew", "Homebrew", "brew install hillelcoren/tap/paasout"),
            ("go", "Go", "go install github.com/hillelcoren/paasout/cmd/paasout@latest")]
    radios = "".join('<input type="radio" name="inst" id="i-%s"%s>' % (k, " checked" if i == 0 else "") for i, (k, _l, _c) in enumerate(tabs))
    labels = "".join('<label for="i-%s">%s</label>' % (k, esc(l)) for k, l, _c in tabs)
    panels = "".join('<div class="panel p-%s">%s</div>' % (k, terminal([c], "inst-" + k)) for k, _l, c in tabs)
    bar = ('<div class="term-bar"><span class="dots" aria-hidden="true"><i></i><i></i><i></i></span>%s'
           '<button type="button" class="copy" data-copy-tab hidden>Copy</button></div>') % labels
    return ('<div class="tabs" role="group" aria-label="Install PaaSOut">%s%s%s<pre class="after"><code><span class="ln cm"># then, in your app\'s repo: a read-only look</span><span class="ln pr">paasout analyze .</span><span class="ln cm"># or the browser UI, on an example app</span><span class="ln pr">paasout ui --demo</span></code></pre></div>'
            % (radios, bar, panels))


def home_page(order, flat, topics_meta):
    flow = [("analyze", "Read the app from its platform. What moves, what needs you, which secrets.", "read"),
            ("plan", "Write a reviewable plan: every action, the monthly cost, the gotchas.", "plan"),
            ("approve", "A person approves that exact plan. Agents can't.", "approve"),
            ("apply", "Create or prepare the server, then build and start the app.", "costs-money"),
            ("verify", "Check the preview URL, health and DNS.", "read"),
            ("cutover", "Final data copy, then the DNS records to change.", "destructive")]
    steps = "".join('<li><a href="/docs/commands/#%s"><span class="n">%02d</span><code>%s</code><p>%s</p>%s</a></li>'
                    % (c, i + 1, c, esc(d), '<span class="badge b-%s">%s</span>' % (e, esc(EFFECTS[e][0]))) for i, (c, d, e) in enumerate(flow))
    groups = []
    for g, slugs in order:
        cards = "".join('<a class="card" href="/docs/%s/"><strong>%s</strong><span>%s</span><span class="slug">%s</span></a>'
                        % (s, esc(LABELS.get(s, s)), esc(BLURBS.get(s) or topics_meta.get(s, "")),
                           esc("paasout commands" if s == "commands" else "paasout docs " + s)) for s in slugs)
        groups.append('<div><div class="kicker">%s</div><div class="cards">%s</div></div>' % (esc(g), cards))
    return """<div class="hero">
  <div class="kicker">PaaSOut documentation</div>
  <h1>Move the app. <span>Keep every detail.</span></h1>
  <p>PaaSOut is a free, open-source CLI, with a local browser UI, that moves an app off Heroku, Render, Railway, Fly.io, Vercel, Netlify or DigitalOcean App Platform onto a server you control. These pages explain every command and every file it puts on the server. The same text ships inside the CLI: <code>paasout docs &lt;topic&gt;</code> reads it offline.</p>
  <div class="hero-grid">
    <a class="start" href="/docs/getting-started/"><span class="kicker">Start here</span><strong>Getting started</strong><span class="t">Try it read-only first, then move one app from start to finish, from <code>analyze</code> to <code>cutover</code>. Nothing changes until a person approves a plan.</span><span class="go">Read the walkthrough →</span></a>
    %s
  </div>
  <dl class="facts">
    <div><dt>Moves from</dt><dd>Heroku, Render, Railway, Fly.io, Vercel, Netlify, DigitalOcean App Platform or Docker Compose. <a href="/docs/sources/">Sources</a></dd></div>
    <div><dt>Moves to</dt><dd>A new server at DigitalOcean, Hetzner, Vultr, Linode, Lightsail or Scaleway, or any server you reach over SSH. <a href="/docs/servers/">Servers</a></dd></div>
    <div><dt>Runs on</dt><dd>Docker Compose with Caddy (the default), Coolify, Dokploy, Dokku or Kamal. <a href="/docs/runtimes/">Runtimes</a></dd></div>
    <div><dt>Costs</dt><dd>PaaSOut is free. You pay your provider for the server, and the plan shows its price first. <a href="/docs/cutover/">Savings</a></dd></div>
    <div><dt>Safety</dt><dd>It only reads until a person approves a plan, and never deletes anything on the old platform. <a href="/docs/approvals/">Approvals</a></dd></div>
  </dl>
</div>
<section aria-labelledby="flow-h">
  <h2 id="flow-h">The flow</h2>
  <p class="sec-intro">Six steps. The first two only read. Nothing changes on a server until a person approves the plan, and the old platform is never touched. <a href="/docs/getting-started/#the-quick-way-paasout-migrate"><code>paasout migrate</code></a> runs the first five in one guided run in your terminal; <a href="/docs/ui/"><code>paasout ui</code></a> runs all six in your browser.</p>
  <ol class="flow">%s</ol>
</section>
<section aria-labelledby="topics-h">
  <h2 id="topics-h">Every topic</h2>
  <p class="sec-intro">In the order a move goes. Something failed? <a href="/docs/troubleshooting/">Troubleshooting</a> lists every error and what to do next.</p>
  <div class="groups">%s</div>
</section>
""" % (install_tabs(), steps, "".join(groups))


# ---------- Search index ----------

STOP = set("""a an and are as at be but by can do does don't each every for from has have if in into is
isn't it it's its no not of on one or so than that the their them then there they this to too up was
were what when where which while who will with without won't you your""".split())


def words(text):
    """The distinct words of some Markdown, lowercased, for the search index (docs.js stems them)."""
    seen, out = set(), []
    for w in re.findall(r"[a-z0-9][a-z0-9_.-]*[a-z0-9]|[a-z0-9]", plain(text).lower()):
        if w not in STOP and w not in seen:
            seen.add(w)
            out.append(w)
    return " ".join(out)


def snippet(md):
    """The first sentence or two of a section's prose, as plain text."""
    para = []
    for line in md.split("\n"):
        if not line.strip() or line.startswith("    ") or line.lstrip().startswith("|"):
            # A lead-in such as "You need:" says little alone: keep going past it.
            if para and len(" ".join(para)) >= 60:
                break
            continue
        para.append(re.sub(r"^\s*([-*]|\d+[.)])\s+", "", line.strip()))
    text = re.sub(r"\s+", " ", plain(" ".join(para))).strip()
    if len(text) > 150:
        text = text[:147].rsplit(" ", 1)[0].rstrip(",;:") + "..."
    return text


def sections(md):
    """Splits a topic into its intro and one chunk per ## or ### heading, in order."""
    intro, chunks, cur = [], [], None
    for line in md.split("\n")[1:]:
        m = HEAD_RE.match(line)
        if m and len(m.group(1)) in (2, 3):
            cur = []
            chunks.append(cur)
            continue
        (cur if cur is not None else intro).append(line)
    return "\n".join(intro), ["\n".join(c) for c in chunks]


# ---------- Build ----------

def asset_hash(text):
    return hashlib.sha1(text.encode("utf-8")).hexdigest()[:10]


def build(write, origin, social):
    """Writes every docs page through write(rel, text) and returns their URL paths."""
    topics = {}
    for f in sorted(os.listdir(TOPICS_DIR)):
        if f.endswith(".md"):
            with open(os.path.join(TOPICS_DIR, f), encoding="utf-8") as fh:
                topics[f[:-3]] = fh.read()
    with open(os.path.join(SITE, "docs", "commands.json"), encoding="utf-8") as fh:
        cmds = json.load(fh)
    with open(os.path.join(SITE, "docs", "gotchas.json"), encoding="utf-8") as fh:
        rules = json.load(fh)
    pages = set(topics) | {"commands"}
    order = [(g, [s for s in slugs if s in pages]) for g, slugs in GROUPS]
    listed = {s for _, slugs in order for s in slugs}
    extra = sorted(s for s in pages if s not in listed)
    if extra:
        order[-1][1].extend(extra)
    flat = [s for _, slugs in order for s in slugs]
    cmd_names = sorted((c["name"] for c in cmds), key=len, reverse=True)
    # Error codes in prose (`PLAN_STALE`) link to their troubleshooting row; generic ones don't.
    codes = set(re.findall(r"(?m)^\| `([A-Z][A-Z_]+)`", topics.get("troubleshooting", ""))) - {"ERROR", "COOLIFY", "DOKPLOY"}
    for s, text in topics.items():
        LABELS.setdefault(s, text.split("\n", 1)[0].lstrip("# ").strip())

    with open(os.path.join(SITE, "docs", "docs.css"), encoding="utf-8") as fh:
        css = fh.read()
    with open(os.path.join(SITE, "docs", "docs.js"), encoding="utf-8") as fh:
        js = fh.read()

    rendered, index = {}, []
    for s in flat:
        conv = Converter(set(pages), cmd_names, codes if s != "troubleshooting" else ())
        if s == "commands":
            title = "Commands"
            body = commands_page(cmds, conv)
            desc = "Every PaaSOut command with its flags, effect (read, plan, costs money, destructive) and examples, generated from the CLI."
            edit, offline = REPO + "/tree/main/internal/cmds", "paasout commands"
        else:
            title, body = conv.convert(topics[s])
            if s == "gotchas":
                body += "\n" + gotcha_rules(rules, conv)
            desc = describe(topics[s]) or BLURBS.get(s, "")
            edit, offline = "%s/blob/main/internal/docs/topics/%s.md" % (REPO, s), "paasout docs " + s
        rendered[s] = (title or LABELS.get(s, s), body, list(conv.headings), desc, edit, offline)
        # Each page and each of its sections, with its words (so a query finds a section by what it
        # says, not only by its heading) and its first sentence to show under the result.
        intro, chunks = sections(topics[s]) if s != "commands" else ("", [])
        index.append({"p": LABELS.get(s, s), "u": "/docs/%s/" % s, "t": plain(title),
                      "k": words(title + " " + BLURBS.get(s, "") + " " + intro), "s": BLURBS.get(s, "")})
        for i, (lvl, hid, text) in enumerate(conv.headings):
            e = {"p": LABELS.get(s, s), "h": text, "u": "/docs/%s/#%s" % (s, hid)}
            if i < len(chunks):
                e["k"], e["s"] = words(chunks[i]), snippet(chunks[i])
            index.append(e)
    for c in cmds:
        flags = " ".join("--%s %s" % (f["flag"], f["doc"]) for f in c.get("fields") or [])
        index.append({"p": "Commands", "h": "paasout " + c["name"], "u": "/docs/commands/#" + c["name"].replace(" ", "-"),
                      "k": words(c["summary"] + " " + (c.get("description") or "") + " " + flags), "s": c["summary"]})
    for r in rules:
        index.append({"p": "Gotchas", "h": r["title"], "u": "/docs/gotchas/#rule-" + r["id"],
                      "k": words(r["id"].replace("-", " ")), "s": "Gotcha rule " + r["id"]})
    # The commands page lists every command as a heading too: merge those into the richer entry.
    seen, dedup = {}, []
    for e in index:
        key = (e["u"], e.get("h"))
        if key in seen:
            seen[key].update({k: v for k, v in e.items() if k in ("k", "s") and v})
        else:
            seen[key] = e
            dedup.append(e)
    index_js = "window.DOCS_INDEX=%s;\n" % json.dumps(dedup, ensure_ascii=False, separators=(",", ":"))
    assets = {"css": asset_hash(css), "js": asset_hash(js), "index": asset_hash(index_js)}
    write("docs/docs.css", css)
    write("docs/docs.js", js)
    write("docs/search-index.js", index_js)

    urls = ["/docs/"]
    home = home_page(order, flat, {s: rendered[s][3] for s in rendered})
    write("docs/index.html", page("PaaSOut docs: move an app off its PaaS, step by step",
                                  "How PaaSOut moves an app off Heroku, Render, Railway, Fly.io, Vercel, Netlify or App Platform onto your own server: install, the flow, every command and every topic.",
                                  origin + "/docs/", None, order, home, "", social, assets, home=True))
    for s in flat:
        title, body, headings, desc, edit, offline = rendered[s]
        title_html = "<h1>%s</h1>" % Converter(set(), []).inline(title, link=False)
        extra = '<a href="%s">Edit on GitHub</a>' % esc(edit)
        main = article(s, LABELS.get(s, s), title_html, body, headings, edit, offline) + pager(flat, s)
        write("docs/%s/index.html" % s, page("%s | PaaSOut docs" % plain(title), desc, "%s/docs/%s/" % (origin, s), s, order,
                                             main, toc(headings, extra), social, assets))
        urls.append("/docs/%s/" % s)
    return urls
