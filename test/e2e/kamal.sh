#!/usr/bin/env bash
# End-to-end test of the kamal runtime: migrates an app onto a throwaway "server" (a local
# Docker-in-Docker container reachable over ssh, as in run.sh) through the real CLI. Kamal runs
# on that server from its official image and deploys to it over ssh to itself. Needs Docker and
# network access (it pulls the Kamal, kamal-proxy, registry and redis images). Not run in CI.
# Usage: test/e2e/kamal.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
WORK=$(mktemp -d)
NAME=paasout-e2e-kamal-$$
PORT=${PAASOUT_E2E_PORT:-2223}
cleanup() { docker rm -fv "$NAME" >/dev/null 2>&1 || true; if [ -n "${E2E_KEEP:-}" ]; then echo "kept $WORK"; else rm -rf "$WORK"; fi; }
trap cleanup EXIT
step() { printf '\n=== %s\n' "$*"; }
fail() { printf 'E2E FAIL: %s\n' "$*" >&2; exit 1; }
S() { docker exec "$NAME" sh -c "$1"; }

step "build paasout and the test server"
go build -o "$WORK/paasout" ./cmd/paasout
docker build -q -t paasout-e2e-server -f test/e2e/server.Dockerfile test/e2e >/dev/null
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
docker run -d --privileged --name "$NAME" -p "127.0.0.1:$PORT:22" paasout-e2e-server >/dev/null
docker cp "$WORK/key.pub" "$NAME:/root/.ssh/authorized_keys"
S 'chown root:root /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys'
until S 'docker info' >/dev/null 2>&1; do sleep 1; done

step "make a git repo for the test app inside the server"
mkdir -p "$WORK/app/www" && cd "$WORK/app"
printf 'hello from kamal\n' > www/index.html && printf 'ok\n' > www/up
printf 'FROM busybox:1.36\nCOPY www /www\nCMD ["httpd", "-f", "-p", "8080", "-h", "/www"]\n' > Dockerfile
git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
git clone -q --bare . "$WORK/app.git" && cd "$ROOT"
docker cp "$WORK/app.git" "$NAME:/srv/app.git"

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
    run_command: sh -c 'echo migrated $API_SECRET_LEN; test -n "$API_SECRET"'
databases:
  - { name: cache, engine: REDIS, production: false }
domains:
  - { domain: e2e-shop.example.test, type: PRIMARY }
YAML
printf "API_SECRET=very-secret-value-123\n" > "$WORK/app.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "plan with the kamal runtime, then apply"
$P plan "$WORK/shop.yaml" --runtime kamal --host root@127.0.0.1 --server e2e --env-file "$WORK/app.env" -o "$WORK/plan.json" --json > "$WORK/out.json" || { cat "$WORK/out.json"; fail "plan"; }
grep -q '"blockers": 0' "$WORK/plan.json" || { cat "$WORK/plan.json"; fail "unexpected blockers"; }
$P apply "$WORK/plan.json" --yes --events > "$WORK/apply.ndjson" || { tail -40 "$WORK/apply.ndjson"; fail "apply"; }
grep -q very-secret-value-123 "$WORK/apply.ndjson" && fail "a secret value leaked into the output"

step "check the app on the server"
web=$(S 'docker ps --filter label=service=e2e-shop --filter label=role=web --format "{{.Names}}"' | head -1)
[ -n "$web" ] || { S 'docker ps -a'; fail "no web container"; }
S 'docker ps --format "{{.Names}}"' | tee "$WORK/ps"
grep -q '^e2e-shop-ticker-' "$WORK/ps" || fail "worker role not running"
grep -q '^e2e-shop-cache$' "$WORK/ps" || fail "redis accessory not running"
grep -q '^kamal-proxy$' "$WORK/ps" || fail "kamal-proxy not running"
S "docker exec $web env" > "$WORK/env"
grep -q "API_SECRET=very-secret-value-123" "$WORK/env" || fail "secret not in the container"
grep -q 'GREETING=costs \$0' "$WORK/env" || fail "literal \$ mangled"
grep -Eq "BUILD=[0-9a-f]{12}" "$WORK/env" || fail "commit hash binding not filled"
grep -q "CACHE_URL=redis://e2e-shop-cache:6379" "$WORK/env" || fail "database binding not filled"
grep -q PAASOUT_ "$WORK/env" && fail "PaaSOut's own settings leaked into the container"
S "docker exec $web wget -qO- http://e2e-shop-cache:6379 2>&1 || true" > /dev/null
S "docker run --rm --network kamal busybox:1.36 wget -qO- http://$web:8080/" | grep -q "hello from kamal" || fail "app unreachable on the kamal network"
code=$(S "curl -s -o /dev/null -w '%{http_code}' -H 'Host: e2e-shop.example.test' http://127.0.0.1/")
[ "$code" = 301 ] || [ "$code" = 308 ] || fail "kamal-proxy didn't route the domain (got $code, want the HTTPS redirect)"
S 'stat -c %a /opt/paasout/apps/e2e-shop/.kamal/secrets' | grep -q 600 || fail ".kamal/secrets permissions"
S 'grep -q "API_SECRET=\$API_SECRET" /opt/paasout/apps/e2e-shop/.kamal/secrets' && fail ".kamal/secrets has no values"
grep -q "migrated" "$WORK/apply.ndjson" || fail "the pre-deploy job didn't run on the first deploy"

