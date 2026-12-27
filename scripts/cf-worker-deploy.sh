#!/usr/bin/env bash
# Deploys the generated Worker (generated/cf/worker.ts) in front of a real D1
# database. Needs CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID.
#
# `nshc deploy --target cf` with NSHC_CF_REMOTE=1 now does this itself (and
# attaches the project's endpoint as a custom domain). This script remains for
# deploying under a Worker name of your choice.
#
# Before:  NSHC_CF_REMOTE=1 nshc deploy --target cf --entry https://<name>.<subdomain>.workers.dev
#
# usage: cf-worker-deploy.sh <project dir> <worker name> [mail from]
# Without a mail sender (a domain onboarded to Cloudflare Email Service) the
# Worker answers 503 to requests for a sign-in code.
set -euo pipefail
proj=$(cd "$1" && pwd) name=$2 mail_from=${3:-}
db=$(jq -r '.targets[] | select(.kind == "cf" and .status != "destroyed" and .status != "preview" and (.locator | startswith("d1:"))) | .locator' "$proj/.nshc/state.json" | tail -1 | sed 's/^d1://')
[ -n "$db" ] || { echo "no real D1 target in $proj/.nshc/state.json" >&2; exit 1; }
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
cp "$proj/generated/cf/worker.ts" "$work/worker.ts"
site=$(jq -r '.site.dir // empty' "$proj/generated/model.json")
# Cloudflare serves dot files too; .assetsignore keeps them out of the upload.
[ -z "$site" ] || [ -f "$proj/$site/.assetsignore" ] || printf '.*\n' > "$proj/$site/.assetsignore"
app=$(jq -r '.name // empty' "$proj/nsh.json" 2>/dev/null || true)
[ -n "$app" ] || app=$(basename "$proj")
jq -n --arg n "$name" --arg db "$db" --arg from "$mail_from" --arg site "${site:+$proj/$site}" \
  --arg app "$app" '{
  name: $n, main: "worker.ts", compatibility_date: "2026-12-01", workers_dev: true,
  d1_databases: [{binding: "DB", database_name: $n, database_id: $db}],
  vars: ({APP_NAME: $app} + (if $from != "" then {MAIL_FROM: $from} else {} end))
} + (if $from != "" then {send_email: [{name: "EMAIL"}]} else {} end)
  + (if $site != "" then {assets: {directory: $site, binding: "ASSETS", not_found_handling: "404-page"}} else {} end)' > "$work/wrangler.json"
(cd "$work" && npx --yes wrangler@4 deploy --config wrangler.json 2>&1 | grep -v '^$' | tail -8)
