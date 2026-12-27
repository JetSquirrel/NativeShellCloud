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
api=https://api.cloudflare.com/client/v4; H="Authorization: Bearer $CLOUDFLARE_API_TOKEN"
id=$(curl -fsS -m 30 -H "$H" "$api/accounts/$CLOUDFLARE_ACCOUNT_ID/workers/domains?hostname=$NSHC_HOSTNAME" | jq -r '.result[0].id // empty')
if [ -n "$id" ]; then
  curl -fsS -m 30 -X DELETE -H "$H" "$api/accounts/$CLOUDFLARE_ACCOUNT_ID/workers/domains/$id" -o /dev/null -w 'detach worker domain: %{http_code}\n'
fi
resp=$(jq -n --arg n "$NSHC_HOSTNAME" --arg c "$NSHC_CNAME_TO" '{type:"CNAME",name:$n,content:$c,proxied:false,ttl:60,comment:"nshc fixed entry"}' |
  curl -fsS -m 30 -H "$H" -H 'content-type: application/json' -d @- "$api/zones/$NSHC_ZONE_ID/dns_records")
printf '%s\n' "$resp" | jq -c '{cname_created:.success,errors}'
printf '%s\n' "$resp" | jq -e '.success == true' >/dev/null
