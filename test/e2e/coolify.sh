#!/usr/bin/env bash
# Optional end-to-end test of the coolify runtime: installs the real Coolify (official script) on
# a throwaway "server" (a privileged Docker-in-Docker container reachable over ssh), then plans
# and applies a small app through the real CLI, twice. Not part of CI: it downloads ~2 GB and
# takes 10-20 minutes. Needs Docker with ~4 GB of memory. Usage: test/e2e/coolify.sh
#
# The app uses images (nginx, busybox) rather than a git repo so the test needs nothing but
# Docker Hub. Coolify's installer expects systemd or OpenRC; the container gets small `service`,
# `systemctl` and `rc-update` shims that start and restart dockerd and sshd. If Coolify can't run
# here (e.g. Docker Desktop without enough memory), the script says so and exits 0 with SKIP.
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
WORK=$(mktemp -d)
NAME=paasout-e2e-coolify-$$
PORT=${PAASOUT_E2E_PORT:-}
KEEP=${PAASOUT_E2E_KEEP:-}
cleanup() { [ -n "$KEEP" ] || docker rm -fv "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT
step() { printf '\n=== %s\n' "$*"; }
fail() { printf 'E2E FAIL: %s\n' "$*" >&2; exit 1; }
skip() { printf 'E2E SKIP: %s\n' "$*" >&2; exit 0; }
S() { docker exec "$NAME" sh -c "$1"; }

docker info >/dev/null 2>&1 || skip "Docker isn't available"

step "build paasout and a server image that Coolify's installer accepts"
go build -o "$WORK/paasout" ./cmd/paasout
docker build -q -t paasout-e2e-platform - >/dev/null <<'DOCKERFILE'
FROM docker:28-dind
RUN apk add --no-cache openssh bash git curl openssl iproute2 jq procps \
 && ssh-keygen -A \
 && sed -i 's/^#\?PermitRootLogin.*/PermitRootLogin prohibit-password/' /etc/ssh/sshd_config \
 && mkdir -p /root/.ssh /etc/cron.d && chmod 700 /root/.ssh
# Init-system shims: "service docker restart" bounces dockerd (kept alive by the loop in start).
COPY --chmod=755 <<'SH' /usr/local/bin/service
#!/bin/sh
case "$1 $2" in
  "sshd status"|"ssh status") pgrep -x sshd >/dev/null ;;
  "sshd start"|"ssh start") pgrep -x sshd >/dev/null || /usr/sbin/sshd ;;
  "docker restart"|"docker stop") pkill -x dockerd; sleep 3
    for i in $(seq 1 60); do docker info >/dev/null 2>&1 && exit 0; sleep 1; done; exit 1 ;;
  "docker status"|"docker start") docker info >/dev/null 2>&1 ;;
  *) exit 0 ;;
esac
SH
COPY --chmod=755 <<'SH' /usr/local/bin/rc-update
#!/bin/sh
exit 0
SH
COPY --chmod=755 <<'SH' /usr/local/bin/start
#!/bin/sh
/usr/sbin/sshd
while true; do dockerd-entrypoint.sh dockerd >>/var/log/dockerd.log 2>&1; sleep 1; done &
exec sleep infinity
SH
ENTRYPOINT ["/usr/local/bin/start"]
DOCKERFILE
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
docker run -d --privileged --name "$NAME" -p "127.0.0.1:${PORT}:22" paasout-e2e-platform >/dev/null
PORT=$(docker port "$NAME" 22/tcp | head -1 | sed 's/.*://')  # a free port unless PAASOUT_E2E_PORT is set
docker cp "$WORK/key.pub" "$NAME:/root/.ssh/authorized_keys"
S 'chown root:root /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys'
for i in $(seq 1 60); do S 'docker info >/dev/null 2>&1' && break; sleep 1; done

cat > "$WORK/app.yaml" <<'YAML'
name: e2e-cool
region: nyc
envs:
  - { key: GREETING, value: 'costs $0' }
  - { key: API_SECRET, type: SECRET }
services:
  - name: web
    image: { registry_type: DOCKER_HUB, repository: nginx, tag: 1.27-alpine }
    http_port: 80
    instance_size_slug: apps-s-1vcpu-0.5gb
    envs:
      - { key: CACHE_URL, value: '${cache.REDIS_URL}' }
