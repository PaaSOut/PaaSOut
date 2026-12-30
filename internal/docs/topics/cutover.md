# Cutover, savings and rolling back

Cutover is the switch from the old app to the one on your server. Run it after `apply`, once the
app works on its preview URL. This page covers the steps, scheduled jobs, what to do if it fails,
DNS, the savings, and how to roll back.

## Cut over, step by step

1. A day ahead, lower the TTL of the app's DNS records.
2. Stop the old app's writes: turn on maintenance mode, or scale it to zero. Stop its workers and
   scheduled jobs too: maintenance mode alone often leaves them running.
3. Approve the cutover: `paasout approve paasout-plan-acme-shop.json --cutover`.
4. Run it: `paasout cutover paasout-plan-acme-shop.json`.
5. Change the DNS records it lists.
6. Run `paasout verify <app> --server <name>` until each domain points at the server.

If you turned scheduled jobs off on the server, turn them on again after step 4 (next section).

## Scheduled jobs: don't run them twice

`apply` turns the app's scheduled jobs on, on the server, while the old app still runs them. Until
you stop the old ones, a job can run on both sides:

- **The database stayed where it was** (`--databases attach`, the default): both runs change the
  same data.
- **The database moved** (`--databases move`): the server's run only changes the test copy, but it
  can still send emails, charge cards or call other services.

That's harmless for a job that's safe to run twice, such as clearing a cache. For any other job:

1. Right after `apply`, turn the job off on the server (below). If even one double run would hurt,
   stop it on the old platform before `apply` instead.
2. At cutover, stop the job on the old platform and let its queued work finish.
3. Run `paasout cutover`.
4. Turn the job on again on the server.

| Runtime | Off | On |
|---|---|---|
| compose, kamal | `rm /etc/cron.d/paasout-<app>` | `install -m 644 /opt/paasout/apps/<app>/crontab /etc/cron.d/paasout-<app>` |
| coolify | The application's Scheduled Tasks: disable each one | Enable it there |
| dokploy | The application's Schedules: disable each one | Enable it there |
| dokku | `dokku cron:set <app> maintenance true` | `dokku cron:set <app> maintenance false` |

With compose, kamal and dokploy, another deploy by PaaSOut turns the jobs on again: running `apply`
or `deploy.sh`, or with compose a push that deploys (`paasout docs deploy-on-push`). Check they're
still off just before cutover.

PaaSOut doesn't track job runs, so its row counts can't tell you a job ran exactly once. To check,
have the job log a unique id for each run and compare the logs on both sides: with compose and
kamal, `/var/log/paasout-<app>-<job>.log`; in Coolify, the task's executions.

## What cutover does

When you run `paasout cutover <plan-file>`, it:

1. stops the app on the server and pauses its scheduled jobs (and deploy on push, with compose), so
   nothing writes to its database during the copy. A job that's running then is stopped;
2. makes the final data copy of every database you moved (`--databases move`), replacing the test
   copy apply made;
3. checks every table's row count matches the old database exactly;
4. restarts the app on the server, on the copied data, and turns on again the jobs it paused (a job
   you turned off yourself stays off);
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

Cutover never changes the old app, so you can go back to it. What to do depends on where the
database is.

**If the databases stayed where they were** (`--databases attach`, the default), both apps use the
same one, so there's nothing to copy:

1. Take the old app out of maintenance (or scale it back up).
2. Point each DNS record back to the value cutover listed as current (if DNS already pointed at
   the server at cutover, restore the values your DNS had before). With a low TTL this takes
   minutes.

**If you moved a database** (`--databases move`), changing DNS isn't enough: anything written after
cutover is only on the server. Say a customer's invoice is created there, and then you decide to go
back. To take the invoice with you, do this in order:

1. Leave the old app in maintenance, its workers and scheduled jobs stopped too, so nothing writes
   to the old database. The copy replaces what's in it.
2. Stop the app on the server, so no more invoices are created there.
3. Copy the server's database back over the old one (below), and compare row counts. The invoice is
   now in the old database.
4. Take the old app out of maintenance (or scale it back up).
5. Point DNS back, as above. Leave the app on the server stopped: until DNS has changed everywhere,
   some visitors still reach it.

If nothing written since cutover matters, skip step 3.

The copy back replaces the old database; it doesn't merge the two. If the old app has taken writes
since cutover too, copying back would lose them: compare the two databases and bring the newer rows
across yourself. Files in a volume on the server aren't in the database: copy those back too if they
matter.

To take the app off the server afterwards: `paasout docs remove`.

## Copy newer data back to the old database

You run this yourself, on the server: it's the cutover copy in the other direction, and the
server's database replaces the old one's contents. First make sure nothing is writing to either
database (steps 1 and 2 above), and back up the old one: most platforms can take a snapshot.

Use the old database's own connection values (from your env file). It must accept connections from
the server (its trusted sources), as it did for the copy. For the compose runtime, `<db>` is the
database's service in `/opt/paasout/apps/<app>/compose.yml`. Put the old database's password in the
shell first, so it stays off the command line: `read -rs PGPASSWORD; export PGPASSWORD` (Postgres)
or `read -rs MYSQL_PWD; export MYSQL_PWD` (MySQL).

The dump goes to a file first, and the `&&` means the old database isn't touched unless the dump
finished.

Postgres:

    cd /opt/paasout/apps/<app>
    docker compose stop <web and worker services>
    umask 077
    docker compose exec -T <db> sh -c 'pg_dump -U "$POSTGRES_USER" --no-owner --no-privileges --clean --if-exists "$POSTGRES_DB"' > /root/copy-back.sql \
      && docker run --rm -i -e PGPASSWORD -e PGSSLMODE=require postgres:<version> \
          psql -h <old host> -p <old port> -U <old user> -d <old database> --single-transaction -v ON_ERROR_STOP=1 < /root/copy-back.sql

MySQL (the `sed` removes DEFINER clauses, which name a user the old database doesn't have):

    cd /opt/paasout/apps/<app>
    docker compose stop <web and worker services>
    umask 077
    docker compose exec -T <db> sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump -uroot --single-transaction --routines --triggers --events --no-tablespaces "$MYSQL_DATABASE"' > /root/copy-back.sql \
      && sed -i -E '/^(\/\*!5[0-9]{4} |CREATE |DELIMITER )/ s/DEFINER=`[^`]+`@`[^`]+`//g' /root/copy-back.sql \
      && docker run --rm -i -e MYSQL_PWD mysql:<version> mysql -h<old host> -P<old port> -u<old user> <old database> < /root/copy-back.sql

With another runtime, stop the app its own way and dump from the database's container instead
(`docker ps` shows it; the names per runtime are in `paasout docs databases`).

Compare row counts on both sides before the old app takes writes again, then delete
`/root/copy-back.sql`: it holds your data. Users and grants aren't copied, as in the forward copy.
