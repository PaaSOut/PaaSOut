#!/usr/bin/env bash
# End-to-end test of a buildpack app (no Dockerfile) on the compose runtime: the Node example with
# a dev Postgres, built on the server by Cloud Native Buildpacks. Needs Docker; pulls the Heroku
# builder image (large) inside the test server.
set -euo pipefail
cd "$(dirname "$0")/../.."
WORK=$(mktemp -d)
NAME=paasout-e2e-bp-$$
PORT=${PAASOUT_E2E_PORT:-2226}
cleanup() { docker rm -fv "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT
fail() { printf 'E2E FAIL: %s\n' "$*" >&2; exit 1; }
S() { docker exec "$NAME" sh -c "$1"; }

go build -o "$WORK/paasout" ./cmd/paasout
docker build -q -t paasout-e2e-server -f test/e2e/server.Dockerfile test/e2e >/dev/null
ssh-keygen -q -t ed25519 -N '' -f "$WORK/key"
docker run -d --privileged --name "$NAME" -p "127.0.0.1:$PORT:22" paasout-e2e-server >/dev/null
docker cp "$WORK/key.pub" "$NAME:/root/.ssh/authorized_keys"
S 'chown root:root /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys'
until S 'docker info' >/dev/null 2>&1; do sleep 1; done

# The example as its own repo, served to the server over file://.
mkdir -p "$WORK/repo" && cp -R examples/node-postgres/. "$WORK/repo/" && cd "$WORK/repo"
git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
git clone -q --bare . "$WORK/repo.git" && cd - >/dev/null
docker cp "$WORK/repo.git" "$NAME:/srv/node.git"
sed -e "s|github: { repo: hillelcoren/paasout, branch: main, deploy_on_push: true }|git: { repo_clone_url: 'file:///srv/node.git', branch: main }|" \
    -e "s|source_dir: examples/node-postgres|source_dir: /|" examples/node-postgres/.do/app.yaml > "$WORK/app.yaml"

export PAASOUT_HOME="$WORK/home" PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
"$WORK/paasout" plan "$WORK/app.yaml" --host root@127.0.0.1 --server bp -o "$WORK/plan.json" >/dev/null
"$WORK/paasout" apply "$WORK/plan.json" --yes > "$WORK/apply.out" 2>&1 || { tail -40 "$WORK/apply.out"; fail "apply"; }
for i in $(seq 1 30); do out=$(S 'docker exec paasout-edge-caddy-1 wget -qO- http://example-node--web:8080/' 2>/dev/null || true); [ -n "$out" ] && break; sleep 2; done
echo "$out"
if ! echo "$out" | grep -q "hello from node on example-node: 1 visits"; then
  tail -15 "$WORK/apply.out"
  S 'cd /opt/paasout/apps/example-node && docker compose ps -a && docker compose logs --tail=30 web'
  fail "the buildpack app didn't answer with its database"
fi
printf '\nE2E PASSED (buildpack)\n'
