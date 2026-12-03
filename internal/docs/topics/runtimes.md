# Runtimes: what the app runs on afterwards

Pick one with `--runtime` on `plan` (and `export`); `paasout targets` lists them. Every runtime
keeps the app's `paasout.json` in `/opt/paasout/apps/<app>` so later plans see every app on the
server, whatever deployed it. One server runs one runtime that owns ports 80/443: a plan
refuses to put Compose next to Coolify, Coolify next to Dokploy, and so on.

| | compose | coolify | dokploy |
|---|---|---|---|
| Installs | nothing (Docker) | Coolify v4, if missing | Dokploy, if missing |
| Proxy on 80/443 | Caddy | Traefik (Coolify's) | Traefik (Dokploy's) |
| Builds | `docker build` / `pack` on the server | Coolify (Dockerfile, Nixpacks) | Dokploy (Dockerfile, Nixpacks) |
| Dev databases | Compose services | Coolify databases | Dokploy databases |
| Cron jobs | `/etc/cron.d` | Coolify scheduled tasks | Dokploy schedules |
| Pre-deploy jobs | before the new containers start | Coolify post-deployment command | `docker exec` after the deploy PaaSOut starts |
| Deploy on push | generated GitHub Action | Coolify, once GitHub has its webhook | Dokploy, once GitHub has its webhook |
| Dashboard | none | port 8000 | port 3000 |

## compose (default)

Plain files, nothing to log in to: one Compose project per app and one shared Caddy with
automatic HTTPS. Redeploy with `/opt/paasout/apps/<app>/deploy.sh`. See `paasout docs
server-layout`.

## coolify

