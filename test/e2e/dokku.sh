#!/usr/bin/env bash
# End-to-end test of the dokku runtime through the real CLI. The "server" is Dokku's official
# image (dokku/dokku, https://dokku.com/docs/getting-started/install/docker/) running inside a
# privileged Docker-in-Docker container, with root reachable over ssh. Dokku is already there, so
# this doesn't cover the bootstrap install (that needs a real Ubuntu VM). Needs Docker and network
# access (Dokku plugins come from GitHub). Not run in CI. Usage: test/e2e/dokku.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
WORK=$(mktemp -d)
NAME=paasout-e2e-dokku-$$
PORT=${PAASOUT_E2E_PORT:-2224}
DOKKU_IMAGE=dokku/dokku:0.38.34
cleanup() { docker rm -fv "$NAME" >/dev/null 2>&1 || true; if [ -n "${E2E_KEEP:-}" ]; then echo "kept $WORK"; else rm -rf "$WORK"; fi; }
trap cleanup EXIT
step() { printf '\n=== %s\n' "$*"; }
fail() { printf 'E2E FAIL: %s\n' "$*" >&2; exit 1; }
H() { docker exec "$NAME" sh -c "$1"; }         # the Docker host
S() { docker exec "$NAME" docker exec dokku sh -c "$1"; } # the Dokku "server"

step "start Docker-in-Docker and Dokku's image inside it"
go build -o "$WORK/paasout" ./cmd/paasout
docker run -d --privileged --name "$NAME" -p "127.0.0.1:$PORT:2222" docker:28-dind >/dev/null
until H 'docker info' >/dev/null 2>&1; do sleep 1; done
docker image inspect "$DOKKU_IMAGE" >/dev/null 2>&1 || docker pull -q "$DOKKU_IMAGE" >/dev/null
docker save "$DOKKU_IMAGE" | docker exec -i "$NAME" docker load -q >/dev/null
H "docker run -d --name dokku -e DOKKU_HOSTNAME=dokku.me \
  -e DOKKU_HOST_ROOT=/var/lib/dokku/home/dokku -e DOKKU_LIB_HOST_ROOT=/var/lib/dokku/var/lib/dokku \
  -p 2222:22 -p 80:80 -p 443:443 -v /var/lib/dokku:/mnt/dokku -v /var/run/docker.sock:/var/run/docker.sock $DOKKU_IMAGE" >/dev/null
until [ "$(H "docker inspect --format '{{.State.Health.Status}}' dokku")" = healthy ]; do sleep 2; done
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
SI() { docker exec -i "$NAME" docker exec -i dokku sh -c "$1"; } # S with stdin
SI 'install -d -m 700 /root/.ssh && cat > /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys' < "$WORK/key.pub"

step "make a git repo for the test app inside the server"
mkdir -p "$WORK/app/www" && cd "$WORK/app"
printf 'hello from dokku\n' > www/index.html && printf 'ok\n' > www/up
# Dokku runs app.json tasks with /bin/bash, so the image needs bash (busybox has none).
printf 'FROM bash:5.2\nRUN apk add --no-cache busybox-extras\nCOPY www /www\nCMD ["busybox-extras", "httpd", "-f", "-p", "8080", "-h", "/www"]\n' > Dockerfile
git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
git clone -q --bare . "$WORK/app.git" && cd "$ROOT"
tar -C "$WORK" -cf - app.git | SI 'mkdir -p /srv && tar -C /srv -xf - && chown -R root:root /srv/app.git'

cat > "$WORK/shop.yaml" <<'YAML'
name: e2e-shop
region: nyc
envs:
  - { key: GREETING, value: 'costs $0' }
  - { key: API_SECRET, type: SECRET }
services:
  - name: web
    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    http_port: 8080
    instance_size_slug: apps-s-1vcpu-0.5gb
    health_check: { http_path: /up }
    envs:
      - { key: BUILD, value: '${_self.COMMIT_HASH}' }
      - { key: CACHE_URL, value: '${cache.REDIS_URL}' }
      - { key: CACHE_HOST, value: '${cache.HOSTNAME}' }
workers:
  - name: ticker
    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    instance_size_slug: apps-s-1vcpu-0.5gb
    run_command: sh -c 'while true; do echo tick; sleep 30; done'
