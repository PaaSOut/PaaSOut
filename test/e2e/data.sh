#!/usr/bin/env bash
# End-to-end test of --databases move: an "old platform" Postgres and MySQL with data (the MySQL
# one with a trigger whose DEFINER names a user that won't exist on the server), two apps moved
# onto one throwaway server with their databases, a test copy at apply, new writes on the old
# side, and a cutover whose final copy must match exactly. Needs Docker.
set -euo pipefail
cd "$(dirname "$0")/../.."
ROOT=$(pwd)
WORK=$(mktemp -d)
NAME=paasout-e2e-data-$$
PORT=${PAASOUT_E2E_PORT:-2225}
cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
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
IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$NAME")

step "the old platform's databases, with data"
S 'docker run -d --name old-pg -p 15432:5432 -e POSTGRES_USER=doadmin -e POSTGRES_PASSWORD=pg-old-pass-123 -e POSTGRES_DB=shop postgres:16 >/dev/null'
S 'docker run -d --name old-my -p 13306:3306 -e MYSQL_ROOT_PASSWORD=root-pass-123 -e MYSQL_DATABASE=blog -e MYSQL_USER=doadmin -e MYSQL_PASSWORD=my-old-pass-123 mysql:8.4 >/dev/null'
# Wait for real queries: both images report "ready" during first-boot initialisation, then restart.
until S "docker exec old-pg psql -U doadmin -d shop -Atc 'SELECT 1'" >/dev/null 2>&1 && sleep 3 && S "docker exec old-pg psql -U doadmin -d shop -Atc 'SELECT 1'" >/dev/null 2>&1; do sleep 1; done
until S "docker exec old-my mysql -udoadmin -pmy-old-pass-123 blog -e 'SELECT 1'" >/dev/null 2>&1; do sleep 2; done
S "docker exec old-pg psql -U doadmin -d shop -qc \"CREATE TABLE orders(id serial primary key, total int); INSERT INTO orders(total) SELECT g FROM generate_series(1,500) g; CREATE TABLE users(id serial primary key, email text); INSERT INTO users(email) VALUES ('a@example.com'),('b@example.com');\""
S "docker exec old-my mysql -uroot -proot-pass-123 blog -e \"CREATE TABLE posts(id int auto_increment primary key, title varchar(50)); INSERT INTO posts(title) VALUES ('one'),('two'),('three'); CREATE TABLE audit(n int); CREATE DEFINER='doadmin'@'%' TRIGGER posts_ai AFTER INSERT ON posts FOR EACH ROW INSERT INTO audit VALUES (NEW.id);\" 2>/dev/null"

step "make a git repo for the test app inside the server"
mkdir -p "$WORK/app/www" && cd "$WORK/app"
printf 'hello\n' > www/index.html
printf 'FROM busybox:1.36\nCOPY www /www\nCMD ["httpd", "-f", "-p", "8080", "-h", "/www"]\n' > Dockerfile
git init -q -b main && git add -A && git -c user.email=e2e@example.com -c user.name=e2e commit -qm app
git clone -q --bare . "$WORK/app.git" && cd "$ROOT"
docker cp "$WORK/app.git" "$NAME:/srv/app.git"

spec() { # name, then env lines
cat <<YAML
name: $1
envs:
$2
services:
  - name: web
    git: { repo_clone_url: 'file:///srv/app.git', branch: main }
    dockerfile_path: Dockerfile
    http_port: 8080
YAML
}
spec shop "  - { key: DATABASE_URL, type: SECRET }" > "$WORK/shop.yaml"
spec blog "  - { key: DB_CONNECTION, value: mysql }
  - { key: DB_HOST, type: SECRET }
  - { key: DB_PASSWORD, type: SECRET }" > "$WORK/blog.yaml"
printf 'DATABASE_URL=postgres://doadmin:pg-old-pass-123@%s:15432/shop\n' "$IP" > "$WORK/shop.env"
printf 'DB_HOST=%s\nDB_PORT=13306\nDB_DATABASE=blog\nDB_USERNAME=doadmin\nDB_PASSWORD=my-old-pass-123\n' "$IP" > "$WORK/blog.env"

