#!/usr/bin/env bash
# PaaSOut: back up this app's databases (see `paasout docs backups`). Runs nightly from
# /etc/cron.d/paasout-<app>--backup; `paasout backup <app> --server <name>` runs it now.
# Written by PaaSOut: the next apply replaces it.
#
# Each database's connection is in db/<name>.env (mode 0600). The client container gets it with
# --env-file, so no password is ever on a command line. Dumps go to dumps/<name>/, gzipped; after
# a good dump, that database's dumps older than 7 days are deleted. With s3.env, each dump is also
# copied to the bucket (expire old ones there with a lifecycle rule).
set -uo pipefail
umask 077
cd "$(dirname "$0")" || exit 1
log() { echo "$(date -u '+%F %T') $*"; }
exec 9>.lock
if ! flock -n 9; then
  log "another backup is still running"
  exit 1
fi
val() { sed -n "s/^$1=//p" "$2" | head -n 1; }
stamp=$(date -u +%Y%m%d-%H%M%S)
failed=0
shopt -s nullglob
for env in db/*.env; do
  name=$(basename "$env" .env)
  # Single quotes: the variables expand inside the container, from the env file.
  case "$(val DB_ENGINE "$env")" in
  postgres) dump='PGPASSWORD="$DB_PASSWORD" pg_dump -h "$DB_HOST" -p "$DB_PORT" -U "$DB_USER" --no-owner --no-privileges --clean --if-exists "$DB_NAME"' ;;
  mysql) dump='MYSQL_PWD="$DB_PASSWORD" mysqldump -h"$DB_HOST" -P"$DB_PORT" -u"$DB_USER" --single-transaction --routines --triggers --events --set-gtid-purged=OFF --no-tablespaces "$DB_NAME"' ;;
  *)
    log "$name: unknown engine, not backed up"
    failed=1
    continue
    ;;
  esac
  mkdir -p "dumps/$name"
  file="dumps/$name/$name-$stamp.sql.gz"
  if docker run --rm --network "$(val DB_NETWORK "$env")" --env-file "$env" "$(val DB_IMAGE "$env")" bash -c "$dump" | gzip >"$file.part"; then
    mv "$file.part" "$file"
  else
    rm -f "$file.part"
    log "$name: dump FAILED (older dumps are kept)"
    failed=1
    continue
  fi
  log "$name: dumped $file ($(du -h "$file" | cut -f1))"
  find "dumps/$name" -name "$name-*.sql.gz" -mtime +6 -delete
  [ -f s3.env ] || continue
  if docker run --rm --env-file s3.env -v "$PWD/dumps:/dumps:ro" --entrypoint /bin/sh amazon/aws-cli:2.43.2 \
    -c 'aws s3 cp --only-show-errors "/dumps/$0" "s3://$BUCKET/$PREFIX$0"' "$name/${file##*/}"; then
    log "$name: copied to the bucket"
  else
    log "$name: copy to the bucket FAILED (the dump is kept on the server)"
    failed=1
  fi
done
exit "$failed"
