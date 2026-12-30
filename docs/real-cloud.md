# Running on real clouds

By default every target is a local stand-in and no cloud account is touched. This page is how to run the same
commands against a real Cloudflare account and a real AWS account. Read [Limits](#limits) before you use it for
anything you care about.

## Switches

`nshc` uses a real database only when told to, by environment:

| Variable | Effect |
|---|---|
| `NSHC_CF_REMOTE=1` | `cf` targets are real D1 databases, reached through the D1 REST API. Needs `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID` |
| `NSHC_PG_URL=<admin url>` | `aws` targets are on PostgreSQL, as databases on that server instead of the Docker one |
| `NSHC_AWS_REMOTE=1` | `aws` targets are made in the AWS account by nshc, through the `aws` command line and its credentials: a DynamoDB table per target, or with `aws/postgres` an RDS PostgreSQL instance for the project (unless `NSHC_PG_URL` names a server), and a Lambda with a function URL per target. Region: `NSHC_AWS_REGION`, or the CLI's own |

`--target aws` takes DynamoDB for a new target, and PostgreSQL when `cloud.ts` asks the database to enforce ownership
or `NSHC_PG_URL` is set. A target that exists stays on the database it has. `--target aws/dynamodb` and
`--target aws/postgres` choose. Without `NSHC_AWS_REMOTE` the table is in a local DynamoDB container (`nshc-ddb`, or
the endpoint of `NSHC_DDB_ENDPOINT`).

A shell that merely holds a Cloudflare token creates nothing: `NSHC_CF_REMOTE` must be set as well. `nshc deploy`
and `nshc migrate` print which kind each target is before asking for confirmation.

Keep tokens, database URLs and DSN files outside the repository, mode 600. `.gitignore` covers `.nshc/`, `*.dsn`,
`*.pem` and `.env*`, but a directory outside the working tree is safer.

## What nshc does, and what you deploy

`nshc` creates and migrates **databases**. The **entries** in front of them are deployed by two scripts, which
`nshc migrate` can call at the right moment:

| Step | Cloudflare | AWS, with PostgreSQL (`aws/postgres`) |
|---|---|---|
| Database | `NSHC_CF_REMOTE=1 nshc deploy --target cf` creates the D1 database | `NSHC_AWS_REMOTE=1 nshc deploy --target aws/postgres` creates the RDS instance `nshc-<project>` the first time (5 to 10 minutes) and a database on it. With `NSHC_PG_URL` the database goes on that server |
| Entry | `nshc deploy` and `nshc migrate` do it (Worker `nshc-<project>-<target>`, site files included), then attach the project's endpoint as a custom domain. `scripts/cf-worker-deploy.sh <project> <worker name> [mail from]` remains for a Worker name of your choice | With `NSHC_AWS_REMOTE=1`, `nshc deploy` and `nshc migrate` do it: Lambda `nshc-<project>-<target>` (the entry function carried inside nshc, the site's files, the RDS CA bundle), its IAM role, a public function URL, and a database role of that target alone (whose password is kept in `.nshc/entry-<target>.pw` and reused across updates so live connections are not disrupted; `nshc entry-role` rotates it on demand). Without the switch: `nshc entry-role > entry.dsn`, then `scripts/aws-entry-deploy.sh` |
| Mail | A domain onboarded to Cloudflare Email Service | A verified SES sender. In the SES sandbox the recipient must be verified too |
| Fixed address | A Worker custom domain, attached by nshc | Not done by nshc. A CNAME to a CloudFront distribution in front of the Function URL, with an ACM certificate in us-east-1 |

Cloudflare token permissions that were needed: Workers Scripts edit, D1 edit, and DNS edit on the zone of the fixed
hostname. AWS permissions: DynamoDB, or RDS and EC2 security groups; Lambda, IAM role creation, CloudWatch Logs deletion, SES send; CloudFront and ACM for a fixed hostname.

