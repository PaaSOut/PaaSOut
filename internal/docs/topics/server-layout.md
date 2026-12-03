# What PaaSOut puts on a server (compose runtime)

With the compose runtime, everything PaaSOut sets up is plain files, containers and cron jobs
you can read and change. Here is every one of them.

    /opt/paasout/edge/compose.yml      one Caddy for the whole server, ports 80/443
    /opt/paasout/edge/Caddyfile        imports /opt/paasout/apps/*/Caddyfile
    /opt/paasout/apps/<app>/
      compose.yml                      the app's components; jobs use the "jobs" profile
      Caddyfile.tmpl / Caddyfile       the app's domains, preview hostname and routes
      deploy.sh                        fetch, build, pre-deploy jobs, start, reload Caddy
      secrets.env                      the app's secret values (0600)
      paasout.env                      PaaSOut's own settings, e.g. PAASOUT_GIT_TOKEN (0600)
      generated.env                    values created on the server once (database passwords)
      paasout.json                     what the app is (for capacity and clash checks)
      crontab                          the app's scheduled jobs, when it has any
      src/                             git checkouts used for builds
      releases.log                     one line per deploy
      release/commits                  the commits the running release was built from
      autodeploy.sh, autodeploy.log    deploy on push: checks the branch every minute
      extras/github-actions-deploy.yml an optional GitHub Action that deploys on push
    Docker volume <app>--<volume>      a persistent volume (uploads, SQLite), kept across deploys

    /opt/paasout/backups/<app>/        nightly database dumps (paasout docs backups)
    /etc/cron.d/paasout-<app>          scheduled jobs
    /etc/cron.d/paasout-<app>--autodeploy   deploy on push
    /etc/cron.d/paasout-<app>--backup  the nightly backup

The app's Compose project is `paasout-<app>`; its database volumes are `paasout-<app>_<db>_data`.
The shared Docker network is `paasout`.

Redeploy: `ssh <server> /opt/paasout/apps/<app>/deploy.sh`. Logs: `docker compose logs -f` in
the app's directory. Nothing here depends on PaaSOut staying installed.

The other runtimes keep at least `paasout.json` in `/opt/paasout/apps/<app>` (so later plans see
every app on the server), plus their own files: see `paasout docs runtimes`.

`paasout remove <app> --server <name>` takes the app's routes out of the edge (Caddy checks the
other apps' routes before the reload), runs `docker compose down`, removes its images, its cron
files and `/opt/paasout/apps/<app>`. Its volumes, `generated.env` (the passwords those volumes
were created with) and `/opt/paasout/backups/<app>` stay unless you pass `--delete-data`
(`paasout docs remove`).