step "redeploy (plan again, apply again): idempotent"
$P plan "$WORK/shop.yaml" --runtime kamal --server e2e --env-file "$WORK/app.env" -o "$WORK/plan2.json" > /dev/null
$P apply "$WORK/plan2.json" --yes --events > "$WORK/apply2.ndjson" || { tail -40 "$WORK/apply2.ndjson"; fail "redeploy"; }
[ "$(S 'wc -l < /opt/paasout/apps/e2e-shop/releases.log')" -eq 2 ] || fail "expected two releases"
grep -q "PaaSOut: running migrate" "$WORK/apply2.ndjson" || fail "the pre-deploy hook didn't run"
[ "$(S 'docker ps --filter name=e2e-shop-cache --format x | wc -l')" -eq 1 ] || fail "the accessory was booted twice"

step "a failing pre-deploy job leaves the running version alone"
before=$(S 'cat /opt/paasout/apps/e2e-shop/.version')
sed 's/test -n "$API_SECRET"/exit 1/' "$WORK/shop.yaml" > "$WORK/broken.yaml"
$P plan "$WORK/broken.yaml" --runtime kamal --server e2e --env-file "$WORK/app.env" -o "$WORK/broken-plan.json" > /dev/null
if $P apply "$WORK/broken-plan.json" --yes > "$WORK/broken.out" 2>&1; then fail "a failing migration must fail the deploy"; fi
[ "$(S 'cat /opt/paasout/apps/e2e-shop/.version')" = "$before" ] || fail "the failed version was promoted"
S "docker run --rm --network kamal busybox:1.36 wget -qO- http://\$(docker ps --filter label=service=e2e-shop --filter label=role=web --format '{{.Names}}' | head -1):8080/" | grep -q "hello" || fail "the app went down"

# What remove must leave alone: another app whose name starts with this one's, and what apps share.
S 'docker run -d --name e2e-shop-two-cache busybox:1.36 sleep 3600 >/dev/null && mkdir -p /opt/paasout/volumes/e2e-shop-two/uploads'
others_untouched() {
  S 'docker ps --format "{{.Names}}"' > "$WORK/ps-after"
  grep -q '^e2e-shop-two-cache$' "$WORK/ps-after" && S 'test -d /opt/paasout/volumes/e2e-shop-two/uploads' || fail "remove touched another app"
  grep -q '^kamal-proxy$' "$WORK/ps-after" && grep -q '^paasout-registry$' "$WORK/ps-after" || { cat "$WORK/ps-after"; fail "remove stopped what other apps share"; }
}
containers_gone() {
  S 'docker ps -a --format "{{.Names}}"' | grep -v '^e2e-shop-two-' | grep '^e2e-shop-' > "$WORK/left" && { cat "$WORK/left"; fail "remove left the app's containers"; }
  return 0
}
data() { S 'mkdir -p /opt/paasout/volumes/e2e-shop/uploads && touch /opt/paasout/volumes/e2e-shop/uploads/file /root/e2e-shop-cache/data/marker'; }

step "remove: containers gone (the database's too), data kept"
data
$P remove e2e-shop --server e2e --yes > "$WORK/rm.out" 2>&1 || { cat "$WORK/rm.out"; fail "remove"; }
cat "$WORK/rm.out"
containers_gone
S 'test -f /root/e2e-shop-cache/data/marker && test -f /opt/paasout/volumes/e2e-shop/uploads/file' || fail "remove deleted data without --delete-data"
grep -q '/root/e2e-shop-cache/data' "$WORK/rm.out" || fail "remove didn't say where the kept data is"
others_untouched

step "deploy again, then remove with --delete-data: data gone"
$P plan "$WORK/shop.yaml" --runtime kamal --server e2e --env-file "$WORK/app.env" -o "$WORK/plan3.json" > /dev/null
$P apply "$WORK/plan3.json" --yes --events > "$WORK/apply3.ndjson" || { tail -40 "$WORK/apply3.ndjson"; fail "deploy after remove"; }
data
$P remove e2e-shop --server e2e --delete-data --yes > "$WORK/rm2.out" 2>&1 || { cat "$WORK/rm2.out"; fail "remove --delete-data"; }
cat "$WORK/rm2.out"
containers_gone
left=$(S 'ls -d /root/e2e-shop-cache /opt/paasout/volumes/e2e-shop /opt/paasout/apps/e2e-shop 2>/dev/null || true')
[ -z "$left" ] || fail "--delete-data left data on the server: $left"
others_untouched

printf '\nE2E KAMAL PASSED\n'