`nshc setup aws` (or `aws/postgres`), `nshc setup cf` and `nshc setup docker` check all of this before anything is made, and only by
reading. For AWS every action a deploy and a destroy make is asked of IAM's policy simulator, and `--policy` prints
the policy to hand an administrator; for Cloudflare, which has no dry run, the token is verified and D1 and Workers
are read, and whether it may edit them stays open until the first deploy. The first `nshc deploy` to a real account
runs the same checks and stops before creating anything when one fails.

## AWS without a server: DynamoDB

`NSHC_AWS_REMOTE=1 nshc deploy --target aws` makes two things, both billed by the request: the table
`nshc-<project>-<target>` (on-demand capacity) and the Lambda of the same name with its function URL. There is no
instance, no security group and no public address of a database. The table's region is the one of the first
deploy and is kept in the target's record, so later commands reach it whichever region the shell works in.

- **The role.** The Lambda's role may read and write items of that one table, and nothing else: it cannot delete
  the table, scan it, or reach another. nshc itself uses the credentials of the `aws` command line's default chain,
  through the AWS SDK, to create the table and to run a migration.
- **Isolation.** DynamoDB has no row-level security. Every read and write names the partition of the caller's own
  records, and that is the entry's doing, as it is the Worker's on Cloudflare. A write is one transaction that also
  checks the write state and that the caller is still an active member, so a freeze or a removal stops a write
  that is already on its way.
- **Verified so far.** On the local stand-in (DynamoDB Local): the protocol's conformance checks, and migrations
  from Cloudflare and from PostgreSQL and back. On an AWS account (`ap-east-1`, 2026-12-24): a first deploy, a
  deploy in place, reads and writes through the function URL under the Lambda's own role, and a destroy that left
  nothing behind. Not yet on an account: sign-in by a mailed code, and a migration.

## Files

An app with `storage()` gets one more thing per target, private and named like the rest of it:

| | Where | How the app reaches it |
|---|---|---|
| `cf` | R2 bucket `nshc-<project>-<target>` | through the Worker, both ways |
| `aws`, both databases | S3 bucket `nshc-<project>-<target>-<account>` | directly, at addresses the Lambda signs. A Lambda takes 6 MB a request, and a photo can be larger |
| `docker` | `.nshc/files/<target>` in the project, mounted into the container | through the entry |
| stand-ins | `.nshc/files/<target>` | through the entry |

- **`nsh.json` on AWS.** An nsh app only calls hosts its manifest lists, and S3 is another host than the entry. Put
  `"*.amazonaws.com"` in `capabilities.network.hosts` before the first build goes out: `nshc check` says so, and
  `nshc migrate` refuses to move an app to AWS without it. A build that is already installed keeps the list it has.
- **Permissions.** Cloudflare: Workers R2 Storage edit, for the account. AWS: the S3 bucket actions `nshc setup aws
  --policy` lists. `nshc setup` reports both, and only the deploy of an app with a storage stops on them. The Lambda's
  role may read, write and delete objects of its own bucket, not list it.
- **A migration** copies the files that are there while the source still takes writes, then freezes it and copies only
  what was added since. All of it passes through the machine that runs nshc. Each file is compared with the size and
  SHA-256 in its record as it is written, before the switch.
- **100 MB** is the most a storage may allow: Cloudflare refuses a larger request on its Free and Pro plans.
- **A docker target** with a storage needs the Docker of this machine: the directory is mounted from here.
- **The two entry scripts** (`scripts/cf-worker-deploy.sh`, `scripts/aws-entry-deploy.sh`) give an entry no place for
  files: its storages answer `503 storage_not_configured`. Let `nshc deploy` deploy the entry of such an app.
- **Left over.** An upload that never finishes leaves a record nobody sees and, on S3, possibly its content. Nothing
  removes them yet. `nshc destroy` deletes the bucket or the directory with everything in it.

