# Getting started

This page moves one app from its PaaS to a server you control, start to finish. PaaSOut never
deletes anything on the old platform, and nothing on the server depends on PaaSOut afterwards.

## Try it first: nothing changes

Two read-only ways to see what PaaSOut does, before you set anything up:

    paasout ui --demo        # the browser UI, on an example app
    paasout analyze .        # in your app's repo: a read-only look

`paasout analyze .` reads the spec file in the directory (`.do/app.yaml`, `fly.toml`,
`render.yaml`, `netlify.toml`, a Compose file, ...) and needs no token. To read an app from its
platform's API instead, export a read-only token and run `paasout sources apps <platform>`
(`paasout docs sources`).

## Before you start

You need:

- PaaSOut on your machine (`paasout docs install`).
- An SSH key. Create one with `ssh-keygen -t ed25519` if you have none.
- A way to read the app: a read-only API token for its platform, or its spec file
  (`paasout docs sources`).
- A server: a cloud provider token to create one, or SSH access as root (or with passwordless
  sudo) to one you have (`paasout docs servers`).

What it costs: PaaSOut is free and open source. You pay your provider for the server. The plan
shows the server's monthly price next to what the app costs today, before anything is created.

What can change: `analyze` and `plan` only read. Nothing changes on a server until a person
approves the plan, and the old app keeps running until you switch DNS.

## The quick way: paasout migrate

    paasout migrate do:acme-shop --new --server apps-1 --env-file acme-shop.env

`migrate` takes the same flags as `plan` and runs steps 1 to 5 of the table below in one go: it
analyzes the app, writes and prints the plan, asks you to approve it (y/N), applies it and
verifies the preview URL. It stops at the first thing that needs you: a blocker, a missing secret
(it names it, e.g. "add DATABASE_URL to acme-shop.env"), or your answer. Saying no changes
nothing.

- It never runs the cutover: once the preview looks right, you cut over yourself (section 7
  below, "Cut over and change DNS").
- If apply fails, fix what the error says and run the same `migrate` again. Once the app is
  deployed, running it again says so and applies nothing.
- `--yes` approves without the prompt, for a person scripting it. With `--json`, `--events` or
  `--non-interactive` and no `--yes`, it stops after the plan: approve it with `paasout approve`.
- It's a person's command: it records your approval, so it isn't an MCP tool. An agent runs the
  steps one by one (`paasout docs agents`).

## Or in your browser: paasout ui

    paasout ui

`paasout ui` runs the same steps as a page in your browser, on this machine only, in nine steps:
Source, Analyze, Target, Secrets, Plan, Approve, Deploy, Preview and Cutover. Unlike `migrate`, it
takes you through the cutover too. The screenshots on this page are from it (`paasout docs ui`).

The rest of this page walks through each step on its own.

## The six steps

| Step | Command | What happens | Changes |
|---|---|---|---|
| 1 | `paasout analyze` | Reads the app: what moves, what needs you, which secrets to supply | Nothing |
| 2 | `paasout plan` | Chooses the server and the runtime, and writes a plan file with every action and its cost | The plan file, on your machine |
| 3 | `paasout approve` | A person approves that exact plan | Nothing |
| 4 | `paasout apply` | Creates or prepares the server, deploys the app, makes a test copy of the data | The server. May cost money |
| 5 | `paasout verify` | Checks the app on its preview URL | Nothing |
| 6 | `paasout cutover` | With the old app stopped, makes the final data copy and lists the DNS records to change | The server's data |

## A worked example

The app `acme-shop` runs on DigitalOcean App Platform: a web service, two workers (`queue` and
`scheduler`), a managed Postgres database, uploads on Spaces and the domain `shop.acme.example`.
It moves to a new Hetzner server called `apps-1`, with its database; the uploads stay on Spaces.
Each step below is one command, and the screenshots show the same app in `paasout ui`.

### 1. Analyze the app

Export a read-only token, find the app, and analyze it:

    export DIGITALOCEAN_TOKEN=...
    paasout sources apps do
    paasout analyze do:acme-shop

Analyze lists the components and databases (each marked as moving or staying), the domains, the
secrets you must supply (names only) and the gotchas. A gotcha is something the platform did
silently that a server won't do until someone sets it up (`paasout docs gotchas`). Read every
warning. A blocker must be fixed before you can apply.

