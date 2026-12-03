# Getting started

PaaSOut moves an app off a PaaS onto a server you control, then steps away. It never deletes
anything on the old platform.

    paasout analyze .do/app.yaml                       # what moves, what needs you, which secrets
    paasout plan .do/app.yaml --new --server apps-1 --env-file shop.env
    paasout apply paasout-plan-shop.json               # shows the plan, asks, then does it
    paasout verify shop --server apps-1                # preview URL, health, DNS
    paasout cutover paasout-plan-shop.json             # final data copy, DNS records to change

Get the spec of a running App Platform app with `doctl apps spec get <app-id> > app.yaml`.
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

## Many apps on one server

Move the first app with `--new --server apps-1`; move the next ones with `--server apps-1`.
Each app is its own Compose project in `/opt/paasout/apps/<app>`; one shared Caddy routes every
app's domains with automatic HTTPS. Each plan checks RAM against the apps already there and
refuses clashing domains.

## Databases

By default a managed database stays where it is. Add `--databases move` to recreate it on the
server and copy its data (a test copy at apply, the final one at cutover). See `paasout docs databases`.

## Savings

Plans show what the app costs today (App Platform's own prices, or `--current-cost` with your bill)
next to the new server's price.
