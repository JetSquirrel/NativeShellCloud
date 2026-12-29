<img src="docs/logo.png" width="150" alt="">

# Native Shell Cloud

**[nativeshell.cloud](https://nativeshell.cloud)** · [Docs](https://nativeshell.cloud/docs/) · [中文](https://nativeshell.cloud/zh-CN/)

Native Shell Cloud is an independent project built around NSH. It is not a Longbridge product.

One backend for a [Native Shell](https://nsh.dev) app, deployed to the cloud you choose. Declare the data and who
may sign in, in one `cloud.ts`; `nshc` builds it in your own account on Cloudflare (Worker + D1), on AWS (Lambda +
DynamoDB, or RDS PostgreSQL with row-level security) or on any machine that
runs Docker (a container + your PostgreSQL). All of them speak the same HTTP protocol, so the app's source and its installed builds are the same wherever it runs,
and `nshc migrate` moves the users and the data from one target to another later.

```sh
nshc init todo --owner you@example.com --endpoint https://todo.example.com
cd todo
nshc dev                       # run it on this machine: a stand-in of its own, sign-in code 123456
nshc                           # deploy it; the same as nshc deploy. --target cf|aws|docker to choose
nshc deploy --preview          # a preview of this branch: its own empty database, never the write end
nshc migrate --to aws          # later: move users and data, switch after every row compares equal
```

Native Shell is the framework and Native Shell Cloud is the place to deploy what it builds, in the way Next.js and
Vercel are a framework and its platform. An nsh app does not need this project, and a backend made here does not
need any one cloud. What the project adds is the short path: `cloud.ts` says what to build, so `nshc` in the
project directory is the whole deploy, and `nshc init` in a directory that already holds an nsh app adds a backend
to it without writing the app's source files. [docs/platform.md](docs/platform.md) compares the two item by item.

**Status: proof of concept.** By default every target is a local stand-in (SQLite for D1, `postgres:16` in Docker
for PostgreSQL) and no cloud account is touched. The same code was also run on real Cloudflare and AWS accounts,
including a migration in each direction under one fixed hostname; [docs/verification.md](docs/verification.md) says
what was measured and what was not.

## Try it

Needs Go 1.26+, Docker and `jq`. About 2 minutes.

```sh
make build        # bin/nshc
make demo         # three acts: Cloudflare -> AWS -> Cloudflare, prints the T1-T4 table and PASS/FAIL
make test         # every test; starts postgres:16 and DynamoDB Local in Docker (containers nshc-pg, nshc-ddb)
make test-fast    # the tests that need no PostgreSQL
```

With [nsh](https://nsh.dev) and Node installed, the Todo template also runs as a real app on real hosts:

```sh
NSHC_E2E_TARGETS=macos,tui,web,ios go test ./internal/migrate -run TestNshTodoApp -v
go test ./internal/migrate -run TestNshAppAcrossClouds -v    # one build through CF -> AWS -> CF
```

By hand:

```sh
bin/nshc init todo --owner a@example.com --endpoint https://todo.example.com && cd todo
../bin/nshc deploy             # no --target: the first of cf, aws, docker that can run what cloud.ts declares
../bin/nshc api --as a@example.com signin
../bin/nshc api --as a@example.com todos add title="Ship the first NSH app"
../bin/nshc migrate --to aws
../bin/nshc status
```

`nshc help` lists every command.

## What `cloud.ts` declares, and what is behind it

An app declares `auth`, a `collection`, a `storage`, a `site`. It never names a cloud product; each platform brings its own:

| | `cf` | `aws` | `docker` |
|---|---|---|---|
| **auth** | Email Service | SES | your SMTP server |
| **collection** | D1 | DynamoDB / RDS PostgreSQL | your PostgreSQL |
| **storage** | R2 | S3 | a directory of the Docker machine |
| **site** | Workers static assets | Lambda package | container image |

`nshc services` prints this, and [docs/services.md](docs/services.md) has the details. On AWS a collection is in
DynamoDB, which bills by the request and costs nothing idle. It is in RDS PostgreSQL, which bills by the hour, when
`cloud.ts` asks for `.owner({ enforce: 'database' })`: DynamoDB has no row-level security, so there the entry function
keeps each member to their own records, as the Worker does on Cloudflare. `--target aws/dynamodb` and
`--target aws/postgres` choose, and `nshc migrate --to aws/dynamodb` moves an app off its PostgreSQL server.

A storage holds files that only their owner reads:

```ts
// cloud.ts
photos: storage({ types: ['image/*'], maxSize: '20MB' }).owner()

// the app
import { Picker } from 'nsh'
import { files } from './generated/cloud'
const [picked] = await Picker.pickImages()          // "picker": true in nsh.json's capabilities
const photo = await files.photos.upload(picked.file) // { id, name, type, size, ... }
const address = await files.photos.url(photo.id)     // for an Image, 15 minutes
```

A migration takes the files along and compares each with the SHA-256 in its record. On AWS the app sends them to S3
itself, so `nsh.json` has to list `"*.amazonaws.com"`; [docs/real-cloud.md](docs/real-cloud.md#files) has the details
and what has not run on a real account yet.

## The app's tests, on devices

`nshc farm` runs an nsh app's own tests (`nsh test`) on each device you name. Every device gets the same bundle of
the app's sources and a backend of its own, started next to it for the run: the entry of the app's `cloud.ts` on a
database file with the project's members and no records. The app's directory is not written to.

```sh
nshc farm                                   # headless, on this machine
nshc farm --on headless,web,tui,macos       # the devices this machine has
NSHC_AWS_REMOTE=1 nshc farm --on linux,windows,android
```

With `NSHC_AWS_REMOTE=1`, in the account the `aws` command line uses:

| Device | Runs on | What is made, and when it goes |
|---|---|---|
| `linux` | an EC2 machine, Ubuntu 24.04 | one `t3.large`; it turns itself off after the run, which deletes it |
| `windows` | an EC2 machine, Windows Server 2022 | the same |
| `android` | a phone of AWS Device Farm (`us-west-2`), `--device <name>` to choose | one run, metered by the minute |

The machines hold no credentials: they read the bundle and write their log and result through addresses that work
for an hour, in a private bucket (`nshc-farm-<account>-<region>`) whose files are deleted after a day. Remote hosts
install the `nsh` release pinned in `.nsh_version` (in the project or an ancestor up to `.git`, falling back to the
local `nsh --version`) directly from GitHub Releases with SHA-256 verification, and verify helper archives
(`ubuntu-base`, `patchelf`, Android `cmdline-tools`) against pinned SHA-256 digests. The backend is on the machine
next to the device, so no entry is deployed and the sign-in code never leaves that machine; a phone reaches it
through `adb reverse`. `--here` keeps every device on this machine.

## Update the installed app

The package registry gives new code to the copies of an nsh app that are already installed, from an R2 bucket and a
Worker in your own Cloudflare account. nsh signs the packages and the app checks them; nshc never sees a signing key.

```
nshc deploy --package-origin https://updates.example.com   # once: make the registry, and updates.ts, which asks it
nshc package push dist                                     # put in what nsh publish and nsh update-manifest made
nshc deploy --package 13                                   # deploy the backend, then give build 13 to every installed app
```

[docs/packages.md](docs/packages.md) has the keys, the checks and what it does not do.

## Is the app up

`nshc watch` looks at the app from outside: the backend answers and takes writes, it refuses a caller without a
session, and the home page opens. The checks are anonymous GET requests; they store nothing and hold no credential.

```sh
nshc watch                                  # once, from this machine
nshc watch --every 30s                      # while testing: prints when it goes down and when it recovers
NSHC_AWS_REMOTE=1 nshc watch enable         # from AWS CloudWatch, day and night, with a mail when it fails
nshc watch status
nshc watch disable                          # deletes all of it
```

`enable` makes a CloudWatch Synthetics canary, its role, log group and bucket, an alarm and an SNS mail topic. It is
billed for as long as it is on, so it first prints the region and where that came from, what is kept there, and the
monthly cost from AWS's price list; without a yes (`--yes` when nobody is at the terminal) nothing is made.

- **Region.** The one you work in (`--region`, `NSHC_AWS_REGION`, or the `aws` configuration). nshc prints the price
  elsewhere but never moves: where data is kept is for you to decide.
- **Cost.** It follows `--every` (default `5m`) alone, not the app's traffic. On 2026-12-24, every 5 minutes was up to
  about $27 a month in `ap-east-1` and $18 in `us-west-2`; every 15 minutes, $11 in `ap-east-1`. `--max-monthly`
  refuses above an amount, `--days` ends the checks by themselves.
- **Mail.** To the first owner of the members file (`--members-file`, as for deploy) or `--email`. AWS first sends that
  address a mail to confirm; no alert is delivered before that.
- **What keeps it down.** No browser, no retries, a 15-second limit on a run, logs and results deleted after 7 days.
  An app that is watched cannot be destroyed until the watch is.

### On this machine, with GrepDash

[GrepDash](https://github.com/NativeShellCloud/GrepDash) is the standard way to see Watch locally. It reads a GreptimeDB
on your machine, and can install and start one (**Settings → GreptimeDB on this computer**). No cloud account is used.

```sh
nshc dev --watch                            # serve the app; record its requests, and a check every 30s
nshc watch --every 30s                      # or only the checks, of an app that runs anywhere
nshc watch dashboard | pbcopy               # then in GrepDash: Dashboards, New, Code, paste over it, Save
```

| Recorded | Table | In GrepDash |
|---|---|---|
| each check: passed or not, its time, what was wrong | `nshc_watch` | the Watch dashboard |
| each request: method, route, status, time | `opentelemetry_traces` | the Watch dashboard, Traces |
| one line per request | `opentelemetry_logs` | Logs |

- **Not recorded.** Record ids, parameters, headers, bodies, addresses and who asked: `/api/todos/42?x=1` is
  `/api/todos/{id}`. The checks' own requests are left out of the traffic.
- **Where.** `http://localhost:4000`, database `public`; `--greptime http://localhost:4000?db=name` for another.
  `nshc watch` records whenever a GreptimeDB answers there, and `--greptime off` turns that off. `nshc dev` records only
  with `--watch`.
- **What it is not.** Nothing is checked while the machine sleeps, and no mail is sent. `nshc watch enable` is for that.

## Documents

| | |
|---|---|
| [docs/rfc.md](docs/rfc.md) | The design (RFC 0.5, Chinese): project files, identity, data format, the migration protocol, milestones |
| [docs/protocol.md](docs/protocol.md) | The HTTP protocol both entries speak |
| [docs/real-cloud.md](docs/real-cloud.md) | Running against real Cloudflare and AWS accounts, and on a Docker host. The website's Deploy document is the short form |
| [docs/verification.md](docs/verification.md) | What was tested, the numbers, and what was not (Chinese) |
| [docs/platform.md](docs/platform.md) | nsh and Native Shell Cloud as framework and platform: what the command line does for that today, and what is missing (Chinese) |
| [docs/paas.md](docs/paas.md) | Design ahead for a hosted Native Shell Cloud (Chinese, design only) |
| [docs/license.zh-CN.md](docs/license.zh-CN.md) | The license in Chinese, for reference only |
| [NativeShellCloud/website](https://github.com/NativeShellCloud/website) | The website, <https://nativeshell.cloud>, in English and Chinese. It is an nshc project and is deployed with `nshc deploy`. A repository of its own since 2026-12-30 |

## Layout

| Path | What |
|---|---|
| `cmd/nshc-runner` | The part of `nshc farm` that runs next to a device: unpacks the bundle, starts the backend, runs `nsh test` |
| `cmd/nshc` | The CLI, and `nshc serve` (runs a target's entry locally: the AWS entry function, or the generated Worker of a local Cloudflare target under Node) |
| `cmd/nshc-entry` | The AWS entry function as a Lambda binary |
| `internal/model` | Restricted `cloud.ts` parser (never executes code), the model, capability check, title normalization |
| `internal/gen` | Generators: D1 schema and write-gate triggers, the Worker, the PostgreSQL migration with RLS, the client `cloud.ts` (pure TypeScript over `fetch` and `Storage`) |
| `internal/project` | Project directory, members file, the state store and its lock; `template/` is the Todo app |
| `internal/backend` | The two targets: the privileged side for deploy and migrate, the API side for users |
| `internal/provider` | The adapters, one per kind of target (`cf`, `aws` on either database, `docker`), behind one interface and a registry; where credentials come from |
| `internal/files` | The content of storages: a directory, or a bucket behind the S3 API (Amazon's, and R2's for a migration). The records are in the database |
| `internal/d1http` | A `database/sql` driver over the D1 REST API |
| `internal/entry` | The AWS entry: the Worker's protocol in front of PostgreSQL; rows are scoped by RLS, not by the entry. Also serves an app's static site |
| `internal/migrate` | Deploy, member sync, and Plan -> Prepare -> Freeze -> Copy -> Verify -> Switch -> Retain; names no cloud |
| `internal/conformance` | `nshc conformance`: checks a running entry against the protocol over HTTP alone |
| `internal/watch` | `nshc watch`: the checks (`index.js`, the same file here and in the cloud), the cost estimate, and what is made in CloudWatch |
| `scripts` | `demo.sh`; the two real-cloud entry deploy scripts; `hooks/` with example migration hooks |

## What is simulated

In the default (local) mode: cloud deploys, mail delivery (sign-in runs for real, with a stand-in mailer), identity
in the Go CLI (`--as`), and issuing and revoking migration credentials. Migration
credentials are simulated in the real-cloud mode too.

## License

nshc is source-available, not open source. The [nshc License](LICENSE) is the Apache License 2.0 with additional
conditions:

- You may use, change and share nshc, deploy your own apps with it (commercial ones too), run it inside your
  organization, and deploy a customer's own apps for them.
- You may not offer nshc, or a modified version, to third parties as a hosted or managed service without written
  permission.
- What nshc generates, and the entry it deploys to your cloud, is yours to use under the Apache License 2.0 alone.

This summary is not the license; the text in [LICENSE](LICENSE) is. A hosted Native Shell Cloud, if there is one, is
a separate product and is not part of this repository.
