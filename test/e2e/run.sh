#!/usr/bin/env bash
# End-to-end test: migrates two apps onto one throwaway "server" (a local Docker-in-Docker
# container reachable over ssh) through the real CLI: plan, apply, a second app on the same
# server, and an idempotent redeploy. Needs Docker. Usage: test/e2e/run.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
WORK=$(mktemp -d)
NAME=paasout-e2e-$$
PORT=${PAASOUT_E2E_PORT:-2222}
cleanup() { [ -n "${PAASOUT_E2E_KEEP:-}" ] || docker rm -fv "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT
step() { printf '\n=== %s\n' "$*"; }
fail() { printf 'E2E FAIL: %s\n' "$*" >&2; exit 1; }

step "build paasout and the test server"
go build -o "$WORK/paasout" ./cmd/paasout
docker build -q -t paasout-e2e-server -f test/e2e/server.Dockerfile test/e2e >/dev/null
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
docker create --privileged --name "$NAME" -p "127.0.0.1:$PORT:22" paasout-e2e-server >/dev/null
# PAASOUT_E2E_REGISTRY_MIRROR (e.g. https://mirror.gcr.io): pull Docker Hub images through a mirror.
if [ -n "${PAASOUT_E2E_REGISTRY_MIRROR:-}" ]; then
  mkdir -p "$WORK/etc/docker"
  printf '{"registry-mirrors": ["%s"]}\n' "$PAASOUT_E2E_REGISTRY_MIRROR" > "$WORK/etc/docker/daemon.json"
  docker cp "$WORK/etc/docker" "$NAME:/etc/"
fi
docker start "$NAME" >/dev/null
docker cp "$WORK/key.pub" "$NAME:/root/.ssh/authorized_keys"
docker exec "$NAME" sh -c 'chown root:root /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys'
until docker exec "$NAME" docker info >/dev/null 2>&1; do sleep 1; done

step "make a git repo for the test app inside the server"
mkdir -p "$WORK/app/www" && cd "$WORK/app"
printf 'hello from paasout\n' > www/index.html && printf 'ok\n' > www/up
printf 'FROM busybox:1.36\nCOPY www /www\nCMD ["httpd", "-f", "-p", "8080", "-h", "/www"]\n' > Dockerfile
git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
git clone -q --bare . "$WORK/app.git" && cd "$ROOT"
docker cp "$WORK/app.git" "$NAME:/srv/app.git"

spec() { # name
cat <<YAML
name: $1
region: nyc
envs:
  - { key: GREETING, value: 'costs \$0' }
  - { key: API_SECRET, type: SECRET }
services:
  - name: web
    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    http_port: 8080
    instance_size_slug: apps-s-1vcpu-0.5gb
    health_check: { http_path: /up }
    envs:
      - { key: BUILD, value: '\${_self.COMMIT_HASH}' }
      - { key: CACHE_URL, value: '\${cache.REDIS_URL}' }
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
    run_command: sh -c 'echo migrated'
databases:
  - { name: cache, engine: REDIS, production: false }
domains:
  - { domain: $1.example.test, type: PRIMARY }
YAML
}
spec e2e-shop > "$WORK/shop.yaml"
spec e2e-blog > "$WORK/blog.yaml"
printf "API_SECRET=very-secret-value-123\n" > "$WORK/app.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "first app: plan against the existing server, then apply"
$P plan "$WORK/shop.yaml" --host root@127.0.0.1 --server e2e --env-file "$WORK/app.env" -o "$WORK/shop-plan.json" --json > "$WORK/out.json" || { cat "$WORK/out.json"; fail "plan"; }
grep -q '"install-docker"' "$WORK/shop-plan.json" && fail "Docker is already there"
grep -q '"id": "edge"' "$WORK/shop-plan.json" || fail "first app must set up the edge"
$P apply "$WORK/shop-plan.json" --yes --events > "$WORK/apply.ndjson" || { tail -30 "$WORK/apply.ndjson"; fail "apply"; }
grep -q very-secret-value-123 "$WORK/apply.ndjson" && fail "a secret value leaked into the output"

step "check the first app on the server"
S() { docker exec "$NAME" sh -c "$1"; }
S 'cd /opt/paasout/apps/e2e-shop && docker compose ps --format "{{.Service}} {{.State}}"' | tee "$WORK/ps"
grep -q "web running" "$WORK/ps" && grep -q "ticker running" "$WORK/ps" && grep -q "cache running" "$WORK/ps" || fail "containers not running"
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello from paasout" || fail "the edge can't reach the app"
S 'cd /opt/paasout/apps/e2e-shop && docker compose exec -T web env' > "$WORK/env"
grep -q "API_SECRET=very-secret-value-123" "$WORK/env" || fail "secret not in the container"
grep -q 'GREETING=costs \$0' "$WORK/env" || fail "literal \$ mangled"
grep -Eq "BUILD=[0-9a-f]{12}" "$WORK/env" || fail "commit hash binding not filled"
grep -q "CACHE_URL=redis://cache:6379" "$WORK/env" || fail "database binding not filled"
grep -q PAASOUT_ "$WORK/env" && fail "PaaSOut's own settings leaked into the container"
code=$(S "curl -s -o /dev/null -w '%{http_code}' -H 'Host: e2e-shop.example.test' http://127.0.0.1/")
[ "$code" = 308 ] || fail "edge didn't route the domain (got $code, want the HTTPS redirect)"
S 'stat -c %a /opt/paasout/apps/e2e-shop/secrets.env' | grep -q 600 || fail "secrets.env permissions"

step "second app onto the same server"
$P plan "$WORK/blog.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/blog-plan.json" --json > "$WORK/out.json" || { cat "$WORK/out.json"; fail "plan 2"; }
grep -q '"e2e-shop"' "$WORK/blog-plan.json" || fail "the second plan doesn't see the first app"
grep -q '"id": "edge"' "$WORK/blog-plan.json" && fail "the edge must be set up only once"
$P apply "$WORK/blog-plan.json" --yes --events > "$WORK/apply2.ndjson" || { tail -30 "$WORK/apply2.ndjson"; fail "apply 2"; }
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-blog--web:8080/' | grep -q "hello" || fail "second app unreachable"
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello" || fail "first app broke"

step "a domain clash is a blocker"
sed 's/e2e-blog.example.test/e2e-shop.example.test/; s/name: e2e-blog/name: e2e-clash/' "$WORK/blog.yaml" > "$WORK/clash.yaml"
$P plan "$WORK/clash.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/clash-plan.json" > /dev/null
grep -q '"domain-clash"' "$WORK/clash-plan.json" || fail "no domain clash detected"

step "redeploy the first app (plan again, apply again)"
$P plan "$WORK/shop.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/shop-plan2.json" > /dev/null
$P apply "$WORK/shop-plan2.json" --yes > /dev/null || fail "redeploy"
[ "$(S 'wc -l < /opt/paasout/apps/e2e-shop/releases.log')" -eq 2 ] || fail "expected two releases"

step "a failing pre-deploy job leaves the running release alone"
before=$(S 'grep PAASOUT_TAG= /opt/paasout/apps/e2e-shop/.env')
sed "s/echo migrated/echo boom; exit 1/" "$WORK/shop.yaml" > "$WORK/shop-broken.yaml"
$P plan "$WORK/shop-broken.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/broken-plan.json" > /dev/null
if $P apply "$WORK/broken-plan.json" --yes > "$WORK/broken.out" 2>&1; then fail "a failing migration must fail the deploy"; fi
grep -q "pre-deploy job migrate failed" "$WORK/broken.out" || { cat "$WORK/broken.out"; fail "unclear failure message"; }
[ "$(S 'grep PAASOUT_TAG= /opt/paasout/apps/e2e-shop/.env')" = "$before" ] || fail "the failed release was promoted"
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello" || fail "the app went down"

step "a release that crash-loops is rolled back automatically"
sed 's/^    http_port: 8080/    http_port: 8080\n    run_command: sh -c "echo crashing; exit 1"/' "$WORK/shop.yaml" > "$WORK/shop-crash.yaml"
$P plan "$WORK/shop-crash.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/crash-plan.json" > /dev/null
if $P apply "$WORK/crash-plan.json" --yes > "$WORK/crash.out" 2>&1; then cat "$WORK/crash.out"; fail "a crash-looping release must fail the deploy"; fi
grep -q "rolled back to the previous release" "$WORK/crash.out" || { tail -20 "$WORK/crash.out"; fail "no rollback"; }
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello" || fail "the previous release isn't serving after the rollback"

step "routes Caddy rejects leave the live routes, the edge and the release alone"
$P plan "$WORK/shop.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/shop-plan3.json" > /dev/null
$P apply "$WORK/shop-plan3.json" --yes > /dev/null || fail "redeploy of the good release"
before=$(S 'grep PAASOUT_TAG= /opt/paasout/apps/e2e-shop/.env')
S 'cd /opt/paasout/apps/e2e-shop && cp Caddyfile.tmpl Caddyfile.tmpl.good && printf "bogus.example.test {\n\tnot_a_directive\n}\n" >> Caddyfile.tmpl'
if S '/opt/paasout/apps/e2e-shop/deploy.sh' > "$WORK/caddy.out" 2>&1; then cat "$WORK/caddy.out"; fail "routes Caddy rejects must fail the deploy"; fi
grep -q "Caddy rejected" "$WORK/caddy.out" || { tail -20 "$WORK/caddy.out"; fail "the deploy failed for another reason"; }
S 'grep -q not_a_directive /opt/paasout/apps/e2e-shop/Caddyfile' && fail "the rejected routes were left in place"
[ "$(S 'grep PAASOUT_TAG= /opt/paasout/apps/e2e-shop/.env')" = "$before" ] || fail "the release was promoted although Caddy rejected its routes"
S 'docker restart paasout-edge-caddy-1 >/dev/null && sleep 3 && docker exec paasout-edge-caddy-1 caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile' || fail "the edge no longer starts or reloads"
code=$(S "curl -s -o /dev/null -w '%{http_code}' -H 'Host: e2e-blog.example.test' http://127.0.0.1/")
[ "$code" = 308 ] || fail "another app's routes broke (got $code)"
S 'cd /opt/paasout/apps/e2e-shop && mv Caddyfile.tmpl.good Caddyfile.tmpl'

step "a Render app: deploy on push and a persistent volume"
# Its repo URL is GitHub's; the server's git maps it to the local bare repo.
S 'chown -R root:root /srv/app.git' # docker cp kept the host's owner, which git refuses
S 'git config --global url."file:///srv/app.git".insteadOf https://github.com/acme/push-app.git && git config --global --add url."file:///srv/app.git".insteadOf https://github.com/acme/push-app'
mkdir -p "$WORK/e2e-push" # the app is named after the blueprint's directory
cat > "$WORK/e2e-push/render.yaml" <<'YAML'
services:
  - type: web
    name: e2e-push
    runtime: docker
    repo: https://github.com/acme/push-app
    branch: main
    dockerfilePath: ./Dockerfile
    envVars:
      - key: PORT
        value: "8080"
    disk:
      name: uploads
      mountPath: /www/uploads
      sizeGB: 1
YAML
$P plan "$WORK/e2e-push/render.yaml" --server e2e --env-file "$WORK/app.env" -o "$WORK/push-plan.json" > "$WORK/push-plan.out" || { cat "$WORK/push-plan.out"; fail "plan render app"; }
grep -q '"id": "deploy-on-push"' "$WORK/push-plan.json" || fail "no deploy-on-push action"
grep -q '"id": "volumes"' "$WORK/push-plan.json" || fail "no volumes action"
$P apply "$WORK/push-plan.json" --yes --events > "$WORK/push.ndjson" 2>&1 || { tail -30 "$WORK/push.ndjson"; fail "apply render app"; }
pushweb() { S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-push--e2e-push:8080/'"$1"; }
pushweb "" | grep -q "hello from paasout" || fail "the render app isn't serving"
S 'cd /opt/paasout/apps/e2e-push && docker compose exec -T e2e-push sh -c "echo kept > /www/uploads/f.txt"' || fail "can't write to the volume"
CRON=/etc/cron.d/paasout-e2e-push--autodeploy
S "test -f $CRON" || fail "no deploy-on-push cron file"
POLL=$(S "grep -m1 '^\\* ' $CRON | cut -d' ' -f7-") # the schedule line, without its schedule and user
[ -n "$POLL" ] || fail "no schedule line in the deploy-on-push cron file"
S "$POLL" ; S 'tail -3 /opt/paasout/apps/e2e-push/autodeploy.log' || fail "the poller wrote no log"
[ "$(S 'wc -l < /opt/paasout/apps/e2e-push/releases.log')" -eq 1 ] || fail "the poller redeployed an unchanged branch"
S 'rm -rf /tmp/push && git clone -q /srv/app.git /tmp/push && cd /tmp/push && echo "hello v2" > www/index.html && git -c user.email=e2e@example.com -c user.name=e2e commit -qam v2 && git push -q origin main'
S "$POLL" || true
pushweb "" | grep -q "hello v2" || { S 'tail -20 /opt/paasout/apps/e2e-push/autodeploy.log'; fail "a push wasn't deployed"; }
pushweb "uploads/f.txt" | grep -q kept || fail "the volume's file didn't survive the redeploy"
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello" || fail "another app broke"

step "remove the render app: data kept, other apps untouched"
$P remove e2e-push --server e2e --yes > "$WORK/remove.out" 2>&1 || { cat "$WORK/remove.out"; fail "remove"; }
cat "$WORK/remove.out"
S 'test -d /opt/paasout/apps/e2e-push' && fail "the app's directory is still there"
S "test -f $CRON" && fail "the deploy-on-push cron file is still there"
S 'docker volume inspect e2e-push--uploads >/dev/null' || fail "remove deleted the volume without --delete-data"
S 'docker exec paasout-edge-caddy-1 wget -qO- http://e2e-shop--web:8080/' | grep -q "hello" || fail "remove broke another app"
code=$(S "curl -s -o /dev/null -w '%{http_code}' -H 'Host: e2e-blog.example.test' http://127.0.0.1/")
[ "$code" = 308 ] || fail "remove broke another app's routes (got $code)"

step "inventory"
$P servers list
printf '\nE2E PASSED\n'
