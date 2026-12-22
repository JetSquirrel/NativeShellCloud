# NSH Cloud website

One page, in English (`/`) and Chinese (`/zh-CN/`). Static output, no dependencies.

```sh
node build.mjs      # writes dist/
make -C .. site     # builds, then serves http://localhost:4322
```

| File | What |
|---|---|
| `build.mjs` | The page template, the measured data and the code samples; writes `dist/` |
| `copy/en.json`, `copy/zh-CN.json` | Every word on the page. Same keys in both, or the build fails |
| `assets/site.css` | Tokens and styles |
| `assets/site.js` | Theme switch, copy button, the timeline's readout. The page reads without it |
| `cloud.ts`, `cloud.members.json` | The site as an nshc project; `cloud/history/` is the model history nshc writes |

`dist/` is plain files and is not committed.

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
- Bands are full-bleed sections separated by a hairline. Kickers are small mono labels.
- **Show the real thing.** The hero is the record of a real migration: one cell for each write sent during the
  Cloudflare to AWS run of 2026-12-22, coloured by the answer it got. The data is `PROBE` in `build.mjs`, taken from
  that run's log. Replace it only with another measured run.
- **Specifics over adjectives.** Every claim is in `docs/verification.md`. Change that file first, then the copy.
  The "Not yet" list is part of the page; keep it honest.
- The mark is NSH's arch and bead, doubled: two arches for two clouds, the bead under the second.

## Writing

- English and Chinese are written together. Numbers, commands and code stay in `build.mjs`.
- "NSH Cloud" is the product; `nshc` is the command, in code only.
- Chinese headings do not end with "。".
- The hosted service is described as a design until it exists.
