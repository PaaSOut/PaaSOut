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
| Deploy on push | the server checks the branch every minute | Coolify, once GitHub has its webhook | Dokploy, once GitHub has its webhook |
| Dashboard | none | port 8000 | port 3000 |

## compose (default)

Plain files, nothing to log in to: one Compose project per app and one shared Caddy with
automatic HTTPS. Redeploy with `/opt/paasout/apps/<app>/deploy.sh`. See `paasout docs
server-layout`.

Deploy on push: when the platform deployed on every push to the branch (App Platform
`deploy_on_push`, Render auto-deploy, Railway, Vercel), `/etc/cron.d/paasout-<app>-autodeploy`
runs the app's `autodeploy.sh` every minute. It asks the git host for the branch's head
(`git ls-remote`, with `PAASOUT_GIT_TOKEN` for a private GitHub repo) and runs deploy.sh when it
differs from the deployed commit. Nothing listens on the server and no new key is needed. One
deploy runs at a time (deploy.sh holds `deploy.lock`; a check during a deploy waits for the next
minute), and a commit whose deploy failed isn't retried until the next push. The log is
`autodeploy.log` in the app's directory, cut back when it passes 1 MB. Heroku's API and
railway.json don't say whether pushes deployed, so for those it stays off (analyze says so).
`--skip deploy-on-push` on `plan` leaves it out, and removes it from an app that had it.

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

## Dokku

