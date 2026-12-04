# Deploy on push

Most platforms redeploy an app on every push to its branch. PaaSOut reads whether yours did, and
keeps it going on the server where the runtime allows. How it works depends on the runtime.

| Runtime | Deploy on push |
|---|---|
| compose | A cron job on the server checks the branch every minute and redeploys when it moves |
| coolify | Coolify's own auto-deploy, turned on by PaaSOut; GitHub must notify Coolify (webhook or GitHub App) |
| dokploy | Dokploy's own auto-deploy, turned on by PaaSOut; GitHub must call Dokploy's deploy webhook |
| kamal | Nothing watches the repo; redeploy by hand, or with the generated GitHub Action |
| dokku | Nothing watches the repo; redeploy by hand, or with the generated GitHub Action |

## Which apps deployed on push

| Source | Read from |
|---|---|
| App Platform | `deploy_on_push` on the component's `github`, `gitlab` or `bitbucket` source |
| Render | the service's auto-deploy setting (`autoDeploy`, `autoDeployTrigger`) |
| Railway API | a service connected to a repo branch |
| Vercel | always (Vercel deploys every push to the production branch) |
| Netlify | the site's production branch, unless builds are stopped (`stop_builds`); netlify.toml: always. Deploy Previews and branch deploys aren't kept |
| Heroku, railway.json | unknown: the API and the file don't record it, so it stays off |

When the source can't tell, analyze warns "Deploy on push is off" and says how to redeploy by
hand. Only components built from a git branch take part; an app deployed from an image has
nothing to watch.

## Compose: the branch check

`/etc/cron.d/paasout-<app>--autodeploy` runs `/opt/paasout/apps/<app>/autodeploy.sh` every
minute, as root. The script:

1. asks the git host for the head of each branch the app deployed from (`git ls-remote`);
2. compares it with the commit the running release was built from (`release/commits`, written by
   every deploy);
3. when a branch moved, runs `deploy.sh`, the same deploy as `apply` (fetch, build, pre-deploy
   jobs, start, health check, reload Caddy; a new release that doesn't stay up is rolled back).

Nothing listens on the server, no port is opened, no webhook is set up and no new key is needed.

- **One deploy at a time.** `deploy.sh` holds `deploy.lock`. A check that finds a deploy in
  progress (its own, or one you started by hand) waits for the next minute.
- **Off means off.** Once it holds the lock, a check deploys only if its cron file is still
  there: one already running when `paasout remove` or `--skip deploy-on-push` deleted it
  deploys nothing.
- **A failed commit isn't retried.** If the deploy of a commit fails, the check records it
  (`autodeploy.failed`) and doesn't try that commit again. The next push deploys. To retry the
  same commit, run `deploy.sh` yourself.
- **The log** is `/opt/paasout/apps/<app>/autodeploy.log`: one line per new commit, the deploy's
  output, and the result. Past 1 MB it's cut back to its last 256 KB. A branch it can't read
  (network, token) is logged and tried again the next minute.

To watch it:

    tail -f /opt/paasout/apps/acme-shop/autodeploy.log

The plan lists it as an action: `Redeploy on push to main, checked every minute`.

## Private repositories

Put a GitHub token in the env file as `PAASOUT_GIT_TOKEN`:

    PAASOUT_GIT_TOKEN=...

- **compose, dokku, kamal**: the token needs read access to the repo (a fine-grained token for
  the repo with Contents: Read). It's kept on the server only in the app's `paasout.env` (mode
  0600), and handed to git as an HTTP header through git's environment, for github.com only:
  never on a command line and never in git config. Every deploy, and the compose branch check,
  use it.
- **coolify**: on GitHub, PaaSOut makes a deploy key on the server, stores its private half in
  Coolify and adds the public half to the repo, read-only. That needs a token with admin rights
  on the repo: a fine-grained token for the repo with Administration: Read and write (and
  Contents: Read). On other git hosts (GitLab, Bitbucket), the token is given to Coolify as HTTPS
  credentials.
- **dokploy**: private GitHub repos get a deploy key the same way (stored with `/sshKey.create`),
  so the token needs the same admin rights. A token in the clone URL would show in Dokploy's
  deploy logs, so PaaSOut doesn't put it there.

On coolify and dokploy, apply asks GitHub whether the token can manage the repo's deploy keys
before it creates or changes anything (a new server included). If it can't, apply stops with
`GIT_TOKEN_ACCESS` and names the token to make; a new token makes a new plan, so plan again.

Without a token, a private repo fails to fetch, and the plan's gotcha says so.

## Coolify and Dokploy: add the webhook

PaaSOut turns on the runtime's auto-deploy for each application that deployed on push, but the
repo is connected as plain git, so GitHub has to tell the runtime about a push:

- **Coolify**: open each application's Webhooks page and add its GitHub webhook (URL and secret)
  to the repo, or connect a GitHub App in Coolify's Sources.
- **Dokploy**: copy each application's webhook URL (Deployments tab) into the repo's webhooks, or
  connect a GitHub provider in Dokploy.

The plan warns with these steps. Dokploy doesn't run pre- or post-deploy jobs for deploys started
by a push (`paasout docs runtimes`).

## Kamal and Dokku: redeploy by hand

Nothing watches the repo. Redeploy after a push with:

    ssh root@<server> /opt/paasout/apps/<app>/deploy.sh

or, with Kamal, `kamal deploy` from your checkout with the generated `config/deploy.yml` and
`.kamal/` copied in. With Dokku a plain `git push dokku` deploys too, but without the generated
app.json and Procfile.

## Use the GitHub Action

For compose, kamal and dokku, when the app deployed on push, PaaSOut also writes
`extras/github-actions-deploy.yml` in the app's files (`paasout export` writes it locally). It
deploys over SSH on every push to the branch, by running `deploy.sh` on the server. To use it:

1. Copy it to `.github/workflows/paasout-deploy.yml` in the app's repo.
2. Add two repository secrets: `PAASOUT_HOST` (`user@server-ip`) and `PAASOUT_SSH_KEY` (a
   private key whose public half is in the server's `~/.ssh/authorized_keys`).

With compose you usually don't need it: the branch check does the same without any secret in
GitHub.

## Turn it off

`--skip deploy-on-push` on `plan` leaves the compose branch check out, and applying removes it
from an app that had it. Or delete `/etc/cron.d/paasout-<app>--autodeploy` on the server. On
Coolify and Dokploy, turn auto-deploy off in their dashboard: `--skip` doesn't change it there.
