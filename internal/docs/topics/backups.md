# Database backups

A managed database comes with daily backups; the same database on your server has none until
something makes them. So apply installs a nightly backup for every Postgres and MySQL database
PaaSOut runs on the server for the app: moved ones (`--databases move`) and dev databases. Redis
and Valkey hold caches and queues and aren't backed up. Databases that stay where they are keep
their platform's backups.

The plan lists it as an action ("Nightly backup of db, keeps 7 days on the server"). Every runtime
gets the same job, reaching each database the way a data copy does.

## What apply installs

    /etc/cron.d/paasout-backup-<app>       once a night, between 03:00 and 03:59 server time
    /opt/paasout/backups/<app>/
      backup.sh                            the job (rewritten by every apply)
      db/<db>.env                          each database's connection (0600)
      s3.env                               the bucket's settings, when set (0600)
      dumps/<db>/<db>-<UTC time>.sql.gz    gzipped dumps
      backup.log                           one line per database per run

Each app gets its own minute in that hour, so apps sharing a server don't all dump at once. New
servers run on UTC.

Each dump runs in the engine's official client image (`pg_dump`, `mysqldump`) on the database's
Docker network. Credentials reach the container through `--env-file`, never a command line. After
a good dump, that database's dumps older than 7 days are deleted; a failed dump deletes nothing,
is logged, and the job exits with an error. Two runs never overlap.

Postgres dumps are plain SQL made with `--no-owner --no-privileges --clean --if-exists`; MySQL
dumps with `--single-transaction --routines --triggers --events`.

## Back up now

    paasout backup acme-shop --server apps-1

runs the job now (before a risky change, say) and lists the dumps on the server with their dates
and sizes. It adds one more dump and changes nothing the app uses, so it needs no approval. It
works only where apply installed the job: for an app without Postgres or MySQL on the server, or
planned with `--skip backups`, it says there are no backups. If a dump fails, the error shows the
end of the log (the same lines are in `backup.log`) and older dumps are kept.

## Copy backups to a bucket

A backup on the same server is lost with the server. Add these to the env file and plan again,
and each dump is also uploaded to an S3-compatible bucket (DigitalOcean Spaces, AWS S3,
Cloudflare R2), with the `amazon/aws-cli` image (a pinned version):

    PAASOUT_BACKUP_S3_BUCKET=acme-backups
    PAASOUT_BACKUP_S3_ENDPOINT=https://nyc3.digitaloceanspaces.com
    PAASOUT_BACKUP_S3_ACCESS_KEY=...
    PAASOUT_BACKUP_S3_SECRET_KEY=...
    PAASOUT_BACKUP_S3_PREFIX=backups/

- `PAASOUT_BACKUP_S3_ENDPOINT`: leave it out for AWS S3. Without a scheme, `https://` is added.
- `PAASOUT_BACKUP_S3_PREFIX`: optional.
- The access key must be able to write to the bucket. A bucket without both keys is a blocker
  in the plan.

Dumps land at `<prefix><app>/<db>/<file>`. PaaSOut never deletes anything in the bucket: set a
lifecycle rule there to expire old dumps. Without a bucket the plan warns that backups stay on
the same server. If the app already keeps files in a bucket, a prefix in it (or a bucket next to
it) is the simplest choice. A failed upload is logged; the dump stays on the server. Values stay
out of plans and output; only the keys are shown.

## Restore a backup

Restoring replaces the database's contents with the dump, so stop the app's own containers first
(nothing should write during the restore), then on the server:

    cd /opt/paasout/backups/<app>
    env=db/<db>.env
    net=$(sed -n 's/^DB_NETWORK=//p' $env); img=$(sed -n 's/^DB_IMAGE=//p' $env)

Postgres (the dump drops and recreates each object; one transaction, so a failure changes
nothing):

    gunzip -c dumps/<db>/<file>.sql.gz | docker run -i --rm --network "$net" --env-file $env "$img" \
      bash -c 'PGPASSWORD="$DB_PASSWORD" psql -h "$DB_HOST" -p "$DB_PORT" -U "$DB_USER" --single-transaction -v ON_ERROR_STOP=1 -q "$DB_NAME"'

MySQL (each table is dropped and recreated):

    gunzip -c dumps/<db>/<file>.sql.gz | docker run -i --rm --network "$net" --env-file $env "$img" \
      bash -c 'MYSQL_PWD="$DB_PASSWORD" mysql -h"$DB_HOST" -P"$DB_PORT" -u"$DB_USER" "$DB_NAME"'

A dump that's only in the bucket: fetch it into `dumps/` first.

    docker run --rm --env-file s3.env -v "$PWD/dumps:/dumps" --entrypoint /bin/sh amazon/aws-cli:2.43.2 \
      -c 'aws s3 cp "s3://$BUCKET/$PREFIX<db>/<file>.sql.gz" /dumps/<db>/'

Then start the app's containers again.

## Turn backups off

`paasout plan ... --skip backups` leaves backups out; the plan warns that nothing backs the
databases up. Applying such a plan removes a nightly job an earlier apply installed, with its
credentials; the dumps already made stay.

A changed database password (or a recreated database) is picked up by the next apply.

`paasout remove` deletes the job and keeps the dumps; `--delete-data` deletes them too
(`paasout docs remove`).
