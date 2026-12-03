<img src="site/brand/icon-512.png" width="72" alt="PaaSOut">

# PaaSOut

**Get off your PaaS. Keep the app, lose the bill.**

PaaSOut is an open-source migration engine. It reads an app from a PaaS (DigitalOcean App
Platform first; Render, Railway and Heroku next), finds what the platform was doing silently,
and moves the app onto a cheap server: **a new droplet it creates, or a server you already
have**, alone or next to your other apps. Then it steps away. Your app runs on plain Docker
Compose + Caddy (Coolify, Dokploy and Kamal coming), not on PaaSOut.

It's built to be used equally by a person or an agent: every command is also an MCP tool.

```sh
paasout analyze .do/app.yaml                                   # what moves, what needs you
paasout plan .do/app.yaml --new --server apps-1 --env-file shop.env
paasout apply paasout-plan-acme-shop.json                      # shows the plan, asks, does it
paasout verify acme-shop --server apps-1                       # preview URL, health, DNS
paasout cutover paasout-plan-acme-shop.json                    # final data copy, then switch DNS

# The next app goes onto the same droplet:
paasout plan ../blog/.do/app.yaml --server apps-1 --env-file blog.env
```

## Why it's safe to try

- **Runs on your machine.** Tokens and secret values never leave it, except to go to your server.
- **Plans before it acts.** Every change is in a plan file with a `plan_id`; `apply` recomputes
  it and refuses if anything changed. Anything that creates servers or costs money needs a
  person's approval.
- **Never touches the old platform.** Test on the preview URL (`https://<app>.<ip>.sslip.io`),
  switch DNS when you're happy, keep the old app paused until you're sure.
- **Plain files.** `paasout export` shows exactly what goes on the server: `compose.yml`, a
  `Caddyfile`, a readable `deploy.sh`. Nothing on the server depends on PaaSOut.

## Databases, moved for you

Keep a managed database where it is, or add `--databases move`: PaaSOut recreates Postgres, MySQL
or Redis on the server, points the app at it, copies the data (a test copy first, the final one at
cutover) and checks every table's row count. The copy runs on the server; data never passes through
your machine.

## See the savings first

Every plan shows today's cost next to the new server's: App Platform's own prices, or your bill
with `--current-cost`.

## What it handles

Workers, pre-deploy jobs (migrations), scheduled jobs (cron), bindable variables
(`${_self.COMMIT_HASH}`, `${db.DATABASE_URL}`, ...), health checks, path routes, dev databases,
buildpack apps (Cloud Native Buildpacks), static sites, custom domains with automatic HTTPS, and
several apps sharing one server with capacity and clash checks. `paasout gotchas` lists every
rule it checks, from managed databases on private networks to apps that call the PaaS's own API.

## For agents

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
| Inputs | DigitalOcean App Platform (spec file or API), Heroku, Render, Railway, Fly.io, Vercel, Docker Compose files |
| Runtimes | Docker Compose + Caddy, Coolify, Dokploy, Kamal, Dokku |
| Servers | Any server over SSH; new servers on DigitalOcean, Hetzner, Vultr, Linode, Lightsail, Scaleway |

## Install

```sh
go install github.com/hillelcoren/paasout/cmd/paasout@latest
```

## License

Apache-2.0.