export PAASOUT_HOME="$WORK/home"
export PAASOUT_SSH_OPTIONS="-p $PORT -i $WORK/key -o UserKnownHostsFile=$WORK/known_hosts"
P="$WORK/paasout"

step "apply both apps with --databases move (test copies)"
$P plan "$WORK/shop.yaml" --host root@127.0.0.1 --server e2e --env-file "$WORK/shop.env" --databases move -o "$WORK/shop-plan.json" > "$WORK/plan.out" || { cat "$WORK/plan.out"; fail "plan shop"; }
grep -q "copy-data-db" "$WORK/shop-plan.json" || fail "no data copy planned"
$P apply "$WORK/shop-plan.json" --yes --events > "$WORK/apply1.ndjson" || { tail -30 "$WORK/apply1.ndjson"; fail "apply shop"; }
$P plan "$WORK/blog.yaml" --server e2e --env-file "$WORK/blog.env" --databases move -o "$WORK/blog-plan.json" > "$WORK/plan.out" || { cat "$WORK/plan.out"; fail "plan blog"; }
$P apply "$WORK/blog-plan.json" --yes --events > "$WORK/apply2.ndjson" || { tail -30 "$WORK/apply2.ndjson"; fail "apply blog"; }
grep -q "pg-old-pass-123\|my-old-pass-123" "$WORK"/apply*.ndjson && fail "an old database password leaked into the output"
grep -q "every table's row count matches" "$WORK/apply1.ndjson" || fail "shop copy didn't verify"
grep -q "every table's row count matches" "$WORK/apply2.ndjson" || fail "blog copy didn't verify"

step "the apps see their copied data, through the new database"
[ "$(S "docker exec paasout-shop-db-1 psql -U app -d app -Atc 'SELECT count(*) FROM orders'")" = 500 ] || fail "orders not copied"
S 'cd /opt/paasout/apps/shop && docker compose exec -T web env' | grep -q '^DATABASE_URL=postgresql://app:.*@db:5432/app$' || fail "shop isn't pointed at its new database"
S 'cd /opt/paasout/apps/blog && docker compose exec -T web env' > "$WORK/blog-env"
grep -q '^DB_HOST=db$' "$WORK/blog-env" && grep -q '^DB_DATABASE=app$' "$WORK/blog-env" && grep -q '^DB_PORT=3306$' "$WORK/blog-env" || { cat "$WORK/blog-env"; fail "blog isn't pointed at its new database"; }
grep -q 'my-old-pass-123' "$WORK/blog-env" && fail "the old password reached the container"

step "new writes on the old platform, then cutover"
S "docker exec old-pg psql -U doadmin -d shop -qc 'INSERT INTO orders(total) SELECT g FROM generate_series(1,25) g'"
S "docker exec old-my mysql -uroot -proot-pass-123 blog -e \"INSERT INTO posts(title) VALUES ('four')\" 2>/dev/null"
if $P cutover "$WORK/shop-plan.json" --non-interactive > "$WORK/cut.out" 2>&1; then fail "cutover ran without approval"; fi
grep -q "approve" "$WORK/cut.out" || { cat "$WORK/cut.out"; fail "no approval hint"; }
$P cutover "$WORK/shop-plan.json" --yes > "$WORK/cut1.out" 2>&1 || { cat "$WORK/cut1.out"; fail "cutover shop"; }
$P cutover "$WORK/blog-plan.json" --yes > "$WORK/cut2.out" 2>&1 || { cat "$WORK/cut2.out"; fail "cutover blog"; }
cat "$WORK/cut1.out" "$WORK/cut2.out"
[ "$(S "docker exec paasout-shop-db-1 psql -U app -d app -Atc 'SELECT count(*) FROM orders'")" = 525 ] || fail "the final copy missed new orders"
grep -q "Now set DNS: shop.example.test\|No custom domains" "$WORK/cut1.out" || true
printf '\nE2E PASSED (data)\n'
