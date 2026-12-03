# Sources: where PaaSOut reads an app from

A source turns a reference into PaaSOut's model of the app: its components (services, workers,
jobs, static sites), databases, domains, variables and secret names. You pass the reference to
`analyze`, `plan` and `export`. Reading never changes anything on the platform.

    paasout sources                  # every source and the reference forms it accepts
    paasout sources apps do          # the apps in your App Platform account

There are two kinds:

- **Files**: a spec file, or a repo directory that holds one. No token needed. Secret values are
  never in these files, so you supply them in an env file (`paasout docs secrets`).
- **APIs**: `<prefix>:<app>`, read live with a token from an environment variable. Some APIs
  also give PaaSOut the secret values, which it reads at apply time and sends straight to the
  server.

## Every source

| Source | Reference forms | Token |
|---|---|---|
| DigitalOcean App Platform (API) | `do:<app-id>`, `do:<app-name>` | `DIGITALOCEAN_TOKEN` |
| DigitalOcean App Platform (spec file) | `.do/app.yaml`, a repo directory, a saved `app.yaml` | none |
| Heroku (Platform API) | `heroku:<app-name>`, `heroku:<app-name>@<owner>/<repo>#<branch>`, `heroku:<app-name>@https://gitlab.com/acme/app.git#main` | `HEROKU_API_KEY` |
| Heroku app repo | a repo directory, `path/to/app.json`, `path/to/Procfile` (also reads `heroku.yml`) | none |
| Render (API) | `render:<service-id>`, `render:<service-name>`, `render:<web-id>,<worker-id>,<cron-id>` | `RENDER_API_KEY` |
| Render Blueprint | `render.yaml`, a repo directory | none |
| Railway (public API) | `railway:<project-id>`, `railway:<project-id>/<environment>` | `RAILWAY_API_TOKEN` or `RAILWAY_TOKEN` |
| Railway config | `railway.json`, `railway.toml`, a repo directory | none |
| Fly.io (Machines API) | `fly:<app-name>` | `FLY_API_TOKEN` |
| Fly.io config | `fly.toml`, a repo directory | none |
| Vercel (REST API) | `vercel:<project-id-or-name>` | `VERCEL_TOKEN` |
| Vercel config | `vercel.json`, a repo directory | none |
| Netlify (API) | `netlify:<site-id-or-name>` | `NETLIFY_AUTH_TOKEN` |
| Netlify config | `netlify.toml`, a repo directory | none |
| Docker Compose | `compose.yaml`, `docker-compose.yml`, a repo directory | none |

Given a directory, PaaSOut uses the first spec file in it that a source reads: `.do/app.yaml`,
`.do/app.yml` or `.do/deploy.template.yaml` first, then the other sources' files (`fly.toml`,
`railway.json`, `railway.toml`, `vercel.json`, `netlify.toml`, `app.json`, `heroku.yml`,
`Procfile`, `compose.yaml`, `compose.yml`, `docker-compose.yaml`, `docker-compose.yml`,
`render.yaml`, `render.yml`). A file no source reads (an Expo `app.json`, say) doesn't hide
another, and a repo with both `vercel.json` and `netlify.toml` is read as a Vercel project. When a
repo holds several, pass the file you mean.

## Tokens for API sources

Create a token that can only read, export it in your shell, and PaaSOut reads it from there. It
never prints a token, never stores it, and never sends it anywhere but the platform's API.