On a real AWS account this ran once, on DynamoDB (2026-12-25, ap-east-1): deploy, deploy again, the protocol's checks,
an 8 MB upload and read by the generated client, destroy. The same day files moved from the local Cloudflare stand-in
to AWS and back, with an nsh app on macOS and in the iOS simulator, and a page in Chrome, sending to S3 in between.
R2 ran the same day: an app with 2000 records and up to 46 MB of files moved from AWS to Cloudflare and back with
`--keep-sessions`, and an 8 MB upload through the Worker was read back. An upload with the wrong length or content was
refused with 400.

## Any machine that runs containers

`--target docker` is the target for everything that is not a cloud nshc knows by name: a server of your own, or a
host that runs a container next to a PostgreSQL database.

```sh
NSHC_PG_URL=<admin url> nshc deploy --target docker
```

nshc creates the database on that server, builds an image with the entry function (the same one as on AWS, for
the CPU of the Docker it talks to), the site's files and the database's CA bundle, and runs it as container
`nshc-<project>-<target>` with a database role of that target alone. `DOCKER_HOST` chooses the machine, as for any
docker command. Without `NSHC_PG_URL` the database is the local `nshc-pg` container, which makes the whole target
a stand-in on this machine.

| Variable | Effect |
|---|---|
| `NSHC_DOCKER_PUBLISH=<address>:<port>` | Where the container's port is published. Default: `127.0.0.1` and a free port, kept across deploys |
| `NSHC_DOCKER_ORIGIN=<origin>` | Where that port is reached from the machine nshc runs on. Default: `http://127.0.0.1:<port>` |
| `NSHC_CLIENT_IP_HEADER=<header>` | The header in which a proxy in front of the container names the caller, such as `X-Real-IP`; the proxy must overwrite what the caller sent. The limits on sign-in codes count by it. Without it a container behind a proxy or a published port sees one private address for everyone, and only the limits per mailbox apply |
| `NSHC_MAIL_FROM` with `NSHC_SMTP_URL=smtp://user:password@host:587` | Sign-in codes go through that mail server (`smtps://` for TLS from the first byte) |

Without `NSHC_MAIL_FROM` the container has no way to send a code and answers `503 mail_not_configured` to a
request for one; `nshc deploy` says so in a `Sign-in` line. `nshc serve --target <name> --dev-code 123456` runs the
same entry on the same database on this machine, with that code for every member, and a session made there is
good at the container too.

nshc stops at an HTTP port. The hostname, the certificate and the proxy in front are yours, and so is the switch
of the hostname in a migration (`--switch-cmd`).

Run on 2026-12-23, on one machine only: a migration from a local Cloudflare target to a docker target, a sign-in
with a code the container sent by SMTP, and the protocol's checks with writes. Not run: a remote `DOCKER_HOST`, a
real mail server, a database over TLS.

## A migration that deploys the entry before writes stop

```sh
export NSHC_CF_REMOTE=1 NSHC_PG_URL=...            # plus the Cloudflare variables
nshc migrate --to aws \
  --entry https://todo.example.com \               # the address apps were built for
  --entry-cmd  scripts/hooks/entry-aws.sh \        # runs after Prepare, before Freeze
  --entry-check https://<function url> \           # the new entry's own address
  --switch-cmd scripts/hooks/switch-cname.sh       # runs right after Switch
```

1. Prepare creates the empty target, closed to writes.
2. `--entry-cmd` deploys the new entry. The source is still taking writes.
3. `nshc` polls `<entry-check>/api/health` once a second until it reports the state of the database under
   preparation five times in a row (5 minutes at most). If it never does, or the command fails, the target is
   isolated and the source was never frozen.
4. Freeze, Copy, Verify with probes, Switch.
5. `--switch-cmd` repoints the fixed hostname.

Both commands run with `NSHC_PROJECT`, `NSHC_TARGET`, `NSHC_TARGET_KIND` and `NSHC_TARGET_LOCATOR` set. The two
scripts in `scripts/hooks/` are the ones used in the measured run, with the account details turned into variables.

## Things the platforms do that their documents do not say

Found by running, on 2026-12-22. Check again before relying on them.

