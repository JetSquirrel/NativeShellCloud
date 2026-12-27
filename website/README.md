# Native Shell Cloud website

The home page, the product pages (`deploy/`, `farm/`, `watch/`) and the docs (`docs/` and the pages under it), each in English (`/`) and Chinese (`/zh-CN/`). Static output, no dependencies.

```sh
node build.mjs      # writes dist/
make -C .. site     # builds, then serves http://localhost:4322
```

| File | What |
|---|---|
| `build.mjs` | The page templates, the measured data and the code samples; writes `dist/` |
| `docs.mjs` | What the docs show that is not prose: commands, code, output as printed, and the code columns of tables |
| `copy/en.json`, `copy/zh-CN.json` | Every word on the page. Same keys in both, or the build fails |
| `services.json` | What `cloud.ts` declares and the service behind it on each cloud. Written by `make services` from the lists `nshc deploy` decides by; a Go test fails when it is stale |
| `assets/site.css` | Tokens and styles |
| `assets/hero.js` | The home page's pictures as one material, in WebGL: the mark in the hero, a picture for each product, the branches under the last words. Without it the page shows the flat mark, boxes and lines |
| `assets/site.js` | Theme switch, copy button, the timeline's readout, the narrow screen's menu, the docs sidebar's marker. The page reads without it |
| `cloud.ts`, `cloud.members.json` | The site as an nshc project; `cloud/history/` is the model history nshc writes |

`dist/` is plain files and is not committed.

## The docs

The docs are laid out like a cloud's own documentation: **one document for each service, and a service only in its own
document**. `docs/` is the catalogue, the services by category. A document is a directory with a sidebar of its own:

| Page | What it holds |
|---|---|
| `docs/<service>/` | "What is ...?": what it does, what it is on each cloud, related services |
| `start/` | Getting started |
| pages of its own | One task each: `auth/members/`, `data/databases/`, `deploy/aws/` |
| `reference/` | Everything of this service in one place: `cloud.ts`, client calls, HTTP routes, commands |
| `limits/` | Sizes, and what it does not do |

`CATEGORIES` and `GUIDES` in `docs.mjs` are the order, also of the sidebars. Something new about a service goes in that
service's document, and other documents link to it. Only what several services share is in `protocol/` (error codes,
write states), `cloud-ts/` (the syntax), `client/` and `cli/` (the list of all commands). The table of every service on
every cloud is `start/services/`.

The words are under `docs` in the two copy files; a page is a list of sections, and a section a list of blocks
(`docBlock` in `build.mjs` names the kinds). A `code` or `ref` block points by key into `docs.mjs`, so a command, an
output or a flag is written once for both languages. The build fails when the two languages differ in section ids,
samples or tables, when a table's words and code rows differ in number, or when a link names a page or a section that
does not exist. `guide/`, the deploy guide until 2026-12-25, leads to `docs/deploy/`.

- The features are called Auth, Data, Storage and Hosting. Do not borrow the words nsh.dev has for its UI parts
  (elements, primitives, base): these are not UI.
- The product names come from `services.json`, never from the copy; `docs.products` only translates them. When nshc
  learns a new service, the build fails until `FEATURES` in `docs.mjs` names a page about it.
- The row "Run for real" and the list "What was run for real" say what ran on a real account. Take it from `docs/verification.md`.

- A command in `docs.mjs` was run on local stand-ins as written, and an output is as printed. When nshc changes,
  run it again and paste what comes back. `docs/verification.md` says what was run.
- A claim comes from the code or from `docs/` in the repository. Where something ran on one machine only, or
  never for real, the page says so.
- On a phone a table becomes one block a row (`data-th` labels the cells), and the sidebar becomes a menu.

## Deploying

This directory is itself an nshc project (`cloud.ts`: a site and nothing else), deployed with nshc like any app:

```sh
node build.mjs
NSHC_CF_REMOTE=1 ../bin/nshc gen --endpoint https://<hostname>     # once: the public address
NSHC_CF_REMOTE=1 ../bin/nshc deploy --target cf                    # first time and every update
```

It needs `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID`. The state of the deployment is in `.nshc/` (not
committed). `cloud.members.json` holds a placeholder owner: the site has no mail sender, so nobody signs in.

## Design

The site follows the Native Shell website's design language (`website/DESIGN.md` in the nsh repository), so the two
read as one family:

- One ink blue-black ground (`#0e1016`; white in light), one citrus accent (`#c8f26d`), tinted status colours.
  Hierarchy comes from type, hairlines and surface depth.
- Bands are full-bleed sections separated by a hairline. A heading stands alone: no small label above it, and one
  scale for every band.
