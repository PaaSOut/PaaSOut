# Changelog

## v0.1.1 (2027-01-01)

- **Fixed: `paasout remove` on Kamal left the databases running and, with `--delete-data`, the data
  on the server.** It still reported success. The app itself was removed, but its database
  containers, their data directories and the app's volumes were not. If you removed a Kamal app
  with v0.1.0, upgrading doesn't clean up what was left. On the server:
  - find the leftover containers with `docker ps` (named `<app>-<database>`) and remove each with
    `docker rm -f <app>-<database>`;
  - only if you want the data gone too, delete `/root/<app>-<database>` for each database, and
    `/opt/paasout/volumes/<app>`. This can't be undone.
- **Fixed: scheduled jobs could write during cutover's final copy.** With Docker Compose, Kamal and
  Dokku, `paasout cutover` stopped the app but not its scheduled jobs. It now pauses them, stops one
  that's running, and turns them on again afterwards. If stopping the app fails, cutover starts it
  again.
- **Fixed: deploying an app again on Dokku after `paasout remove`** was refused when the app had
  databases there, because PaaSOut no longer knew the databases it had kept were the app's. If you
  removed one with v0.1.0, put its services back on the list before deploying: on the server, one
  line for each, such as `redis <app>-<database>`, in `/opt/paasout/apps/<app>/dokku-services`.
- **New warning in plans:** scheduled jobs run on both sides from `apply` until the old app stops.
  The plan says how to turn them off on the server, and `paasout docs cutover` has the steps.
- **Docs:** rolling back after a moved database, in order: copy the newer data back before the old
  app takes writes again.

## v0.1.0 (2026-12-05)

First public release.

- **Sources:** DigitalOcean App Platform (spec file or API, `do:<app>`), Heroku (API and
  app.json/Procfile), Render (API and render.yaml), Railway (API and railway.json/toml), Fly.io
  (Machines API and fly.toml), Vercel (API and vercel.json), Netlify (API and netlify.toml;
  static sites and Node apps, with functions, forms and other Netlify-only features flagged),
  Docker Compose files.
  `paasout sources apps <source>` lists an account's apps.
- **Runtimes:** Docker Compose + Caddy (default), Coolify, Dokploy, Kamal, Dokku; PaaSOut installs
  the runtime on the server when it's missing.
- **Servers:** any server over SSH, or a new one on DigitalOcean, Hetzner, Vultr, Linode,
  Lightsail or Scaleway. Several apps per server, with capacity and clash checks.
- **One guided run:** `paasout migrate <source>` (the same flags as `plan`) analyzes, plans,
  asks a person to approve that plan (or `--yes`), applies it and verifies the preview, stopping
  at blockers and naming any missing secret. It never cuts over, and it's CLI only, like
  `approve`.
- **Browser UI:** `paasout ui` runs the move as a local page on 127.0.0.1 (source, analyze,
  target, secrets, plan, approve, deploy with a live log, preview, cutover, and a read-only list
  of your servers' apps). Every button runs the same command as the CLI; its Approve step records
  the same approval as `paasout approve`, so like `approve` it's CLI only. A session token from
  the printed address, Host and Origin checks guard it; secret values go only into a new 0600
  env file and never back to the page. Fonts and scripts are built in, so it works offline.
  `paasout ui --demo` shows every screen with an example app, planned by the real plan code.
- **Plans:** every change in a plan file with a content-hash id; apply recomputes it and refuses
  a stale plan; creating, paid and destructive steps need a person's approval.
- **Gotchas:** what the platform did silently (release commands, workers and cron, secrets,
  bindable variables, private networks, apps calling the PaaS API, real-IP headers, buildpacks,
  deploy-on-push, ...), with a fix for each.
- **Databases:** keep them attached, or `--databases move`: recreated on the server, data copied
  and checked table by table (Postgres, MySQL); `paasout cutover` makes the final copy.
- **Backups:** Postgres and MySQL on the server (moved or dev) get a nightly dump, 7 days kept,
  copied to an S3-compatible bucket when `PAASOUT_BACKUP_S3_*` is set; `paasout backup` runs
  one now and lists the dumps. `--skip backups` opts out.
- **Keep parts where they are:** `--keep NAME` leaves a component on the old platform or a
  database where it is (even with `--databases move`); plans list what moves and what stays.
  File storage (Spaces, S3, R2) always stays, CDN included.
- **Savings:** today's cost (App Platform prices or `--current-cost`) next to the new server's;
  cutover ends with the saving, and `paasout savings <plan>` prints a short text to share it.
- **Remove:** `paasout remove <app> --server <name>` takes an app off a server on every runtime
  (containers, routes, cron jobs, its directory, its inventory entry), keeping its databases,
  persistent volumes and backup dumps and listing where; `--delete-data` removes them too. A
  person approves each removal (`paasout approve --remove`, a terminal prompt, or `--yes`).
- **Rollback guide:** cutover lists each DNS record's old value next to the new one and says how
  to go back; `paasout docs cutover` shows how to copy newer data back to the old database.
- **Server security:** new servers get automatic security updates (no automatic reboots) and
  key-only SSH (`--skip security-updates` leaves them out); existing servers are only inspected
  for both, with the commands to fix them.
- **Persistent volumes:** Render disks, Fly and Railway volumes and Compose volumes are mounted
  at the same path on the server with every runtime and kept across deploys and rollbacks; the
  plan gives the commands that copy their files across. `--skip volumes` leaves them out.
- **Deploy on push:** when the platform deployed on every push, the compose runtime keeps doing
  it: a cron job checks the branch every minute and runs deploy.sh when it moves, one deploy at a
  time, without retrying a commit that failed (`--skip deploy-on-push` leaves it out). Coolify
  and Dokploy get their own auto-deploy turned on.
- **Sizing:** new servers are sized from the app's services and workers plus an allowance for each
  database that runs on the server (Postgres 512 MB, MySQL 768 MB, MongoDB 512 MB, Redis or
  Valkey 128 MB), about 1 GB for the system, at least 2 GB. `paasout targets sizes` lists a
  provider's sizes and which fit.
- **Safety:** secrets never shown or logged; failed deploys roll back (compose); the old platform
  is never touched; one apply, cutover or removal at a time per plan and per server; approvals
  are records only a person creates, bound to the plan they approve.
- **Agents:** every command except `approve`, `migrate` and `ui` (which a person runs) is an MCP
  tool (`paasout mcp`), with JSON results, next steps and structured errors. An agent can do
  everything but approve. A Claude Code plugin (`/plugin install paasout --marketplace
  paasout/paasout`) adds the MCP server and a skill that walks an agent through the move,
  from analyze to cutover.
- **Docs:** PaaSOut.com/docs, the same topics `paasout docs` prints offline, with a commands
  reference, every gotcha, and a troubleshooting page for every error code.
- **Install:** the install script, `brew install paasout/tap/paasout`, or `go install`.