![The Analyze step in paasout ui: acme-shop's web service, two workers and Postgres database all move, with 3 secrets to supply and 2 warnings](../../../docs/screenshots/02-analyze.png)

Other platforms, and spec files instead of a token: `paasout docs sources`.

### 2. Write the env file

Secret values are never in a spec, so you put them in an env file: one `KEY=VALUE` per line.

    DATABASE_URL=postgres://shop:...@acme-pg.db.example:25060/shop
    SPACES_KEY=...
    SPACES_SECRET=...

Save it as `acme-shop.env`. `paasout export do:acme-shop` writes `secrets.env.example` with every
key the app needs. With `--databases move`, the env file holds the old database's connection,
which the data copy reads. A private repo also needs `PAASOUT_GIT_TOKEN`: a GitHub
fine-grained token for the repo with Contents: Read for compose, dokku and kamal, or with
Administration: Read and write for coolify and dokploy, which add a deploy key to the repo
(`paasout docs deploy-on-push`). Values never leave your machine except to go to the server
(`paasout docs secrets`).

![The Secrets step in paasout ui: the three values acme-shop needs, by name only, all found in acme-shop.env](../../../docs/screenshots/04-secrets.png)

### 3. Make a plan

    export HCLOUD_TOKEN=...
    paasout plan do:acme-shop --new --provider hetzner --server apps-1 --databases move \
      --current-cost 35.15 --env-file acme-shop.env

`HCLOUD_TOKEN` lets PaaSOut price and later create the Hetzner server; without `--provider` it
creates a DigitalOcean droplet (`paasout docs servers`). `--current-cost` is what the app costs
you today, from your bill, so the plan can show the saving.

This writes the plan file `paasout-plan-acme-shop.json` and prints it: what moves and what stays,
every action (create the server, deploy, copy the data, nightly backups), the server's size,
region and monthly price, whether the apps fit in its memory, today's cost next to the new one,
the preview URL and the gotchas. Nothing has changed anywhere yet.

![The Plan step in paasout ui: $35.15 a month today, $20.09 on the new server, and every action in order](../../../docs/screenshots/05-plan.png)

The choices you make here:

| Choice | Flags | More |
|---|---|---|
| Where the app goes | `--new` creates a server (`--provider`, `--region`, `--size`). `--host root@203.0.113.10` uses one you already run. `--server apps-1` puts it next to an app you've moved | `paasout docs servers` |
| What it runs on | `--runtime compose` (the default: Docker Compose and Caddy), `coolify`, `dokploy`, `kamal` or `dokku` | `paasout docs runtimes` |
| The databases | `--databases attach` (the default) keeps a managed database where it is. `--databases move` recreates it on the server and copies the data | `paasout docs databases` |
| Parts that stay | `--keep NAME` leaves a component on the old platform, or a database where it is | `paasout docs keep-and-skip` |
| Features to leave out | `--skip backups`, `deploy-on-push`, `security-updates` or `volumes` | `paasout docs keep-and-skip` |

If the plan has blockers, fix what each one says and plan again.

### 4. Approve the plan

    paasout approve paasout-plan-acme-shop.json

This shows the plan, asks you to confirm, and records your approval. You can skip it when you run
`apply` yourself in a terminal: apply shows the plan and asks. In `paasout ui`, the Approve step
records the same approval. An agent can never approve (`paasout docs approvals`).

![The Approve step in paasout ui: the plan id, what the plan creates and what it costs, a checkbox to confirm you've read it, and Approve and apply](../../../docs/screenshots/06-approve.png)

### 5. Apply

    paasout apply paasout-plan-acme-shop.json

Apply recomputes the plan and refuses if anything changed since you approved it. Then it creates
the server (with Docker, a firewall, swap, automatic security updates and key-only SSH), deploys
the app, makes a test copy of the database and counts every table on both sides, and installs the
nightly backup. The old app keeps running and writing, so small differences in the test copy are
expected.

![The Deploy step in paasout ui: all seven actions done, with the live log from the server; acme-shop is running on apps-1 and the old app is untouched](../../../docs/screenshots/07-deploy.png)

If apply fails, fix what the error says and run the same command again. A failed apply is safe to
repeat and keeps its approval. If it says `PLAN_STALE`, plan again and approve the new plan. Every
error and its fix: `paasout docs troubleshooting`.

### 6. Verify on the preview URL

    paasout verify acme-shop --server apps-1

Verify checks the containers, the preview URL `https://acme-shop.<server-ip>.sslip.io` and the
health check over HTTPS, and whether `shop.acme.example` points at the server yet. Try the app on
the preview URL, with real data.

![The Preview step in paasout ui: the preview URL, HTTP checks passing, four containers running, and DNS still on the old platform](../../../docs/screenshots/08-preview.png)

If the app had persistent volumes, copy their files now (`paasout docs volumes`). If it deployed
on every push, that keeps working on the server (`paasout docs deploy-on-push`).

### 7. Cut over and change DNS

1. A day ahead, lower the TTL of the app's DNS records, so the switch (and a rollback) takes
   minutes.
2. Stop the old app's writes: turn on maintenance mode, or scale it to zero. Stop its scheduled
   jobs too: they've been running on both sides since apply (`paasout docs cutover` says how to
   avoid that).
3. Approve the cutover: `paasout approve paasout-plan-acme-shop.json --cutover`.
4. Run it: `paasout cutover paasout-plan-acme-shop.json`. It makes the final copy, refuses to
   finish unless every table's row count matches, restarts the app on the copied data, and lists
   the DNS records to change next to their current values.
5. Change those DNS records at your DNS provider.
6. Run `paasout verify acme-shop --server apps-1` until the domain points at the server.

![The Cutover step in paasout ui: the final copy matched table by table, and the DNS record to change next to its old value](../../../docs/screenshots/09-cutover.png)

Then `paasout savings paasout-plan-acme-shop.json` prints a short text to share what the move
saved. If the cutover fails, or you want to roll back: `paasout docs cutover`.

## Move the next app to the same server

    paasout plan do:acme-blog --server apps-1 --env-file blog.env

The plan checks the server's memory against the apps already there, and refuses a domain another
app serves. See `paasout docs servers`.

## Undo the move

Take the old app out of maintenance and point DNS back: it was never deleted. If you moved the
database, first copy back anything written on the server since cutover, or it stays behind
(`paasout docs cutover` has the steps). Then `paasout remove acme-shop --server apps-1` takes the app off the
server and keeps its data (databases, volumes, backups), saying where. `--delete-data` removes
that too. See `paasout docs remove`.

## Let an agent run it

Each step is also an MCP tool: `claude mcp add paasout -- paasout mcp`, or in Claude Code the
PaaSOut plugin, which adds a skill that walks the move. An agent can do everything above except
approve. See `paasout docs agents`.