jobs:
  - name: migrate
    kind: PRE_DEPLOY
    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    run_command: sh -c 'echo migrated; test -n "$API_SECRET"'
databases:
  - { name: cache, engine: REDIS, production: false }
domains:
  - { domain: e2e-shop.example.test, type: PRIMARY }
YAML
printf "API_SECRET=very-secret-value-123\n" > "$WORK/app.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "plan with the dokku runtime, then apply"
$P plan "$WORK/shop.yaml" --runtime dokku --host root@127.0.0.1 --server e2e --env-file "$WORK/app.env" -o "$WORK/plan.json" --json > "$WORK/out.json" || { cat "$WORK/out.json"; fail "plan"; }
grep -q '"install-dokku"' "$WORK/plan.json" && fail "Dokku is already there"
grep -q '"blockers": 0' "$WORK/plan.json" || { cat "$WORK/plan.json"; fail "unexpected blockers"; }
$P apply "$WORK/plan.json" --yes --events > "$WORK/apply.ndjson" || { tail -40 "$WORK/apply.ndjson"; fail "apply"; }
grep -q very-secret-value-123 "$WORK/apply.ndjson" && fail "a secret value leaked into the output"

step "check the app on the server"
S 'dokku ps:report e2e-shop' | tee "$WORK/ps"
grep -Eq 'Status web 1: +running' "$WORK/ps" || fail "web not running"
grep -Eq 'Status ticker 1: +running' "$WORK/ps" || fail "worker not running"
web=$(H 'docker ps --filter label=com.dokku.app-name=e2e-shop --filter label=com.dokku.process-type=web --format "{{.Names}}"' | head -1)
[ -n "$web" ] || fail "no web container"
H "docker exec $web env" > "$WORK/env"
grep -q "API_SECRET=very-secret-value-123" "$WORK/env" || fail "secret not in the container"
grep -q 'GREETING=costs \$0' "$WORK/env" || fail "literal \$ mangled"
grep -Eq "BUILD=[0-9a-f]{12}" "$WORK/env" || fail "commit hash binding not filled"
grep -Eq "CACHE_URL=redis://.*@dokku-redis-e2e-shop-cache:6379" "$WORK/env" || fail "the link didn't set CACHE_URL"
grep -q "CACHE_HOST=dokku-redis-e2e-shop-cache" "$WORK/env" || fail "HOSTNAME binding not filled"
grep -q PAASOUT_ "$WORK/env" && fail "PaaSOut's own settings leaked into the container"
S "curl -fsS -H 'Host: e2e-shop.example.test' http://127.0.0.1/" | grep -q "hello from dokku" || fail "Dokku's nginx doesn't route the domain"
# Dokku 0.38.34 has config:import: the secret goes in on stdin and lives in Dokku's config.
S 'dokku config:get e2e-shop API_SECRET' | grep -qx very-secret-value-123 || fail "the secret isn't in Dokku's config"
S 'test ! -e /opt/paasout/apps/e2e-shop/dokku.env' || fail "the env-file fallback was used though config:import exists"
grep -q "migrated" "$WORK/apply.ndjson" || fail "the predeploy task didn't run"

step "redeploy (plan again, apply again): idempotent"
$P plan "$WORK/shop.yaml" --runtime dokku --server e2e --env-file "$WORK/app.env" -o "$WORK/plan2.json" > /dev/null
$P apply "$WORK/plan2.json" --yes --events > "$WORK/apply2.ndjson" || { tail -40 "$WORK/apply2.ndjson"; fail "redeploy"; }
[ "$(S 'wc -l < /opt/paasout/apps/e2e-shop/releases.log')" -eq 2 ] || fail "expected two releases"
S 'dokku config:get e2e-shop API_SECRET' | grep -qx very-secret-value-123 || fail "secret lost on redeploy"
S "curl -fsS -H 'Host: e2e-shop.example.test' http://127.0.0.1/" | grep -q "hello" || fail "app down after redeploy"

