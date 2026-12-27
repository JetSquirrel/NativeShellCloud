# Services

`cloud.ts` declares what an app needs, never the cloud product behind it. Each platform builds it from its own.

Written by `make services` from the capability sets deploy decides by. Do not edit it: a test fails when it differs.

| | `cf` | `aws` | `docker` |
|---|---|---|---|
| **auth** | Email Service | SES | your SMTP server |
| **collection** | D1 | DynamoDB / RDS PostgreSQL | your PostgreSQL |
| **storage** | R2 | S3 | a directory of the Docker machine |
| **site** | Workers static assets | Lambda package | container image |
| **api** | Worker | Lambda | container |

## auth

Members sign in with a code mailed to them. In `cloud.ts`: `auth.emailOTP()`.

`auth.emailOTP({ signup: 'open' })` runs only on `cf`. Elsewhere it is refused before anything is made.

## collection

Records that only their owner reads and writes. In `cloud.ts`: `collection({ ... }).owner()`.

`.owner({ enforce: 'database' })` runs only on `aws/postgres`, `docker`. Elsewhere it is refused before anything is made.

On `aws` a new target takes DynamoDB, or RDS PostgreSQL when cloud.ts needs what DynamoDB cannot do or `NSHC_PG_URL` names a server.
To choose: `--target aws/dynamodb` or `--target aws/postgres`.

## storage

Files that only their owner reads and writes. In `cloud.ts`: `storage({ maxSize: '20MB' }).owner()`.

## site

The app's web files, at the same address as the API. In `cloud.ts`: `site.static('dir')`.

## api

The HTTP API in front of the others, the same on every cloud.
