#!/bin/sh
# Example --switch-cmd: moves the fixed entry hostname from a Worker custom
# domain to a CNAME (for instance a CloudFront distribution in front of the
# AWS entry). nshc runs it right after Switch.
#
# Cloudflare refuses a record while the Worker domain exists, so the domain is
# detached first: for a few seconds the hostname points nowhere (522). Measured
# once: three failed requests at one request a second (docs/verification.md).
#
# Set: CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID
#      NSHC_ZONE_ID   zone of the hostname
#      NSHC_HOSTNAME  the fixed entry, e.g. todo.example.com
#      NSHC_CNAME_TO  where it should point
set -eu
api=https://api.cloudflare.com/client/v4
cfg=$(mktemp); trap 'rm -f "$cfg"' EXIT; chmod 600 "$cfg"
printf 'header = "Authorization: Bearer %s"\n' "$CLOUDFLARE_API_TOKEN" > "$cfg"
dom_resp=$(curl -fsS -m 30 -K "$cfg" "$api/accounts/$CLOUDFLARE_ACCOUNT_ID/workers/domains?hostname=$NSHC_HOSTNAME")
printf '%s\n' "$dom_resp" | jq -e '.success == true' >/dev/null
id=$(printf '%s\n' "$dom_resp" | jq -r '.result[0].id // empty')
if [ -n "$id" ]; then
  curl -fsS -m 30 -X DELETE -K "$cfg" "$api/accounts/$CLOUDFLARE_ACCOUNT_ID/workers/domains/$id" -o /dev/null -w 'detach worker domain: %{http_code}\n'
fi
rec_resp=$(curl -fsS -m 30 -K "$cfg" "$api/zones/$NSHC_ZONE_ID/dns_records?type=CNAME&name=$NSHC_HOSTNAME")
printf '%s\n' "$rec_resp" | jq -e '.success == true' >/dev/null
rec_id=$(printf '%s\n' "$rec_resp" | jq -r '.result[0].id // empty')
payload=$(jq -n --arg n "$NSHC_HOSTNAME" --arg c "$NSHC_CNAME_TO" '{type:"CNAME",name:$n,content:$c,proxied:false,ttl:60,comment:"nshc fixed entry"}')
if [ -n "$rec_id" ]; then
  resp=$(printf '%s\n' "$payload" | curl -fsS -m 30 -X PUT -K "$cfg" -H 'content-type: application/json' -d @- "$api/zones/$NSHC_ZONE_ID/dns_records/$rec_id")
else
  resp=$(printf '%s\n' "$payload" | curl -fsS -m 30 -K "$cfg" -H 'content-type: application/json' -d @- "$api/zones/$NSHC_ZONE_ID/dns_records")
fi
printf '%s\n' "$resp" | jq -c '{cname_updated:.success,errors}'
printf '%s\n' "$resp" | jq -e '.success == true' >/dev/null
