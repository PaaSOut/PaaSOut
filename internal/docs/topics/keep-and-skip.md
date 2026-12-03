# Move only part of an app

You don't have to move everything at once. Two flags on `plan` let you move less:

- `--keep NAME` leaves a part of the app where it is: a component stays on the old platform, a
  database stays where it is. On `analyze`, `plan` and `export`.
- `--skip NAME` leaves out a feature PaaSOut would add on the server (backups, deploy on push,
  ...). On `plan`.

Both can be repeated, or given a comma list: `--keep docs --keep cache` is `--keep docs,cache`.

## Keep a component on the old platform

A component is a service, worker, job or static site, named as `paasout analyze` lists it.
Every analyze and plan says, for each component and database, whether it moves or stays and the
flag that changes it:

    - web [service] image docker.io/acme/web:1.4: moves to the server (--keep web leaves it on App Platform)
    - database db [postgres] managed cluster: stays where it is, attached (--databases move moves it)

A kept component:

- stays on the old platform and keeps running (and billing) there;
- gets no files from any runtime (`export` writes none for it) and isn't deployed;
- isn't counted when the new server is sized, nor in the savings PaaSOut estimates from the
  platform's prices. `--current-cost` is your whole bill, kept parts included, and PaaSOut
  doesn't know their share: the savings line then says what they still cost isn't taken off,
  so the real saving is smaller by that.

The plan warns about the links between what stays and what moves:

- **Same domain**: if a kept component answers on the same domain as components that move (say
  `/docs` on `shop.acme.example`), its paths aren't served by the new server once DNS switches.
  Give it its own domain on the platform.
- **Private network**: variables that reached it on the platform's private network (its private
  URL or hostname) can't work from the new server. They become values you supply in the env file,
  usually its public URL.
- **Public URL**: `${docs.PUBLIC_URL}` becomes the kept component's App Platform URL when PaaSOut
  knows it; otherwise the plan asks you for it.
- **Shared database**: a kept component that uses a database you move would keep writing to the
  old database after cutover. Keep both, or neither.

At least one component must move: keeping every component is refused.

## Keep a database where it is

A kept database stays where it is and attached, even with `--databases move`:

    paasout plan do:acme-shop --new --databases move --keep cache --env-file shop.env

moves every database except `cache`, which the new server connects to with the connection values
in your env file. A database `analyze` lists as a dev database (App Platform's dev databases,
for example) lives inside the app on the platform, so there's nothing separate to keep: `--keep`
refuses it. PaaSOut recreates it on the
server, empty; if its data matters, move it to a managed database first, then keep that one.

File storage (Spaces, S3, R2) isn't a component or a database: it always stays where it is, CDN
included, and the app keeps its credentials. PaaSOut doesn't copy or move it.

A full example, moving the web, worker and API, leaving the docs site on App Platform and the
cache where it is:

    paasout analyze do:acme-shop --keep docs --keep cache
    paasout plan do:acme-shop --new --server apps-1 --databases move --keep docs --keep cache \
      --env-file shop.env

## Leave out a feature PaaSOut adds

`--skip NAME` on `plan` leaves out one of these. `--skip` refuses any other name, and lists the
valid ones.

| Name | What it leaves out | Details |
|---|---|---|
| `backups` | The nightly dumps of Postgres and MySQL databases on the server | `paasout docs backups` |
| `deploy-on-push` | The compose runtime's branch check that redeploys on a push | `paasout docs deploy-on-push` |
| `security-updates` | Automatic security updates and key-only SSH on a server PaaSOut creates | `paasout docs servers` |
| `volumes` | Persistent volumes at the paths the app used on its platform | `paasout docs volumes` |

### What each skip does

- **backups**: no nightly backup job is installed, and the plan warns that nothing backs the
  databases up. Applying such a plan removes a nightly job an earlier apply installed, with its
  credentials. The dumps already made stay.
- **deploy-on-push**: with the compose runtime, no cron job checks the branch, and applying
  removes one an earlier apply installed. The generated GitHub Action
  (`extras/github-actions-deploy.yml`) is still written for you to use. Coolify and Dokploy have
  their own auto-deploy, which PaaSOut turns on whatever `--skip` says: turn it off in their
  dashboard. Dokku and Kamal never had a poller.
- **security-updates**: a new server's first boot doesn't install unattended-upgrades or turn
  off password SSH. It has no effect on an existing server, which PaaSOut never changes.
- **volumes**: nothing is mounted at the volumes' paths, so files written there are lost on every
  redeploy. Use it when the files moved to object storage. The plan warns about it.

For example, for an app whose uploads already live in S3 and whose database you back up
yourself:

    paasout plan render:acme-shop --server apps-1 --skip volumes --skip backups --env-file shop.env

A skip is part of the plan (and its id): changing it means planning and approving again.
