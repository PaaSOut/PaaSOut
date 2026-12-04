# Secrets and the env file

Secret values (API keys, passwords, database URLs) go from your env file to the server, and
nowhere else. They never appear in a report, plan, result, event or log: PaaSOut shows their
names only.

## The env file

Platforms don't give most secret values back (App Platform returns them encrypted), so you
supply them in an env file: `KEY=VALUE` lines, passed as `--env-file`.

    DATABASE_URL=postgres://acme:...@db.acme.example:25060/shop
    STRIPE_KEY=...
    PAASOUT_GIT_TOKEN=...

- `paasout analyze <app>` lists every secret the app needs ("Secrets to supply"), and with
  `--env-file` which ones are still missing.
- `paasout export <app>` writes `secrets.env.example` listing every key, ready to fill in.
- A plan lists the secrets still missing, and `apply` refuses to run until every one has a
  value (`MISSING_SECRETS`): add them to the env file and plan again.

PaaSOut reads only the keys when analyzing and planning (and a few values, only to tell a
database's engine or host apart). The values are read at apply, sent to the server, and scrubbed
from everything the server prints back.

## Values read from the source

Some API sources return secret values: Heroku config vars, Render env vars, Railway variables,
Vercel's encrypted variables, Netlify's variables (except those marked secret). For those, PaaSOut
reads the values itself at apply and sends them straight to the server; you don't need an env file
for them. `analyze` lists them under "Read from ... at apply". When the env file has the same key,
the env file wins. See `paasout docs sources`.

## Settings for PaaSOut and the runtimes

Keys starting with `PAASOUT_`, `COOLIFY_`, `DOKPLOY_`, `KAMAL_` or `DOKKU_` are settings, not the
app's variables. They're never given to the app.

| Setting | What it's for |
|---|---|
| `PAASOUT_GIT_TOKEN` | A private repo: a GitHub token with Contents: Read (compose, dokku, kamal) or Administration: Read and write (coolify, dokploy: they add a deploy key). `paasout docs deploy-on-push` |
| `PAASOUT_REGISTRY_USER`, `PAASOUT_REGISTRY_PASSWORD` | Private container images |
| `PAASOUT_BACKUP_S3_BUCKET`, `_ENDPOINT`, `_ACCESS_KEY`, `_SECRET_KEY`, `_PREFIX` | Backups copied to a bucket (`paasout docs backups`) |
| `COOLIFY_API_TOKEN`, `COOLIFY_URL`, `COOLIFY_ROOT_EMAIL`, `COOLIFY_SERVER_UUID` | Coolify (`paasout docs runtimes`) |
| `DOKPLOY_API_KEY`, `DOKPLOY_URL`, `DOKPLOY_ADMIN_EMAIL` | Dokploy |
| `DOKKU_LETSENCRYPT_EMAIL` | Dokku's HTTPS certificates |

The plan id covers the values of these settings (as a hash, never stored), so changing one makes
the plan stale (`paasout docs approvals`).

## On the server

With the compose, Kamal and Dokku runtimes, apply writes two files in `/opt/paasout/apps/<app>`,
both mode 0600:

- `secrets.env`: exactly the secret values the app needs, given to its containers;
- `paasout.env`: PaaSOut's own settings (such as `PAASOUT_GIT_TOKEN`), read only by the deploy
  scripts.

`generated.env` holds values created on the server once and kept, such as database passwords.
With Coolify and Dokploy the values go to the runtime through its API and are stored there.

Values containing a single quote can't be stored in `secrets.env`; change them or set them on
the server by hand.

## What PaaSOut never does

- print, log or store a secret value on your machine (plans hold key names; approvals and the
  servers list hold no secrets);
- put a value on a command line on the server (values travel in files or on stdin);
- send a token anywhere but where it's meant to go: source tokens to the platform's API, provider
  tokens to the provider's API, `PAASOUT_GIT_TOKEN` to the git host.
