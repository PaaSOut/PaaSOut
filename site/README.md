# PaaSOut site

Colours: bright green accent (`--acc`) on near-black and near-white neutrals, light and dark. All colours are CSS variables at the top of each page.

Static, no backend.

| File | What it is |
| --- | --- |
| `Landing-Page.dc.html` | The landing page and savings calculator |
| `Migration-Guide.dc.html` | Template for `/migrate/{source}-to-{provider}` pages |
| `prices.json` | All price data for the calculator |
| `cli/` | A real recorded run, one file per step, that the "How it works" terminal plays (the build inlines it; only addresses and temp paths were changed, long docker pull lines trimmed) |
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

A platform with an empty `sizes` list (Vercel, Netlify) is treated as usage-billed and only offers "my monthly bill" mode. Server sizing rules are under `sizing`.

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

It also copies `install.sh` from the repo root. The landing page's "Read the code" button and link
open a modal that explains it step by step with its real lines, which the build fills in from the
script.
The build fails if `install.sh` changes at all; then update the modal's words in
`Landing-Page.dc.html` and the line hashes (`INSTALL_SH_RANGES`) in `build.py`.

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

## Comparison pages (/compare/)

`comparesite.py` builds `/compare/` (a hub) and three pages: `/compare/paas-platforms/` (every
platform PaaSOut reads apps from), `/compare/self-hosted-paas/` (every runtime) and
`/compare/vps-providers/` (every provider, and your own server). Nothing on them is typed twice:

