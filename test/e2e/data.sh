#!/usr/bin/env bash
# End-to-end test of --databases move: an "old platform" Postgres and MySQL with data (the MySQL
# one with a trigger whose DEFINER names a user that won't exist on the server), two apps moved
# onto one throwaway server with their databases, a test copy at apply, new writes on the old
# side, and a cutover whose final copy must match exactly and restarts the apps. Needs Docker.
# Not run in CI.
#
# PAASOUT_E2E_RUNTIME picks the runtime: compose (default), kamal, dokku, coolify or dokploy.
# dokku runs Dokku's official image inside Docker-in-Docker (as dokku.sh does); coolify and
# dokploy install the real platform (as coolify.sh and dokploy.sh do, whose server images this
# reuses): 10-20 minutes and a few GB of downloads. Usage: PAASOUT_E2E_RUNTIME=kamal test/e2e/data.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
RUNTIME=${PAASOUT_E2E_RUNTIME:-compose}
WORK=$(mktemp -d)
NAME=paasout-e2e-data-$RUNTIME-$$
PORT=${PAASOUT_E2E_PORT:-}
cleanup() { [ -n "${PAASOUT_E2E_KEEP:-}" ] || docker rm -fv "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT
step() { printf '\n=== [%s] %s\n' "$RUNTIME" "$*"; }
fail() {
  printf 'E2E FAIL (%s): %s\n' "$RUNTIME" "$*" >&2
  if grep -qs toomanyrequests "$WORK"/*.ndjson "$WORK"/*.out; then
    printf 'NOTE: Docker Hub refused a pull (toomanyrequests): a rate limit, not necessarily a PaaSOut failure\n' >&2
  fi
  exit 1
}
skip() { printf 'E2E SKIP (%s): %s\n' "$RUNTIME" "$*" >&2; exit 0; }
H() { docker exec "$NAME" sh -c "$1"; } # the Docker-in-Docker container
S() { H "$1"; }                         # the server PaaSOut deploys to (it has a docker CLI)
SI() { docker exec -i "$NAME" sh -c "$1"; }
# The server image of a sibling test, from its Dockerfile heredoc (one source of truth).
server_image() { # tag script
  sed -n "/<<'DOCKERFILE'/,/^DOCKERFILE$/p" "test/e2e/$2" | sed '1d;$d' | docker build -q -t "$1" - >/dev/null
}
# The privileged "server" container, its ssh port on 127.0.0.1. With PAASOUT_E2E_REGISTRY_MIRROR
# (e.g. https://mirror.gcr.io) its Docker pulls Docker Hub images through that mirror, which
# avoids Docker Hub's anonymous rate limit (toomanyrequests).
start_server() { # image ssh-port
  docker create --privileged --name "$NAME" -p "127.0.0.1:${PORT}:$2" "$1" >/dev/null
  if [ -n "${PAASOUT_E2E_REGISTRY_MIRROR:-}" ]; then
    mkdir -p "$WORK/etc/docker"
    printf '{"registry-mirrors": ["%s"]}\n' "$PAASOUT_E2E_REGISTRY_MIRROR" > "$WORK/etc/docker/daemon.json"
    docker cp "$WORK/etc/docker" "$NAME:/etc/"
  fi
  docker start "$NAME" >/dev/null
}

case "$RUNTIME" in compose | kamal | dokku | coolify | dokploy) ;; *) fail "unknown runtime (compose, kamal, dokku, coolify, dokploy)" ;; esac
docker info >/dev/null 2>&1 || skip "Docker isn't available"

step "build paasout and the test server"
go build -o "$WORK/paasout" ./cmd/paasout
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
case "$RUNTIME" in
compose | kamal)
  docker build -q -t paasout-e2e-server -f test/e2e/server.Dockerfile test/e2e >/dev/null
  start_server paasout-e2e-server 22
  ;;
coolify)
  server_image paasout-e2e-platform coolify.sh
  start_server paasout-e2e-platform 22
  ;;
dokploy)
  server_image paasout-e2e-dokploy dokploy.sh
  start_server paasout-e2e-dokploy 22
  ;;
dokku)
  DOKKU_IMAGE=$(sed -n 's/^DOKKU_IMAGE=//p' test/e2e/dokku.sh)
  start_server docker:28-dind 2222
  ;;
esac
SSH_PORT=$(docker port "$NAME" | head -1 | sed 's/.*://') # a free port unless PAASOUT_E2E_PORT is set
for i in $(seq 1 60); do H 'docker info >/dev/null 2>&1' && break; sleep 1; done
if [ "$RUNTIME" = dokku ]; then
  docker image inspect "$DOKKU_IMAGE" >/dev/null 2>&1 || docker pull -q "$DOKKU_IMAGE" >/dev/null
  docker save "$DOKKU_IMAGE" | docker exec -i "$NAME" docker load -q >/dev/null
  H "docker run -d --name dokku -e DOKKU_HOSTNAME=dokku.me \
    -e DOKKU_HOST_ROOT=/var/lib/dokku/home/dokku -e DOKKU_LIB_HOST_ROOT=/var/lib/dokku/var/lib/dokku \
    -p 2222:22 -p 80:80 -p 443:443 -v /var/lib/dokku:/mnt/dokku -v /var/run/docker.sock:/var/run/docker.sock $DOKKU_IMAGE" >/dev/null
  until [ "$(H "docker inspect --format '{{.State.Health.Status}}' dokku")" = healthy ]; do sleep 2; done
  S() { docker exec "$NAME" docker exec dokku sh -c "$1"; }
  SI() { docker exec -i "$NAME" docker exec -i dokku sh -c "$1"; }
fi
SI 'install -d -m 700 /root/.ssh && cat > /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys' < "$WORK/key.pub"
IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")

step "the old platform's databases, with data"
S 'docker run -d --name old-pg -p 15432:5432 -e POSTGRES_USER=doadmin -e POSTGRES_PASSWORD=pg-old-pass-123 -e POSTGRES_DB=shop postgres:16 >/dev/null'
S 'docker run -d --name old-my -p 13306:3306 -e MYSQL_ROOT_PASSWORD=root-pass-123 -e MYSQL_DATABASE=blog -e MYSQL_USER=doadmin -e MYSQL_PASSWORD=my-old-pass-123 mysql:8.4 >/dev/null'
# Wait for real queries: both images report "ready" during first-boot initialisation, then restart.
for i in $(seq 1 90); do
  S "docker exec old-pg psql -U doadmin -d shop -Atc 'SELECT 1'" >/dev/null 2>&1 && sleep 3 && S "docker exec old-pg psql -U doadmin -d shop -Atc 'SELECT 1'" >/dev/null 2>&1 && break
  [ "$i" = 90 ] && { S 'docker logs old-pg 2>&1 | tail -5'; fail "the old Postgres didn't start"; }
  sleep 2
done
for i in $(seq 1 90); do
  S "docker exec old-my mysql -udoadmin -pmy-old-pass-123 blog -e 'SELECT 1'" >/dev/null 2>&1 && break
  [ "$i" = 90 ] && { S 'docker logs old-my 2>&1 | tail -5'; fail "the old MySQL didn't start"; }
  sleep 2
done
S "docker exec old-pg psql -U doadmin -d shop -qc \"CREATE TABLE orders(id serial primary key, total int); INSERT INTO orders(total) SELECT g FROM generate_series(1,500) g; CREATE TABLE users(id serial primary key, email text); INSERT INTO users(email) VALUES ('a@example.com'),('b@example.com');\""
S "docker exec old-my mysql -uroot -proot-pass-123 blog -e \"CREATE TABLE posts(id int auto_increment primary key, title varchar(50)); INSERT INTO posts(title) VALUES ('one'),('two'),('three'); CREATE TABLE audit(n int); CREATE DEFINER='doadmin'@'%' TRIGGER posts_ai AFTER INSERT ON posts FOR EACH ROW INSERT INTO audit VALUES (NEW.id);\" 2>/dev/null"

# The apps: built from a git repo on the server, except on Coolify and Dokploy, which clone
# inside their own containers (no file:// repo there): those run an image. E2E_APP marks each
# app's containers.
case "$RUNTIME" in
coolify | dokploy)
  SOURCE="    image: { registry_type: DOCKER_HUB, repository: nginx, tag: 1.27-alpine }
    http_port: 80"
  ;;
*)
  step "make a git repo for the test app inside the server"
  mkdir -p "$WORK/app/www" && cd "$WORK/app"
  printf 'hello\n' > www/index.html
  printf 'FROM busybox:1.36\nCOPY www /www\nCMD ["httpd", "-f", "-p", "8080", "-h", "/www"]\n' > Dockerfile
  git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
  git clone -q --bare . "$WORK/app.git" && cd "$ROOT"
  tar -C "$WORK" -cf - app.git | SI 'mkdir -p /srv && tar -C /srv -xf - && chown -R root:root /srv/app.git'
  SOURCE="    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    http_port: 8080"
  ;;
esac
spec() { # name, then env lines
  cat <<YAML
name: $1
envs:
  - { key: E2E_APP, value: $1 }
$2
services:
  - name: web
$SOURCE
YAML
}
spec shop "  - { key: DATABASE_URL, type: SECRET }" > "$WORK/shop.yaml"
# A scheduled job, on the runtimes that run it in a new container (cutover must pause it there).
case "$RUNTIME" in
compose | kamal | dokku)
  cat >> "$WORK/shop.yaml" <<YAML
jobs:
  - name: tick
    kind: SCHEDULED
    schedule: { cron: '0 3 * * *' }
    run_command: sleep 600
$SOURCE
YAML
  ;;
esac
spec blog "  - { key: DB_CONNECTION, value: mysql }
  - { key: DB_HOST, type: SECRET }
  - { key: DB_PASSWORD, type: SECRET }" > "$WORK/blog.yaml"
printf 'DATABASE_URL=postgres://doadmin:pg-old-pass-123@%s:15432/shop\n' "$IP" > "$WORK/shop.env"
printf 'DB_HOST=%s\nDB_PORT=13306\nDB_DATABASE=blog\nDB_USERNAME=doadmin\nDB_PASSWORD=my-old-pass-123\n' "$IP" > "$WORK/blog.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $SSH_PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "apply both apps with --databases move (test copies)"
$P plan "$WORK/shop.yaml" --runtime "$RUNTIME" --host root@127.0.0.1 --server e2e --env-file "$WORK/shop.env" --databases move -o "$WORK/shop-plan.json" > "$WORK/plan.out" || { cat "$WORK/plan.out"; fail "plan shop"; }
grep -q "copy-data-db" "$WORK/shop-plan.json" || fail "no data copy planned"
$P apply "$WORK/shop-plan.json" --yes --events > "$WORK/apply1.ndjson" 2>&1 || { tail -30 "$WORK/apply1.ndjson"; fail "apply shop"; }
$P plan "$WORK/blog.yaml" --runtime "$RUNTIME" --server e2e --env-file "$WORK/blog.env" --databases move -o "$WORK/blog-plan.json" > "$WORK/plan.out" || { cat "$WORK/plan.out"; fail "plan blog"; }
$P apply "$WORK/blog-plan.json" --yes --events > "$WORK/apply2.ndjson" 2>&1 || { tail -30 "$WORK/apply2.ndjson"; fail "apply blog"; }
grep -q "pg-old-pass-123\|my-old-pass-123" "$WORK"/apply*.ndjson && fail "an old database password leaked into the output"
grep -q "copied 2 tables, 502 rows.*every table's row count matches" "$WORK/apply1.ndjson" || { tail -20 "$WORK/apply1.ndjson"; fail "shop copy didn't verify"; }
grep -q "copied 2 tables, 3 rows.*every table's row count matches" "$WORK/apply2.ndjson" || { tail -20 "$WORK/apply2.ndjson"; fail "blog copy didn't verify"; }

# The app's web container (by its E2E_APP marker), and queries through the app's own settings,
# from a client container in the web container's network namespace: what the app sees.
web() { S "for c in \$(docker ps -q); do [ \"\$(docker exec \$c printenv E2E_APP 2>/dev/null)\" = $1 ] && echo \$c && break; done; true"; }
started() { S "docker inspect -f '{{.State.StartedAt}}' $1"; }
count() { # app table
  local c
  c=$(web "$1")
  [ -n "$c" ] || fail "no running container for $1"
  if [ "$1" = shop ]; then
    S "docker exec $c env | grep '^DATABASE_URL=' > /tmp/e2e-$1.env && docker run --rm --network container:$c --env-file /tmp/e2e-$1.env postgres:16 sh -c 'psql \"\$DATABASE_URL\" -Atc \"SELECT count(*) FROM $2\"'"
  else
    S "docker exec $c env | grep '^DB_' > /tmp/e2e-$1.env && docker run --rm --network container:$c --env-file /tmp/e2e-$1.env mysql:8.4 sh -c 'MYSQL_PWD=\"\$DB_PASSWORD\" mysql -N -B -h\"\$DB_HOST\" -P\"\$DB_PORT\" -u\"\$DB_USERNAME\" \"\$DB_DATABASE\" -e \"SELECT COUNT(*) FROM $2\"' 2>/dev/null"
  fi
}

step "the apps see their copied data, through the new databases"
SHOP=$(web shop) BLOG=$(web blog)
[ -n "$SHOP" ] && [ -n "$BLOG" ] || fail "the apps aren't running"
S "docker exec $SHOP env" > "$WORK/shop-env"
S "docker exec $BLOG env" > "$WORK/blog-env"
grep -q '^DATABASE_URL=postgres' "$WORK/shop-env" && ! grep -q "15432\|pg-old-pass-123" "$WORK/shop-env" || { cat "$WORK/shop-env"; fail "shop isn't pointed at its new database"; }
grep -q '^DB_PORT=3306$' "$WORK/blog-env" && grep -q '^DB_DATABASE=.' "$WORK/blog-env" && ! grep -q "^DB_HOST=$IP$" "$WORK/blog-env" || { cat "$WORK/blog-env"; fail "blog isn't pointed at its new database"; }
grep -q 'my-old-pass-123' "$WORK/blog-env" && fail "the old password reached the container"
[ "$(count shop orders)" = 500 ] || fail "orders not copied (the app sees $(count shop orders))"
[ "$(count blog posts)" = 3 ] || fail "posts not copied (the app sees $(count blog posts))"

step "new writes on the old platform, then cutover"
S "docker exec old-pg psql -U doadmin -d shop -qc 'INSERT INTO orders(total) SELECT g FROM generate_series(1,25) g'"
S "docker exec old-my mysql -uroot -proot-pass-123 blog -e \"INSERT INTO posts(title) VALUES ('four')\" 2>/dev/null"
BEFORE_SHOP=$(started "$SHOP") BEFORE_BLOG=$(started "$BLOG")
# Start the scheduled job as cron would, so it's running when cutover starts.
ticks() { S "docker ps --no-trunc --format '{{.Command}}' | grep -c 'sleep 600' || true"; }
schedule() { # the job's line, without its schedule and user
  case "$RUNTIME" in
  dokku) S "crontab -l -u dokku 2>/dev/null | sed -n 's/^0 3 \* \* \* //p'" ;;
  *) S "sed -n 's/^0 3 \* \* \* root //p' /etc/cron.d/paasout-shop 2>/dev/null || true" ;;
  esac
}
case "$RUNTIME" in
compose | kamal | dokku)
  TICK=$(schedule)
  [ -n "$TICK" ] || fail "the scheduled job isn't installed"
  printf '%s\n' "$TICK" | SI 'cat > /tmp/tick.sh'
  S 'nohup sh /tmp/tick.sh >/tmp/tick.log 2>&1 &'
  for i in $(seq 1 60); do [ "$(ticks)" = 0 ] || break; sleep 1; done
  [ "$(ticks)" != 0 ] || { S 'cat /tmp/tick.log'; fail "the scheduled job didn't start"; }
  ;;
esac
if $P cutover "$WORK/shop-plan.json" --non-interactive > "$WORK/cut.out" 2>&1; then fail "cutover ran without approval"; fi
grep -q "approve" "$WORK/cut.out" || { cat "$WORK/cut.out"; fail "no approval hint"; }
$P cutover "$WORK/shop-plan.json" --yes > "$WORK/cut1.out" 2>&1 || { cat "$WORK/cut1.out"; fail "cutover shop"; }
$P cutover "$WORK/blog-plan.json" --yes > "$WORK/cut2.out" 2>&1 || { cat "$WORK/cut2.out"; fail "cutover blog"; }
cat "$WORK/cut1.out" "$WORK/cut2.out"
grep -q "pg-old-pass-123\|my-old-pass-123" "$WORK"/cut*.out && fail "an old database password leaked into the output"
grep -q "copied 2 tables, 527 rows" "$WORK/cut1.out" && grep -q "copied 2 tables, 5 rows" "$WORK/cut2.out" || fail "the final copies didn't count every row"
if [ -n "${TICK:-}" ]; then
  [ "$(ticks)" = 0 ] || fail "cutover left a scheduled job running through the final copy"
  [ "$(schedule)" = "$TICK" ] || fail "the scheduled job wasn't turned back on after cutover"
  grep -q "paused.*cron" "$WORK/cut1.out" && grep -q "resumed.*cron" "$WORK/cut1.out" || fail "cutover didn't say it paused and resumed the scheduled job"
fi
grep -q "Restarted shop" "$WORK/cut1.out" && grep -q "Restarted blog" "$WORK/cut2.out" || fail "cutover didn't restart the apps"
# A restart may finish just after cutover returns (Coolify queues it; Swarm rolls a service).
restarted() { # app before
  for i in $(seq 1 60); do
    c=$(web "$1")
    [ -n "$c" ] && [ "$(started "$c")" != "$2" ] && return 0
    sleep 2
  done
  return 1
}
restarted shop "$BEFORE_SHOP" || fail "shop wasn't restarted"
restarted blog "$BEFORE_BLOG" || fail "blog wasn't restarted"
[ "$(count shop orders)" = 525 ] || fail "the final copy missed new orders (the app sees $(count shop orders))"
[ "$(count blog posts)" = 4 ] || fail "the final copy missed new posts (the app sees $(count blog posts))"
if [ "$RUNTIME" = compose ]; then
  step "backups: a dump now, readable, and the nightly cron"
  $P backup shop --server e2e > "$WORK/backup.out" 2>&1 || { cat "$WORK/backup.out"; fail "backup"; }
  cat "$WORK/backup.out"
  grep -q "pg-old-pass-123" "$WORK/backup.out" && fail "a password leaked into the backup output"
  S 'ls /etc/cron.d/ | grep -qx paasout-shop--backup' || fail "no nightly backup cron"
  dump=$(S 'ls -t /opt/paasout/backups/shop/dumps/*/*.sql.gz 2>/dev/null | head -1')
  [ -n "$dump" ] || fail "no dump on the server"
  S "gunzip -t $dump" || fail "the dump isn't a valid gzip"
  S "gunzip -c $dump" | grep -q "orders" || fail "the dump doesn't hold the orders table"
fi
printf '\nE2E PASSED (data, %s)\n' "$RUNTIME"
