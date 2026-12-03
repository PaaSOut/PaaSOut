<img src="site/brand/icon-512.png" width="72" alt="PaaSOut">

# PaaSOut

**Get off your PaaS. Keep the app, lose the bill.**

PaaSOut is an open-source migration engine. It reads an app from a PaaS (DigitalOcean App
Platform, Heroku, Render, Railway, Fly.io, Vercel, Netlify, or a Docker Compose file), finds what
the platform was doing silently, and moves the app onto a cheap server: **a new one it creates, or
a server you already have**, alone or next to your other apps. Then it steps away. Your app runs on tools you
already trust (plain Docker Compose + Caddy, Coolify, Dokploy, Kamal or Dokku), not on PaaSOut.

It's built to be used equally by a person or an agent: every command is also an MCP tool.

```sh
paasout sources apps do                                        # your App Platform apps (read-only token)
paasout analyze do:acme-shop                                   # what moves, what needs you, the cost today
paasout plan do:acme-shop --new --server apps-1 --runtime coolify --databases move --env-file shop.env
paasout apply paasout-plan-acme-shop.json                      # shows the plan, asks, does it
paasout verify acme-shop --server apps-1                       # preview URL, health, DNS
paasout approve paasout-plan-acme-shop.json --cutover          # once the old app is in maintenance
paasout cutover paasout-plan-acme-shop.json                    # final data copy, then switch DNS

# The next app goes onto the same droplet:
paasout plan ../blog/.do/app.yaml --server apps-1 --env-file blog.env
```

Or in one guided run: `paasout migrate do:acme-shop --new --server apps-1 --env-file shop.env`
analyzes, plans, asks you to approve the plan, applies it and verifies the preview. It stops at
anything that needs you, and leaves the cutover to you.

Prefer a browser? `paasout ui` opens the same steps as a local page on your machine
(`paasout docs ui`); `paasout ui --demo` shows every screen with example data.

## Why it's safe to try

- **Runs on your machine.** Tokens and secret values never leave it, except to go to your server.
- **Plans before it acts.** Every change is in a plan file with a `plan_id`; `apply` recomputes
  it and refuses if anything changed. Anything that creates servers or costs money needs a
  person's approval.
- **Never touches the old platform.** Test on the preview URL (`https://<app>.<ip>.sslip.io`),
  switch DNS when you're happy, keep the old app paused until you're sure.
- **Plain files.** `paasout export` shows exactly what goes on the server: `compose.yml`, a
  `Caddyfile`, a readable `deploy.sh` (or the Coolify, Dokploy, Kamal or Dokku setup). Nothing on
  the server depends on PaaSOut.
- **A way back.** Changed your mind? `paasout remove <app> --server <name>` takes the app off the
  server and keeps its data (databases, volumes, backups), saying where; `--delete-data` removes
  that too. Other apps on the server are untouched.
- **Deploys that don't stay up roll back.** With the compose runtime, a new release that
  crash-loops or doesn't answer HTTP is replaced by the previous one automatically.

## Databases, moved for you

Keep a managed database where it is, or add `--databases move`: PaaSOut recreates Postgres, MySQL
or Redis on the server, points the app at it, copies the data (a test copy first, the final one at
cutover) and checks every table's row count. The copy runs on the server; data never passes through
your machine.

## See the savings first

Every plan shows today's cost next to the new server's: App Platform's own prices, or your bill
with `--current-cost`. A typical small app (web, workers, database, file storage) saves about
30–40% with its database moved; several apps sharing one server save more.

## What it handles

Workers, pre-deploy jobs (migrations), scheduled jobs (cron), bindable variables
(`${_self.COMMIT_HASH}`, `${db.DATABASE_URL}`, ...), health checks, path routes, dev databases,
buildpack apps (Cloud Native Buildpacks), static sites, custom domains with automatic HTTPS,
persistent disks and volumes (mounted at the same path on the server and kept across deploys, with
the commands to copy their files across), deploy on push (the server checks the branch every
minute: no webhook, no open port), and several apps sharing one server with capacity and clash
checks. `paasout gotchas` lists every
rule it checks, from managed databases on private networks to apps that call the PaaS's own API.

### Database backups

A managed database came with daily backups; on your server, PaaSOut sets them up. Every Postgres
and MySQL database it runs there (moved or dev) gets a nightly gzipped dump, 7 days kept on the
server, and a copy in any S3-compatible bucket (Spaces, S3, R2) when you set
`PAASOUT_BACKUP_S3_*` in the env file. `paasout backup <app> --server <name>` runs one now and
lists the dumps; `paasout docs backups` shows how to restore. `--skip backups` opts out.

### Keep parts where they are

Opt out part by part. `--keep NAME` leaves a component (a service, worker, job or static site) on
the old platform, or a database where it is, while the rest moves:

```sh
paasout plan do:acme-shop --new --databases move --keep cache --keep docs --env-file shop.env
```

This moves every database except `cache` and leaves the `docs` site on App Platform. The plan
lists each part as moving or staying, and warns when a kept part shares a domain with what moves
or is reached over the platform's private network. File storage such as DigitalOcean Spaces
always stays where it is, with its CDN; the app keeps the same credentials.

## For agents

In Claude Code, install the PaaSOut plugin: the MCP server plus a skill that walks the move from
analyze to cutover (ask "move my Heroku app to my server", or type `/paasout:migrate`):

```text
/plugin marketplace add hillelcoren/paasout
/plugin install paasout@paasout
```

Or from your shell: `claude plugin install paasout --marketplace hillelcoren/paasout`. The plugin
runs `paasout mcp`, so the `paasout` binary must be on your `PATH` (see Install below).

Any MCP client, or Claude Code without the plugin:

```sh
claude mcp add paasout -- paasout mcp
```

Every command is an MCP tool with a JSON Schema, structured results with `next` steps, and
structured errors with hints. Read `paasout docs agents`. An agent can analyze, plan, apply an
approved plan and verify; only a person can approve (`paasout approve <plan>`), unless you start
the server with `--approve=auto`.

## Inputs and outputs

| | Supported |
|---|---|
| Inputs | DigitalOcean App Platform (spec file or API), Heroku, Render, Railway, Fly.io, Vercel, Netlify, Docker Compose files |
| Runtimes | Docker Compose + Caddy, Coolify, Dokploy, Kamal, Dokku |
| Servers | Any server over SSH; new servers on DigitalOcean, Hetzner, Vultr, Linode, Lightsail, Scaleway |

## Install

```sh
curl -fsSL https://PaaSOut.com/install.sh | sh
# or: brew install hillelcoren/tap/paasout
# or: go install github.com/hillelcoren/paasout/cmd/paasout@latest
```

## License

Apache-2.0 (see `LICENSE` and `NOTICE`). The name and logo are covered by the
[trademark policy](TRADEMARKS.md): forks are welcome, under their own name.