- Beside a longer list, the code or the demo stays in view (sticky) on a wide, tall window.
- Small text uses `--faint`, which keeps 4.5:1 on every ground. Do not lighten it.
- In the words of the home page and the product pages, a flag is set as code by `say()` in `build.mjs`.
- **Show the real thing.** The hero is the record of a real migration: one cell for each write sent during the
  Cloudflare to AWS run of 2026-12-22, coloured by the answer it got. The data is `PROBE` in `build.mjs`, taken from
  that run's log. Replace it only with another measured run.
- **Specifics over adjectives.** Every claim is in `docs/verification.md`. Change that file first, then the copy.
  The "Not yet" list is part of the page; keep it honest.
- The mark is NSH's arch and bead, doubled: two arches for two clouds, the bead under the second.

## Writing

- English and Chinese are written together. Numbers, commands and code stay in `build.mjs`.
- "Native Shell Cloud" is the product; `nshc` is the command, in code only.
- Chinese headings do not end with "。".
- The hosted service is described as a design until it exists.

## The live demo

The home page has a demo that writes to the site's own backend. The site is an Native Shell Cloud app (`cloud.ts`): its
pages are the static site, and `notes` is its one collection. The demo's script (`assets/site.js`) signs in with an
emailed code and then lists, adds and deletes notes through `/api`, the same protocol every entry speaks.

- Sign-in is by invitation, like every Native Shell Cloud app: a code goes only to an address in the member list. The
  committed `cloud.members.json` holds a placeholder; deploy with `--members-file <path outside the repository>` to
  keep real addresses out of version control.
- Codes are mailed only when the deployment has a sender (`NSHC_MAIL_FROM`, on a domain onboarded to Cloudflare
  Email Service). Without one the demo says so.
- To try it locally: `node build.mjs`, then in this directory `nshc deploy --target cf`, and
  `nshc serve --dev-code 123456` (every code is then 123456; never expose that listener).

## The hero

The hero is for the platform, not for one product: Deploy, Farm and Watch each have a page, and more products may come.
Its words say what the platform is for, and its picture is the mark, which no new product changes. A new product goes
into the sections under it.

`assets/hero.js` draws the mark as liquid glass: the same shape as `LOGO`, the dot field bent through it, a few drops that
leave it and come back, and a cursor that blinks. When `LOGO` changes, change `sdBody()` and `sdPrompt()` with it.

The other pictures use the same pieces (`KIT`): one for each product, and the branches at the end of the page. Each
product has a picture of its own kind, which says how that product works:

- **Deploy**, `PATH`: from the app through the fixed entry to a cloud. A solid cloud is a target nshc deploys to today;
  Container is the `docker` target. The page asks its own `/api/health` which cloud answered and marks that one.
- **Farm**, `MATRIX`: every test on every device. The keys fill device by device, because nshc farm runs one device at a
  time; when it runs them at once, let them fill at once. Seven devices and three tests are what passed.
- **Watch**, `SCOPE`: checks along a line and three gauges. It is an illustration and its caption says so: the page has
  no live data of a Watch.

All three take their places from the HTML, so words and columns are changed in `build.mjs`, `copy/` and `site.css`. The
plain version stays in the page for browsers without WebGL.

The mark is a cloud with a command prompt in it (`LOGO` in `build.mjs`, `assets/favicon.svg`).

## The home page and the product pages

The home page belongs to no product. Under the cards it has one section a product (`homeProduct()` in `build.mjs`), named
after it: the thing itself, three numbers, and a link to its page. Then the live
demo. Detail goes on the product's page: the commands, `cloud.ts`, the table of clouds, the migration and the security
checks are on Deploy (`deployBands()`). Every product page ends with what was run for real and what was not (`done` and
`open` of the product in `copy/`).

A new product is a key in `PRODUCTS`, its words in both languages, and one more `homeProduct()`.

A migration that fails before the switch is rolled back by nshc; after the new end has taken a write, nothing is. Say
"automatic rollback" only for the first.

## What each section has to show

The site borrows one rule from nsh.dev and none of its pictures: a section's heading is a claim, and the section
shows the thing itself, not a description of it.

| Claim | What the visitor can check |
|---|---|
| The same backend runs on either cloud | The path of a request marks the cloud answering this page; the migration section shows the measured log of a move |
| This page has a backend | The notes demo, writing to the site's own database |
| One protocol on both clouds | `nshc conformance` output against this site, as printed |
| Rules you can test from outside | Five requests sent from the visitor's browser, each next to what must come back |

A number or an output on the page is copied from a run, with its date. When it goes stale, run it again and
replace it; do not round it or reword it.