- **DigitalOcean**: `DIGITALOCEAN_TOKEN` (or `DIGITALOCEAN_ACCESS_TOKEN`). Create it at
  [cloud.digitalocean.com/account/api/tokens](https://cloud.digitalocean.com/account/api/tokens)
  with the custom scope `app:read` and nothing else. The same variable also prices the app from
  App Platform's list prices (any read scope works for that). If you also create droplets with
  `--new`, that needs more scopes (`paasout docs servers`).
- **Heroku**: `HEROKU_API_KEY`. Create a scoped token with
  `heroku authorizations:create --scope read,read-protected -d paasout`. `read-protected` is what
  lets it read config var values. The API key in Account settings works too, but has full access.
- **Render**: `RENDER_API_KEY`. Create it in the Render Dashboard under Account Settings >
  API Keys. Render keys can't be limited to read-only, so PaaSOut only ever sends GET requests
  with it.
- **Railway**: an account or workspace token (Account Settings > Tokens) in `RAILWAY_API_TOKEN`,
  or a project token (Project Settings > Tokens) in `RAILWAY_TOKEN`.
- **Fly.io**: `FLY_API_TOKEN`, from `fly tokens create readonly` (or the dashboard's Tokens page).
  `FLY_ORG` picks the organization `sources apps fly` lists (default `personal`).
- **Vercel**: `VERCEL_TOKEN`, from Account Settings > Tokens, scoped to the project's team. Set
  `VERCEL_TEAM_ID` for a team's projects.
- **Netlify**: `NETLIFY_AUTH_TOKEN` (the variable the Netlify CLI reads), a personal access token
  from User settings > Applications > Personal access tokens. Netlify tokens can't be limited to
  read-only, so PaaSOut only ever sends GET requests with it. It sees every team its user is in.

Example:

    export DIGITALOCEAN_TOKEN=...
    paasout sources apps do
    paasout analyze do:acme-shop

## Listing the apps in an account

`paasout sources apps <source>` lists the apps an API token can see, each with the reference to
pass to `analyze` or `plan`. It takes a prefix or a source name: `do`, `heroku`, `render`,
`railway`, `fly`, `vercel`, `netlify`.

    paasout sources apps render

File sources have nothing to list: pass the file or directory directly.

## Secret values, per source

- **App Platform**: the API and spec files return secret values encrypted (`EV[...]`), so only
  their names are read. Supply the values with `--env-file`. Without a token, save a spec with
  `doctl apps spec get <app-id> > app.yaml` and analyze that file.
- **Heroku API**: config var values are read from Heroku at apply and go straight to the server.
  A Heroku repo holds names only (app.json `env`); analyze `heroku:<app>` to read the values.
- **Render API**: every env var is treated as a secret (Render doesn't mark which are); values
  are read from Render at apply. A Blueprint holds no values (`sync: false` and `generateValue`
  variables live on Render).
- **Railway API**: variable values are read at apply; reference variables to databases and
  services become PaaSOut bindings. Config files hold only build and deploy settings.
- **Fly.io**: Fly never returns secret values outside the app's own Machines, so only names are
  read. `fly ssh console -C env` prints them from a running Machine. `fly.toml` holds no secrets.
- **Vercel API**: plain variables are read as values, encrypted ones at apply, and sensitive
  ones are write-only on Vercel, so you supply those. Only production variables are read.
- **Netlify API**: variable values are read at apply (the production value, or the one for all
  contexts). Variables marked Contains secret values can't be read back, so you supply those, and
  so are the team's shared variables, which aren't read. `netlify.toml` holds only build
  variables (`[build.environment]`), which are committed and read as values, for the build only.
- **Docker Compose**: variables whose names look like credentials (PASSWORD, SECRET, TOKEN, KEY),
  values with credentials in a URL, values interpolated from your shell (`${VAR}`) and
  `env_file` keys are read as names only; supply their values with `--env-file`.

When the source can read a value and the env file has it too, the env file wins.
`analyze` lists which secrets are read from the source at apply and which you must still supply.

## Things a source can't know

- **Heroku's repository.** The Platform API doesn't say where an app's code lives, so give it in
  the reference: `heroku:acme-shop@acme/shop#main` (GitHub) or a full git URL. Without one the
  app is still analyzed, but a blocker asks for it before apply. Analyzing your local checkout
  (a directory with app.json or a Procfile) reads the repo from its git remote instead.
- **Whether pushes deployed.** Heroku's API and railway.json don't record it, so deploy on push
  stays off for those (`paasout docs deploy-on-push`).
- **Netlify's base directory.** The API doesn't return it, so a site built from a subdirectory of
  a monorepo is read as building at the repo root. Analyze its `netlify.toml` (with `base` set)
  instead, or check the build in the plan.
- **What Netlify ran besides the files.** Functions, Edge Functions, scheduled functions, Forms,
  Identity, Blobs, Image CDN and build plugins aren't moved; the gotchas list the ones the site
  uses (the API can't see functions, so pass `--repo` to look in the checkout).
- **Several Render services as one app.** Render has no app grouping: list the services together,
  `render:<web-id>,<worker-id>,<cron-id>`.

## Code-level checks

`--repo path/to/checkout` on `analyze` or `plan` lets the gotcha rules look at the app's code too
(for example, code that reads the platform's visitor-IP header, such as `Fly-Client-IP`). See
`paasout docs gotchas`.
