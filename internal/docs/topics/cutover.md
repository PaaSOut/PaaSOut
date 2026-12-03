# Cutover, savings and rolling back

`paasout cutover <plan>` is the switch: with the old app stopped (maintenance mode, or scaled to
zero), it makes the final data copy (with `--databases move`), checks every table matches,
restarts the app on the server, and lists the DNS records to change. It never changes DNS or
the old platform for you.

The result lists, for each domain, the new record next to what DNS shows today (for App Platform
usually a CNAME to the app's `ondigitalocean.app` hostname). Keep that list: it's what you restore
to roll back.

## Savings

When the plan knew what the app costs today (App Platform prices, or `--current-cost` with your
bill), cutover ends with the saving, e.g. `acme-shop: $40 → $25/mo, about $180/yr saved (38%)`.
`paasout savings <plan>` prints a short text to share:

    Moved acme-shop off App Platform with PaaSOut: $40 → $25 a month. https://paasout.com

Without a known current cost, or when the move doesn't lower it, neither shows a number.

## Rolling back

1. Take the old app out of maintenance (or scale it back up). It was never deleted.
2. Point each DNS record back to the value cutover listed as current (if DNS already pointed at
   the server at cutover, restore the values your DNS had before). With a low TTL this takes
   minutes.
3. If the databases moved: anything written to the server's databases after cutover isn't in the
   old database. If it matters, copy it back before the old app takes writes again (below).

If the databases stayed where they were (`--databases attach`, the default), both apps used the
same database and there's nothing to copy.

## Copying newer data back to the old database

It's the cutover copy in the other direction: the server's database replaces the old one's
contents. Stop the app on the server first so nothing writes during the copy, run it on the server
from the app's directory, and use the old database's own connection values (from your env file).
For the compose runtime, `<db>` is the database's service in `/opt/paasout/apps/<app>/compose.yml`.
Put the old database's password in the shell first, so it stays off the command line:
`read -rs PGPASSWORD; export PGPASSWORD` (Postgres) or `read -rs MYSQL_PWD; export MYSQL_PWD` (MySQL).

Postgres:

    cd /opt/paasout/apps/<app>
    docker compose stop <web and worker services>
    docker compose exec -T <db> sh -c 'pg_dump -U "$POSTGRES_USER" --no-owner --no-privileges --clean --if-exists "$POSTGRES_DB"' \
      | docker run --rm -i -e PGPASSWORD -e PGSSLMODE=require postgres:<version> \
          psql -h <old host> -p <old port> -U <old user> -d <old database> --single-transaction -v ON_ERROR_STOP=1

MySQL:

    cd /opt/paasout/apps/<app>
    docker compose stop <web and worker services>
    docker compose exec -T <db> sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump -uroot --single-transaction --routines --triggers --events --no-tablespaces "$MYSQL_DATABASE"' \
      | docker run --rm -i -e MYSQL_PWD mysql:<version> mysql -h<old host> -P<old port> -u<old user> <old database>

The old database must accept connections from the server (its trusted sources), as it did for
the copy. Then compare row counts on both sides before the old app takes
writes again. Users and grants aren't copied, as in the forward copy.
