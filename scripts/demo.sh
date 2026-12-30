#!/usr/bin/env bash
# The demo: Cloudflare -> AWS -> Cloudflare in three acts, against local stand-ins.
# Usage: scripts/demo.sh [workdir]   (needs Docker for postgres:16, and jq)
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
N="$ROOT/bin/nshc"
[ -x "$N" ] || (cd "$ROOT" && go build -o bin/nshc ./cmd/nshc)
WORK="${1:-$(mktemp -d)}"
APP="todo-$(date +%s)"
cd "$WORK"
say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
id_of() { jq -r '.[0].id'; }

say "Act 1 · deploy to Cloudflare"
"$N" init "$APP" --owner a@example.com
cd "$APP"
"$N" deploy --target cf --yes
"$N" members add b@example.com
"$N" deploy --yes
"$N" api --as a@example.com signin
"$N" api --as b@example.com signin
T1=$("$N" api --as a@example.com todos add title="发布第一个 NSH 应用" --json | id_of)
"$N" api --as a@example.com todos set "$T1" done=true >/dev/null
"$N" api --as a@example.com todos set "$T1" done=false >/dev/null
T2=$("$N" api --as a@example.com todos add title="临时任务" --json | id_of)
T3=$("$N" api --as b@example.com todos add title="仅 B 可见的采购单" --json | id_of)

say "Act 2 · migrate to AWS"
"$N" migrate --to aws --yes
"$N" api --as a@example.com todos set "$T1" done=true >/dev/null
"$N" api --as a@example.com todos rm "$T2"
T4=$("$N" api --as a@example.com todos add title="检查迁回后的数据" --json | id_of)
echo "old CF entry, write attempt by A:"
"$N" api --as a@example.com --target cf-01 todos add title=x || true

say "Act 3 · migrate back to a new D1 database"
"$N" migrate --to cf --yes
"$N" status

say "Result table (read through the API as each user)"
A=$("$N" api --as a@example.com todos list --json)
B=$("$N" api --as b@example.com todos list --json)
row() {
  local name=$1 id=$2 who=$3 json=$4
  local v
  v=$(jq -r --arg id "$id" 'map(select(.id==$id)) | if length==0 then "不存在" elif .[0].fields.done then "已完成" else "待办" end' <<<"$json")
  printf '%-4s %-26s %-2s %s\n' "$name" "$id" "$who" "$v"
}
row T1 "$T1" A "$A"
row T2 "$T2" A "$A"
row T3 "$T3" B "$B"
row T4 "$T4" A "$A"
printf 'A sees T3? %s\n' "$(jq --arg id "$T3" 'any(.[]; .id==$id)' <<<"$A")"

want="T1 已完成|T2 不存在|T3 待办|T4 待办"
got="T1 $(row T1 "$T1" A "$A" | awk '{print $4}')|T2 $(row T2 "$T2" A "$A" | awk '{print $4}')|T3 $(row T3 "$T3" B "$B" | awk '{print $4}')|T4 $(row T4 "$T4" A "$A" | awk '{print $4}')"
if [ "$got" = "$want" ] && [ "$(jq --arg id "$T3" 'any(.[]; .id==$id)' <<<"$A")" = false ]; then
  say "PASS · round trip CF → AWS → CF preserved updates, deletes, inserts and ownership"
else
  say "FAIL · got: $got"; exit 1
fi
echo "workdir: $WORK/$APP"
