# Databases: keep them where they are, or move them

PaaSOut finds an app's databases whether the platform declared them (App Platform `databases:`,
Render databases, Heroku add-ons) or the app reaches them through its own variables
(`DATABASE_URL`, or Laravel-style `DB_HOST`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD`, ...).

## --databases attach (default)

A managed database stays where it is; the new server connects to it. Put its connection values in
your env file and add the server to the database's trusted sources (or put the server in the same
VPC). Nothing is copied. Dev databases (no data worth keeping) are recreated empty on the server.

## --databases move

PaaSOut recreates Postgres, MySQL and Redis on the server, points the app at them, and copies the
data of Postgres and MySQL (Redis starts empty: it usually holds cache or queue entries).

To move some and keep others, add `--keep NAME` for each database that stays:
`--databases move --keep cache` moves every database except `cache`, which stays attached (its
connection values come from your env file). A component you keep on the old platform that uses a
database you move would write to the old one after cutover: the plan warns, so keep both or
neither. A dev database can't be kept: it lives inside the app on the platform.

1. `paasout plan ... --databases move --env-file app.env`: the env file holds the OLD database's
   connection (the app's own `DATABASE_URL` or `DB_*` values); the plan shows `copy-data` actions.
   Pass `--db-engine mysql|postgres` if PaaSOut can't tell the engine.
2. `paasout apply`: deploys, then makes a **test copy** and counts every table on both sides.
   The old app keeps running and writing; small differences are expected here.
3. Check the app on its preview URL, with real data.
4. Stop the old app's writes (maintenance mode, or scale it to zero).
5. `paasout approve <plan> --cutover`, then `paasout cutover <plan>`: the **final copy** replaces
   the test copy; cutover refuses to finish unless every table's row count matches exactly; the
   app restarts on the copied data. The result lists the DNS records to change.
6. Change DNS. `paasout verify <app> --server <name>` tells you when it points at the server.

**How the copy runs:** on the server, in the engine's official client image (`pg_dump | psql`,
`mysqldump | mysql`), so data never passes through your machine. Credentials travel in a 0600 file
that's deleted afterwards. The old database must accept connections from the server during the copy.

**Rollback:** point DNS back and take the old app out of maintenance. Anything written on the new
server after cutover exists only there: copy it back first if it matters (`paasout docs cutover`
shows the reverse copy).

**Not copied:** users and grants (the new database has its own), MySQL DEFINER clauses (stripped),
Redis data, files on a platform's disks or volumes. File storage such as Spaces, S3 or R2 isn't a
database and isn't moved: it stays where it is, CDN included, and the app keeps its credentials.

**Backups:** databases PaaSOut runs on the server (moved or dev Postgres and MySQL) get a nightly
backup, optionally copied to a bucket: see `paasout docs backups` (restore steps included).

## Files on disks and volumes

A platform's persistent disk or volume (Render disks, Fly and Railway volumes, Compose volumes)
is mounted on the server at the same path, so uploads and SQLite files survive redeploys (see
`paasout docs runtimes`). Its files are NOT copied: the volume starts empty. The plan's gotchas
give the two commands for each one, to run with the old app's writes stopped, just before DNS
changes: one archives the volume on the old platform (`fly ssh console ... tar`, `railway ssh`,
`ssh` to the Render service, `docker run -v ... tar` on the old host), the other restores it on
the server. If a disk was sized larger than the server's free disk, the plan says so.
