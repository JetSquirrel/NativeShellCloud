# The entry protocol

Every Native Shell Cloud app talks to one HTTP origin, its **entry**. On Cloudflare the entry is the generated Worker
(`internal/gen/worker.go` writes it); on AWS it is the entry function (`internal/entry`, deployed by
`cmd/nshc-entry`). Both speak the protocol below: the same routes, status codes and error codes. That is what lets
one client build keep working after a migration.

The generated client (`generated/cloud.ts`) is the only caller an app needs. This page is for people writing a new
entry, a test, or a proxy in front of one.

## Rules that hold for every route

- JSON in, JSON out. Requests carry `content-type: application/json`.
- Authentication is `Authorization: Bearer <token>`. No cookies, so no cross-site request forgery surface. A browser
  page of another origin can call the API only if `cloud.ts` lists that origin ("Other origins" below).
- An error is `{"error": "<code>", "detail"?: "...", "location"?: "..."}` with the status listed below.
- Times are UTC milliseconds. Ids are lowercase UUIDs.
- The path names no tenant, account or cloud. An entry serves one app; the hostname selects it.

## Sign-in

| Route | Body | Answer |
|---|---|---|
| `POST /api/auth/start` | `{"email", "flow"}` | `200 {"ok": true}`, whether or not the address is a member |
| `POST /api/auth/verify` | `{"email", "code", "flow"}` | `200 {"token", "email", "expires_at"}` |
| `GET /api/auth/me` | | `200 {"email"}` |
| `POST /api/auth/signout` | | `200 {"ok": true}`, also for an unknown token |

The rules, the same on both entries and checked by the same tests:

- The code is 6 digits, lives 10 minutes, dies after 5 wrong attempts, and signs in once.
- `flow` is a random id the client makes up before it asks for a code (16 to 64 of `A-Z a-z 0-9 _ -`, anything else
  is `400 invalid`) and sends again with the code. A code is good only in its flow, and attempts are counted per
  flow, so whoever knows an address cannot use up the code its owner is waiting for. Asking again keeps the flow: it
  gets one code a minute, and a new code replaces the last. A request without `flow`, from a client generated before
  flows, is in one flow shared by all such requests for the mailbox.
- `start` counts requests by the hour: 5 from one network for one mailbox, 20 for one mailbox from everywhere, and 100
  from one network (20 with open sign-up). Past any of them it answers `429 rate_limited`. The counts run before
  anything is looked up, the same for members and strangers, so a refusal says nothing about who is a member. A
  successful sign-in resets the first two.
- A network is an IPv4 address or the /64 of an IPv6 address. The Worker takes it from `CF-Connecting-IP`, the entry
  function from the connection, or from the header a proxy in front of it sets (`NSHC_CLIENT_IP_HEADER`). When it is
  unknown or a private address, only the mailbox is counted. Networks and mailboxes are kept as hashes, for about a day
  at most.
- Only the SHA-256 of `email:code` and of the token is stored.
- The token is 43 URL-safe characters and lives 30 days. Member status is checked on every request, so removing a
  member ends their access at once.
- `start` answers the same for members and strangers, sends mail only to members, and holds every answer for at
  least 1500 ms so the time taken does not tell them apart. A mail that fails to send is logged and still answers
  200; `/api/health` says that mail is failing.

### Open sign-up

`auth: auth.emailOTP({ signup: 'open' })` lets anyone who receives mail at an address sign in with it. The routes and
the client are the same. Today only the Worker does this (`cf`); `nshc check`, `deploy` and `migrate` refuse other
targets before anything is made. What differs:

- `start` mails a code to an address nobody invited. `verify` makes it a member, so an address that was only typed in
  has no row. A disabled member stays out.
- A network asks for at most 20 codes an hour, not 100.
- At most 500 codes a day go to addresses that are not members yet. Past that `start` still answers 200, no mail is
  sent, and the entry logs it. Members are not counted.
- The members file says who is invited, and deploy disables nobody for not being in it. Going back to
  `auth.emailOTP()` makes the file the whole list again: deploy then asks before it disables everyone else.

## Data

`<collection>` is a collection of the app's `cloud.ts`. Rows are always the caller's own.

| Route | Body | Answer |
|---|---|---|
| `GET /api/<collection>?limit=&after=` | | `200 {"items": [record], "next"}`, ordered by `created_at`, then `id` |
| `POST /api/<collection>` | `{"request_id", "fields": {...}}` | `201 record` |
| `PATCH /api/<collection>/<id>` | `{field: value, ...}` (flat, not wrapped) | `200 record` |
| `DELETE /api/<collection>/<id>` | | `200 {"ok": true}` |
| `POST /api/session` | | `200 {"ok": true}`: binds the signed-in identity on first use |

- `limit` defaults to 100, at most 500. `after` is `<created_at>_<id>` of the last row seen, where `<id>` is a lowercase UUID (anything else is `400 invalid`).
- `next` is the `after` of the following page, or `null` when this page is the last. The oldest rows come first, so a
  client that reads one page of a longer list does not see what was added last.
