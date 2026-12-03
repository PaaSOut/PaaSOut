# What PaaSOut puts on a server (compose runtime)

    /opt/paasout/edge/compose.yml      one Caddy for the whole server, ports 80/443
    /opt/paasout/edge/Caddyfile        imports /opt/paasout/apps/*/Caddyfile
    /opt/paasout/apps/<app>/
      compose.yml                      the app's components; jobs use the "jobs" profile
      Caddyfile.tmpl / Caddyfile       the app's domains, preview hostname and routes
      deploy.sh                        fetch, build, pre-deploy jobs, start, reload Caddy
      secrets.env                      secret values (0600)
      generated.env                    values created on the server once (database passwords)
      paasout.json                     what the app is (for capacity and clash checks)
      src/                             git checkouts used for builds
      releases.log                     one line per deploy
      release/commits                  the commits the running release was built from
      autodeploy.sh, autodeploy.log    deploy on push: checks the branch every minute
    Docker volume <app>--<volume>      a persistent volume (uploads, SQLite), kept across deploys

    /opt/paasout/backups/<app>/          nightly database dumps (paasout docs backups)

Redeploy: `ssh <server> /opt/paasout/apps/<app>/deploy.sh`. Logs: `docker compose logs -f` in
the app's directory. Scheduled jobs: `/etc/cron.d/paasout-<app>`;
deploy on push: `/etc/cron.d/paasout-<app>-autodeploy`. Docker network: `paasout`.
Nothing here depends on PaaSOut staying installed.

`paasout remove <app> --server <name>` takes the app's routes out of the edge (Caddy checks the
other apps' routes before the reload), runs `docker compose down`, removes its images, its cron
files and `/opt/paasout/apps/<app>`. Its volumes, `generated.env` (the passwords those volumes
were created with) and `/opt/paasout/backups/<app>` stay unless you pass `--delete-data`.
