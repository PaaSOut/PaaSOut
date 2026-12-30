# Databases: keep them where they are, or move them

For each database, you choose: keep it where it is and connect the server to it (the default),
or move it onto the server with a copy PaaSOut checks table by table.

PaaSOut finds an app's databases whether the platform declared them (App Platform `databases:`,
Render databases, Heroku add-ons) or the app reaches them through its own variables
(`DATABASE_URL`, `POSTGRES_URL`, `MYSQL_URL`, `DB_URL`, ..., or Laravel-style `DB_HOST`,
`DB_PORT`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD`). `analyze` lists each one with its
engine, whether it's a managed database or a dev database, and whether it moves.

- A **managed** database runs outside the app (a managed cluster, a Render Postgres, a Heroku
  Postgres add-on). By default it stays where it is.
- A **dev** database lives inside the app on the platform. PaaSOut recreates it on the server,
  empty, whatever you choose.

## Keep the database where it is (default)

With `--databases attach`, the default, a managed database stays where it is and the new server
connects to it. Put its connection values in your env file and add the server to the database's
trusted sources (or put the server in the same VPC: an App Platform app moving to a new DigitalOcean
droplet joins the app's VPC by default, `paasout docs servers`). Nothing is copied.

## Move the database to the server

With `--databases move`, PaaSOut recreates Postgres, MySQL, Redis and Valkey on the server, points
the app at them, and copies the data of Postgres and MySQL (Redis and Valkey start empty: they
usually hold cache or queue entries, so let queued jobs drain on the old platform before cutover).
Other engines (a managed MongoDB, say) stay attached. Every runtime can do it.

To move some and keep others, add `--keep NAME` for each database that stays:
`--databases move --keep cache` moves every database except `cache`, which stays attached (its
connection values come from your env file). A component you keep on the old platform that uses a
database you move would write to the old one after cutover: the plan warns, so keep both or
neither. A dev database can't be kept: it lives inside the app on the platform. See
`paasout docs keep-and-skip`.

### Step by step

1. `paasout plan ... --databases move --env-file app.env`: the env file holds the OLD database's
   connection (the app's own `DATABASE_URL` or `DB_*` values); the plan shows `copy-data` actions.
   Pass `--db-engine mysql|postgres` if PaaSOut can't tell the engine (it's a blocker until
   you do). With an API source that returns variable values (Heroku, Render, Railway, Vercel,
   Netlify), the old connection can come from the source at apply instead.
2. `paasout apply`: deploys, then makes a **test copy** and counts every table on both sides.
   The old app keeps running and writing; small differences are expected here.
3. Check the app on its preview URL, with real data.
4. Stop the old app's writes (maintenance mode, or scale it to zero), its workers and scheduled jobs
   included.
5. `paasout approve <plan-file> --cutover`, then `paasout cutover <plan-file>`: the **final copy**
   replaces the test copy; cutover refuses to finish unless every table's row count matches exactly;
   the app restarts on the copied data. The result lists the DNS records to change.
6. Change DNS. `paasout verify <app> --server <name>` tells you when it points at the server.

Example:

    paasout plan do:acme-shop --new --server apps-1 --databases move --env-file shop.env
    paasout apply paasout-plan-acme-shop.json
    paasout approve paasout-plan-acme-shop.json --cutover
    paasout cutover paasout-plan-acme-shop.json

### How the copy runs

On the server, in the engine's official client image (`pg_dump | psql`,
`mysqldump | mysql`), so data never passes through your machine. Credentials travel in a 0600 file
that's deleted afterwards. The old database must accept connections from the server during the copy.

### Roll back

Anything written on the new server after cutover exists only there, so pointing DNS back isn't
enough. Leave the old app in maintenance, stop the app on the server, copy its database back over the
old one, and only then take the old app out of maintenance and point DNS back. `paasout docs cutover`
has the steps and the commands.

### What isn't copied

Users and grants (the new database has its own), MySQL DEFINER clauses (stripped),
Redis and Valkey data, files on a platform's disks or volumes. File storage such as Spaces, S3 or
R2 isn't a database and isn't moved: it stays where it is, CDN included, and the app keeps its
credentials.

### TLS settings

Variables that pointed at the managed database's CA certificate or TLS mode
(`DB_CA_CERT`, `MYSQL_ATTR_SSL_CA`, `DB_SSLMODE`, `PGSSLMODE`, `DATABASE_CA_CERT`, `DB_SSL_CA`)
are cleared: the database on the server is reached on a private Docker network.

### Backups

Databases PaaSOut runs on the server (moved or dev Postgres and MySQL) get a nightly
backup, optionally copied to a bucket: see `paasout docs backups` (restore steps included).

## Where the database is, per runtime

The copy (and the nightly backup) runs on the server in the engine's client image, joined to the
network where the new database is, as a user that can restore a full dump:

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

## Files on disks and volumes

A platform's persistent disk or volume (Render disks, Fly and Railway volumes, Compose volumes)
is mounted on the server at the same path, so uploads and SQLite files survive redeploys. Its
files are NOT copied: the volume starts empty. The plan's gotchas give the commands that copy
each one across. See `paasout docs volumes`.
