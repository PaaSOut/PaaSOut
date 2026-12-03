#!/usr/bin/env bash
# Build the site and deploy it to Cloudflare Pages (project "paasout", production branch main).
# Needs CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID in the environment (or in
# ~/.paasout-cloudflare). Run from anywhere: site/deploy.sh
# The deploy runs from site/ so Cloudflare picks up site/functions/ (the pre-launch gate).
set -euo pipefail
cd "$(dirname "$0")"
if [ -z "${CLOUDFLARE_API_TOKEN:-}" ] && [ -f "$HOME/.paasout-cloudflare" ]; then
  set -a; . "$HOME/.paasout-cloudflare"; set +a
fi
python3 build.py
npx --yes wrangler@4 pages deploy dist --project-name paasout --branch main --commit-dirty=true
