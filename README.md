<img src="site/brand/icon-512.png" width="72" alt="PaaSOut">

# PaaSOut

**Get off your PaaS. Keep the app, lose the bill.**

PaaSOut launched on [Product Hunt](https://www.producthunt.com/posts/paasout) on December 6, 2026.
Feedback there, or in [Issues](https://github.com/PaaSOut/PaaSOut/issues), is very welcome.

PaaSOut is a free, open-source migration engine. It reads an app from DigitalOcean App Platform,
Heroku, Render, Railway, Fly.io, Vercel, Netlify or a Docker Compose file, finds what the platform
was doing silently, and moves the app onto a cheap server: a new one it creates, or one you already
have, alone or next to your other apps. Then it steps away. Your app runs on tools you already
trust (Docker Compose + Caddy, Coolify, Dokploy, Kamal or Dokku), not on PaaSOut.

![The Plan step in paasout ui: acme-shop moves from App Platform to a new Hetzner server, $35.15 a month down to $20.09, with every action listed before anything changes](docs/screenshots/05-plan.png)

Two easy ways in, both on your machine:

- **`paasout migrate`** walks the move in your terminal: it analyzes, plans, asks you to approve,
  applies and verifies, and stops at anything that needs you.
- **`paasout ui`** opens the same steps in your browser. `paasout ui --demo` shows every screen on
  an example app first.

Each step is also an MCP tool, so an agent can run the move with you (see [For agents](#for-agents)).
Website and docs: [PaaSOut.com](https://paasout.com), or offline with `paasout docs`.

## How a move works

Six commands. The first two only read; nothing changes on a server until a person approves the
plan, and the old platform is never touched. The screenshots are `paasout ui`, which runs the same
commands as its nine steps (Source, Analyze, Target, Secrets, Plan, Approve, Deploy, Preview,
Cutover).

### 1. Analyze

Reads the app, read-only: what moves, what needs you, the secrets it needs (names only), the
gotchas the platform handled silently, and what it costs today.

![The Analyze step: acme-shop's web service, two workers and Postgres database all move, with 3 secrets to supply and 2 warnings](docs/screenshots/02-analyze.png)

```sh
paasout sources apps do              # your App Platform apps (read-only token)
paasout analyze do:acme-shop
```

### 2. Plan

Choose where it goes (a new server, one you already run, or next to an app you've moved) and
what it runs on, and give it your env file. The plan lists every action, the monthly cost before
and after, whether the app fits, and the preview URL. It's a file on your machine; nothing has
changed yet.

![The Target step: a new Hetzner server named apps-1, cpx22 as PaaSOut's pick for the app, and Docker Compose + Caddy as the runtime](docs/screenshots/03-target.png)

```sh
paasout plan do:acme-shop --new --provider hetzner --server apps-1 --databases move --env-file acme-shop.env
```

### 3. Approve

A person approves that exact plan, bound to its plan id: if anything changes, it needs a new
approval. Agents can't approve.

![The Approve step: approving the plan by its id; it creates a Hetzner server at about $20.09 a month; the old app keeps running](docs/screenshots/06-approve.png)

```sh
paasout approve paasout-plan-acme-shop.json
```

### 4. Apply

Creates or prepares the server, deploys the app, makes a test copy of the data and checks every
table. A failed apply is safe to run again.

![The Deploy step: all seven actions done, with the live log from the server; acme-shop is running on apps-1 and the old app is untouched](docs/screenshots/07-deploy.png)

```sh
paasout apply paasout-plan-acme-shop.json
```

### 5. Verify

Try the app on its preview URL with real data. Verify checks the containers, HTTP and DNS. Your
domain still points at the old platform.

![The Preview step: the preview URL https://acme-shop.203.0.113.24.sslip.io, HTTP checks passing, four containers running, and DNS still on the old platform](docs/screenshots/08-preview.png)

```sh
paasout verify acme-shop --server apps-1
```

### 6. Cutover

Put the old app in maintenance and approve the cutover. PaaSOut makes the final data copy, refuses
to finish unless every table's row count matches, and lists the DNS records to change next to
their old values, so you can point back.

Going back after a moved database has taken writes needs one more step. An invoice created on the
new server isn't in the old database, so copy the data back before you reopen the old app and point
DNS back: [the steps, in order](https://paasout.com/docs/cutover/#roll-back).

![The Cutover step: acme-shop is ready on apps-1, the final copy matched table by table, and one DNS record to change, with what it was before](docs/screenshots/09-cutover.png)

```sh
paasout approve paasout-plan-acme-shop.json --cutover
paasout cutover paasout-plan-acme-shop.json
paasout savings paasout-plan-acme-shop.json  # a short text to share what you saved
```

The next app can go onto the same server: `paasout plan do:acme-blog --server apps-1 --env-file blog.env`.
The whole walkthrough is in `paasout docs getting-started`.

## What you get at the end

Your app, on a tool you trust. Here is acme-shop after a move with `--runtime coolify`: one
project in Coolify's own dashboard, with the web service, the worker, Postgres and Redis running
and the preview address ready. It can equally be Dokploy, Kamal, Dokku or plain Docker Compose
(`paasout docs runtimes`). Coolify is a separate open-source project; PaaSOut isn't affiliated
with it.

![acme-shop in Coolify after the move: the production environment of the acme-shop project with four resources, the Redis cache, the Postgres database, the web application on acme-shop.203.0.113.24.sslip.io and the worker, all running](docs/screenshots/coolify-project.png)

## Install

```sh
curl -fsSL https://PaaSOut.com/install.sh | sh
# or: brew install paasout/tap/paasout
# or: go install github.com/paasout/paasout/cmd/paasout@latest
```

## Why it's safe to try

- **Runs on your machine.** Tokens and secret values never leave it, except to go to your server.
  `paasout ui` listens on 127.0.0.1 only, behind a session token.
- **Plans before it acts.** Every change is in a plan file with a `plan_id`; `apply` recomputes it
  and refuses if anything changed. Anything that creates servers or costs money needs a person's
  approval.
- **Never touches the old platform.** Test on the preview URL (`https://<app>.<ip>.sslip.io`),
  switch DNS when you're happy, keep the old app paused until you're sure.
- **Plain files.** `paasout export` shows exactly what goes on the server: `compose.yml`, a
  `Caddyfile`, a readable `deploy.sh` (or the Coolify, Dokploy, Kamal or Dokku setup). Nothing on
  the server depends on PaaSOut.
- **Bad releases roll back.** With the compose runtime, a release that crash-loops or doesn't
  answer HTTP is replaced by the previous one automatically.
- **A way back.** `paasout remove <app> --server <name>` takes the app off the server and keeps
  its data (databases, volumes, backups), saying where; `--delete-data` removes that too. Other
  apps on the server are untouched.

## See the savings first

Every plan shows today's cost next to the new server's: App Platform's own prices, or your bill
with `--current-cost`. The app in the screenshots (a web service, two workers and managed Postgres
on App Platform) goes from $35.15 to $20.09 a month on a Hetzner server with its database moved:
about $181 a year. Several apps sharing one server save more.

## Databases, moved for you

Keep a managed database where it is, or add `--databases move`: PaaSOut recreates Postgres, MySQL
or Redis on the server, points the app at it, copies the data (a test copy first, the final one at
cutover) and checks every table's row count. The copy runs on the server; data never passes
through your machine.

Every Postgres and MySQL database PaaSOut runs gets a nightly gzipped dump, 7 days kept on the
server, and a copy in any S3-compatible bucket (Spaces, S3, R2) when you set `PAASOUT_BACKUP_S3_*`
in the env file. `paasout backup <app> --server <name>` runs one now; `paasout docs backups` shows
how to restore.

## Keep parts where they are

`--keep NAME` leaves a component (a service, worker, job or static site) on the old platform, or a
database where it is, while the rest moves. `--skip` leaves out a feature (`backups`,
`deploy-on-push`, `security-updates`, `volumes`).

```sh
paasout plan do:acme-shop --new --databases move --keep cache --keep docs --env-file acme-shop.env
```

This moves every database except `cache` and leaves the `docs` site on App Platform. The plan
lists each part as moving or staying, and warns when a kept part shares a domain with what moves.
File storage such as DigitalOcean Spaces always stays where it is, with the same credentials.

## What it handles

Workers, pre-deploy jobs (migrations), cron jobs, bindable variables (`${db.DATABASE_URL}`, ...),
health checks, path routes, buildpack apps, static sites, custom domains with automatic HTTPS,
persistent volumes, deploy on push (the server checks the branch every minute: no webhook, no open
port), and several apps on one server with capacity and domain-clash checks. `paasout gotchas`
lists every rule it checks.

| | Supported |
|---|---|
| Inputs | DigitalOcean App Platform (spec file or API), Heroku, Render, Railway, Fly.io, Vercel, Netlify, Docker Compose files |
| Runtimes | Docker Compose + Caddy, Coolify, Dokploy, Kamal, Dokku |
| Servers | Any server over SSH; new servers on DigitalOcean, Hetzner, Vultr, Linode, Lightsail, Scaleway |

## Why not just ask your agent?

It will try. On its own, Claude Code, Cursor or any other agent improvises a new migration every
time, from whatever it remembers, in a terminal that holds your tokens. PaaSOut gives it a safe,
tested tool instead:

- **The same tested steps.** Every move runs the same code, tested end to end on every runtime.
- **95 gotchas, written down.** Release commands, cron, workers, private database networks,
  buildpacks, proxy headers: `paasout gotchas` lists every rule, and every app is checked
  against all of them.
- **A plan a person approves.** Every change and its cost is in a plan whose id is a hash of what
  it depends on. The agent can't approve its own plan, and a changed plan is refused.
- **Secrets the agent never sees.** Values go from your env file to your server; every result
  carries names only, so the agent needs the file's path, never the values.
- **Data checked table by table**, and DNS records listed with their old values for rollback.
- **One run at a time** per plan and per server, whoever starts it.

The best setup is both: your agent driving PaaSOut over MCP (below).

## For agents

In Claude Code, install the PaaSOut plugin: the MCP server plus a skill that walks the move from
analyze to cutover (ask "move my Heroku app to my server", or type `/paasout:migrate`):

```text
/plugin marketplace add paasout/paasout
/plugin install paasout@paasout
```

Or from your shell: `claude plugin install paasout --marketplace paasout/paasout`. The plugin
runs `paasout mcp`, so the `paasout` binary must be on your `PATH`. Any other MCP client:

```sh
claude mcp add paasout -- paasout mcp
```

Every command except `approve`, `migrate` and `ui` (a person's steps) is an MCP tool with a JSON
Schema, structured results with `next` steps, and structured errors with hints
(`paasout docs agents`). An agent can analyze, plan, apply an approved plan, verify and cut over;
only a person can approve, with `paasout approve`, unless you start the server with
`--approve=auto`.

## Share what bit you

An agent's lesson ends with the chat; PaaSOut's lessons ship in the next release. If your
platform did something silently that bit you when you moved (or that PaaSOut missed), please
[open an issue](https://github.com/PaaSOut/PaaSOut/issues) saying what happened: it gets fixed
or added as a rule once, in the open, and everyone's next plan catches it. Test moves on a real
DigitalOcean account have hardened it this way already (the GitHub token each runtime needs,
deploy keys an organisation turns off, Coolify health checks that need curl in the image, SSH
connections dropping on a brand-new server).

Code is welcome too: a gotcha rule is a small Go function with one fixture that triggers it and
one that doesn't, and a new platform, runtime or provider is one adapter directory
(`paasout docs writing-an-adapter`, and `AGENTS.md` for the ground rules).

## License

Apache-2.0 (see `LICENSE` and `NOTICE`). The name and logo are covered by the
[trademark policy](TRADEMARKS.md): forks are welcome, under their own name.
