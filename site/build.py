#!/usr/bin/env python3
"""Build the static site for Cloudflare Pages into site/dist (no dependencies).

- index.html is the landing page; /migrate/<source>-to-<target>/ is one pre-rendered guide per
  pair, with the names baked into the HTML so search engines see real text, not {{ from }}.
- sitemap.xml, robots.txt and _headers (cache rules) are generated.
Run: python3 site/build.py   (Cloudflare Pages: build command `python3 site/build.py`,
output directory `site/dist`)
"""
import html, json, os, re, shutil

SITE = os.path.dirname(os.path.abspath(__file__))
DIST = os.path.join(SITE, "dist")
ORIGIN = "https://paasout.com"

# URL slugs for each calculator id (the footer links use these).
SOURCE_SLUGS = {"app-platform": "digitalocean-app-platform", "heroku": "heroku", "render": "render",
                "railway": "railway", "fly": "fly", "vercel": "vercel"}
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


def links(text):
    text = text.replace('href="Landing-Page.dc.html"', 'href="/"')
    text = text.replace("'Landing-Page.dc.html?", "'/?")
    return text


def guide(template, src, tgt):
    # Bake the pair into the visible text and the component's defaults.
    out = template.replace("{{ from }}", html.escape(src["name"])).replace("{{ to }}", html.escape(tgt["name"]))
    out = out.replace("&quot;default&quot;:&quot;DigitalOcean App Platform&quot;", "&quot;default&quot;:&quot;%s&quot;" % html.escape(src["name"]))
    out = out.replace("&quot;default&quot;:&quot;Hetzner&quot;", "&quot;default&quot;:&quot;%s&quot;" % html.escape(tgt["name"]))
    out = out.replace("&quot;default&quot;:&quot;app-platform&quot;", "&quot;default&quot;:&quot;%s&quot;" % src["id"])
    out = out.replace("&quot;default&quot;:&quot;hetzner&quot;", "&quot;default&quot;:&quot;%s&quot;" % tgt["id"])
    title = "Migrate from %s to %s, step by step | PaaSOut" % (src["name"], tgt["name"])
    out = re.sub(r"<title>.*?</title>", "<title>%s</title>" % html.escape(title), out, count=1, flags=re.S)
    return links(out)


def main():
    shutil.rmtree(DIST, ignore_errors=True)
    os.makedirs(DIST)
    prices = json.loads(read("prices.json"))
    landing = links(read("Landing-Page.dc.html"))
    landing = landing.replace('href="Migration-Guide.dc.html">App Platform to Hetzner', 'href="/migrate/digitalocean-app-platform-to-hetzner/">App Platform to Hetzner')
    landing = landing.replace('href="Migration-Guide.dc.html">Heroku to Hetzner', 'href="/migrate/heroku-to-hetzner/">Heroku to Hetzner')
    landing = landing.replace('href="Migration-Guide.dc.html">Render to DigitalOcean', 'href="/migrate/render-to-digitalocean/">Render to DigitalOcean')
    landing = landing.replace('href="Migration-Guide.dc.html">Railway to Vultr', 'href="/migrate/railway-to-vultr/">Railway to Vultr')
    landing = landing.replace('href="Migration-Guide.dc.html"', 'href="/migrate/digitalocean-app-platform-to-hetzner/"')
    write("index.html", landing)
    for f in ["support.js", "prices.json", "llms.txt", "icon.svg", "og.png"]:
        shutil.copy(os.path.join(SITE, f), os.path.join(DIST, f))
    shutil.copytree(os.path.join(SITE, "brand"), os.path.join(DIST, "brand"))
    shutil.copy(os.path.join(SITE, "..", "install.sh"), os.path.join(DIST, "install.sh"))  # curl -fsSL paasout.com/install.sh | sh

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
    write("sitemap.xml", '<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n'
          + "".join("  <url><loc>%s%s</loc></url>\n" % (ORIGIN, u) for u in urls) + "</urlset>\n")
    write("robots.txt", "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\n" % ORIGIN)
    write("_headers", "/prices.json\n  Cache-Control: public, max-age=3600\n/*.js\n  Cache-Control: public, max-age=86400\n/*\n  X-Content-Type-Options: nosniff\n  Referrer-Policy: strict-origin-when-cross-origin\n")
    write("_redirects", "/Landing-Page.dc.html / 301\n/Migration-Guide.dc.html /migrate/digitalocean-app-platform-to-hetzner/ 301\n")
    print("built %d pages into %s" % (len(urls), DIST))


if __name__ == "__main__":
    main()