- `request_id` (1 to 64 characters) makes a create safe to retry: the same id returns the row as it is now. The same
  id with different content is `409 request_conflict`.
- A record is `{"id", "request_id", "created_at", "updated_at", ...fields}`; `request_id` is the one it was created with. The client cannot set `id`, the owner or the times.
- A create may leave out a field that has a default: a boolean (its declared default) and a string that may be
  empty (`min` 0; the default is the empty string). This is what lets the model grow under installed builds: an
  app that does not know a newer field keeps creating records.
- Whether a retried create carries "the same content" is decided by a hash of its fields as first sent. A field
  at its default is not part of the hash, so a field added to the model later changes no earlier request.

## Files

`<storage>` is a `storage()` of the app's `cloud.ts`. The record of a file is made first, its content goes to an address
the entry gives, and the file is listed once the content is there and was checked. A file never changes.

| Route | Body | Answer |
|---|---|---|
| `POST /api/<storage>` | `{"request_id", "fields": {"name", "type", "size", "sha256"}}` | `201 file`, with `upload` until the file is ready |
| *`upload.method`* *`upload.url`* | the content | any `2xx`; `412` from another service means it is there already |
| `POST /api/<storage>/<id>/ready` | | `200 file`; `409 not_uploaded` when the content is not there. Again: the same answer |
| `GET /api/<storage>?limit=&after=` | | `200 {"items": [file], "next"}`, ready files only |
| `GET /api/<storage>/<id>/url` | | `200 {"url", "expires_at"}`: an address that reads the file for 15 minutes |
| `DELETE /api/<storage>/<id>` | | `200 {"ok": true}`: the record, then the content |

- A file is `{"id", "name", "type", "size", "sha256", "request_id", "created_at", "updated_at"}`. `size` is a number of
  bytes, `sha256` lowercase hexadecimal, `type` a lowercase media type without parameters.
- `upload` is `{"url", "method", "headers"}`; send those headers. A `url` that starts with `/` is on the entry and takes
  the session token. Any other is on another service, carries its permission in itself, and must not be sent the token.
  It works for 15 minutes; the same create again returns a new one.
