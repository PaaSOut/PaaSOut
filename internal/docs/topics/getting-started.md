# Getting started

PaaSOut moves an app off a PaaS onto a server you control, then steps away. It never deletes
anything on the old platform, and nothing on the server depends on PaaSOut afterwards.

The flow is always the same:

1. **analyze**: read the app; see what moves, what needs you, which secrets to supply.
2. **plan**: choose the server and the runtime; get a plan file with every action and its cost.
3. **approve**: a person approves the plan.
4. **apply**: create or prepare the server, deploy the app, copy the data for a first test.
5. **verify**: check the app on its preview URL.
6. **cutover**: with the old app stopped, the final data copy; then you change DNS.

Install first if you haven't: `paasout docs install`.

## A worked example

The app `acme-shop` runs on DigitalOcean App Platform: a web service, a worker, a Postgres
database and the domain `shop.acme.example`. It moves to a new droplet called `apps-1`, with
its database.

### 1. Analyze

Give PaaSOut a read-only token and look at the app:

    export DIGITALOCEAN_TOKEN=...
    paasout sources apps do
    paasout analyze do:acme-shop

Analyze lists the components and databases (each marked as moving or staying), the domains, the
secrets you must supply (names only) and the gotchas: what the platform did silently that a
server won't do until someone sets it up. Read every warning; a blocker must be fixed before
apply. Sources other than App Platform, and spec files instead of a token:
`paasout docs sources`. Gotchas: `paasout docs gotchas`.

### 2. Write the env file

Secret values are never in a spec. Put them in an env file, `KEY=VALUE` per line:

    DATABASE_URL=postgres://acme:...@acme-pg.example:25060/shop
    STRIPE_KEY=...
    PAASOUT_GIT_TOKEN=...

`paasout export do:acme-shop` writes `secrets.env.example` with every key the app needs. With
`--databases move` the env file holds the OLD database's connection, which the data copy reads.
See `paasout docs secrets`.

### 3. Plan

    paasout plan do:acme-shop --new --server apps-1 --databases move --env-file shop.env

This writes `paasout-plan-acme-shop.json` and prints it: what moves and what stays, every
action (create the droplet, deploy, copy the data, nightly backups), the droplet's size, region
and monthly price, the capacity line, today's cost next to the new one, the preview URL and the
gotchas. Nothing has changed anywhere yet.

Choices you can make here:

- **Where**: `--new` creates a server (`--provider digitalocean`, `hetzner`, `vultr`, `linode`,
  `lightsail` or `scaleway`; `--region`, `--size`), `--host root@203.0.113.10` uses one you
  have, `--server apps-1` reuses one from your inventory. See `paasout docs servers`.
- **What it runs on**: `--runtime compose` (default: plain Docker Compose and Caddy), `coolify`,
  `dokploy`, `kamal` or `dokku`. See `paasout docs runtimes`.
- **Databases**: `--databases attach` (default) keeps a managed database where it is;
  `--databases move` recreates it on the server and copies the data. See `paasout docs databases`.
- **Keep parts where they are**: `--keep NAME` leaves a component on the old platform, or a
  database where it is. See `paasout docs keep-and-skip`.
- **Leave features out**: `--skip NAME` leaves out something PaaSOut would add on the server:
  `backups` (nightly dumps, `paasout docs backups`), `deploy-on-push` (the branch check,
  `paasout docs deploy-on-push`), `security-updates` (on a new server, `paasout docs servers`)
  and `volumes` (persistent volumes, `paasout docs volumes`). See `paasout docs keep-and-skip`.

### 4. Approve and apply

    paasout apply paasout-plan-acme-shop.json

In a terminal, apply shows the plan and asks. To let an agent (or a later run) apply it, a
person runs `paasout approve paasout-plan-acme-shop.json` first. Apply recomputes the plan and
refuses if anything changed since. See `paasout docs approvals`.

Apply creates the droplet (Docker, a firewall, swap, automatic security updates, key-only SSH),
deploys the app, makes a test copy of the database and counts every table on both sides, and
installs the nightly backup. The old app keeps running and writing; small differences in the test
copy are expected. A failed apply is safe to run again.

### 5. Verify

    paasout verify acme-shop --server apps-1

checks the containers, the preview URL `https://acme-shop.<server-ip>.sslip.io` and the health
check over HTTPS, and whether `shop.acme.example` points at the server yet. Try the app on the
preview URL, with real data.

If the app had persistent volumes, copy their files now (`paasout docs volumes`). If it
deployed on push, that keeps working on the server (`paasout docs deploy-on-push`).

### 6. Cut over

Stop the old app's writes (maintenance mode, or scale it to zero), then:

    paasout approve paasout-plan-acme-shop.json --cutover
    paasout cutover paasout-plan-acme-shop.json

Cutover makes the final copy, refuses to finish unless every table's row count matches, restarts
the app on the copied data, and lists the DNS records to change, next to their current values.
Change DNS, then run `paasout verify` again until the domain points at the server.

    paasout savings paasout-plan-acme-shop.json

prints a short text to share what the move saved. Rolling back: `paasout docs cutover`.

## The next app on the same server

    paasout plan do:acme-blog --server apps-1 --env-file blog.env

The plan checks the server's memory against the apps already there and refuses domains another
app serves. See `paasout docs servers`.

## Changed your mind

`paasout remove acme-shop --server apps-1` takes the app off the server and keeps its data
(databases, volumes, backups), saying where; `--delete-data` removes that too. Nothing changes on
the old platform. See `paasout docs remove`.

## From an agent

Every command is also an MCP tool: `claude mcp add paasout -- paasout mcp`. An agent can do
everything above except approve. See `paasout docs agents`.