Hands the app to [Coolify v4](https://coolify.io) through its
[API](https://coolify.io/docs/api-reference/authorization). PaaSOut calls the API from the
server itself (`curl` over ssh to `http://127.0.0.1:8000/api/v1`), so port 8000 never has to be
open; the token and request bodies travel inside the ssh session, never on a command line.

What the plan does:

- **No Coolify yet**: installs it with the official script
  (`curl -fsSL https://cdn.coollabs.io/coolify/install.sh | bash`), passing `ROOT_USER_EMAIL`
  and a random `ROOT_USER_PASSWORD` so the first admin exists before anyone can open the
  dashboard and claim it. The login is kept in `/opt/paasout/coolify/admin.env` (root-only);
  set `COOLIFY_ROOT_EMAIL` in the env file to choose the email. Then it validates Coolify's
  localhost server, which starts Coolify's proxy.
- **API token**: with `COOLIFY_API_TOKEN` in the env file, PaaSOut uses it (it needs the
  `root` permission, or `write`, `deploy` and `read:sensitive`). Without it, PaaSOut creates one
  for Coolify's root user in the root team (`php artisan tinker` in the `coolify` container),
  turns API access on and keeps the token in `/opt/paasout/coolify/api-token` (root-only). If
  that can't work (no root user yet, or an older Coolify), the apply stops and says what to do
  once: Coolify > Keys & Tokens > API tokens > create, then `COOLIFY_API_TOKEN=...` in the env
  file.
- **Blockers**: PaaSOut's Compose edge, Dokploy, Dokku or Kamal on the server, or something else
  on ports 80/443 when Coolify isn't installed. A warning under 2 GB of memory.

What the deploy creates (found by name the next time, so re-running updates, never duplicates):

- a project named after the app (environment `production`);
- an application per service, worker and static site, named `<app>-<component>`: from the git
  repo (Dockerfile build pack, or Nixpacks for buildpack apps and static sites) or from the image,
  with its port, domains and the preview host `https://<app>.<server-ip>.sslip.io`, health
  check, memory limit, start command (Nixpacks `start_command`, or `--entrypoint` in custom
  Docker options for images and Dockerfiles), and `<app>-<component>` as its network alias so
  `${web.PRIVATE_URL}` keeps working;
- its variables (bulk endpoint, literal values, secrets included; never logged);
- a Coolify database per dev database (Postgres, MySQL, Redis/Valkey, MongoDB); its internal URL
  replaces the `${db.DATABASE_URL}`-style bindings;
- a scheduled task per cron job, inside the application built from the same code;
- pre/post-deploy jobs as the application's **post-deployment command**. Coolify's
  pre-deployment command runs in the container being replaced and is skipped on the first
  deploy, so it can't run a new release's migrations; the post-deployment command runs in the new
  container right after it starts, on every deploy. A failure there is logged, not rolled back.

Then it deploys every application (`POST /deploy`) and polls each deployment until it finishes,
printing the end of Coolify's log if one fails. Private repos: on GitHub, PaaSOut makes a deploy
key on the server, stores its private half in Coolify (`/security/keys`) and adds the public
half to the repo, read-only, with `PAASOUT_GIT_TOKEN` (which needs admin rights on the repo);
elsewhere it passes the token as Coolify's HTTPS credentials. Deploy on push needs GitHub to
call Coolify: add each application's webhook (Coolify > the application > Webhooks) or connect a
GitHub App. `coolify.json` in the app's files records every API call, without secrets.

## dokploy

Hands the app to [Dokploy](https://dokploy.com) through its
[API](https://docs.dokploy.com/docs/api), called from the server itself (`curl` over ssh to
`http://127.0.0.1:3000/api` with the `x-api-key` header).

What the plan does:

- **No Dokploy yet**: installs it with the official script
  (`curl -sSL https://dokploy.com/install.sh | sh`). It needs ports 80, 443 and 3000 free and turns
  the server's Docker into a single-node **Swarm** manager, with Traefik on 80/443.
- **API key**: with `DOKPLOY_API_KEY` in the env file, PaaSOut uses it. Without it, on a fresh
  Dokploy PaaSOut registers the admin at once (the first sign-up becomes the owner, so nobody
  else can claim the dashboard; login in `/opt/paasout/dokploy/admin.env`, root-only, email from
  `DOKPLOY_ADMIN_EMAIL`), creates an API key with that session and keeps it in
  `/opt/paasout/dokploy/api-key`. On a Dokploy whose admin someone else created, the apply stops
  and asks for a key once: Dokploy > Settings > Profile > API keys, then `DOKPLOY_API_KEY=...`.
  Turn the key's rate limiting off: a deploy makes dozens of calls, and Dokploy's default key
  limit is a handful per day (PaaSOut creates its own key without one).
- **Blockers**: as for Coolify (the Compose edge, Coolify, Dokku, Kamal, or ports 80/443 taken).

What the deploy creates (found by name, so re-running updates):

- a project named after the app (its default `production` environment);
- an application per service, worker and static site (`<app>-<component>`; Dokploy adds a
  suffix to the service name, and PaaSOut uses the real one for `${web.PRIVATE_URL}`): git
  provider "git" with the clone URL and branch, or a Docker image; build type `dockerfile`, or
  `nixpacks` for buildpack apps and static sites (`NIXPACKS_BUILD_CMD`/`NIXPACKS_START_CMD`);
  workers get their command as the service command (`sh -c ...`); replicas; auto-deploy;
- variables (runtime env, and build args for Dockerfile builds), domains with path prefixes
  (Let's Encrypt) and the sslip.io preview host;
- a Dokploy database per dev database (Postgres, MySQL, Redis, MongoDB; PaaSOut generates the
  password) with its internal URL in place of the bindings;
- a schedule per cron job (time zone kept), run in the application built from the same code.

Then it deploys each application (`application.deploy`) and polls `deployment.all` until done.
Dokploy has no deploy hooks: pre/post-deploy jobs run with `docker exec` in the new container
right after PaaSOut's deploy of that application (the apply fails if the job fails); deploys
started from Dokploy or a push don't run them. Health checks and memory limits are not copied
(listed in the plan). Private GitHub repos: a deploy key, as for Coolify, stored with
`/sshKey.create`; a token in the clone URL would show in Dokploy's deploy logs. `dokploy.json`
records every API call, without secrets.

## Moving between runtimes

A plan for an app already on the server with another runtime is blocked; deploy a copy with
`--name`, check it, then remove the old one in its own tool. PaaSOut never deletes anything.
