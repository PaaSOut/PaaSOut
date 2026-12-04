#!/usr/bin/env bash
# The golden path, on a REAL DigitalOcean account: three App Platform-style apps (Node, Python, Go,
# each with Postgres) moved onto ONE new droplet running Coolify, through the real CLI. It creates
# a droplet (billed hourly by DigitalOcean while it exists) and deletes it at the end unless
# --keep is given.
#
#   export DIGITALOCEAN_TOKEN=...        # droplet + ssh_key scopes
#   echo "PAASOUT_GIT_TOKEN=github_pat_..." > golden.env   # while the repo is private: Coolify adds a
#     deploy key, so a fine-grained token with Administration: Read and write (and Contents: Read)
#   test/golden/do-to-coolify.sh --i-understand-this-costs-money [--keep] [--env-file golden.env]
set -euo pipefail
cd "$(dirname "$0")/../.."
KEEP=0 OK=0 ENVFILE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --keep) KEEP=1 ;;
    --i-understand-this-costs-money) OK=1 ;;
    --env-file) ENVFILE=$(cd "$(dirname "$2")" && pwd)/$(basename "$2"); shift ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
  shift
done
[ "$OK" = 1 ] || { echo "This creates a real droplet on your DigitalOcean account. Re-run with --i-understand-this-costs-money." >&2; exit 2; }
[ -n "${DIGITALOCEAN_TOKEN:-}" ] || { echo "export DIGITALOCEAN_TOKEN first" >&2; exit 2; }
WORK=$(mktemp -d)
export PAASOUT_HOME="$WORK/home"
SERVER="paasout-golden-$(date +%m%d%H%M)"
go build -o "$WORK/paasout" ./cmd/paasout
P="$WORK/paasout"
env_flag=(); [ -n "$ENVFILE" ] && env_flag=(--env-file "$ENVFILE")

cleanup() {
  if [ "$KEEP" = 0 ]; then
    id=$(python3 -c "import json,sys; s=[x for x in json.load(open('$PAASOUT_HOME/servers.json'))['servers'] if x['name']=='$SERVER']; print(s[0]['id'] if s else '')" 2>/dev/null || true)
    if [ -n "$id" ]; then
      echo "deleting droplet $SERVER ($id)"
      curl -fsS -X DELETE -H "Authorization: Bearer $DIGITALOCEAN_TOKEN" "https://api.digitalocean.com/v2/droplets/$id" >/dev/null && echo "deleted"
    fi
  else
    echo "kept $SERVER: delete it in the DigitalOcean console when done"
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

first=1
for lang in node python go; do
  echo "=== $lang"
  if [ "$first" = 1 ]; then
    target=(--new --provider digitalocean --server "$SERVER" --runtime coolify)
    first=0
  else
    target=(--server "$SERVER" --runtime coolify)
  fi
  $P plan "examples/$lang-postgres" "${target[@]}" "${env_flag[@]}" --current-cost 22 -o "$WORK/$lang.json"
  $P apply "$WORK/$lang.json" --yes
  addr=$(python3 -c "import json; print([x for x in json.load(open('$PAASOUT_HOME/servers.json'))['servers'] if x['name']=='$SERVER'][0]['address'])")
  url="https://example-$lang.$addr.sslip.io/"
  for i in $(seq 1 60); do body=$(curl -fsS --max-time 10 "$url" 2>/dev/null || true); [ -n "$body" ] && break; sleep 10; done
  echo "$body"
  echo "$body" | grep -q "hello from $lang" || { echo "GOLDEN FAIL: $lang didn't answer on $url" >&2; exit 1; }
  second=$(curl -fsS --max-time 10 "$url")
  echo "$second" | grep -q "2 visits\|[0-9] visits" || { echo "GOLDEN FAIL: $lang database not counting" >&2; exit 1; }
done
$P servers inspect "$SERVER"
echo "GOLDEN PASSED"
