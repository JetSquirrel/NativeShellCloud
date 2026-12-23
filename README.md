# Native Shell Cloud

One backend for a [Native Shell](https://nsh.dev) app, deployed to the cloud you choose. Declare the data and who
may sign in, in one `cloud.ts`; `nshc` builds it in your own account on Cloudflare (Worker + D1), on AWS (Lambda +
RDS PostgreSQL with row-level security) or on any machine that runs Docker (a container + your PostgreSQL). All
three speak the same HTTP protocol, so the app's source and its installed builds are the same wherever it runs,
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
make test         # every test; starts postgres:16 in Docker (container nshc-pg)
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

## Documents

| | |
|---|---|
| [docs/rfc.md](docs/rfc.md) | The design (RFC 0.5, Chinese): project files, identity, data format, the migration protocol, milestones |
| [docs/protocol.md](docs/protocol.md) | The HTTP protocol both entries speak |
| [docs/real-cloud.md](docs/real-cloud.md) | Running against real Cloudflare and AWS accounts, and on a Docker host. The website's guide page is the short form |
| [docs/verification.md](docs/verification.md) | What was tested, the numbers, and what was not (Chinese) |
| [docs/platform.md](docs/platform.md) | nsh and Native Shell Cloud as framework and platform: what the command line does for that today, and what is missing (Chinese) |
| [docs/paas.md](docs/paas.md) | Design ahead for a hosted Native Shell Cloud (Chinese, design only) |
| [website/](website/) | The website, in English and Chinese: `make site` builds and serves it. It is an nshc project and is deployed with `nshc deploy` |

## Layout

| Path | What |
|---|---|
| `cmd/nshc` | The CLI, and `nshc serve` (runs a target's entry locally: the AWS entry function, or the generated Worker of a local Cloudflare target under Node) |
| `cmd/nshc-entry` | The AWS entry function as a Lambda binary |
| `internal/model` | Restricted `cloud.ts` parser (never executes code), the model, capability check, title normalization |
| `internal/gen` | Generators: D1 schema and write-gate triggers, the Worker, the PostgreSQL migration with RLS, the client `cloud.ts` (pure TypeScript over `fetch` and `Storage`) |
| `internal/project` | Project directory, members file, the state store and its lock; `template/` is the Todo app |
| `internal/backend` | The two targets: the privileged side for deploy and migrate, the API side for users |
| `internal/provider` | The adapters, one per kind of target (`cf`, `aws`, `docker`), behind one interface and a registry; where credentials come from |
| `internal/d1http` | A `database/sql` driver over the D1 REST API |
| `internal/entry` | The AWS entry: the Worker's protocol in front of PostgreSQL; rows are scoped by RLS, not by the entry. Also serves an app's static site |
| `internal/migrate` | Deploy, member sync, and Plan -> Prepare -> Freeze -> Copy -> Verify -> Switch -> Retain; names no cloud |
| `internal/conformance` | `nshc conformance`: checks a running entry against the protocol over HTTP alone |
| `scripts` | `demo.sh`; the two real-cloud entry deploy scripts; `hooks/` with example migration hooks |

## What is simulated

In the default (local) mode: cloud deploys, mail delivery (sign-in runs for real, with a stand-in mailer), identity
in the Go CLI (`--as`), and issuing and revoking migration credentials. Migration
credentials are simulated in the real-cloud mode too.
