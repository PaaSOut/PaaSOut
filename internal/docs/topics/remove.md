# Removing an app from a server

Changed your mind, or moving an app elsewhere? `paasout remove` takes an app PaaSOut deployed
off a server, and keeps its data unless you ask otherwise.

    paasout remove acme-shop --server apps-1
    paasout remove acme-shop --server apps-1 --delete-data

It never touches another app on the server, the shared edge (the one Caddy that routes every
compose app), the runtime itself (Coolify, Dokploy, Dokku, Kamal's proxy and registry) or the
server. Nothing changes on the old platform.

## What goes

- The app's containers and routes (its domains stop being served by the server).
- What the runtime set up for it: its Compose project, Coolify or Dokploy applications (with their
  scheduled tasks), its Dokku app, or its Kamal app.
- Its cron jobs: scheduled jobs (`/etc/cron.d/paasout-<app>`), deploy on push
  (`/etc/cron.d/paasout-<app>--autodeploy`) and the nightly backup
  (`/etc/cron.d/paasout-<app>--backup`, with its job and credentials).
- Its directory, `/opt/paasout/apps/<app>`.
- Its entry in `paasout servers list`.

The cron jobs go first, so no deploy on push starts while the app is being removed. A deploy
already running (deploy on push, or `deploy.sh` run by hand) is waited for, up to 15 minutes,
before the containers go. One that runs longer stops the removal (`DEPLOY_IN_PROGRESS`): let it
finish, then run `remove` again.

## What stays, unless --delete-data

- Its databases, still running where the runtime keeps them, with their data.
- Its persistent volumes.
- Its backup dumps in `/opt/paasout/backups/<app>/dumps`.
- `generated.env` in its directory: the database passwords the kept data was created with. A later
  deploy of the same app reuses them. (When the app has no databases it's empty, and the whole
  directory goes.)
- With Dokku, `dokku-services` in its directory: the list of the database services it created. A
  later deploy of the same app uses only services on that list, never another app's.

The result lists where each kept piece is and the command that deletes it, for example:

    Removed acme-shop from apps-1 (compose): its containers, routes, cron jobs and its files in /opt/paasout/apps/acme-shop (except what's listed below). Its data was kept:
      Docker volume paasout-acme-shop_db_data (delete it with: docker volume rm paasout-acme-shop_db_data)
      Generated database passwords in /opt/paasout/apps/acme-shop/generated.env, which a later deploy of acme-shop reuses (delete them with: rm -rf /opt/paasout/apps/acme-shop)
      3 backup dumps in /opt/paasout/backups/acme-shop/dumps (delete them with: rm -rf /opt/paasout/backups/acme-shop)

`--delete-data` deletes all of it as well: databases, volumes, `generated.env` and the backup
directory. After that, a later apply of the app copies data onto the server again.

## Per runtime

| Runtime | Removed | Kept without `--delete-data` |
|---|---|---|
| compose | The app's routes leave the shared Caddy (Caddy checks the other apps' routes before reloading; if it rejects them, nothing is removed), then `docker compose down`, and its own images | Its Docker volumes (databases and persistent volumes): those labelled with its Compose project, `paasout-<app>` |
| coolify | Each of its applications (`DELETE /applications/<uuid>`), with their containers, routes and scheduled tasks | Its Coolify databases, still running with their volumes; its applications' persistent storages, as Docker volumes. The Coolify project stays (it holds the kept databases) |
| dokploy | Each of its applications (`application.delete`), with their services, routes and schedules | Its Dokploy databases, still running; its volume mounts, as Docker volumes. The Dokploy project stays |
| dokku | Its database services are unlinked, then `dokku apps:destroy --force` | The plugin services it created (`/var/lib/dokku/services/<plugin>/<service>`), still running; its storage directories |
| kamal | `kamal app remove` (routes off kamal-proxy, containers, images), and its accessories' containers | The accessories' data directories and `/opt/paasout/volumes/<app>` |

With `--delete-data`: compose runs `docker compose down -v` and removes the project's volumes;
Coolify deletes the applications' volumes and the databases with theirs; Dokploy removes the
volumes and the databases; Dokku destroys the services and deletes the storage directories; Kamal
runs `kamal accessory remove all` and deletes `/opt/paasout/volumes/<app>`.

Only resources PaaSOut created for this app are touched, found by exact name, label or the
deploy's own record. Coolify and Dokploy need their API to remove: when the deploy used your own
`COOLIFY_API_TOKEN`, `DOKPLOY_API_KEY`, `COOLIFY_URL` or `DOKPLOY_URL`, pass the same env file
with `--env-file` (only PaaSOut and runtime settings are read from it).

## Approve a removal

Removing is a person's step each time. Any one of these approves it:

- run `paasout remove` in a terminal and answer yes (it shows what it will do first);
- pass `--yes` on the CLI (a person scripting it);
- approve it for an agent: `paasout approve --remove <app> --server <name> [--delete-data]`, in
  a terminal. Then the agent (or you) runs `remove` with the same flags.

The approval covers that server (its host and address), that app and the choice of data:
approving a removal that keeps the data doesn't cover `--delete-data`. It's used up when the
removal succeeds; a failed removal keeps it, so the retry needs no new one. Over MCP, `remove`
without an approval returns `NEEDS_APPROVAL` with the `approve` command to show the person.

## Before you remove

If the server's database became the live one at cutover, copy the data back to the old database
before the old app takes writes again. If the app's domains point at the server, point them back to
the old platform before removing, or they'll stop answering. `paasout docs cutover` has both, in
order. Removing keeps the server's data by default.

A failed removal is safe to run again: every step checks what's already gone. Removing an app
that PaaSOut didn't deploy there is refused (`APP_NOT_FOUND`); if `paasout servers list` still
showed it there, it stops showing it.