| What | Comes from |
| --- | --- |
| The platforms, runtimes and providers; reference forms, tokens, setup notes, regions | `docs/sources.json`, `docs/targets.json` (the CLI's registry, regenerated as above) |
| The gotcha rules per platform | `docs/gotchas.json` |
| Prices, sizes, the as-of date | `prices.json` (the calculator's file); the typical app is the calculator's `typical` |
| Per-runtime behaviour (proxy, builds, cron, deploy on push, dashboard), first boot | the tables and sections of `internal/docs/topics/runtimes.md`, `deploy-on-push.md`, `servers.md` |
| Vendor facts (licences, billing, what a product is), our "choose it if" wording | `compare.json` |

In `compare.json` every fact is `{text, url, as_of}`: the url is the vendor's own page or a
`internal/docs/topics` file. No prices there. Each platform sorts its gotcha rules into `handled`,
`noted` or `flagged`.

The build stops with a list of what disagrees when:

- `compare.json` lacks a platform, runtime or provider the CLI supports, or has one it doesn't;
  `prices.json`'s platforms and providers, and `build.py`'s guide slugs, don't match them;
- a fact has no https source (or no existing docs file) or no past `as_of` date;
- a gotcha rule isn't sorted (or is sorted twice) for its platform;
- the runtimes table in `runtimes.md` or the runtime table in `deploy-on-push.md` misses a runtime;
- the landing page's logo grid doesn't have exactly one tile per platform, runtime and server, each
  linking to its section here, in a row laid out for that many tiles (`wk-8`, `wk-6`, `wk-7`);
- the guide template's quirks list or calculator ids miss a platform or provider;
- the savings quoted in the guide template, the landing page's FAQ or `llms.txt` (the typical App
  Platform app on Hetzner and DigitalOcean) differ from what `prices.json` gives;
- a sentence in the landing page, guide template, `llms.txt` or a docs topic names most platforms
  or providers but not all (add the rest, or list a deliberate subset in `SUBSETS_OK`).

## Brand

- `icon.svg` (also `brand/icon.svg`): the green block with the exit arrow, `#75F269` on `#110C09`.
  PNG sizes in `brand/` (16, 32 for favicons; 180 for Apple touch; 192, 512 for app icons).
- `brand/logo-light.png`, `brand/logo-dark.png`: the wordmark "PaaS" + "Out" in the green badge,
  the green arrow icon, then "PaaS" in ink and "Out" in green, in IBM Plex Sans 700 (as in the page header).
- `og.png`: the 1200x630 social preview.
- `brand/logos/*.svg`: other companies' marks for the landing page's "Will it work for my app?"
  grid, mostly unmodified from [Simple Icons](https://simpleicons.org) 16.39.0
  (`https://cdn.jsdelivr.net/npm/simple-icons@16.39.0/icons/<slug>.svg`). The SVG files are CC0;
  the trademarks belong to their owners. The page inlines the same paths with `fill="currentColor"`
  so they render monochrome in our palette. Use marks Simple Icons ships, or the project's own
  SVG when its terms allow it; never draw or trace one. Simple Icons has none for Heroku, Dokploy,
  Kamal, Dokku or Lightsail. Two come from the projects themselves, made one colour
  (`currentColor`) with their shapes kept, each file saying where it came from:
  - `dokploy.svg`: [Dokploy's repo](https://github.com/Dokploy/dokploy/blob/canary/apps/dokploy/public/logo.svg),
    Apache-2.0 per its [LICENSE.MD](https://github.com/Dokploy/dokploy/blob/canary/LICENSE.MD) (only
    `/proprietary` folders are under another license). No brand guidelines; its
    [terms](https://dokploy.com/terms-of-service) grant no trademark rights but don't bar naming it.
  - `dokku.svg`: [Dokku's repo](https://github.com/dokku/dokku/blob/master/docs/assets/dokku-logo.svg)
    (the file dokku.com uses), [MIT](https://github.com/dokku/dokku/blob/master/LICENSE), no trademark
    note. The colour boundaries (hat against whale, face lines) are cut-out masks.
  Heroku, Kamal and Lightsail stay text-only: their owners ask for permission before logo use
  (for Kamal, [37signals' terms](https://37signals.com/policies/terms) item 4 and its
  [brand guidelines](https://github.com/basecamp/api/blob/master/sections/brand_guidelines.md);
  Kamal's only mark is its site favicon).
  Frame them as compatibility ("From", "Runs on", "Onto", "Works with"), never as partners,
  customers or endorsements, and keep the trademark line in the footer.

## Outbound links

- Links to sites that aren't ours (anything but PaaSOut.com and github.com/PaaSOut/PaaSOut)
  use `rel="nofollow noopener noreferrer"`. The landing page's logo grid links to our own
  comparison pages (same tab); those pages link out to each vendor, nofollow.
- Exception: the maker's own links in the landing footer and the FAQ (Hillel Coren's X, GitHub,
  Bluesky and hillel.dev, Invoice Ninja, Event Schedule) are followed links, no nofollow, on
  purpose. Every external link opens in a new tab (the build adds `target="_blank"`).
- An affiliate or paid link must use `rel="sponsored nofollow noopener"` and be labelled as one
  on the page (the footer's provider links carry "Some provider links are affiliate links").

## Sponsors

The landing page's `#sponsor` section (just before the footer, linked from the footer's Project
column) asks companies to email contact@PaaSOut.com, subject "Sponsoring PaaSOut". It lists no
sponsors, tiers or prices yet; don't add placeholder logos or names. When a real sponsor is added:

- Its link uses `rel="sponsored nofollow noopener"` and sits under a "Sponsors" label, so it reads
  as paid placement.
- Frame it as a sponsor only, never as an endorsement of PaaSOut or a claim about compatibility,
  and never let it change the calculator, a plan's recommendation or the provider list.
- Use the sponsor's own logo file with their permission, monochrome like the logo grid.

## Deploying, and the pre-launch gate

`site/deploy.sh` builds the site and deploys it to the Cloudflare Pages project `paasout` (it reads
CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID from the environment or ~/.paasout-cloudflare).

Pre-launch gate: `site/functions/_middleware.js` shows a "coming soon" page, marked noindex,
unless the visitor opened the site once with `?preview=<key>` (remembered in a cookie for 30
days). The key is the `PREVIEW_KEY` secret on the Pages project (never in the repo). To launch,
delete `PREVIEW_KEY` in the project's settings (Settings, Variables and Secrets) and run
`site/deploy.sh`: with no key the gate lets everything through.
