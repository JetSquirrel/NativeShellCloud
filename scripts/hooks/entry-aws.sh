#!/bin/sh
# Example --entry-cmd for `nshc migrate --to aws`: gives the entry function a
# database role on the target being prepared, then deploys the function.
# nshc runs it after Prepare and before Freeze, with NSHC_PROJECT and
# NSHC_TARGET set (see docs/real-cloud.md).
#
# Set: NSHC_SECRETS  a private directory for the DSN (mode 700)
#      NSHC_CA       CA bundle the function verifies the database with
#      NSHC_FUNCTION Lambda function name
#      NSHC_MAIL_FROM, NSHC_MAIL_REGION  optional, a verified SES sender
set -eu; umask 077
root=$(cd "$(dirname "$0")/../.." && pwd)
dsn="$NSHC_SECRETS/entry-$NSHC_TARGET.dsn"
"$root/bin/nshc" -C "$NSHC_PROJECT" entry-role --target "$NSHC_TARGET" 2>/dev/null | grep '^postgres' > "$dsn"
"$root/scripts/aws-entry-deploy.sh" "$NSHC_PROJECT" "$dsn" "$NSHC_CA" "${NSHC_MAIL_FROM:-}" "${NSHC_MAIL_REGION:-}"