`--runtime dokku` hands the app to [Dokku](https://dokku.com/docs), the single-server
Heroku-style PaaS. Afterwards it's an ordinary Dokku app: `dokku ps:report <app>`,
`dokku logs <app> -t`, `dokku run <app> <command>`.

- **Install**: on a server without Dokku, deploy.sh runs the official bootstrap script, pinned
  (`DOKKU_TAG=v0.38.34`). Ubuntu or Debian only. A server where PaaSOut's compose edge, Coolify,
  Dokploy or Kamal owns ports 80/443 is a blocker.
- **One Dokku app per PaaS app**: the main service is the `web` process; workers are further
  process types in a generated Procfile (`ps:scale` sets their counts). Dockerfile apps get a
  Procfile too: Dokku reads it from the source tree. The web line is left out when the service had
  no run command, so the image's own CMD runs. Builder: `dockerfile` (with `dockerfile-path`) or
  `herokuish` for buildpack apps; `build-dir` for monorepo source dirs. Image apps deploy from a
  one-line `FROM <image>` Dockerfile.
- **app.json**: pre-deploy jobs become `scripts.dokku.predeploy`, post-deploy jobs
  `scripts.dokku.postdeploy`, scheduled jobs `cron`, the health check `healthchecks.web`. PaaSOut
  puts app.json and the Procfile in `.paasout/` of the commit it deploys and points Dokku at them
  (`app-json:set appjson-path`, `ps:set procfile-path`), so files in your repo are untouched.
- **Code**: deploy.sh fetches the branch on the server (a private repo's `PAASOUT_GIT_TOKEN`
  travels as an HTTP header in git's environment, never in argv or on disk), commits the
  `.paasout/` files on top, and runs `dokku git:sync --build <app> <that checkout> paasout-deploy`.
  Dokku keeps the running containers when the build, predeploy task or health check fails.
- **Env**: plain values with `config:set --no-restart`. Secret values never go on a command
  line: they're piped to `config:import` on stdin (v0.38.34 has it). On an older Dokku without it
  they go in `/opt/paasout/apps/<app>/dokku.env` (0600, owned by dokku) passed with
  `docker-options:add <app> deploy,run --env-file`, so they don't show in `dokku config` and
  buildpack builds don't see them.
- **Web without a run command**: Dokku runs only the process types a Procfile names, so when the
  main service used its image's CMD and there are workers, deploy.sh reads the CMD (a quick
  `docker build` whose layers Dokku's build reuses) and writes it as the `web` line.
  Predeploy/postdeploy tasks run with `/bin/bash -c`, so the image needs bash.
- **Dev databases**: the official dokku-postgres, -mysql and -redis plugins (installed pinned if
  missing), one service per database named `<app>-<db>`. `<plugin>:link --env-var KEY` sets the
  variable that was `${db.DATABASE_URL}` / `${db.REDIS_URL}`; other bindings (HOSTNAME,
  PASSWORD, ...) are read from `<plugin>:info --dsn` and treated as secrets.
- **Domains and HTTPS**: `domains:set` with your domains and the preview
  `<app>.<server-ip>.sslip.io`; `ports:set http:80:<port>`. With `DOKKU_LETSENCRYPT_EMAIL` in the
  env file, dokku-letsencrypt gets a certificate covering every domain (so run it again once DNS
  points here; Let's Encrypt rate-limits sslip.io).
- **Not carried over** (listed in `NOT-MIGRATED.md` and as a plan warning): static sites, components
  built from a different source than the main one, routes' path prefixes, extra services' routes,
  `${component.PRIVATE_URL}` bindings (they must come from the env file).
- **Redeploy**: `ssh <server> /opt/paasout/apps/<app>/deploy.sh`, or the generated GitHub Action.
  Nothing watches the repo: a plain `git push dokku` deploys, but without the generated app.json
  and Procfile.

## Kamal

`--runtime kamal` sets the app up as a normal [Kamal 2](https://kamal-deploy.org/docs) project:
`config/deploy.yml`, `.kamal/secrets`, `.kamal/hooks/`. Copy those into your repo to run Kamal
from a laptop or CI later.

- **Where Kamal runs**: on the server, from Kamal's official image
  (`ghcr.io/basecamp/kamal:v2.12.0`, via `bin/kamal`), with the server's Docker socket. Kamal
  reaches its "host" over ssh to the server itself, with a key made for that in
  `/opt/paasout/kamal/ssh` (added to root's authorized_keys; an ssh config there maps the public
  IP to 127.0.0.1). Nothing is installed on your machine; root login by key must be allowed.
- **Registry**: Kamal pushes images to a registry and pulls them on each host. Its built-in local
  registry (`server: localhost:5555`) forwards a port from the deploying machine to each host,
  which can't bind when both are the same machine, so PaaSOut runs `registry:3` on the server
  (container `paasout-registry`, bound to 127.0.0.1:5555) and sets `registry: server:
  127.0.0.1:5555`. Builds use `builder: driver: docker` so the daemon pushes. No Docker Hub.
- **deploy.yml**: one role per long-running component (`cmd` = its run command, memory limits as
  `options`); the main service is the primary role behind kamal-proxy (`proxy.hosts` = your
  domains and the sslip.io preview, `app_port`, `ssl: true`, the health check path, `/` if the
  PaaS had none). Buildpack apps use `builder: pack` (heroku/builder:24); PaaSOut adds the pack CLI
  to Kamal's image on the server. Values known only on the server (IP, CPU, commit) come through
  ERB (`ENV.fetch`).
- **Secrets**: the bundle's `.kamal/secrets` names variables only (`KEY=$KEY`). On the server
  deploy.sh writes the real one (0600) from secrets.env, generated passwords and values built from
  them; it never leaves the server.
- **Jobs**: pre-deploy jobs run in `.kamal/hooks/pre-deploy` with `kamal app exec --version
  $KAMAL_VERSION` (a new container of the new version; a failure stops the deploy). On the first
  deploy Kamal hasn't written the app's env file yet, so they run from the post-deploy hook that
  once. Scheduled jobs: `/etc/cron.d/paasout-<app>` runs `bin/kamal app exec`.
- **Dev databases**: accessories (postgres/mysql/redis/valkey) with a data directory, booted once by
  `kamal setup`; passwords generated on the server and passed as aliased secrets.
- **Not carried over** (`NOT-MIGRATED.md`, plan warning): static sites, components built from a
  different source, more than one instance per role, `${component.PRIVATE_URL}` bindings.
- **Redeploy**: `ssh <server> /opt/paasout/apps/<app>/deploy.sh` (fetch, `kamal setup`), `kamal
  deploy` from your checkout with the generated config, or the generated GitHub Action. Nothing
  watches the repo. Rollback: `bin/kamal rollback <commit>`.

## Data moves (`--databases move`)

Every runtime can recreate the app's Postgres or MySQL database on the server and copy its data
in (a test copy at `apply`, the final one at `cutover`, then the app restarts). The copy runs on
the server in the engine's client image, joined to the network where the new database is, as a
user that can restore a full dump:

- **compose**: the app's Compose network, the service name; the Postgres superuser, MySQL root.
  Restart: `docker compose restart` of the app's services.
- **coolify**: the database's destination network (`coolify` on the localhost server), its
  container (the database's uuid, as in its internal URL); the Postgres user (the image's
  superuser), MySQL root (`mysql_root_password`, so the token needs `root` or `read:sensitive`).
  Restart: `POST /applications/<uuid>/restart`, waited on.
- **dokploy**: `dokploy-network`, the database's service name; the Postgres user, MySQL root
  (`databaseRootPassword`). Restart: `application.reload`.
- **dokku**: the plugin service's own container (`--network container:<id>`, `127.0.0.1`),
  whatever networks the plugin links apps over; Postgres as the DSN's `postgres` superuser,
  MySQL as root (`ROOTPASSWORD` in the service's directory). Restart: `dokku ps:restart <app>`.
- **kamal**: the `kamal` network, the accessory `<app>-<db>`; Postgres as the accessory's user
  (its superuser), MySQL as root (a generated root password in `generated.env`). Restart:
  `bin/kamal app boot`.

## Persistent volumes

A Render disk, Fly volume, Railway volume or Compose volume (or host directory the service
writes to) becomes a volume on the server, mounted at the same path. Deploys and rollbacks keep
it. Components that named the same volume share it; a volume is `<app>-<volume>`:

- **compose**: a named Docker volume `<app>-<volume>` in the app's Compose project. Deploys never
  remove it (only `docker compose down -v` would).
- **coolify**: a persistent storage on each application (`POST /applications/<uuid>/storages`,
  type `persistent`): the Docker volume `<app>-<volume>`. One that's already at the path is kept.
- **dokploy**: a volume mount on each application (`mounts.create`, type `volume`): the Docker
  volume `<app>-<volume>`. One that's already at the path is kept.
- **kamal**: the host directory `/opt/paasout/volumes/<app>/<volume>`, as `--volume` in the
  role's `options` (jobs run in the primary role, with its volumes). It's created by root: if
  the app runs as another user, `chown` it once.
- **dokku**: `storage:ensure-directory <app>-<volume>` (owned by Dokku's default user, 32767) and
  `storage:mount` of `/var/lib/dokku/data/storage/<app>-<volume>`, which reaches every process.

The volumes start empty: the data isn't copied. The plan's gotchas give, for each volume, the
command that archives it on the old platform and the one that restores it on the server. With
`--skip volumes` nothing is mounted (for files you moved to object storage).

## Moving between runtimes

A plan for an app already on the server with another runtime is blocked; deploy a copy with
`--name`, check it, then remove the old one in its own tool. PaaSOut never deletes anything.