- **D1 REST API**: numbered placeholders (`?1`) work; number and null parameters work; a `batch` is atomic; the text
  of a trigger's `RAISE(ABORT)` comes back in `errors[].message` with HTTP 400. Booleans arrive as the text `"true"`,
  so `nshc` sends 0 and 1. Integers above 2^53 lose precision.
- **A new Worker on workers.dev** answers 404 (`error code: 1042`) now and then for a few minutes after its first
  deploy. This is why the entry check wants five good answers in a row.
- **A public Lambda Function URL** needs two permissions: `lambda:InvokeFunctionUrl`, and `lambda:InvokeFunction`
  granted with `--invoked-via-function-url`. With only the first it answers 403.
- **A Function URL cannot carry a custom domain.** CloudFront in front of it can; forward every viewer header except
  `Host` and turn caching off.
- **Cloudflare will not attach a Worker custom domain over an existing DNS record**, and will not create a record
  while the Worker domain exists. Moving a hostname between the two therefore has a gap of a few seconds.
- **RDS**: the master user is not a superuser, and TLS must be verified against the RDS CA bundle, which the
  function has to carry with it.

## Limits

- The database URL sits in the function's environment, and the RDS instance nshc creates accepts connections from the internet (its security group opens 5432 to every address; a Lambda outside a VPC has no fixed address to allow). Password and verified TLS are all that guard it.
- The instance's admin URL, with the master password, is in the project's `.nshc/aws-pg.url` on the machine that created it, and nowhere else.
- Sessions are not migrated unless `nshc migrate --keep-sessions` is given: without it everyone signs in again after a switch. With it the unexpired session rows (token hashes, never tokens) are copied just before the switch; a sign-out on the old end after that moment does not reach the new one.
- The limits on sign-in codes count by the caller's network. Behind CloudFront the Lambda sees CloudFront's address, so set `NSHC_CLIENT_IP_HEADER=CloudFront-Viewer-Address` for `nshc deploy` and have the distribution's origin request policy add that header; a caller who goes straight to the Function URL can then write the header themselves, and is held only by the limit of the mailbox. Someone who asks from four or more networks can use up a mailbox's 20 codes an hour. This setup was not run on a real distribution. General request limits are left to the platform.
- Tokens are kept in nsh `Storage`, which is not the system keychain.
- The largest migration to a real account so far is 10000 records, from the local stand-in to DynamoDB: 1 min 56 s, about 75 s of it without writes. To D1 it is 2000 records; an import is one request there, and whether a larger one is refused or times out was not measured.
- DNS timing was watched from one machine.
- Not tried: moving an app that has real users, the installers `nsh package` makes for Android, Windows and Linux, an
  app on an iPhone, and the policy `nshc setup aws --policy` prints as the only permissions of an identity.

## The site of this project, deployed with nshc

The website is an nshc project with nothing but a site (`cloud.ts`). It was the `website/` directory of this
repository until 2026-12-30 and is now [NativeShellCloud/website](https://github.com/NativeShellCloud/website). It was
deployed on 2026-12-23 with, in its directory:

```sh
node build.mjs
NSHC_CF_REMOTE=1 nshc gen --endpoint https://<hostname>
NSHC_CF_REMOTE=1 nshc deploy --target cf
```

One command created the D1 database, uploaded the Worker with the 6 files, waited until the Worker answered
`/api/health` five times, and made the hostname a custom domain of the Worker. Found by running it:

- The hostname had a CNAME from an earlier deployment. Cloudflare attaches no custom domain over an existing
  record, so nshc asks, deletes the record, then attaches. Between the two calls the hostname has no entry.
- For under a minute after the attach, some requests to the hostname answered `HTTP 500, error code: 1104`,
  others correctly. `nshc deploy` now reports Ready only after the hostname itself answers five times in a row.
- Cloudflare serves dot files in the assets directory. nshc uploads a copy without them.
- Running `nshc deploy` again replaces the Worker and its files in place; the hostname is already attached and is
  left alone.

The AWS side of the site capability (files in the Lambda package, `NSHC_SITE_DIR`) is covered by tests against the
entry function locally; it has not been deployed to a real Lambda.