- The content must be the announced one: another size or SHA-256 is refused.
- An address to read is a permission by itself: whoever has it reads that one file until it expires. It answers `Range`
  requests with one range. On the entry's own origin (`/api/<storage>/<id>/content?...`) it needs no token, is `403
  forbidden` when it was changed or has expired, and the content is sent with `X-Content-Type-Options: nosniff` and,
  except a PDF, a `Content-Security-Policy` that keeps it from running as a page of the app.
- While writes are stopped, `ready` and an upload to the entry answer `409` like any write. An upload to another service
  may still arrive, and is not listed.
- `PATCH` is `405`. A storage of an entry that was given no place for files answers `503 storage_not_configured` (after authentication on member routes; before authentication only on `/api/<storage>/<id>/content`).

## Other origins

`origins: ['https://app.example.com']` in `cloud.ts` names the web origins, other than the entry's own, whose pages
may call `/api/` from a browser. An origin is written as a browser sends it: scheme, host and a port that is not the
scheme's default, in lowercase, with nothing after. `https` only, except `http` for `localhost`, `127.0.0.1` and
`[::1]`. No wildcards; at most 20. The list is a setting of the entry: it is not part of the model digest, and
`nshc deploy` applies a change to it.

For a request to `/api/` whose `Origin` header is on the list, the entry adds:

| Header | Value |
|---|---|
| `Access-Control-Allow-Origin` | the request's origin, never `*` |
| `Vary` | `Origin`, on every `/api/` answer of an entry with a list |

A preflight from a listed origin (`OPTIONS` with `Access-Control-Request-Method`) is answered `204` without a token,
with `Access-Control-Allow-Methods: GET, POST, PUT, PATCH, DELETE`, `Access-Control-Allow-Headers: authorization,
content-type` and `Access-Control-Max-Age: 600`.

- An origin that is not listed gets none of these headers, and its browser refuses the answer. The request itself is
  answered as any other.
- `Access-Control-Allow-Credentials` is never sent. Being listed signs nobody in: the page still needs a session token.
- An entry with no list sends none of these headers, `Vary` included.
- `nshc serve` and `nshc dev` also accept any `http` origin of the same machine (the Worker under them runs with
  `DEV_ORIGINS=loopback`, the entry function with `Options.DevOrigins`). A deployed entry never does.

Both implementations: `crossOrigin` in `internal/entry/entry.go`, and `fetch` in `internal/gen/worker.go`.

## Site

An app may declare a static site (`site: site.static('dist')` in `cloud.ts`). Its entry then serves the files of
that directory on every path outside `/api`. Everything in the directory is public. The rules are those Cloudflare
applies to a Worker's static assets by default; the entry function implements the same ones
(`internal/entry/site.go`):

| Request | Answer |
|---|---|
| `/` | `index.html` |
| `/dir/` | `dir/index.html` |
| `/dir` | `307` to `/dir/` when `dir/index.html` exists |
| `/page` | `page.html` |
| `/page.html`, `/index.html` | `307` to `/page`, `/` |
| `/assets/site.css` | the file |
| anything else | the nearest `404.html` up the tree, with status 404 |

Files and directories whose name starts with a dot are never served, and never uploaded. Only `GET` and `HEAD`.
The files are part of a deploy, not of the data: a migration deploys them with the new entry and copies nothing.
An app may be a site and nothing else (no collections); it still has members, sign-in and a write state.

Not the same on both ends: caching headers and `ETag` values, and on Cloudflare a file is served without running
the Worker, so the old end of a migration keeps serving the site while its `/api` answers `409 moved`.

## Health

`GET /api/health` needs no token and answers `{"ok": true, "write_state": "<state>", "mail": {"state": "ok"}}`. `nshc migrate --entry-check`
reads it to confirm that a newly deployed entry is connected to the database under preparation before the source
stops taking writes.

`mail.state` says whether sign-in codes go out, which `start` does not:

- `ok`: the last mail was accepted for delivery, or none was sent yet.
- `failing`: mails have failed since `mail.since` (UTC ms), and none went out after that. A mail that fails because of
  the address it is for does not count.
- `not_configured`: the entry has no mail sender.

There is no time of the last mail that went out: anyone could ask for a code, look here, and learn from the change
whether the address is a member. The operator sees both times in `nshc status`.

## Errors

| Status | Code | When |
|---|---|---|
| 400 | `invalid` | A field fails the model, or the body is malformed. `detail` says which |
| 401 | `unauthenticated` | No token, or one that is unknown, expired or signed out |
| 401 | `invalid_code` | Wrong, expired or used code, or too many attempts |
| 402 | `quota_exceeded` | Reserved. The app is over a limit of its plan. No entry sends it today; a hosted entry may. The client keeps the sign-in and raises it like any other code |
| 403 | `not_member` | The address is not an active member |
| 403 | `link_required` | The address already has an account that this end holds no identity for. A migration writes the identities of all active members, so this means the end was not reached by one |
| 404 | `not_found` | No such route or collection |
| 404 | `not_found_or_forbidden` | An update or delete touched no row |
| 403 | `forbidden` | An address to read a file that was changed or has expired |
| 405 | `method_not_allowed` | The route exists, not with this method |
| 429 | `rate_limited` | Too many codes were asked for in the last hour, for this mailbox or from this network |
| 409 | `frozen` | A migration has stopped writes; reads still work |
| 409 | `moved` | This end was migrated away, and answers this to every request but `/api/health`. `location` is the current address |
| 409 | `not_uploaded` | A file's content is not there, or not all of it |
| 409 | `request_conflict` | A `request_id` reused with different content |
| 500 | `internal` | The entry failed; nothing about the cause is returned |
| 503 | `mail_not_configured` | The entry has no mail sender |
| 503 | `storage_not_configured` | The app has a storage and the entry no place for files |

The client raises all of them as `CloudError` with the same `code`, plus `network` when the request never got an
answer, `upload_failed` when another service refused a file, and `session_storage` when the device could not write
the session (a full disk, a keychain that refused).

## Write states

One row per database says who may write. The entry reports it at `/api/health`; the migration moves it.

| State | Who may write |
|---|---|
| `open` | Members |
| `frozen` | Nobody |
| `import` | The migration role only |
| `probe` | The migration role and the two probe users of a migration |
| `moved` | Nobody |

In `moved` the entry answers every `/api` request except `/api/health` with `409 moved` and the new address, before it
looks at the token: reads and sign-in too. Members removed after the migration are not removed on the old end, and its
data stops at the switch.

## Reserved names

`session`, `auth`, `health` and `site` cannot be collection names.

## Two implementations

The protocol exists twice, in TypeScript (the Worker) and in Go (the entry function), with no shared code. They are
kept in step by running the same sign-in checks against both and the same nsh app test through both
(`internal/gen/testdata/worker_smoke.mjs`, `internal/entry/entry_test.go`, `internal/migrate/nshcross_test.go`).

A third entry must pass the same checks. The ones that need nothing but HTTP are packaged as a command, which
`internal/conformance/conformance_test.go` runs against both entries:

```sh
nshc conformance https://todo.example.com                      # anonymous checks; stores nothing
nshc -C <project> conformance https://todo.example.com --email you@example.com --write
```

With `--email` the entry mails that member a code and the command asks for it. `--write` creates one record as that
member, changes it and deletes it, and uploads, reads and deletes one small file if the app has a storage. Rules that need a clock or a mailbox under test control (code expiry, the hourly
limits, lockout after 5 wrong codes, failing mail) stay in the two test files above.