workers:
  - name: ticker
    image: { registry_type: DOCKER_HUB, repository: busybox, tag: '1.36' }
    instance_size_slug: apps-s-1vcpu-0.5gb
    run_command: sh -c 'while true; do echo "tick $GREETING"; sleep 30; done'
jobs:
  - name: migrate
    kind: PRE_DEPLOY
    image: { registry_type: DOCKER_HUB, repository: nginx, tag: 1.27-alpine }
    run_command: sh -c 'date > /tmp/migrated'
databases:
  - { name: cache, engine: REDIS, production: false }
YAML
printf "API_SECRET=very-secret-value-123\n" > "$WORK/app.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "plan: Coolify isn't installed yet"
$P plan "$WORK/app.yaml" --runtime coolify --host root@127.0.0.1 --server e2e --env-file "$WORK/app.env" -o "$WORK/plan.json" --json > "$WORK/out.json" || { cat "$WORK/out.json"; fail "plan"; }
grep -q '"install-coolify"' "$WORK/plan.json" || fail "the plan must install Coolify"
grep -q '"coolify-token"' "$WORK/plan.json" || fail "the plan must get a token"

step "apply: install Coolify, then deploy (10-20 minutes)"
if ! $P apply "$WORK/plan.json" --yes --events > "$WORK/apply.ndjson" 2>&1; then
  tail -40 "$WORK/apply.ndjson"
  if grep -q "installing Coolify failed" "$WORK/apply.ndjson"; then skip "Coolify's installer doesn't run in this Docker-in-Docker container"; fi
  fail "apply"
fi
grep -q very-secret-value-123 "$WORK/apply.ndjson" && fail "a secret value leaked into the output"
S 'stat -c %a /opt/paasout/coolify/api-token' | grep -q 600 || fail "API token file permissions"
S 'grep -q ROOT_USER_PASSWORD /opt/paasout/coolify/admin.env' || fail "no admin login kept"

API='curl -fsS -H "Authorization: Bearer $(cat /opt/paasout/coolify/api-token)" http://127.0.0.1:8000/api/v1'
step "check the app in Coolify and on the server"
S "$API/applications" > "$WORK/apps.json"
[ "$(jq '[.[] | select(.name | startswith("e2e-cool-"))] | length' "$WORK/apps.json")" = 2 ] || { cat "$WORK/apps.json"; fail "expected 2 applications"; }
container_with() { S "for c in \$(docker ps -q); do docker exec \$c env 2>/dev/null | grep -q '$1' && echo \$c && break; done"; }
WEB=$(container_with 'CACHE_URL=')  # the web container (the worker has no CACHE_URL)
[ -n "$WEB" ] || fail "no web container"
S "docker exec $WEB env" > "$WORK/env"
grep -q '^API_SECRET=very-secret-value-123$' "$WORK/env" || fail "secret not in the container"
grep -q 'GREETING=costs \$0' "$WORK/env" || fail "literal \$ mangled"
grep -q '^CACHE_URL=redis://' "$WORK/env" || fail "database binding not filled"
grep -q PAASOUT_ "$WORK/env" && fail "PaaSOut's own settings leaked into the container"
S "docker exec $WEB cat /tmp/migrated" >/dev/null || fail "the pre-deploy job didn't run"
S 'docker logs $(docker ps -q --filter ancestor=busybox:1.36 | head -1) 2>&1' | grep -q 'tick costs \$0' || fail "the worker's command isn't running"
HOST=$(jq -r '.[] | select(.name=="e2e-cool-web") | .fqdn' "$WORK/apps.json" | tr ',' '\n' | grep sslip.io | sed -E 's#^https?://##; s#/.*##' | head -1)
[ -n "$HOST" ] || fail "no preview hostname"
code=$(S "curl -s -o /dev/null -w '%{http_code}' -H 'Host: $HOST' http://127.0.0.1/")
case "$code" in 200|301|302|307|308) ;; *) fail "Coolify's proxy didn't route $HOST (HTTP $code)";; esac

step "apply again: updates, never duplicates"
$P plan "$WORK/app.yaml" --runtime coolify --server e2e --env-file "$WORK/app.env" -o "$WORK/plan2.json" > /dev/null
grep -q '"install-coolify"' "$WORK/plan2.json" && fail "Coolify must be detected the second time"
$P apply "$WORK/plan2.json" --yes > "$WORK/apply2.out" 2>&1 || { tail -30 "$WORK/apply2.out"; fail "second apply"; }
S "$API/applications" > "$WORK/apps2.json"
[ "$(jq '[.[] | select(.name | startswith("e2e-cool-"))] | length' "$WORK/apps2.json")" = 2 ] || fail "applications duplicated"
[ "$(S "$API/databases" | jq '[.[] | select(.name == "e2e-cool-cache")] | length')" = 1 ] || fail "database duplicated"
S 'test -f /opt/paasout/apps/e2e-cool/paasout.json' || fail "no manifest"

