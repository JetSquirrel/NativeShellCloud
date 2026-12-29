# Updates for the installed app: the package registry

An installed nsh app can take new code (TSX, images, fonts) without a new install. nsh makes, signs and checks the
packages. nshc keeps them in a package registry in your own Cloudflare account, and gives installed apps the build you
release. No signing key ever comes near nshc.

```
nshc deploy --package-origin https://updates.example.com   # once: make the registry
nshc package push dist                                     # put a package in, for nobody yet
nshc package list
nshc deploy --package 13                                   # deploy the backend, then give build 13 to every installed app
nshc deploy --package 12                                   # build 13 is bad: stop giving it out
```

## Once

1. Make the keys. Keep `*.secret` out of version control, and the root key offline.

   ```
   nsh keygen keys/root && nsh keygen keys/release && nsh keygen keys/update
   nsh certify --root keys/root.secret --key keys/release.pub --apps 'com.example.*' -o keys/release.cert
   ```

2. Put the public halves in `nsh.json`:

   ```json
   "updater": {
     "publicKey": "<keys/update.pub>",
     "packages": { "roots": ["<keys/root.pub>"], "source": "runtime" }
   }
   ```

3. `NSHC_CF_REMOTE=1 nshc deploy --package-origin https://updates.example.com` deploys as always, then makes the registry:
   a private R2 bucket and a Worker, both `nshc-packages`, and the hostname. All apps of the account share it: for the
   next app, give the same address. It writes `cloud.package.json` and `updates.ts`; commit both.

   The address is in every app you ship and cannot be changed in those that are out, so it has to be a hostname under a
   domain of yours, whose zone is in the Cloudflare account. It must be free: a hostname that a Worker answers at, or
   that has DNS records, is refused.
4. Call `getUpdate()` of `updates.ts` once the app is up, build the app with `nsh package`, and ship it as usual. Only apps
   built this way take updates. The new code runs from the next start, on trial: nsh keeps it once it has run for 10
   seconds without a fatal error, and otherwise goes back to the code before it.

The token (`CLOUDFLARE_API_TOKEN`, with `CLOUDFLARE_ACCOUNT_ID`) needs Workers Scripts, Workers R2 Storage, and DNS on that
zone, all to edit.

## Push

```
# raise "build" in nsh.json first, here to 13
nsh publish --key keys/release.secret --cert keys/release.cert -o dist/app-13.nshpkg
nsh update-manifest --package dist/app-13.nshpkg --notes CHANGES.md --key keys/update.secret -o dist
NSHC_CF_REMOTE=1 nshc package push dist
```

Checked before anything is uploaded (`--dry-run` stops there):

- the manifest's signature against `publicKey`, and the package's against `roots`, with `nsh verify`;
- every file the manifest names, by size and SHA-256; and that no `*.secret` is in the directory;
- that `updates.ts` asks the address in `cloud.package.json`, as apps that took other code would get no more updates.

The build must be higher than every build that apps were given, as an app takes only newer ones. Until it is released
it can be pushed again. In CI, sign in one job that has the keys and no Cloudflare token, and push in another that has
the token and no
keys.

## Release

`NSHC_CF_REMOTE=1 nshc deploy --package 13`, in this order:

1. The build is in the registry, its manifest is signed with the key in `nsh.json`, and this `cloud.ts` declares every
   collection and field that the one it was pushed with did. If not, nothing is deployed.
2. The backend is deployed. If that fails, no app is told of the build.
3. nshc asks once more, fetches the files from the public address, and only when they arrive as they were pushed are apps
   given the build. If they do not, apps keep what they had; run the command again to go on.

A release changes the Worker, which all apps share, only when it is older than this nshc needs.

## A bad build

`nshc deploy --package 12`, with a build that was released before, stops build 13: apps that have not taken it are given
build 12, or keep it. Apps that took build 13 keep it, as nsh never goes back to an older build. They are corrected by a
higher one: fix the code, raise the build to 14, publish, push and release it.

An app without `cloud.ts` uses the same commands; there is then no backend to deploy.

## The address

`/v1/<app id>/<build>/<runtime>/<group>/latest.json`: the app, the build it runs, the version of its nsh, and a number from
0 to 99 that each installation draws once. The Worker gives an app the newest released build that its nsh version can run.
Build and group choose nothing yet; they are sent so that a release to a part of the users will need no new app.

## What it does not do

- **Release to a part of the users.** Every release goes to everybody.
- **Keep packages secret.** They are signed, not encrypted: whoever knows the address can download them.
- **Survive stolen keys.** Somebody with the release key, the update key and the Cloudflare token can put code into every
  installed app. With the token alone they can only hold updates back or give out an older signed one.
- **Keep apps apart when the registry is down.** One Worker answers for all of them. An app that gets no answer runs on
  with the code it has.
- **Terminal and web apps.** `nsh package --target tui` leaves the updater out, and `getUpdate()` then does nothing. A web
  app is updated by deploying it.
- **AWS.** The registry is on Cloudflare, wherever the backend is, and a migration does not touch it.

A check is two requests, and Cloudflare's free plan has 100,000 a day for all Workers of the account.

## What was tried

On 2026-12-30, with nsh 0.11.0 on macOS and a real Cloudflare account:

- `nshc deploy --package-origin` made the bucket, the Worker and the hostname in 20 seconds; run again, it changed
  nothing.
- Builds 13 and 14 were pushed and released, and build 14 stopped by `nshc deploy --package 13`. An app packaged as build
  12 then downloaded build 13 from that address, ran it from the next start, and still did at the one after.
- Against a local Worker, an app that was stopped 8 seconds into its first run of an update went back to build 12 and
  downloaded the update again.

The app had no `cloud.ts`: a release together with a real backend has only been run in tests. No phone, Linux or Windows
app has been tried, and only one app has used the registry.