step "a failing predeploy task leaves the running containers alone"
before=$(H "docker ps --filter label=com.dokku.app-name=e2e-shop --filter label=com.dokku.process-type=web --format '{{.ID}}'")
sed 's/test -n "$API_SECRET"/exit 1/' "$WORK/shop.yaml" > "$WORK/broken.yaml"
$P plan "$WORK/broken.yaml" --runtime dokku --server e2e --env-file "$WORK/app.env" -o "$WORK/broken-plan.json" > /dev/null
if $P apply "$WORK/broken-plan.json" --yes > "$WORK/broken.out" 2>&1; then fail "a failing migration must fail the deploy"; fi
[ "$(H "docker ps --filter label=com.dokku.app-name=e2e-shop --filter label=com.dokku.process-type=web --format '{{.ID}}'")" = "$before" ] || fail "the web container changed"
S "curl -fsS -H 'Host: e2e-shop.example.test' http://127.0.0.1/" | grep -q "hello" || fail "the app went down"

# What remove must leave alone: another app, service and directory whose names start with this app's.
S 'dokku apps:create e2e-shop-two && dokku redis:create e2e-shop-two-cache && mkdir -p /var/lib/dokku/data/storage/e2e-shop-two--uploads' > "$WORK/two.out" 2>&1 || { cat "$WORK/two.out"; fail "create another app"; }
others_untouched() {
  S 'dokku apps:exists e2e-shop-two && test -d /var/lib/dokku/data/storage/e2e-shop-two--uploads' >/dev/null 2>&1 || fail "remove touched another app"
  running dokku.redis.e2e-shop-two-cache || fail "remove touched another app's service"
}
running() { [ "$(H "docker inspect --format '{{.State.Running}}' $1 2>/dev/null || true")" = true ]; }
app_gone() {
  if S 'dokku apps:exists e2e-shop' >/dev/null 2>&1; then fail "remove left the Dokku app"; fi
  left=$(H 'docker ps -a --filter label=com.dokku.app-name=e2e-shop --format "{{.Names}}"')
  [ -z "$left" ] || fail "remove left the app's containers: $left"
}
UPLOADS=/var/lib/dokku/data/storage/e2e-shop--uploads
SERVICE=/var/lib/dokku/services/redis/e2e-shop-cache
# A persistent volume, mounted as deploy.sh does it, with a file in it and one in the database's data.
data() { S "mkdir -p $UPLOADS && touch $UPLOADS/file $SERVICE/data/marker && dokku storage:mount e2e-shop $UPLOADS:/uploads" >/dev/null || fail "add data"; }

step "remove: the app gone, its database and data kept"
data
$P remove e2e-shop --server e2e --yes > "$WORK/rm.out" 2>&1 || { cat "$WORK/rm.out"; fail "remove"; }
cat "$WORK/rm.out"
app_gone
running dokku.redis.e2e-shop-cache || fail "remove stopped the database without --delete-data"
S "test -f $UPLOADS/file && test -f $SERVICE/data/marker" || fail "remove deleted data without --delete-data"
grep -q "$SERVICE" "$WORK/rm.out" && grep -q "$UPLOADS" "$WORK/rm.out" || fail "remove didn't say where the kept data is"
others_untouched

grep -q '/opt/paasout/apps/e2e-shop/dokku-services' "$WORK/rm.out" || fail "remove didn't keep the list of its database services"

step "deploy again on the kept database, then remove with --delete-data: data gone"
$P plan "$WORK/shop.yaml" --runtime dokku --server e2e --env-file "$WORK/app.env" -o "$WORK/plan3.json" > /dev/null
$P apply "$WORK/plan3.json" --yes --events > "$WORK/apply3.ndjson" || { tail -40 "$WORK/apply3.ndjson"; fail "deploy after remove"; }
S "test -f $SERVICE/data/marker" || fail "deploying again didn't reuse the kept database"
data
$P remove e2e-shop --server e2e --delete-data --yes > "$WORK/rm2.out" 2>&1 || { cat "$WORK/rm2.out"; fail "remove --delete-data"; }
cat "$WORK/rm2.out"
app_gone
left=$(H 'docker ps -a --format "{{.Names}}"' | grep '^dokku\.redis\.e2e-shop-cache' || true)
[ -z "$left" ] || fail "--delete-data left the database's containers: $left"
left=$(S "ls -d $UPLOADS $SERVICE /opt/paasout/apps/e2e-shop 2>/dev/null || true")
[ -z "$left" ] || fail "--delete-data left data on the server: $left"
others_untouched

printf '\nE2E DOKKU PASSED\n'