step "a Render app with a disk: the volume survives a redeploy"
mkdir -p "$WORK/e2e-vol" # the app is named after the blueprint's directory
cat > "$WORK/e2e-vol/render.yaml" <<'YAML'
services:
  - type: web
    name: e2e-vol
    runtime: image
    image:
      url: docker.io/library/nginx:1.27-alpine
    envVars:
      - key: E2E_VOL
        value: "1"
      - key: POcoolify
        value: "80"
    disk:
      name: uploads
      mountPath: /usr/share/nginx/html/uploads
      sizeGB: 1
YAML
$P plan "$WORK/e2e-vol/render.yaml" --runtime coolify --server e2e --env-file "$WORK/app.env" -o "$WORK/vol-plan.json" > "$WORK/vol-plan.out" || { cat "$WORK/vol-plan.out"; fail "plan the disk app"; }
grep -q '"id": "volumes"' "$WORK/vol-plan.json" || fail "no volumes action"
$P apply "$WORK/vol-plan.json" --yes > "$WORK/vol-apply.out" 2>&1 || { tail -30 "$WORK/vol-apply.out"; fail "apply the disk app"; }
vol_container() { for i in $(seq 1 90); do c=$(container_with 'E2E_VOL='); [ -n "$c" ] && [ "$c" != "${1:-}" ] && { echo "$c"; return 0; }; sleep 2; done; return 1; }
VOL=$(vol_container) || fail "the disk app isn't running"
S "docker exec $VOL sh -c 'echo kept > /usr/share/nginx/html/uploads/f.txt'" || fail "can't write to the volume"
$P plan "$WORK/e2e-vol/render.yaml" --runtime coolify --server e2e --env-file "$WORK/app.env" -o "$WORK/vol-plan2.json" > /dev/null
$P apply "$WORK/vol-plan2.json" --yes > "$WORK/vol-apply2.out" 2>&1 || { tail -30 "$WORK/vol-apply2.out"; fail "redeploy the disk app"; }
VOL2=$(vol_container "$VOL") || { echo "note: the redeploy kept the same container"; VOL2=$VOL; }
[ "$(S "docker exec $VOL2 cat /usr/share/nginx/html/uploads/f.txt")" = kept ] || fail "the volume's file didn't survive the redeploy"

step "verify reads a coolify app"
$P verify e2e-vol --server e2e > "$WORK/verify.out" 2>&1 || true
grep -q "containers run by coolify" "$WORK/verify.out" || { cat "$WORK/verify.out"; fail "verify can't read a coolify app"; }

step "remove the disk app: data kept, the other app untouched"
$P remove e2e-vol --server e2e --yes > "$WORK/rm.out" 2>&1 || { cat "$WORK/rm.out"; fail "remove"; }
cat "$WORK/rm.out"
S "$API/applications" > "$WORK/apps3.json"
[ "$(jq '[.[] | select(.name | startswith("e2e-vol-"))] | length' "$WORK/apps3.json")" = 0 ] || { cat "$WORK/apps3.json"; fail "the removed app is still in Coolify"; }
[ "$(jq '[.[] | select(.name | startswith("e2e-cool-"))] | length' "$WORK/apps3.json")" = 2 ] || fail "remove touched another app"
S 'docker volume ls --format "{{.Name}}"' | grep -q 'e2e-vol--uploads' || fail "remove deleted the volume without --delete-data"

step "remove the first app with --delete-data"
$P remove e2e-cool --server e2e --delete-data --yes > "$WORK/rm2.out" 2>&1 || { cat "$WORK/rm2.out"; fail "remove --delete-data"; }
[ "$(S "$API/applications" | jq '[.[] | select(.name | startswith("e2e-cool-"))] | length')" = 0 ] || fail "the first app is still in Coolify"
[ "$(S "$API/databases" | jq '[.[] | select(.name == "e2e-cool-cache")] | length')" = 0 ] || fail "--delete-data left the database"

printf '\nE2E PASSED (coolify)\n'
