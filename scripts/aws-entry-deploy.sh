#!/bin/sh
# Deploys the AWS entry function (cmd/nshc-entry) as a Lambda with a public
# Function URL. POC-grade: the database URL goes into the function's
# environment and the database must be reachable from Lambda.
#
# Before: a PostgreSQL the project was deployed to with
#   NSHC_PG_URL=<admin url> nshc deploy --target aws --yes
#   NSHC_PG_URL=<admin url> nshc entry-role > entry.dsn   (keep it private)
#
# usage: aws-entry-deploy.sh <project dir> <file with the entry DSN> <CA bundle .pem> [mail from] [mail region]
set -eu
proj=$1 dsn_file=$2 ca=$3 mail_from=${4:-} mail_region=${5:-}
name=${NSHC_FUNCTION:-nshc-poc-entry} role_name=${NSHC_ROLE:-${NSHC_FUNCTION:-nshc-poc-entry}}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT; umask 077

(cd "$root" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -ldflags="-s -w" -o "$work/bootstrap" ./cmd/nshc-entry)
cp "$ca" "$work/rds-ca.pem"
(cd "$work" && zip -q entry.zip bootstrap rds-ca.pem)
# An app with a site (site.static in cloud.ts): its files travel in the package
# and the entry serves them outside /api.
site=$(jq -r '.site.dir // empty' "$proj/generated/model.json")
if [ -n "$site" ]; then
  [ -f "$proj/$site/index.html" ] || { echo "site directory $proj/$site has no index.html; build the site first" >&2; exit 1; }
  mkdir "$work/site" && cp -R "$proj/$site/." "$work/site/"
  (cd "$work" && zip -q -r entry.zip site -x 'site/.*' -x '*/.*')
fi

# The DSN must verify the server against the bundled CA.
dsn=$(tr -d '\r\n' < "$dsn_file")
case "$dsn" in
  *sslrootcert=*) dsn=$(printf '%s' "$dsn" | sed 's#sslrootcert=[^&]*#sslrootcert=/var/task/rds-ca.pem#') ;;
  *\?*) dsn="${dsn}&sslrootcert=/var/task/rds-ca.pem" ;;
  *) dsn="${dsn}?sslmode=verify-full&sslrootcert=/var/task/rds-ca.pem" ;;
esac
app=$(jq -r '.name // empty' "$proj/nsh.json" 2>/dev/null || true)
[ -n "$app" ] || app=$(basename "$(cd "$proj" && pwd)")
jq -n --arg m "$(jq -c . "$proj/generated/model.json")" --arg d "$dsn" \
  --arg f "$mail_from" --arg r "$mail_region" --arg s "$site" \
  --arg a "$app" \
  '{Variables:({NSHC_MODEL:$m,NSHC_DATABASE_URL:$d,NSHC_APP_NAME:$a}
     + (if $s != "" then {NSHC_SITE_DIR:"/var/task/site"} else {} end)
     + (if $f != "" then {NSHC_MAIL_FROM:$f,NSHC_MAIL_REGION:$r} else {} end))}' > "$work/env.json"

if ! aws iam get-role --role-name "$role_name" >/dev/null 2>&1; then
  aws iam create-role --role-name "$role_name" --assume-role-policy-document \
    '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"lambda.amazonaws.com"},"Action":"sts:AssumeRole"}]}' >/dev/null
  aws iam attach-role-policy --role-name "$role_name" --policy-arn arn:aws:iam::aws:policy/service-role/AWSLambdaBasicExecutionRole
  aws iam put-role-policy --role-name "$role_name" --policy-name ses-send --policy-document \
    '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"ses:SendEmail","Resource":"*"}]}'
  sleep 10 # a new role is not usable at once
fi
role=$(aws iam get-role --role-name "$role_name" --query Role.Arn --output text)

if aws lambda get-function --function-name "$name" >/dev/null 2>&1; then
  aws lambda update-function-code --function-name "$name" --zip-file "fileb://$work/entry.zip" >/dev/null
  aws lambda wait function-updated-v2 --function-name "$name"
  aws lambda update-function-configuration --function-name "$name" --environment "file://$work/env.json" >/dev/null
else
  aws lambda create-function --function-name "$name" --runtime provided.al2023 --architectures arm64 \
    --handler bootstrap --role "$role" --zip-file "fileb://$work/entry.zip" --timeout 20 --memory-size 256 \
    --environment "file://$work/env.json" >/dev/null
  aws lambda wait function-active-v2 --function-name "$name"
fi
aws lambda wait function-updated-v2 --function-name "$name"
if ! aws lambda get-function-url-config --function-name "$name" >/dev/null 2>&1; then
  aws lambda create-function-url-config --function-name "$name" --auth-type NONE >/dev/null
fi
# A public Function URL needs both permissions.
aws lambda add-permission --function-name "$name" --statement-id url-public \
  --action lambda:InvokeFunctionUrl --principal '*' --function-url-auth-type NONE >/dev/null 2>&1 || true
aws lambda add-permission --function-name "$name" --statement-id url-invoke \
  --action lambda:InvokeFunction --principal '*' --invoked-via-function-url >/dev/null 2>&1 || true
aws lambda get-function-url-config --function-name "$name" --query FunctionUrl --output text
