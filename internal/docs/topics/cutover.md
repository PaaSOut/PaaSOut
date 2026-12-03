# Cutover, savings and rolling back

Cutover is the switch from the old app to the one on your server. Run it after `apply`, once the
app works on its preview URL. This page covers the steps, what to do if it fails, DNS, the
savings, and how to roll back.

## Cut over, step by step

1. A day ahead, lower the TTL of the app's DNS records.
2. Stop the old app's writes: turn on maintenance mode, or scale it to zero.
3. Approve the cutover: `paasout approve paasout-plan-acme-shop.json --cutover`.
4. Run it: `paasout cutover paasout-plan-acme-shop.json`.
5. Change the DNS records it lists.
6. Run `paasout verify <app> --server <name>` until each domain points at the server.

## What cutover does

When you run `paasout cutover <plan-file>`, it:

1. stops the app on the server, so nothing writes to its database during the copy;
2. makes the final data copy of every database you moved (`--databases move`), replacing the test
   copy apply made;
3. checks every table's row count matches the old database exactly;
4. restarts the app on the server, on the copied data;
5. lists the DNS records to change.

It never changes DNS or the old platform for you. With databases that stayed where they were
(`--databases attach`, the default) there's nothing to copy: cutover only lists the DNS records.

## Approve the cutover

Cutover replaces the server's data, so it needs a person's approval each time: answer yes when
`paasout cutover` asks in a terminal, pass `--yes` on the CLI, approve it in the Cutover step of
`paasout ui`, or run `paasout approve <plan-file> --cutover` (in a terminal) so an agent can run it.
The approval is bound to the server (its host and address), the databases being copied and where
they come from, and the env file. If any of them changes, cutover refuses and asks for a new
approval. It's used up when the cutover succeeds.

## If cutover fails

- **A table's row count differs** after the final copy (`DATA_MISMATCH`): the old app is probably
  still writing. Cutover starts the app on the server again and stops; DNS hasn't been touched.
  Stop the old app's writes, then run cutover again.
- **The app doesn't start** after a good copy (`RESTART_FAILED`): the server's database is now the
  live one. Run `paasout apply` on the plan to start the app (it won't copy data over it), then
  change DNS.
- **Cutover again** after a successful one is refused (`ALREADY_CUT_OVER`): the server's database is
  the live one, and a second cutover would replace it with the old platform's data. Only if that's
  really what you want: approve again with `--cutover` and run `cutover --repeat`.

After cutover, applying the same plan again (a redeploy) never copies data over the server's
database.

## Change DNS

The result lists, for each domain, an A record pointing at the server's address, next to what
DNS shows today (for App Platform usually a CNAME to the app's `ondigitalocean.app` hostname).
Keep that list: it's what you restore to roll back. Lower the records' TTL a day ahead, so the
change (and a rollback) takes minutes.

After changing DNS, `paasout verify <app> --server <name>` tells you when each domain points at
the server and the site answers there. A domain proxied through Cloudflare shows Cloudflare's
addresses: check the origin in Cloudflare's DNS settings.

## Savings

What the move saves, in the plan and after cutover.

Plans show what the app costs today next to the new cost:

- **Today's cost** comes from App Platform's own list prices (read with `DIGITALOCEAN_TOKEN`; any
  read scope), for its services and workers. That number leaves out managed databases and
  bandwidth, and the plan says so. For any platform, `--current-cost 40` on `analyze` or `plan`
  uses your real monthly bill (USD) instead. Other platforms show no number without it.
- **The new cost** is the new server's monthly price, or $0 on a server you already pay for.

The plan prints a line like:

    Savings: $40.00/month now (your bill) → $25.00/month (a new DigitalOcean s-2vcpu-4gb): about $180 a year (38% less).

Cutover ends with the saving, e.g. `acme-shop: $40 → $25/mo, about $180/yr saved (38%)`.
`paasout savings <plan-file>` prints a short text to share:

    Moved acme-shop off App Platform with PaaSOut: $40 → $25 a month. https://PaaSOut.com

Onto a server you already run, both say the move saves about $40 a month on a server already
paid for, rather than "$40 → $0". With `--keep` and `--current-cost` (your whole bill), they add
that what the kept parts still cost on the old platform isn't taken off.

Without a known current cost, or when the move doesn't lower it, neither shows a number. The
estimate isn't part of the plan id, so prices changing never makes a plan stale.

## Roll back

1. Take the old app out of maintenance (or scale it back up). It was never deleted.
2. Point each DNS record back to the value cutover listed as current (if DNS already pointed at
   the server at cutover, restore the values your DNS had before). With a low TTL this takes
   minutes.
3. If the databases moved: anything written to the server's databases after cutover isn't in the
   old database. If it matters, copy it back before the old app takes writes again (below).

If the databases stayed where they were (`--databases attach`, the default), both apps used the
same database and there's nothing to copy.

To take the app off the server afterwards: `paasout docs remove`.

## Copy newer data back to the old database

It's the cutover copy in the other direction: the server's database replaces the old one's
contents. Stop the app on the server first so nothing writes during the copy, run it on the server
from the app's directory, and use the old database's own connection values (from your env file).
For the compose runtime, `<db>` is the database's service in `/opt/paasout/apps/<app>/compose.yml`.
Put the old database's password in the shell first, so it stays off the command line:
`read -rs PGPASSWORD; export PGPASSWORD` (Postgres) or `read -rs MYSQL_PWD; export MYSQL_PWD`
(MySQL).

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

With another runtime, dump from the database's own container instead (`docker ps` shows it; the
names per runtime are in `paasout docs databases`).

The old database must accept connections from the server (its trusted sources), as it did for
the copy. Then compare row counts on both sides before the old app takes
writes again. Users and grants aren't copied, as in the forward copy.
