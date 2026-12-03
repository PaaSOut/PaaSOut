# PaaSOut site

Colours: bright green accent (`--acc`) on near-black and near-white neutrals, light and dark. All colours are CSS variables at the top of each page.

Static, no backend.

| File | What it is |
| --- | --- |
| `Landing-Page.dc.html` | The landing page and savings calculator |
| `Migration-Guide.dc.html` | Template for `/migrate/{source}-to-{provider}` pages |
| `prices.json` | All price data for the calculator |
| `llms.txt` | Summary for AI agents (serve at the site root) |
| `docsite.py` | Builds `/docs/` from `internal/docs/topics/*.md` (what `paasout docs` prints) |
| `docs/` | Docs stylesheet and script, and `commands.json` / `gotchas.json` generated from the CLI |

## Updating prices

Everything the calculator knows about money is in `prices.json`. The UI holds no prices.

1. Replace the numbers under `platforms[].sizes[].price`, `platforms[].managed_db_price` and `providers[].servers[]` (`name`, `ram_mb`, `vcpu`, `price`). All prices are USD per month.
2. Set `as_of` to the date you checked them (`YYYY-MM-DD`). It is shown in the small print.
3. Set `"placeholder": false`. This removes the "placeholder prices" warning.
4. Replace `providers[].url` with the real (or affiliate) links.

The file is plain JSON so a scheduled job can rewrite it. Keep the shape and ids the same; ids appear in shared URLs (`?from=heroku&to=hetzner`).

A platform with an empty `sizes` list (Vercel) is treated as usage-billed and only offers "my monthly bill" mode. Server sizing rules are under `sizing`.

## Updating copy

All landing page copy is in the template of `Landing-Page.dc.html`, top to bottom in page order. Edit it in the editor by clicking the text, or in the file. Guide copy is in `Migration-Guide.dc.html`; the source and provider names come from its `from` / `to` props, so one template serves every pair.

## Before launch

- The landing page's `paasout plan` output and the agent conversation come from a real run; keep them that way (replace both together if you rerun it).
- Guide copy must read right for every pair, including "your own server" as the target and "DigitalOcean App Platform" to "DigitalOcean": write "on {{ to }}" or "to {{ to }}", never "a {{ to }} server".
- Savings figures in the copy (about 38% on Hetzner, about 28% on a DigitalOcean Droplet, Heroku 70% or more) come from `prices.json`; recheck them when prices change.

## Hosting (Cloudflare Pages)

`python3 site/build.py` builds the site into `site/dist`: the landing page as `index.html`, one
pre-rendered guide per pair at `/migrate/<source>-to-<target>/` (names baked into the HTML for search
engines), `sitemap.xml`, `robots.txt`, `_headers` (cache rules) and `_redirects`.

Cloudflare Pages settings: build command `python3 site/build.py`, build output directory `site/dist`,
production branch `main`. Add `PaaSOut.com` as a custom domain (its DNS must be on Cloudflare to
serve the bare domain).

## Docs (/docs/)

The docs pages render `internal/docs/topics/*.md`, the same files `paasout docs <topic>` prints, so
edit the topics there. The sidebar order and card blurbs are at the top of `docsite.py`.
`/docs/commands/` and the rule list on `/docs/gotchas/` come from `docs/commands.json` and
`docs/gotchas.json`, generated from the command registry because Cloudflare's build has no Go.
After changing a command, a flag or a gotcha rule, regenerate them and commit:

    go test ./internal/cmds -run TestSiteDocsJSON -update-site

`go test ./...` (and so CI) fails while they're out of date.

## Brand

- `icon.svg` (also `brand/icon.svg`): the green block with the exit arrow, `#75F269` on `#110C09`.
  PNG sizes in `brand/` (16, 32 for favicons; 180 for Apple touch; 192, 512 for app icons).
- `brand/logo-light.png`, `brand/logo-dark.png`: the wordmark "PaaS" + "Out" in the green badge,
  the green arrow icon, then "PaaS" in ink and "Out" in green, in IBM Plex Sans 700 (as in the page header).
- `og.png`: the 1200x630 social preview.
- `brand/logos/*.svg`: other companies' marks for the landing page's "Will it work for my app?"
  grid, unmodified from [Simple Icons](https://simpleicons.org) 16.39.0
  (`https://cdn.jsdelivr.net/npm/simple-icons@16.39.0/icons/<slug>.svg`). The SVG files are CC0;
  the trademarks belong to their owners. The page inlines the same paths with `fill="currentColor"`
  so they render monochrome in our palette. Only use marks Simple Icons ships (it has none for
  Heroku, Dokploy, Kamal, Dokku or Lightsail, so those show their name as text); never draw one.
  Frame them as compatibility ("From", "Runs on", "Onto", "Works with"), never as partners,
  customers or endorsements, and keep the trademark line in the footer.

## Outbound links

- Links to sites that aren't ours (anything but PaaSOut.com and github.com/hillelcoren/paasout)
  use `rel="nofollow noopener noreferrer"`; the logo grid also opens them in a new tab.
- An affiliate or paid link must use `rel="sponsored nofollow noopener"` and be labelled as one
  on the page (the footer's provider links carry "Some provider links are affiliate links").
