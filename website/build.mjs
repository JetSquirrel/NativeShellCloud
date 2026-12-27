// Builds the Native Shell Cloud website into dist/: one page in English (/) and in
// Chinese (/zh-CN/). No dependencies: `node build.mjs`.
//
// Words live in copy/<lang>.json, with the same keys in both. Numbers,
// commands and code stay in this file, the same in every language.
import { cp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { CATEGORIES, CODE as DOC_CODE, FARM_OUT, FARM_TEST, FEATURES, PAGES as DOC_PAGES, REF as DOC_REF, pagesOf } from './docs.mjs';

const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// Escaped words in which a flag, with the command before it and the target after it, is set
// as code: `--target`, `nshc migrate --to aws`. It never breaks at its dashes.
const say = (s) => esc(s).replace(/(?:nshc [a-z]+ (?:[a-z]+-\d+ )?)?--[a-z][a-z-]*(?: (?:cf|aws(?:\/[a-z]+)?|docker)\b)?/g, '<code class="flag">$&</code>');

// What cloud.ts declares and the service behind it on each cloud, written by
// `make services` from the lists nshc deploy decides by.
const SERVICES = JSON.parse(await readFile(here('services.json'), 'utf8'));
for (const s of SERVICES) if (!DOC_PAGES.includes(FEATURES[s.name])) throw new Error(`docs: no page about ${s.name} (FEATURES in docs.mjs)`);

// ---- measured data -------------------------------------------------------
// One write a second to the fixed address during the Cloudflare -> AWS run of
// 2026-12-22 (docs/verification.md). [seconds since `nshc migrate` started, answer].
// A second with no entry is one where the previous request was still in flight.
const PROBE = [[-3,'ok'],[-1,'ok'],[0,'ok'],[1,'ok'],[3,'ok'],[4,'ok'],[5,'ok'],[7,'ok'],[8,'ok'],[10,'ok'],[11,'ok'],[13,'ok'],[14,'ok'],[15,'ok'],[17,'ok'],[18,'ok'],[19,'ok'],[21,'ok'],[22,'ok'],[24,'ok'],[25,'ok'],[26,'ok'],[28,'ok'],[29,'frozen'],[31,'frozen'],[32,'frozen'],[33,'frozen'],[35,'frozen'],[36,'frozen'],[37,'frozen'],[39,'frozen'],[40,'frozen'],[42,'frozen'],[43,'frozen'],[44,'frozen'],[46,'moved'],[47,'moved'],[48,'moved'],[50,'gap'],[51,'gap'],[53,'relogin'],[54,'relogin'],[55,'gap'],[57,'relogin'],[58,'relogin'],[59,'relogin'],[61,'relogin'],[62,'relogin'],[63,'relogin'],[65,'relogin'],[66,'relogin'],[67,'relogin'],[69,'relogin'],[70,'relogin']];
const T0 = -3, T1 = 70;
const LEGEND = [['ok', '0–28 s', '200'], ['frozen', '29–44 s', '409 frozen'], ['moved', '46–48 s', '409 moved'], ['gap', '50–55 s', '522'], ['relogin', '53 s →', '401']];
const SWATCH = { ok: 'var(--t-ok)', frozen: 'var(--t-frozen)', moved: 'var(--t-moved)', gap: 'var(--t-gap)', relogin: 'var(--t-relogin)' };
const STATS = ['3', '1', '0'];

// The hosts the app test ran on (true) and the ones it has not (false). The
// last three ran through `nshc farm`: EC2 machines and a Device Farm phone.
const HOSTS = [['Headless engine', true], ['macOS', true], ['Terminal', true], ['Web', true], ['iOS simulator', true], ['Linux', true], ['Windows', true], ['Android', true]];

// ---- code ----------------------------------------------------------------
const CMD = `nshc init todo --owner you@example.com
cd todo
nshc dev                       # run it on this machine

# deploy it: nshc alone lets cloud.ts pick, or say where
nshc deploy --target cf        # Worker + D1
nshc deploy --target aws       # Lambda + DynamoDB
nshc deploy --target docker    # a container + your PostgreSQL

# later, move the users and the data
nshc migrate --to aws`;

const CLOUD_TS = `import { app, auth, collection, field } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})`;

// This site's own cloud.ts, shown beside the demo as it is on disk.
const SITE_CLOUD_TS = (await readFile(here('cloud.ts'), 'utf8')).replace(/^\/\/.*\n/gm, '').replace(/\n\n+/g, '\n\n').trim();

// `nshc conformance https://nativeshell.cloud`, 2026-12-27, as printed.
const CONFORMANCE = `$ nshc conformance https://nativeshell.cloud
✓ health answers {ok, write_state} without a token
✓ no token is 401 unauthenticated
✓ an unknown token is 401 unauthenticated
✓ signing out an unknown token is 200
✓ a code nobody was sent is 401 invalid_code
✓ a code request by a stranger answers 200 {ok} and nothing else
✓ a code request is held for at least 1.5s
✓ the site's home page is served as HTML
✓ a page the site does not have is 404
✓ a dot file is never served
✓ a collection without a token is 401 unauthenticated
✓ creating without a token is 401 unauthenticated
✓ updating without a token is 401 unauthenticated
✓ deleting without a token is 401 unauthenticated
– sign-in, reads and writes as a member  (not run: no sign-in given (--email or --token))

14 passed, 0 failed, 1 not run`;

// What a stranger's browser may send to this site's backend, and what the
// protocol says comes back. The page sends them when asked and shows the answer.
const PROBES = [
  ['GET', '/api/health', 'none', 200, ''],
  ['GET', '/api/notes', 'none', 401, 'unauthenticated'],
  ['POST', '/api/notes', 'none', 401, 'unauthenticated'],
  ['GET', '/api/notes', 'made-up', 401, 'unauthenticated'],
  ['DELETE', '/api/notes/<id>', 'none', 401, 'unauthenticated'],
];

function probe(c) {
  const p = c.probe;
  return `
      <div class="split probe" data-probe data-pass="${esc(p.pass)}" data-fail="${esc(p.fail)}" data-offline="${esc(p.offline)}" data-again="${esc(p.again)}">
        <div>
          <h3>${esc(p.title)}</h3>
          <p class="lead">${esc(p.lead)}</p>
          <p style="margin-top:1.25rem"><button class="button button--accent" type="button" data-probe-run hidden>${esc(p.run)}</button></p>
          <p class="note">${esc(p.note)}</p>
        </div>
        <ol class="probe__list">${PROBES.map(([m, path, token, status, code], i) => `
          <li data-method="${m}" data-path="${esc(path)}" data-token="${token}" data-status="${status}">
            <code>${m} ${esc(path)}${token === 'made-up' ? ' <i>+ Bearer ????</i>' : ''}</code>
            <span>${esc(p.says[i])}</span>
            <small>${esc(p.expect)} <b>${status}${code ? ' ' + code : ''}</b></small>
            <em data-got></em>
          </li>`).join('')}
        </ol>
      </div>`;
}

// A small highlighter: comments, strings, numbers, and a few words per language.
function highlight(code, lang) {
  if (lang === 'plain') return esc(code);
  const words = lang === 'ts' ? /^(import|from|export|default|const|let|for|if|break|try|catch|switch|case|throw|class|extends|interface|type|readonly|instanceof|await|true|false|null)$/ : /^(nshc|cd|go|make|git|curl|export|scripts\/demo\.sh)$/;
  const re = lang === 'ts'
    ? /(\/\/[^\n]*)|('[^'\n]*')|(\b\d+\b)|([A-Za-z_]\w*(?=\())|([A-Za-z_]\w*)/g
    : /(#[^\n]*)|('[^'\n]*')|(--[a-z-]+)|()([A-Za-z_][\w./-]*)/g;
  let out = '', last = 0;
  for (const m of code.matchAll(re)) {
    out += esc(code.slice(last, m.index));
    last = m.index + m[0].length;
    const [all, comment, string, third, call, word] = m;
    if (comment) out += `<span class="c">${esc(all)}</span>`;
    else if (string) out += `<span class="s">${esc(all)}</span>`;
    else if (third) out += `<span class="${lang === 'ts' ? 'n' : 'k'}">${esc(all)}</span>`;
    else if (call) out += `<span class="f">${esc(all)}</span>`;
    else if (word && words.test(word)) out += `<span class="${lang === 'ts' ? 'k' : 'f'}">${esc(all)}</span>`;
    else out += esc(all);
  }
  return out + esc(code.slice(last));
}

// The three dots mark a terminal; a file or an output has only its name.
const LIGHTS = '<span class="lights" aria-hidden="true"><i></i><i></i><i></i></span>';

const codePanel = (file, code, lang, c, copy = false) => `
        <div class="panel">
          <div class="panel__bar">${file === 'Terminal' ? LIGHTS : ''}<b>${esc(file)}</b>${copy ? `<button class="copy" type="button" data-copy data-done="${esc(c.closing.copied)}" data-failed="${esc(c.closing.failed)}">${esc(c.closing.copy)}</button>` : ''}</div>
          <pre><code>${highlight(code, lang)}</code></pre>
        </div>`;

// The mark: a cloud with a command prompt in it. nshc is a command line that
// makes clouds, and that is all the mark says.
const LOGO = `<svg viewBox="0 0 32 32" fill="none" aria-hidden="true"><path d="M9.5 25.5a6.5 6.5 0 0 1-1.2-12.9 8.6 8.6 0 0 1 16.3-1.5A7.3 7.3 0 0 1 23.2 25.5Z" fill="#93c821"/><path d="M11.5 14.5l4 3.5-4 3.5M17.5 21.5h4" stroke="#17181c" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>`;

function timeline(c) {
  const seen = new Map(PROBE);
  const n = T1 - T0 + 1;
  let cells = '';
  for (let t = T0; t <= T1; t++) {
    const k = seen.get(t);
    cells += k ? `<i tabindex="0" data-k="${k}" data-t="${t} s" data-say="${esc(c.timeline.says[k])}"></i>` : '<i></i>';
  }
  const tick = (t) => `<span style="left:${(((t - T0 + 0.5) / n) * 100).toFixed(2)}%">${t} s</span>`;
  const legend = LEGEND.map(([k, range, code], i) => `
            <li><i style="background:${SWATCH[k]}"></i><span>${range}</span><code>${code}</code><span>${esc(c.timeline.legend[i])}</span></li>`).join('');
  return `
      <figure class="panel timeline" style="margin:0" data-timeline>
        <div class="panel__bar"><b>probe.log</b><span>${esc(c.timeline.bar)}</span><span class="tag">${esc(c.timeline.tag)}</span></div>
        <div class="panel__body">
          <figcaption class="timeline__head">${esc(c.timeline.title)}</figcaption>
          <div class="timeline__cells" role="img" aria-label="${esc(c.timeline.title)}" data-cells>${cells}</div>
          <div class="timeline__axis" aria-hidden="true">${[0, 29, 46, 57].map(tick).join('')}</div>
          <p class="timeline__readout" data-readout aria-live="polite">${esc(c.timeline.idle)}</p>
          <ul class="timeline__legend">${legend}
          </ul>
          <p class="note" style="margin-top:0.9rem">${esc(c.timeline.source)}</p>
        </div>
      </figure>`;
}


// The hero figure is the product's one idea: nshc at the root, one protocol
// as the bar, and a branch up to each cloud. A solid branch is a cloud nshc
// deploys to today (Container stands for any machine that runs containers); the dashed one is planned and not built. The page asks its own
// /api/health which cloud answered, and that branch is marked.
function targets(c) {
  const t = c.tree;
  // sub is "service · service": one line each, so it can be read on a phone.
  const card = (x, key, name, sub, note, off) => `
          <g class="tree__node${off ? ' tree__node--off' : ''}" data-cloud="${key}">
            <rect x="${x - 62}" y="28" width="124" height="120" rx="16"/>
            <text class="tree__name" x="${x}" y="64">${esc(name)}</text>${sub.split(' · ').map((line, i) => `
            <text class="tree__sub" x="${x}" y="${86 + i * 16}">${esc(line)}</text>`).join('')}
            ${note ? `<text class="tree__plan" x="${x}" y="133">${esc(note)}</text>` : `<text class="tree__here" x="${x}" y="133">● ${esc(t.here)}</text>`}
          </g>`;
  // The same picture is drawn by assets/hero.js with a shader; these labels sit
  // on it, placed in the units of the drawing (560 by 470).
  const label = (x, key, name, sub, note) => `
            <div class="tree__label${note ? ' tree__label--off' : ''}" data-cloud="${key}" style="left:${(x / 5.6).toFixed(2)}%"><b>${esc(name)}</b>${sub.split(' · ').map((line) => `<span>${esc(line)}</span>`).join('')}${note ? `<i>${esc(note)}</i>` : `<em>${esc(t.here)}</em>`}</div>`;
  return `
      <figure class="tree rise" style="--i:3" data-tree data-live="${esc(t.live)}">
        <div class="tree__stage">
          <div class="tree__labels" aria-hidden="true">${label(74, 'aws', 'AWS', 'Lambda · DynamoDB')}${label(210, 'cf', 'Cloudflare', 'Worker · D1')}${label(346, 'docker', t.docker, t.dockerSub)}${label(486, 'azure', 'Azure', 'Functions · PostgreSQL', t.planned)}
            <span class="tree__tag tree__tag--bar">${esc(t.bar)}</span>
            <span class="tree__tag tree__tag--cli">nshc deploy</span>
            <span class="tree__tag tree__tag--file">cloud.ts</span>
          </div>
        <svg viewBox="0 0 560 446" role="img" aria-label="${esc(c.archNote)}">
          <defs>
            <linearGradient id="branch" gradientUnits="userSpaceOnUse" x1="0" y1="352" x2="0" y2="148"><stop offset="0" stop-color="#5f8a10"/><stop offset="0.5" stop-color="#93c821"/><stop offset="1" stop-color="#c9f060"/></linearGradient>
          </defs>
          <path class="tree__branch tree__branch--off" d="M280 262H448a30 30 0 0 0 30-30V148"/>
          <path class="tree__branch" data-cloud="aws" d="M280 262H112a30 30 0 0 1-30-30V148"/>
          <path class="tree__branch" data-cloud="cf" d="M214 262V148"/>
          <path class="tree__branch" data-cloud="docker" d="M280 262H316a30 30 0 0 0 30-30V148"/>
          <path class="tree__branch tree__trunk" d="M280 352V262"/>${card(82, 'aws', 'AWS', 'Lambda · DynamoDB')}${card(214, 'cf', 'Cloudflare', 'Worker · D1')}${card(346, 'docker', t.docker, t.dockerSub)}${card(478, 'azure', 'Azure', 'Functions · PostgreSQL', t.planned, true)}
          <text class="tree__bar" x="148" y="290">${esc(t.bar)}</text>
          <rect class="tree__root" x="212" y="346" width="136" height="50" rx="25"/>
          <text class="tree__cli" x="280" y="378">nshc deploy</text>
          <text class="tree__file" x="280" y="424">cloud.ts</text>
        </svg>
        </div>
        <figcaption>${esc(c.archNote)}</figcaption>
        <p class="tree__live" data-live-line hidden></p>
      </figure>`;
}

const GITHUB = 'https://github.com/JetSquirrel/NativeShellCloud';
const OCTOCAT = '<svg viewBox="0 0 16 16" width="18" height="18" aria-hidden="true"><path fill="currentColor" d="M8 0a8 8 0 0 0-2.53 15.59c.4.07.55-.17.55-.38v-1.33c-2.23.48-2.7-1.07-2.7-1.07-.36-.93-.89-1.17-.89-1.17-.73-.5.05-.49.05-.49.8.06 1.23.83 1.23.83.72 1.22 1.88.87 2.33.66.07-.52.28-.87.5-1.07-1.77-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82a7.6 7.6 0 0 1 4 0c1.53-1.03 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.28.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48v2.19c0 .21.15.46.55.38A8 8 0 0 0 8 0Z"/></svg>';

function demo(c) {
  const d = c.demo;
  return `
  <section class="band band--tinted" id="demo">
    <div class="band__inner">
      <h2>${esc(d.title)}</h2>
      <p class="lead">${esc(d.lead)}</p>
      <div class="split">
        <div class="panel demo" data-demo data-state="boot">
          <div class="panel__bar"><b>${esc(d.bar)}</b><span class="tag is-out" data-demo-tag>${esc(d.tagOut)}</span></div>
          <div class="panel__body">
            <noscript><p class="demo__hint">${esc(d.noscript)}</p></noscript>
            <form class="demo__form" data-step="out">
              <label for="demo-email">${esc(d.email)}</label>
              <div class="demo__row"><input id="demo-email" name="email" type="email" required autocomplete="email" placeholder="${esc(d.emailPh)}"><button class="button button--accent" type="submit">${esc(d.send)}</button></div>
              <p class="demo__hint">${esc(d.members)}</p>
            </form>
            <form class="demo__form" data-step="code">
              <p class="demo__hint" data-demo-sent></p>
              <label for="demo-code">${esc(d.code)}</label>
              <div class="demo__row"><input id="demo-code" name="code" inputmode="numeric" pattern="[0-9]{6}" maxlength="6" required autocomplete="one-time-code" placeholder="000000"><button class="button button--accent" type="submit">${esc(d.verify)}</button></div>
              <button class="demo__link" type="button" data-demo-back>${esc(d.back)}</button>
            </form>
            <div data-step="in">
              <div class="demo__who"><span data-demo-who></span><button class="demo__link" type="button" data-demo-out>${esc(d.signOut)}</button></div>
              <form class="demo__form" data-demo-add>
                <div class="demo__row"><input name="text" maxlength="200" required aria-label="${esc(d.notePh)}" placeholder="${esc(d.notePh)}"><button class="button button--accent" type="submit">${esc(d.add)}</button></div>
              </form>
              <ul class="demo__notes" data-demo-notes aria-live="polite"></ul>
              <p class="demo__foot"><span><b data-demo-count>0</b> ${esc(d.count)}</span><button class="demo__link" type="button" data-demo-reload>${esc(d.reload)}</button></p>
            </div>
            <p class="demo__error" data-demo-error role="alert" hidden></p>
            <p class="demo__wire" data-demo-wire>${esc(d.idle)}</p>
          </div>
          <script type="application/json" data-demo-copy>${JSON.stringify({ sent: d.sent, tagIn: d.tagIn, tagOut: d.tagOut, empty: d.empty, remove: d.remove, errors: d.errors }).replace(/</g, '\\u003c')}</script>
        </div>
        <div>
          <ul class="rows">${d.points.map(([t, b]) => `
            <li><b>${esc(t)}</b><span>${esc(b)}</span></li>`).join('')}
          </ul>
          <div style="margin-top:1.5rem">${codePanel('cloud.ts', SITE_CLOUD_TS, 'ts', c)}</div>
          <p class="note" style="margin-top:0.8rem">${esc(d.file)}</p>
        </div>
      </div>
    </div>
  </section>
`;
}

const table = (cols, rows, strongLast = false) => `
      <div class="table-wrap">
        <table>
          <thead><tr>${cols.map((h) => `<th scope="col">${esc(h)}</th>`).join('')}</tr></thead>
          <tbody>${rows.map((r) => `
            <tr>${r.map((d, i) => `<td class="is-prose" data-th="${esc(cols[i])}">${strongLast && i === r.length - 1 ? `<strong>${esc(d)}</strong>` : esc(d)}</td>`).join('')}</tr>`).join('')}
          </tbody>
        </table>
      </div>`;

// Loaded without blocking: where Google's font server is slow or blocked, the page shows in the system font.
const BARS = '<svg viewBox="0 0 20 20" width="20" height="20" aria-hidden="true"><path d="M3 7h14M3 13h14" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round"/></svg>';

// The frame every page shares. path is '' for the home page, and 'docs/' or
// 'docs/<page>/' for the docs, any number of directories deep; links are relative, so the site works under any address.
// One entry of the top navigation that opens a panel as wide as the page:
// columns of [heading, [[href, label, current?], ...]].
const CHEVRON = '<svg viewBox="0 0 12 12" width="12" height="12" aria-hidden="true"><path d="M2.5 4.5 6 8l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg>';
const OUT = '<svg viewBox="0 0 12 12" width="0.6em" height="0.6em" aria-hidden="true"><path d="M3 9 9 3M4 3h5v5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"/></svg>';
function drop(label, cols, here = false) {
  return `
      <details class="drop" name="site-drop" data-drop>
        <summary${here ? ' class="is-here"' : ''}>${esc(label)}${CHEVRON}</summary>
        <div class="drop__panel">
          <div class="drop__inner">${cols.map(([head, links]) => `
            <div>
              <p>${esc(head)}</p>${links.map(([href, text, now]) => `
              <a href="${href}"${now ? ' aria-current="page"' : ''}${/^https:/.test(href) ? ' rel="noopener"' : ''}>${esc(text)}${/^https:/.test(href) ? OUT : ''}</a>`).join('')}
            </div>`).join('')}
          </div>
        </div>
      </details>`;
}

const BACKEND = CATEGORIES.find(([key]) => key === 'backend')[1];

function frame(c, lang, path, title, description, main) {
  const zh = lang === 'zh-CN';
  const depth = path.split('/').filter(Boolean).length;
  const section = path.split('/')[0];
  const up = '../'.repeat((zh ? 1 : 0) + depth);
  const home = '../'.repeat(depth) || './';
  const at = path ? home : '';
  const other = up + (zh ? '' : 'zh-CN/') + path;
  const current = (s) => (section === s ? ' aria-current="page"' : '');
  const inDocs = section === 'docs';
  const products = PRODUCTS.map((k) => `
      <a href="${at}${k}/"${current(k)}>${esc(c.products[k].name)}</a>`).join('');
  return `<!doctype html>
<html lang="${lang}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${esc(title)}</title>
<meta name="description" content="${esc(description)}">
<meta property="og:title" content="${esc(title)}">
<meta property="og:description" content="${esc(description)}">
<meta property="og:type" content="website">
<meta name="twitter:card" content="summary">
<link rel="alternate" hreflang="${zh ? 'en' : 'zh-CN'}" href="${other}">
<link rel="icon" href="${up}assets/favicon.svg" type="image/svg+xml">
<script>(function(){try{var t=localStorage.getItem('theme');var d=t==='dark'||(t!=='light'&&matchMedia('(prefers-color-scheme: dark)').matches);if(!d)document.documentElement.classList.add('light')}catch(e){}})()</script>
<link rel="preload" href="${up}assets/figtree-latin.woff2" as="font" type="font/woff2" crossorigin>
<link rel="stylesheet" href="${up}assets/site.css">
</head>
<body>
<a class="skip" href="#main">${esc(c.skip)}</a>
<header class="site-nav">
  <div class="site-nav__inner">
    <a class="brand" href="${home}" aria-label="Native Shell Cloud">${LOGO}<span>Native Shell Cloud</span></a>
    ${inDocs ? `<a class="brand__sub" href="${at}docs/">${esc(c.docs.nav)}</a>` : ''}
    ${inDocs ? '' : `<nav class="site-nav__links" aria-label="Native Shell Cloud">${drop(c.menu.products, [
        [c.menu.products, PRODUCTS.map((k) => [`${at}${k}/`, c.products[k].name, section === k])],
        [c.menu.platform, [[`${at}docs/deploy/`, c.menu.multicloud], [`${at}docs/migration/`, c.nav.migration], [`${at}docs/protocol/`, c.docs.guides.protocol[0]]]],
        [c.menu.tools, [[`${at}docs/cli/`, c.menu.cli], [`${at}docs/client/`, c.menu.client], [`${at}docs/cloud-ts/`, 'cloud.ts'], ['https://nsh.dev', c.nav.nsh]]],
      ], PRODUCTS.includes(section))}${drop(c.menu.resources, [
        [c.menu.build, [...BACKEND.map((g) => [`${at}docs/${g}/`, c.docs.guides[g][0]]), [`${at}docs/start/services/`, c.docs.pages['start/services'].h1]]],
        [c.docs.nav, [[`${at}docs/`, c.docs.overview], [`${at}docs/start/`, c.docs.guides.start[0]]]],
        [c.menu.project, [[`${GITHUB}/blob/main/docs/verification.md`, c.menu.record], [GITHUB, 'GitHub']]],
      ])}
      <a href="${at}#demo">${esc(c.nav.demo)}</a>
    </nav>`}
    <div class="site-nav__end">
      <a class="icon-link" href="${GITHUB}" aria-label="${esc(c.nav.github)}">${OCTOCAT}</a>
      <a class="lang-link" href="${other}" lang="${zh ? 'en' : 'zh-CN'}">${esc(c.nav.otherLang)}</a>
      ${inDocs ? '' : `<a class="nav-btn nav-btn--docs" href="${at}docs/">${esc(c.docs.nav)}</a>`}
      <a class="nav-btn nav-btn--primary" href="${at}docs/start/">${esc(c.start)}</a>
      <details class="nav-menu" data-menu>
        <summary aria-label="${esc(c.nav.menu)}">${BARS}</summary>
        <nav aria-label="${esc(c.nav.menu)}">${products}
          <a class="is-first" href="${at}#demo">${esc(c.nav.demo)}</a>
          <a href="${at}#migration">${esc(c.nav.migration)}</a>
          <a href="${at}#security">${esc(c.nav.security)}</a>
          <a class="is-first" href="${at}docs/"${current('docs')}>${esc(c.docs.nav)}</a>
          <a href="${at}docs/deploy/">${esc(c.nav.guide)}</a>
          <a class="is-first" href="${GITHUB}">GitHub</a>
          <a href="${other}" lang="${zh ? 'en' : 'zh-CN'}">${esc(c.nav.otherLang)}</a>
        </nav>
      </details>
    </div>
  </div>
</header>

<main id="main">${main}</main>

<footer class="footer">
  <div class="footer__cols">
    <div class="footer__about">
      <a class="brand" href="${home}">${LOGO}<span>Native Shell Cloud</span></a>
      <p>${esc(c.footer.line)}</p>
      <p>${esc(c.footer.docs)}</p>
    </div>
    <nav aria-label="${esc(c.footer.cols[0])}">
      <h2>${esc(c.footer.cols[0])}</h2>${products}
      <a href="${at}#demo">${esc(c.nav.demo)}</a>
      <a href="${at}#migration">${esc(c.nav.migration)}</a>
      <a href="${at}#security">${esc(c.nav.security)}</a>
      <a href="${at}#status">${esc(c.nav.status)}</a>
    </nav>
    <nav aria-label="${esc(c.footer.cols[1])}">
      <h2>${esc(c.footer.cols[1])}</h2>
      <a href="${at}docs/">${esc(c.docs.overview)}</a>${['start', 'deploy', 'migration', 'cloud-ts', 'client', 'cli', 'protocol'].map((g) => `
      <a href="${at}docs/${g}/">${esc(c.docs.guides[g][0])}</a>`).join('')}
    </nav>
    <nav aria-label="${esc(c.footer.cols[2])}">
      <h2>${esc(c.footer.cols[2])}</h2>
      <a href="${GITHUB}">GitHub</a>
      <a href="https://nsh.dev">${esc(c.nav.nsh)}</a>
      <a href="${other}" lang="${zh ? 'en' : 'zh-CN'}">${esc(c.nav.otherLang)}</a>
    </nav>
  </div>
  <div class="footer__inner">
    <span>${esc(c.badge)}</span>
    <div class="segmented footer__end" role="group" aria-label="${esc(c.nav.theme)}">
      <button type="button" data-theme="system" aria-pressed="true">${esc(c.nav.system)}</button>
      <button type="button" data-theme="light" aria-pressed="false">${esc(c.nav.light)}</button>
      <button type="button" data-theme="dark" aria-pressed="false">${esc(c.nav.dark)}</button>
    </div>
  </div>
</footer>
<script type="module" src="${up}assets/site.js"></script>
</body>
</html>
`;
}

const MOVE_CMD = `nshc migrate --to aws --dry-run
nshc migrate --to aws
nshc status

# when the old end is no longer needed
nshc destroy cf-01`;

const rowList = (rows) => `
          <ul class="rows rows--guide">${rows.map(([k, v]) => `
            <li><b>${esc(k)}</b><span>${say(v)}</span></li>`).join('')}
          </ul>`;

// ---- the products: deploy/, farm/, watch/ ---------------------------------
// The words are c.products[key] (copy/<lang>.json). A section may have a panel
// here, by its position: [file, code, language].
const PRODUCTS = ['deploy', 'farm', 'watch'];
const PRODUCT_CODE = {
  deploy: [
    ['cloud.ts', CLOUD_TS, 'ts'],
    ['Terminal', `nshc deploy --target cf        # a Worker and D1
nshc deploy --target aws       # a Lambda and DynamoDB
nshc deploy --target docker    # a container and any PostgreSQL`, 'sh'],
    ['Terminal', MOVE_CMD, 'sh'],
    ['Terminal', `nshc init todo --owner you@example.com
cd todo
nshc dev                       # http://127.0.0.1:8787, code 123456`, 'sh'],
  ],
  farm: [
    ['Terminal', FARM_OUT, 'log'],
    ['App.test.tsx', FARM_TEST, 'ts'],
    ['Terminal', `nshc farm                                # headless, on this machine
nshc farm --on headless,web,tui,macos    # the devices this machine has
NSHC_AWS_REMOTE=1 nshc farm --on linux,windows,android`, 'sh'],
  ],
  watch: [
    ['Terminal', DOC_CODE['watch.out'][2], 'log'],
    ['Terminal', DOC_CODE['watch.cloud'][2], 'sh'],
    ['Terminal', `nshc dev --watch                 # serve the app, record requests and checks
nshc watch dashboard | pbcopy    # the dashboard, to paste into GrepDash`, 'sh'],
  ],
};
const PRODUCT_LINKS = {
  deploy: [['docs/start/', (c) => c.start], ['docs/deploy/', (c) => c.nav.guide]],
  farm: [['docs/farm/', (c) => c.products.docs], ['docs/start/', (c) => c.start]],
  watch: [['docs/watch/', (c) => c.products.docs], ['docs/start/', (c) => c.start]],
};

function product(c, lang, key) {
  const p = c.products[key];
  const band = (s, i) => {
    const code = PRODUCT_CODE[key][i];
    const bars = PRODUCT_BARS[key]?.[i];
    return `
  <section class="band${i % 2 === 0 ? ' band--tinted' : ''}">
    <div class="band__inner beside">
      <div class="beside__say">
        <h2>${esc(s.title)}</h2>
        <p class="lead">${say(s.lead)}</p>
      </div>
      <div class="stack">${code ? codePanel(code[0], code[1], code[2], c, code[2] === 'sh') : ''}${bars ? barList(s.rows, bars) : rowList(s.rows)}
      </div>
    </div>
  </section>`;
  };
  const others = PRODUCTS.filter((k) => k !== key);
  const main = `
  <section class="hero hero--page hero--product">
    <div class="band__inner">
      <div class="hero__split">
      <div>
      <p class="product__kicker"><b>${esc(p.name)}</b><span class="tag">${esc(p.status)}</span></p>
      <h1>${esc(p.h1)}</h1>
      <p class="hero__lead">${say(p.lead)}</p>
      <div class="hero__actions">${PRODUCT_LINKS[key].map(([href, label], i) => `
        <a class="button ${i === 0 ? 'button--accent' : 'button--secondary'}" href="../${href}">${esc(label(c))}</a>`).join('')}
      </div>
      </div>
      <figure class="board" aria-label="${esc(p.board.title)}">
        <figcaption><i></i><i></i><i></i><code>${esc(p.board.title)}</code></figcaption>
        <ul>${p.board.rows.map(([state, name, detail, value]) => `
          <li${state === 'todo' ? ' class="todo"' : ''}><i></i><b>${esc(name)}</b><span>${esc(detail)}</span><em>${esc(value)}</em></li>`).join('')}
        </ul>
      </figure>
      </div>${p.facts.length ? `
      <dl class="facts">${p.facts.map(([n, unit, what]) => `
        <div><dt>${esc(what)}</dt><dd>${esc(n)}<small>${esc(unit)}</small></dd></div>`).join('')}
      </dl>` : ''}
    </div>
  </section>
${p.sections.map(band).join('\n')}

  <section class="band${p.sections.length % 2 === 0 ? ' band--tinted' : ''}">
    <div class="band__inner beside">
      <div class="beside__say"><h2>${esc(c.products.notYet)}</h2></div>
      <div>
        <ul class="points points--open">${p.open.map((x) => `
          <li>${say(x)}</li>`).join('')}
        </ul>
      </div>
    </div>
  </section>

  <section class="band">
    <div class="band__inner">
      <div class="products products--two">${others.map((k) => productCard(c, k, '../')).join('')}
      </div>
    </div>
  </section>

  <section class="band band--tinted closing closing--plain">
    <div class="band__inner">
      <h2>${esc(p.cta.title)}</h2>
      <p class="lead">${esc(p.cta.body)}</p>
      <div class="closing__actions">
        <a class="button button--accent button--big" href="../docs/start/">${esc(c.start)}</a>
        <a class="button button--secondary button--big" href="${GITHUB}" rel="noopener">GitHub</a>
      </div>
    </div>
  </section>
`;
  return frame(c, lang, `${key}/`, p.title, p.description, main);
}

// Rows of a section drawn with a bar each: how long a run took, in seconds.
const PRODUCT_BARS = { farm: { 3: [146, 159, 140, 13] } };
function barList(rows, values) {
  const most = Math.max(...values);
  return `
        <ul class="bars">${rows.map(([name, text], i) => `
          <li><b>${esc(name)}</b><span class="bars__track"><i style="width:${Math.max(2, Math.round((values[i] / most) * 100))}%"></i></span><span>${esc(text)}</span></li>`).join('')}
        </ul>`;
}

function productCard(c, key, at) {
  const p = c.products[key];
  return `
        <a class="product" href="${at}${key}/">
          <span class="product__top"><b>${esc(p.name)}</b><span class="tag">${esc(p.status)}</span></span>
          <span class="product__line">${esc(p.line)}</span>
          <span class="product__more">${esc(c.products.more)} →</span>
        </a>`;
}

// ---- the docs: docs/, docs/<document>/ and docs/<document>/<page>/ ---------
// The words are c.docs (copy/<lang>.json); code, output and the code columns
// of tables are in docs.mjs. A page is sections of blocks:
//   ['p', text] ['h', text] ['note', text] ['list', items] ['steps', items]
//   ['code', key]                  a panel from DOC_CODE
//   ['table', cols, rows]          words only
//   ['ref', key, cols, rows]       code cells from DOC_REF[key], then the words
//   ['map']                        every feature, and the service behind it on each cloud
//   ['clouds', service, rows]      one service of services.json, a column a cloud; the first row is the product
// Text may hold `code`, **strong** and [links](doc:deploy/reference#env | home:#status | repo:docs/x.md | https://... | #id).
function rich(s, home, docs, here) {
  const href = (to) => {
    if (to.startsWith('#')) {
      if (!sectionIds[here]?.includes(to.slice(1))) throw new Error(`docs: ${here} links to its section ${to}, which it does not have`);
      return to;
    }
    if (to.startsWith('https://')) return to;
    const [kind, rest] = [to.slice(0, to.indexOf(':')), to.slice(to.indexOf(':') + 1)];
    if (kind === 'doc') {
      const [slug, frag] = rest.split('#');
      if (!DOC_PAGES.includes(slug)) throw new Error(`docs: link to unknown page ${to}`);
      if (frag && !sectionIds[slug].includes(frag)) throw new Error(`docs: link to unknown section ${to}`);
      return `${docs}${slug}/${frag ? '#' + frag : ''}`;
    }
    if (kind === 'home') return `${home}${rest}`;
    if (kind === 'repo') return `${GITHUB}/blob/main/${rest}`;
    throw new Error(`docs: unknown link ${to}`);
  };
  return esc(s)
    .replace(/`([^`]+)`/g, '<code>$1</code>')
    .replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>')
    .replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_, text, to) => `<a href="${href(to)}">${text}</a>`);
}

// The products behind a service on one cloud, in the page's language.
function productsOn(on, c) {
  return on.native.map((name) => {
    if (!c.docs.products[name]) throw new Error(`docs: docs.products has no name for "${name}"`);
    return `<b>${esc(c.docs.products[name])}</b>`;
  }).join(` ${esc(c.docs.or)} `);
}

function featureMap(c, r) {
  const m = c.docs.map;
  return `
        <div class="table-wrap">
          <table class="map">
            <thead><tr>${m.cols.map((x) => `<th scope="col">${esc(x)}</th>`).join('')}</tr></thead>
            <tbody>${SERVICES.map((s) => {
              const [title, what] = c.docs.features[s.name];
              return `
              <tr><td>${r(`[${title}](doc:${FEATURES[s.name]})`)}<span>${esc(what)}</span>${s.declared === 'generated' ? `<small>${esc(m.generated)}</small>` : `<code>${esc(s.declared)}</code>`}</td>${s.on.map((on, i) => `<td data-th="${esc(m.cols[i + 1])}">${productsOn(on, c)}</td>`).join('')}</tr>`;
            }).join('')}
            </tbody>
          </table>
        </div>`;
}

function docBlock(block, c, r) {
  const [kind, a, b, d] = block;
  // A cell of sentences needs room; a cell of code or a word does not. On a
  // phone each row becomes a block and data-th labels its cells.
  const prose = (x) => x.replace(/<code>.*?<\/code>/g, '').replace(/<[^>]+>/g, '').replace(/&[a-z]+;/g, '.').length > 40;
  const tableOf = (cols, rows) => `
        <div class="table-wrap">
          <table>
            <thead><tr>${cols.map((x) => `<th scope="col">${esc(x)}</th>`).join('')}</tr></thead>
            <tbody>${rows.map((cells) => `
              <tr>${cells.map((x, i) => `<td data-th="${esc(cols[i])}"${prose(x) ? ' class="is-prose"' : ''}>${x}</td>`).join('')}</tr>`).join('')}
            </tbody>
          </table>
        </div>`;
  switch (kind) {
    case 'p': return `
        <p>${r(a)}</p>`;
    case 'h': return `
        <h3>${r(a)}</h3>`;
    case 'note': return `
        <p class="callout">${r(a)}</p>`;
    case 'list': return `
        <ul>${a.map((x) => `<li>${r(x)}</li>`).join('')}</ul>`;
    case 'steps': return `
        <ol>${a.map((x) => `<li>${r(x)}</li>`).join('')}</ol>`;
    case 'code': {
      if (!DOC_CODE[a]) throw new Error(`docs: no code sample ${a}`);
      const [file, lang, text, copy] = DOC_CODE[a];
      return codePanel(c.docs.labels[file] ?? file, text, lang, c, copy);
    }
    case 'table': return tableOf(a, b.map((cells) => cells.map(r)));
    case 'map': return featureMap(c, r);
    case 'clouds': {
      const { on } = SERVICES.find((s) => s.name === a);
      if (b.some((row) => row.length !== on.length + 1)) throw new Error(`docs: a row about ${a} does not have a cell for each cloud`);
      const rows = [[esc(c.docs.map.row), ...on.map((x) => productsOn(x, c))], ...b.map((cells) => cells.map(r))];
      return tableOf(['', ...c.docs.map.cols.slice(1)], rows).replace('<table>', '<table class="clouds">');
    }
    case 'ref': {
      const codes = DOC_REF[a];
      if (!codes || codes.length !== d.length) throw new Error(`docs: table ${a} has ${codes?.length} code rows and ${d.length} rows of words`);
      const cell = (x) => (x ? x.split('\n').map((line) => `<code>${esc(line)}</code>`).join('<br>') : '');
      return tableOf(b, codes.map((row, i) => [...row.map(cell), ...d[i].map(r)]));
    }
  }
  throw new Error(`docs: unknown block ${kind}`);
}

// Plain text of a line that may hold code and links, for <meta>.
const plain = (s) => s.replace(/`([^`]+)`/g, '$1').replace(/\*\*([^*]+)\*\*/g, '$1').replace(/\[([^\]]+)\]\([^)\s]+\)/g, '$1');

// slug is one of DOC_PAGES, or '' for the index. The index is the catalogue of
// services; a page has the sidebar of its own document and of no other.
function docPage(c, lang, slug) {
  const d = c.docs;
  const guide = slug.split('/')[0];
  const base = '../'.repeat(slug.split('/').filter(Boolean).length) || './';
  const home = base === './' ? '../' : `../${base}`;
  const r = (s) => rich(s, home, base, slug);
  const catalogue = () => CATEGORIES.map(([key, guides]) => `
      <section>
        <h2>${esc(d.categories[key])}</h2>
        <div class="docs__index">${guides.map((g) => `
          <a href="${g}/"><b>${esc(d.guides[g][0])}</b><span>${r(d.guides[g][1])}</span></a>`).join('')}${key === 'begin' ? `
          <a href="start/services/"><b>${esc(d.pages['start/services'].h1)}</b><span>${r(d.index.services)}</span></a>` : ''}
        </div>
      </section>`).join('');
  if (!slug) {
    const main = `
  <div class="docs docs--index">
    <article class="docs__main">
      <h1>${esc(d.index.h1)}</h1>
      <p class="docs__lead">${r(d.index.lead)}</p>${catalogue()}
      <section>
        <h2>${esc(d.index.statusTitle)}</h2>
        <ul>${d.index.status.map((x) => `<li>${r(x)}</li>`).join('')}</ul>
      </section>
    </article>
  </div>
`;
    return frame(c, lang, 'docs/', d.index.title, d.index.description, main);
  }
  const pg = d.pages[slug];
  const pages = pagesOf(guide);
  const name = d.guides[guide][0];
  const category = d.categories[CATEGORIES.find(([, guides]) => guides.includes(guide))[0]];
  const nav = `
      <nav class="docs__nav" aria-label="${esc(name)}">
        <p>${esc(name)}</p>
        <ul>${pages.map((s) => `
          <li><a href="${base}${s}/"${s === slug ? ' aria-current="page"' : ''}>${esc(d.pages[s].h1)}</a>${s === slug && pg.sections.length > 1 ? `
            <ul>${pg.sections.map((x) => `<li><a href="#${x.id}">${esc(x.title)}</a></li>`).join('')}</ul>` : ''}</li>`).join('')}
        </ul>
      </nav>`;
  const i = pages.indexOf(slug);
  const [prev, next] = [pages[i - 1], pages[i + 1]];
  const main = `
  <div class="docs">
    <aside class="docs__side">
      <a class="docs__all" href="${base}">← ${esc(d.all)}</a>${nav}
    </aside>
    <article class="docs__main">
      <details class="docs__menu">
        <summary><span>${esc(name)}</span><b>${esc(pg.h1)}</b></summary>${nav}
      </details>
      <nav class="docs__crumbs" aria-label="${esc(d.crumbs)}"><a href="${base}">${esc(d.nav)}</a><span>${esc(category)}</span>${slug === guide ? `<span>${esc(name)}</span>` : `<a href="${base}${guide}/">${esc(name)}</a>`}</nav>
      <h1>${esc(pg.h1)}</h1>
      <p class="docs__lead">${r(pg.lead)}</p>${pg.sections.map((s) => `
      <section id="${s.id}">
        <h2><a href="#${s.id}">${esc(s.title)}</a></h2>${s.blocks.map((b) => docBlock(b, c, r)).join('')}
      </section>`).join('')}
      <nav class="docs__pager" aria-label="${esc(d.prev)} / ${esc(d.next)}">${prev ? `
        <a href="${base}${prev}/"><small>← ${esc(d.prev)}</small><b>${esc(d.pages[prev].h1)}</b></a>` : ''}${next ? `
        <a class="is-next" href="${base}${next}/"><small>${esc(d.next)} →</small><b>${esc(d.pages[next].h1)}</b></a>` : `
        <a class="is-next" href="${base}"><small>${esc(d.next)} →</small><b>${esc(d.all)}</b></a>`}
      </nav>
    </article>
  </div>
`;
  return frame(c, lang, `docs/${slug}/`, `${pg.h1} · ${name} — Native Shell Cloud`, plain(pg.lead), main);
}

// The docs of both languages must have the same sections, samples and tables.
function docOutline(c) {
  return DOC_PAGES.map((s) => c.docs.pages[s].sections.map((x) => [x.id, x.blocks.map((b) => (b[0] === 'code' || b[0] === 'ref' ? `${b[0]}:${b[1]}` : b[0]))]));
}

function page(c, lang) {
  const zh = lang === 'zh-CN';
  const main = `
  <section class="hero">
    <div class="band__inner hero__inner">
      <div>
        <span class="badge rise"><i></i>${esc(c.badge)}</span>
        <h1 class="rise" style="--i:1"><span>${esc(c.hero.title[0])}</span><span>${esc(c.hero.title[1])}</span></h1>
        <p class="hero__lead rise" style="--i:2">${esc(c.hero.lead)}</p>
        <div class="hero__actions rise" style="--i:3">
          <a class="button button--accent" href="docs/start/">${esc(c.start)}</a>
          <a class="button button--secondary" href="#demo">${esc(c.nav.demo)}</a>
        </div>
      </div>${targets(c)}
    </div>
  </section>
  <script type="module" src="${zh ? '../' : ''}assets/hero.js"></script>

  <section class="band" id="products">
    <div class="band__inner">
      <div class="head">
        <h2>${esc(c.products.title)}</h2>
        <p>${esc(c.products.lead)}</p>
      </div>
      <div class="products">${PRODUCTS.map((k) => productCard(c, k, '')).join('')}
      </div>
    </div>
  </section>

  <section class="band band--tinted numbers">
    <div class="band__inner">
      <div class="head">
        <h2>${esc(c.numbers.title)}</h2>
        <p>${esc(c.numbers.lead)} <a href="docs/migration/limits/">${esc(c.numbers.more)}</a></p>
      </div>
      <dl class="numbers__row">${c.numbers.items.map(([n, unit, what]) => `
        <div><dt>${esc(what)}</dt><dd>${esc(n)}<small>${esc(unit)}</small></dd></div>`).join('')}
      </dl>
    </div>
  </section>

  <section class="band pillar" id="how">
    <div class="band__inner">
      <h2>${say(c.cmd.title)}</h2>
      <div class="pillar__grid">
        <div class="pillar__show">${codePanel('Terminal', CMD, 'sh', c)}
          <p class="note">${esc(c.cmd.note)}</p>
        </div>
        <aside>
          <p class="pillar__say">${say(c.cmd.lead)}</p>
          <p class="pillar__label">${esc(c.pillar.targets)}</p>
          <ul class="pillar__list">${c.cmd.rows.map((r) => `
            <li><b>${esc(r[0])}</b><span>${say(r[1])}</span><small>${esc(r[2])}</small></li>`).join('')}
          </ul>
          <p class="pillar__more"><a href="docs/deploy/">${esc(c.cmd.more)} →</a><a href="docs/cli/">${esc(c.docs.guides.cli[0])} →</a></p>
        </aside>
      </div>
      <div class="pillar__below">
        <h3>${esc(c.clouds.title)}</h3>
        <p class="lead">${esc(c.clouds.lead)}</p>
        <div class="path">
          <div class="path__node"><b>${esc(c.clouds.path.app)}</b><span>${esc(c.clouds.path.appSub)}</span></div>
          <span class="path__link" aria-hidden="true"></span>
          <div class="path__node is-accent"><b>${esc(c.clouds.path.entry)}</b><span>${esc(c.clouds.path.entrySub)}</span></div>
          <span class="path__link path__link--fork" aria-hidden="true"></span>
          <div class="path__ends">
            <div class="path__node"><b>${esc(c.clouds.path.cf)}</b><span>${esc(c.clouds.path.cfSub)}</span></div>
            <div class="path__node"><b>${esc(c.clouds.path.aws)}</b><span>${esc(c.clouds.path.awsSub)}</span></div>
            <div class="path__node"><b>${esc(c.clouds.path.docker)}</b><span>${esc(c.clouds.path.dockerSub)}</span></div>
          </div>
        </div>${table(c.clouds.cols, c.clouds.rows)}
        <p class="note">${esc(c.clouds.note)}</p>
        <p class="pillar__more"><a href="docs/start/services/">${esc(c.clouds.more)} →</a></p>
      </div>
    </div>
  </section>

  <section class="band band--tinted pillar pillar--flip">
    <div class="band__inner">
      <h2>${esc(c.project.title)}</h2>
      <div class="pillar__grid">
        <div class="pillar__show">${codePanel('cloud.ts', CLOUD_TS, 'ts', c)}
          <ul class="chips">${HOSTS.map(([h, ran]) => `
            <li${ran ? '' : ' class="todo"'}><i></i>${esc(h)} <small>${esc(ran ? c.clients.ran : c.clients.notRun)}</small></li>`).join('')}
          </ul>
          <p class="note">${esc(c.clients.note)}</p>
        </div>
        <aside>
          <p class="pillar__say">${esc(c.project.lead)}</p>
          <p class="pillar__label">${esc(c.pillar.files)}</p>
          <ul class="pillar__list">${c.project.files.map(([f, d]) => `
            <li><b><code>${esc(f)}</code></b><span>${esc(d)}</span></li>`).join('')}
          </ul>
          <p class="pillar__more"><a href="docs/cloud-ts/">${esc(c.docs.guides['cloud-ts'][0])} →</a><a href="docs/client/">${esc(c.docs.guides.client[0])} →</a></p>
        </aside>
      </div>
    </div>
  </section>
${demo(c).replace('band band--tinted', 'band')}

  <section class="band band--tinted pillar" id="migration">
    <div class="band__inner">
      <h2>${esc(c.migrate.title)}</h2>
      <div class="pillar__grid">
        <div class="pillar__show">
          <div class="measured">${timeline(c)}
          </div>
        </div>
        <aside>
          <p class="pillar__say">${esc(c.migrate.lead)}</p>
          <p class="pillar__label">${esc(c.pillar.stages)}</p>
          <ol class="pillar__list pillar__list--steps">${c.migrate.steps.map((s) => `
            <li><b>${esc(s.title)}</b><span>${esc(s.body)}</span></li>`).join('')}
          </ol>
          <p class="pillar__more"><a href="docs/migration/">${esc(c.docs.guides.migration[0])} →</a></p>
        </aside>
      </div>
    </div>
  </section>

  <section class="band pillar pillar--flip" id="security">
    <div class="band__inner">
      <h2>${esc(c.security.title)}</h2>
      <div class="pillar__grid">
        <div class="pillar__show">${codePanel('Terminal', CONFORMANCE, 'log', c)}
          <p class="note">${esc(c.conform.lead)}</p>
        </div>
        <aside>
          <p class="pillar__say">${esc(c.security.lead)}</p>
          <p class="pillar__label">${esc(c.pillar.rules)}</p>
          <ul class="pillar__list">${c.security.cards.map((s) => `
            <li><b>${esc(s.title)}</b><span>${esc(s.body)}</span></li>`).join('')}
          </ul>
          <p class="pillar__more"><a href="docs/protocol/">${esc(c.docs.guides.protocol[0])} →</a></p>
        </aside>
      </div>${probe(c)}
    </div>
  </section>

  <section class="band band--tinted" id="status">
    <div class="band__inner">
      <h2>${esc(c.status.title)}</h2>
      <p class="lead">${esc(c.status.lead)}</p>
      <div class="split">
        <div>
          <h3>${esc(c.status.doneTitle)}</h3>
          <ul class="points">${c.status.done.map((p) => `
            <li>${say(p)}</li>`).join('')}
          </ul>
        </div>
        <div>
          <h3>${esc(c.status.openTitle)}</h3>
          <ul class="points points--open">${c.status.open.map((p) => `
            <li>${say(p)}</li>`).join('')}
          </ul>
        </div>
      </div>
    </div>
  </section>

  <section class="band closing" id="start">
    <div class="band__inner">
      <h2>${esc(c.closing.title[0])}${esc(c.closing.title[1])}</h2>
      <p class="lead">${esc(c.closing.body)}</p>
      <div class="closing__actions">
        <a class="button button--accent button--big" href="docs/start/">${esc(c.start)}</a>
        <a class="button button--secondary button--big" href="${GITHUB}" rel="noopener">GitHub</a>
      </div>
    </div>
    <svg class="closing__tree" viewBox="0 0 560 150" aria-hidden="true">
      <defs>
        <linearGradient id="fade" gradientUnits="userSpaceOnUse" x1="0" y1="0" x2="0" y2="150"><stop offset="0" stop-color="#5f8a10"/><stop offset="0.45" stop-color="#93c821"/><stop offset="1" stop-color="#c9f060" stop-opacity="0"/></linearGradient>
      </defs>
      <path d="M280 8V150M280 52H150a30 30 0 0 0-30 30V150M280 52H410a30 30 0 0 1 30 30V150"/>
    </svg>
  </section>
`;
  return frame(c, lang, '', c.title, c.description, main);
}

// The two languages must hold the same keys, in the same shape.
function shape(v) {
  if (Array.isArray(v)) return v.map(shape);
  if (v && typeof v === 'object') return Object.fromEntries(Object.keys(v).sort().map((k) => [k, shape(v[k])]));
  return typeof v;
}

const copy = {};
for (const lang of ['en', 'zh-CN']) copy[lang] = JSON.parse(await readFile(here(`copy/${lang}.json`), 'utf8'));
if (JSON.stringify(shape(copy.en)) !== JSON.stringify(shape(copy['zh-CN']))) {
  console.error('copy/en.json and copy/zh-CN.json differ in keys or shape');
  process.exit(1);
}

for (const lang of ['en', 'zh-CN']) {
  const { guides, categories, pages } = copy[lang].docs;
  const same = (a, b) => JSON.stringify([...a].sort()) === JSON.stringify([...b].sort());
  if (!same(Object.keys(pages), DOC_PAGES) || !same(Object.keys(guides), CATEGORIES.flatMap(([, g]) => g)) || !same(Object.keys(categories), CATEGORIES.map(([k]) => k))) {
    console.error(`docs: the pages, documents or categories in copy/${lang}.json are not those of docs.mjs`);
    process.exit(1);
  }
}
if (JSON.stringify(docOutline(copy.en)) !== JSON.stringify(docOutline(copy['zh-CN']))) {
  console.error('the docs in copy/en.json and copy/zh-CN.json differ in section ids, code samples or tables');
  process.exit(1);
}
const sectionIds = Object.fromEntries(DOC_PAGES.map((s) => [s, copy.en.docs.pages[s].sections.map((x) => x.id)]));

await rm(here('dist/docs/'), { recursive: true, force: true });
await rm(here('dist/zh-CN/docs/'), { recursive: true, force: true });
await mkdir(here('dist/zh-CN/'), { recursive: true });
await cp(here('assets/'), here('dist/assets/'), { recursive: true });
await writeFile(here('dist/index.html'), page(copy.en, 'en'));
await writeFile(here('dist/zh-CN/index.html'), page(copy['zh-CN'], 'zh-CN'));
await mkdir(here('dist/guide/'), { recursive: true });
await mkdir(here('dist/zh-CN/guide/'), { recursive: true });
// The deploy guide was a page of its own once. Its address leads to the Deploy document.
for (const root of ['dist/', 'dist/zh-CN/']) {
  await writeFile(here(`${root}guide/index.html`), `<!doctype html>
<meta charset="utf-8">
<title>Native Shell Cloud</title>
<meta http-equiv="refresh" content="0; url=../docs/deploy/">
<link rel="canonical" href="../docs/deploy/">
<a href="../docs/deploy/">Deploy</a>
`);
}
for (const [lang, root] of [['en', 'dist/'], ['zh-CN', 'dist/zh-CN/']]) {
  for (const key of PRODUCTS) {
    await mkdir(here(`${root}${key}/`), { recursive: true });
    await writeFile(here(`${root}${key}/index.html`), product(copy[lang], lang, key));
  }
}
for (const [lang, root] of [['en', 'dist/'], ['zh-CN', 'dist/zh-CN/']]) {
  for (const slug of ['', ...DOC_PAGES]) {
    await mkdir(here(`${root}docs/${slug}`), { recursive: true });
    await writeFile(here(`${root}docs/${slug}${slug ? '/' : ''}index.html`), docPage(copy[lang], lang, slug));
  }
}
// What the entry answers for a path the site does not have. Paths are absolute:
// the page is served under whatever address was asked for.
await writeFile(here('dist/404.html'), `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Not found · Native Shell Cloud</title>
<link rel="icon" href="/assets/favicon.svg" type="image/svg+xml">
<style>
  html { background: #0e1016; color: #e8eaf0; font: 16px/1.6 ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; text-align: center; }
  p { margin: 0 0 8px; }
  .code { font: 13px ui-monospace, SFMono-Regular, Menlo, monospace; letter-spacing: .08em; color: #c8f26d; }
  a { color: #c8f26d; }
  @media (prefers-color-scheme: light) { html { background: #fff; color: #14161c; } .code, a { color: #4f6e0c; } }
</style>
</head>
<body>
<main>
  <p class="code">404</p>
  <p>This page does not exist. 没有这个页面。</p>
  <p><a href="/">Native Shell Cloud</a> · <a href="/zh-CN/">简体中文</a></p>
</main>
</body>
</html>
`);
console.log('built dist/index.html, dist/zh-CN/index.html and dist/404.html');
