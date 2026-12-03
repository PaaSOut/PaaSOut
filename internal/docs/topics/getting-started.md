# Getting started

PaaSOut moves an app off a PaaS onto a server you control, then steps away. It never deletes
anything on the old platform.

    paasout analyze .do/app.yaml                       # what moves, what needs you, which secrets
    paasout plan .do/app.yaml --new --server apps-1 --env-file shop.env
    paasout apply paasout-plan-shop.json               # shows the plan, asks, then does it
    paasout verify shop --server apps-1                # preview URL, health, DNS
    paasout cutover paasout-plan-shop.json             # final data copy, DNS records to change

Sources: a spec file or repo (`.do/app.yaml`, `render.yaml`, `fly.toml`, `railway.json`,
`app.json`/`Procfile`, `vercel.json`, `compose.yaml`) or an API reference (`do:<app>`,
`heroku:<app>`, `render:<service>`, `railway:<project>`, `fly:<app>`, `vercel:<project>`), with a
read-only token. `paasout sources` lists them; `paasout sources apps do` lists your App Platform apps.
Without a token, get an App Platform spec with `doctl apps spec get <app-id> > app.yaml`.

Runtimes (`--runtime`): `compose` (default: plain Docker Compose + Caddy), `coolify`, `dokploy`,
`kamal`, `dokku`. PaaSOut installs the runtime on the server if it isn't there.

Secret values are never in a spec: put them in an env file (KEY=VALUE lines) and pass
`--env-file`. `paasout export` writes `secrets.env.example` listing every key the app needs.

## New server or existing server

- `--new [--provider NAME] [--server NAME] [--region nyc1] [--size s-2vcpu-4gb]` creates a
  server (Ubuntu 24.04) at a cloud provider; the default is DigitalOcean. The plan shows the
  monthly price before anything is created, and picks the region nearest the app and the
  cheapest shared-CPU size that fits unless you pass `--region`/`--size`. Credentials:

  | `--provider`   | Cloud            | Credentials (env vars)                                                       |
  |----------------|------------------|------------------------------------------------------------------------------|
  | `digitalocean` | DigitalOcean     | `DIGITALOCEAN_TOKEN`                                                         |
  | `hetzner`      | Hetzner Cloud    | `HCLOUD_TOKEN` (prices in EUR, shown as about-USD)                           |
  | `vultr`        | Vultr            | `VULTR_API_KEY`                                                              |
  | `linode`       | Akamai Linode    | `LINODE_TOKEN`                                                               |
  | `lightsail`    | Amazon Lightsail | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` (+ `AWS_SESSION_TOKEN`, `AWS_REGION`); ssh user `ubuntu` |
  | `scaleway`     | Scaleway         | `SCW_SECRET_KEY`, `SCW_DEFAULT_PROJECT_ID` (prices in EUR, shown as about-USD) |

  When they're missing, the plan says where to create them and which permissions they need
  (`paasout targets` lists the providers). PaaSOut never prints credentials.
- `--host user@address [--server NAME]` uses a server you already have, over ssh with your keys.
  The plan inspects it read-only first.
- `--server NAME` alone targets a server already in your inventory (`paasout servers list`).

A new server's first boot installs Docker, a firewall (ssh, 80 and 443 only) and 2 GB swap, and
turns on two safety defaults: automatic security updates (unattended-upgrades; it never reboots
on its own, so apps aren't restarted unexpectedly: reboot when convenient after kernel updates)
and key-only SSH (no passwords; root keeps key login, and Lightsail's `ubuntu` user keeps its
key). `--skip security-updates` on `plan` leaves both out.

PaaSOut never changes these on a server it didn't create. `paasout servers inspect` and the plan
for an existing server say whether security updates are automatic and whether SSH accepts
passwords, with the commands to change each.

When the platform deployed on every push, the compose runtime keeps doing it: the server checks
the branch every minute and redeploys when it moves (`paasout docs runtimes`). `--skip
deploy-on-push` on `plan` leaves it out.

## Many apps on one server

Move the first app with `--new --server apps-1`; move the next ones with `--server apps-1`.
With the compose runtime each app is its own Compose project in `/opt/paasout/apps/<app>` and one
shared Caddy routes every app's domains with automatic HTTPS; with Coolify, Dokploy, Kamal or
Dokku each app is one more app there. Each plan checks RAM against the apps already there and
refuses clashing domains.

## Databases

By default a managed database stays where it is. Add `--databases move` to recreate it on the
server and copy its data (a test copy at apply, the final one at cutover). See `paasout docs databases`.

## Keep parts where they are

Opt out part by part with `--keep NAME` (repeat it; names as `paasout analyze` lists them) on
`analyze`, `plan` and `export`:

- A **component** (service, worker, job, static site) stays on the old platform: no runtime
  generates or deploys it, and the server isn't sized for it. If it answers on the same domain as
  what moves, the plan warns that its paths won't be served by the new server once DNS switches
  (give it its own domain there). Variables that reached it on the platform's private network
  become values you supply in the env file (its public URL); `${name.PUBLIC_URL}` becomes its
  App Platform URL when PaaSOut knows it.
- A **database** stays where it is and attached, even with `--databases move`:
  `--databases move --keep cache` moves every database except `cache`. A dev database lives
  inside the app, so there's nothing to keep: PaaSOut refuses `--keep` for it.
- **File storage** (Spaces, S3, R2) always stays where it is, CDN included; the app keeps its
  credentials. PaaSOut doesn't copy or move it.

Every analyze and plan lists each component and database as moving or staying, with the flag
that changes it.

## Leave features out

`--skip NAME` on `plan` leaves out something PaaSOut would add on the server:

- `volumes`: persistent volumes at the paths the app used on its platform (Render disks, Fly and
  Railway volumes, Compose volumes). Skip them when the files moved to object storage; otherwise
  files written there are lost on every redeploy.

## Changed your mind

`paasout remove <app> --server <name>` takes an app off the server: its containers, routes, cron
jobs (scheduled jobs, deploy on push, the nightly backup) and its directory go, and the inventory
forgets it. Its data stays: databases, persistent volumes and backup dumps, and the result lists
where each one is and how to delete it. `--delete-data` removes them too. Other apps on the
server, the shared edge and the runtime are never touched, and nothing changes on the old platform.

Removing is a person's step each time: run it in a terminal (it asks), pass `--yes`, or approve it
for an agent with `paasout approve --remove <app> --server <name> [--delete-data]`. The approval
covers that server, app and choice of data, and is used up when the removal succeeds. If the app's
domains already point at the server, point them back first (`paasout docs cutover`).

## Savings

Plans show what the app costs today (App Platform's own prices, or `--current-cost` with your bill)
next to the new server's price.
Cutover ends with the saving, and `paasout savings <plan>` prints a short text to share it. With
no known current cost, neither claims one. Rolling back: `paasout docs cutover`.
