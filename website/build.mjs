// Builds the NSH Cloud website into dist/: one page in English (/) and in
// Chinese (/zh-CN/). No dependencies: `node build.mjs`.
//
// Words live in copy/<lang>.json, with the same keys in both. Numbers,
// commands and code stay in this file, the same in every language.
import { cp, mkdir, readFile, writeFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';

const here = (p) => fileURLToPath(new URL(p, import.meta.url));
const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');

// ---- measured data -------------------------------------------------------
// One write a second to the fixed address during the Cloudflare -> AWS run of
// 2026-12-22 (docs/verification.md). [seconds since `nshc migrate` started, answer].
// A second with no entry is one where the previous request was still in flight.
const PROBE = [[-3,'ok'],[-1,'ok'],[0,'ok'],[1,'ok'],[3,'ok'],[4,'ok'],[5,'ok'],[7,'ok'],[8,'ok'],[10,'ok'],[11,'ok'],[13,'ok'],[14,'ok'],[15,'ok'],[17,'ok'],[18,'ok'],[19,'ok'],[21,'ok'],[22,'ok'],[24,'ok'],[25,'ok'],[26,'ok'],[28,'ok'],[29,'frozen'],[31,'frozen'],[32,'frozen'],[33,'frozen'],[35,'frozen'],[36,'frozen'],[37,'frozen'],[39,'frozen'],[40,'frozen'],[42,'frozen'],[43,'frozen'],[44,'frozen'],[46,'moved'],[47,'moved'],[48,'moved'],[50,'gap'],[51,'gap'],[53,'relogin'],[54,'relogin'],[55,'gap'],[57,'relogin'],[58,'relogin'],[59,'relogin'],[61,'relogin'],[62,'relogin'],[63,'relogin'],[65,'relogin'],[66,'relogin'],[67,'relogin'],[69,'relogin'],[70,'relogin']];
const T0 = -3, T1 = 70;
const LEGEND = [['ok', '0–28 s', '200'], ['frozen', '29–44 s', '409 frozen'], ['moved', '46–48 s', '409 moved'], ['gap', '50–55 s', '522'], ['relogin', '53 s →', '401']];
const SWATCH = { ok: 'var(--up)', frozen: 'var(--warn)', moved: 'var(--info)', gap: 'var(--danger)', relogin: 'var(--citrus)' };
const STATS = ['28 s', '50 s', '0'];

// The hosts the app test ran on (true) and the ones it has not (false).
const HOSTS = [['Headless engine', true], ['macOS', true], ['Terminal', true], ['Web', true], ['iOS simulator', true], ['Android', false], ['Windows', false], ['Linux', false]];

// ---- code ----------------------------------------------------------------
const CMD = `nshc init todo
cd todo
nshc deploy --target cf

# after using it on Cloudflare for a while
nshc migrate --to aws

# after new data on AWS
nshc migrate --to cf`;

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

// `nshc conformance https://nsh.jetsquirrel.cloud`, 2026-12-23, as printed.
const CONFORMANCE = `$ nshc conformance https://nsh.jetsquirrel.cloud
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
– sign-in, reads and writes as a member  (not run: no sign-in given)

11 passed, 0 failed, 1 not run`;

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
          <li data-method="${m}" data-path="${path}" data-token="${token}" data-status="${status}">
            <code>${m} ${path}${token === 'made-up' ? ' <i>+ Bearer ????</i>' : ''}</code>
            <span>${esc(p.says[i])}</span>
            <small>${esc(p.expect)} <b>${status}${code ? ' ' + code : ''}</b></small>
            <em data-got></em>
          </li>`).join('')}
        </ol>
      </div>`;
}

const START = `go build -o bin/nshc ./cmd/nshc
scripts/demo.sh        # Cloudflare -> AWS -> Cloudflare on local stand-ins
go test ./...`;

// A small highlighter: comments, strings, numbers, and a few words per language.
function highlight(code, lang) {
  const words = lang === 'ts' ? /^(import|from|export|default|const|await|true|false)$/ : /^(nshc|cd|go|scripts\/demo\.sh)$/;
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

const codePanel = (file, code, lang, c, copy = false) => `
        <div class="panel">
          <div class="panel__bar"><span class="lights" aria-hidden="true"><i></i><i></i><i></i></span><b>${esc(file)}</b>${copy ? `<button class="copy" type="button" data-copy data-done="${esc(c.closing.copied)}" data-failed="${esc(c.closing.failed)}">${esc(c.closing.copy)}</button>` : ''}</div>
          <pre><code>${highlight(code, lang)}</code></pre>
        </div>`;

const LOGO = `<svg viewBox="0 0 32 32" fill="none" aria-hidden="true"><path d="M5 25V15.5a5.5 5.5 0 0 1 11 0V25M16 15.5a5.5 5.5 0 0 1 11 0V25" stroke="var(--citrus)" stroke-width="3.4" stroke-linecap="round" stroke-linejoin="round"/><circle cx="21.5" cy="21" r="2.5" fill="currentColor"/></svg>`;

function timeline(c) {
  const seen = new Map(PROBE);
  const n = T1 - T0 + 1;
  let cells = '';
  for (let t = T0; t <= T1; t++) {
    const k = seen.get(t);
    cells += k ? `<i data-k="${k}" data-t="${t} s" data-say="${esc(c.timeline.says[k])}"></i>` : '<i></i>';
  }
  const tick = (t) => `<span style="left:${(((t - T0 + 0.5) / n) * 100).toFixed(2)}%">${t} s</span>`;
  const legend = LEGEND.map(([k, range, code], i) => `
            <li><i style="background:${SWATCH[k]}"></i><span>${range}</span><code>${code}</code><span>${esc(c.timeline.legend[i])}</span></li>`).join('');
  return `
      <figure class="panel timeline" style="margin:0" data-timeline>
        <div class="panel__bar"><span class="lights" aria-hidden="true"><i></i><i></i><i></i></span><b>probe.log</b><span>${esc(c.timeline.bar)}</span><span class="tag">${esc(c.timeline.tag)}</span></div>
        <div class="panel__body">
          <figcaption class="timeline__head">${esc(c.timeline.title)}</figcaption>
          <div class="timeline__cells" role="img" aria-label="${esc(c.timeline.title)}">${cells}</div>
          <div class="timeline__axis" aria-hidden="true">${[0, 29, 46, 57].map(tick).join('')}</div>
          <p class="timeline__readout" data-readout aria-live="polite">${esc(c.timeline.idle)}</p>
          <ul class="timeline__legend">${legend}
          </ul>
          <p class="note" style="margin-top:0.9rem">${esc(c.timeline.source)}</p>
        </div>
      </figure>`;
}


// The hero's picture is the product's one idea, drawn with its mark: two
// arches for two clouds, a bead for the data, a line under both for the
// address that does not change. It replays the measured migration: each cell
// is one second of PROBE, and the bead is where the data was at that second.
const FREEZE = 29, SWITCH = 46;
function moving(c) {
  const seen = new Map(PROBE);
  let cells = '';
  for (let t = T0; t <= T1; t++) {
    const k = seen.get(t);
    cells += `<i data-t="${t}"${k ? ` data-k="${k}" data-say="${esc(c.timeline.says[k])}"` : ''}></i>`;
  }
  const arch = (x) => `M${x} 362V214a92 92 0 0 1 184 0V362`;
  const side = (x, name, cls) => `
          <text class="move__name" x="${x}" y="262">${name}</text>
          <g class="move__state move__state--${cls}" transform="translate(${x} 288)">
            <text data-s="open">open</text><text data-s="frozen">frozen</text><text data-s="moved">moved</text><text data-s="none">${esc(c.move.dash)}</text>
          </g>`;
  return `
      <figure class="move rise" style="--i:3" data-move data-phase="cf" data-freeze="${FREEZE}" data-switch="${SWITCH}" data-live="${esc(c.move.live)}" data-again="${esc(c.move.again)}">
        <svg viewBox="0 0 560 420" role="img" aria-label="${esc(c.archNote)}">
          <defs>
            <linearGradient id="arch-on" x1="0" y1="0" x2="0.9" y2="1"><stop offset="0" stop-color="#c9f060"/><stop offset="0.55" stop-color="#93c821"/><stop offset="1" stop-color="#5f8a10"/></linearGradient>
            <linearGradient id="arch-off" x1="0" y1="0" x2="1" y2="1"><stop offset="0" class="art__hi"/><stop offset="0.6" class="art__mid"/><stop offset="1" class="art__lo"/></linearGradient>
            <radialGradient id="bead" cx="0.36" cy="0.3" r="0.8"><stop offset="0" class="art__bead-hi"/><stop offset="0.35" class="art__bead"/><stop offset="1" class="art__bead-lo"/></radialGradient>
          </defs>
          <g class="move__bead"><circle cx="188" cy="338" r="21" fill="url(#bead)"/></g>
          <path class="move__arch" d="${arch(96)}"/><path class="move__arch" d="${arch(280)}"/>
          <path class="move__arch move__arch--on move__arch--cf" d="${arch(96)}"/>
          <path class="move__arch move__arch--on move__arch--aws" d="${arch(280)}"/>${side(188, 'Cloudflare', 'cf')}${side(372, 'AWS', 'aws')}
          <path class="move__ground" d="M36 362H524"/>
          <text class="move__address" x="280" y="392">${esc(c.move.address)}</text>
        </svg>
        <figcaption>${esc(c.move.label)}</figcaption>
        <div class="move__cells timeline__cells" role="img" aria-label="${esc(c.timeline.title)}">${cells}</div>
        <div class="move__foot">
          <p class="move__readout" data-readout aria-live="polite">${esc(c.move.rest)}</p>
          <button class="button button--secondary" type="button" data-play hidden>${esc(c.move.play)}</button>
        </div>
        <p class="move__live" data-live-line hidden></p>
      </figure>`;
}

const GITHUB = 'https://github.com/JetSquirrel/NativeShellCloud';
const OCTOCAT = '<svg viewBox="0 0 16 16" width="18" height="18" aria-hidden="true"><path fill="currentColor" d="M8 0a8 8 0 0 0-2.53 15.59c.4.07.55-.17.55-.38v-1.33c-2.23.48-2.7-1.07-2.7-1.07-.36-.93-.89-1.17-.89-1.17-.73-.5.05-.49.05-.49.8.06 1.23.83 1.23.83.72 1.22 1.88.87 2.33.66.07-.52.28-.87.5-1.07-1.77-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82a7.6 7.6 0 0 1 4 0c1.53-1.03 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.28.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48v2.19c0 .21.15.46.55.38A8 8 0 0 0 8 0Z"/></svg>';

function demo(c) {
  const d = c.demo;
  return `
  <section class="band band--tinted" id="demo">
    <div class="band__inner">
      <p class="kicker">${esc(d.kicker)}</p>
      <h2>${esc(d.title)}</h2>
      <p class="lead">${esc(d.lead)}</p>
      <div class="split">
        <div class="panel demo" data-demo data-state="boot">
          <div class="panel__bar"><span class="lights" aria-hidden="true"><i></i><i></i><i></i></span><b>${esc(d.bar)}</b><span class="tag is-out" data-demo-tag>${esc(d.tagOut)}</span></div>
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
            <tr>${r.map((d, i) => `<td>${strongLast && i === r.length - 1 ? `<strong>${esc(d)}</strong>` : esc(d)}</td>`).join('')}</tr>`).join('')}
          </tbody>
        </table>
      </div>`;

function page(c, lang) {
  const zh = lang === 'zh-CN';
  const up = zh ? '../' : '';
  const other = zh ? '../' : 'zh-CN/';
  return `<!doctype html>
<html lang="${lang}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${esc(c.title)}</title>
<meta name="description" content="${esc(c.description)}">
<meta property="og:title" content="NSH Cloud">
<meta property="og:description" content="${esc(c.slogan)}">
<meta property="og:type" content="website">
<meta name="twitter:card" content="summary">
<link rel="alternate" hreflang="${zh ? 'en' : 'zh-CN'}" href="${other}">
<link rel="icon" href="${up}assets/favicon.svg" type="image/svg+xml">
<script>(function(){try{var t=localStorage.getItem('theme');var d=t==='dark'||(t!=='light'&&matchMedia('(prefers-color-scheme: dark)').matches);if(!d)document.documentElement.classList.add('light')}catch(e){}})()</script>
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Figtree:wght@300..700&display=swap">
<link rel="stylesheet" href="${up}assets/site.css">
</head>
<body>
<a class="skip" href="#main">${esc(c.skip)}</a>
<header class="site-nav">
  <div class="site-nav__inner">
    <a class="brand" href="${zh ? './' : './'}" aria-label="NSH Cloud">${LOGO}<span>NSH Cloud</span></a>
    <nav class="site-nav__links" aria-label="NSH Cloud">
      <a href="#demo">${esc(c.nav.demo)}</a>
      <a href="#how">${esc(c.nav.how)}</a>
      <a href="#migration">${esc(c.nav.migration)}</a>
      <a href="#security">${esc(c.nav.security)}</a>
      <a href="#status">${esc(c.nav.status)}</a>
      <a href="#roadmap">${esc(c.nav.roadmap)}</a>
    </nav>
    <div class="site-nav__end">
      <a class="nsh-link" href="https://nsh.dev">${esc(c.nav.nsh)}</a>
      <a class="icon-link" href="${GITHUB}" aria-label="${esc(c.nav.github)}">${OCTOCAT}</a>
      <a href="${other}" lang="${zh ? 'en' : 'zh-CN'}">${esc(c.nav.otherLang)}</a>
      <div class="segmented" role="group" aria-label="${esc(c.nav.theme)}">
        <button type="button" data-theme="system" aria-pressed="true">${esc(c.nav.system)}</button>
        <button type="button" data-theme="light" aria-pressed="false">${esc(c.nav.light)}</button>
        <button type="button" data-theme="dark" aria-pressed="false">${esc(c.nav.dark)}</button>
      </div>
    </div>
  </div>
</header>

<main id="main">
  <section class="hero">
    <div class="band__inner hero__inner">
      <div>
        <span class="badge rise"><i></i>${esc(c.badge)}</span>
        <h1 class="rise" style="--i:1">NSH Cloud</h1>
        <p class="hero__slogan rise" style="--i:1">${esc(c.slogan)}</p>
        <ul class="hero__clouds rise" style="--i:2"><li>Cloudflare</li><li>AWS</li><li>${esc(c.yourAccount)}</li></ul>
        <p class="hero__note rise" style="--i:2">${esc(c.archNote)}</p>
        <p class="hero__lead rise" style="--i:2">${esc(c.lead)}</p>
        <div class="hero__actions rise" style="--i:3">
          <a class="button button--accent" href="#start">${esc(c.start)}</a>
          <a class="button button--secondary" href="#demo">${esc(c.nav.demo)}</a>
          <a class="button button--secondary" href="#how">${esc(c.how)}</a>
        </div>
        <dl class="hero__stats rise" style="--i:4">${STATS.map((n, i) => `
          <div><dt>${esc(c.stats[i])}</dt><dd>${n}</dd></div>`).join('')}
        </dl>
      </div>${moving(c)}
    </div>
  </section>
${demo(c)}

  <section class="band" id="how">
    <div class="band__inner">
      <p class="kicker">${esc(c.cmd.kicker)}</p>
      <h2>${esc(c.cmd.title)}</h2>
      <p class="lead">${esc(c.cmd.lead)}</p>
      <div class="split">${codePanel('Terminal', CMD, 'sh', c)}
        <ul class="rows">${c.cmd.rows.map((r) => `
          <li><b>${esc(r[0])}</b><span>${esc(r[1])}${zh ? '。' : '.'}<br>${esc(c.cmd.cols[2])}${zh ? '：' : ': '}${esc(r[2])}${zh ? '。' : '.'}</span></li>`).join('')}
        </ul>
      </div>
    </div>
  </section>

  <section class="band band--tinted">
    <div class="band__inner">
      <p class="kicker">${esc(c.project.kicker)}</p>
      <h2>${esc(c.project.title)}</h2>
      <p class="lead">${esc(c.project.lead)}</p>
      <div class="split">
        <div>
          <ul class="rows rows--files">${c.project.files.map(([f, d]) => `
            <li><b><code>${esc(f)}</code></b><span>${esc(d)}</span></li>`).join('')}
          </ul>
          <ul class="points">${c.project.points.map((p) => `
            <li>${esc(p)}</li>`).join('')}
          </ul>
        </div>${codePanel('cloud.ts', CLOUD_TS, 'ts', c)}
      </div>
    </div>
  </section>

  <section class="band">
    <div class="band__inner">
      <p class="kicker">${esc(c.clouds.kicker)}</p>
      <h2>${esc(c.clouds.title)}</h2>
      <p class="lead">${esc(c.clouds.lead)}</p>
      <div class="path">
        <div class="path__node"><b>${esc(c.clouds.path.app)}</b><span>${esc(c.clouds.path.appSub)}</span></div>
        <span class="path__arrow" aria-hidden="true">→</span>
        <div class="path__node is-accent"><b>${esc(c.clouds.path.entry)}</b><span>${esc(c.clouds.path.entrySub)}</span></div>
        <span class="path__arrow" aria-hidden="true">→</span>
        <div class="path__ends">
          <div class="path__node"><b>${esc(c.clouds.path.cf)}</b><span>${esc(c.clouds.path.cfSub)}</span></div>
          <div class="path__node"><b>${esc(c.clouds.path.aws)}</b><span>${esc(c.clouds.path.awsSub)}</span></div>
        </div>
      </div>${table(c.clouds.cols, c.clouds.rows)}
      <p class="note">${esc(c.clouds.note)}</p>
      <div class="split" style="margin-top:3.5rem">
        <div>
          <h3>${esc(c.conform.title)}</h3>
          <p class="lead">${esc(c.conform.lead)}</p>
        </div>${codePanel('Terminal', CONFORMANCE, 'log', c)}
      </div>
    </div>
  </section>

  <section class="band band--dots">
    <div class="band__inner">
      <p class="kicker">${esc(c.clients.kicker)}</p>
      <h2>${esc(c.clients.title)}</h2>
      <p class="lead">${esc(c.clients.lead)}</p>
      <ul class="chips">${HOSTS.map(([h, ran]) => `
        <li${ran ? '' : ' class="todo"'}><i></i>${esc(h)} <small>${esc(ran ? c.clients.ran : c.clients.notRun)}</small></li>`).join('')}
      </ul>
      <p class="note">${esc(c.clients.note)}</p>
    </div>
  </section>

  <section class="band band--tinted" id="migration">
    <div class="band__inner">
      <p class="kicker">${esc(c.migrate.kicker)}</p>
      <h2>${esc(c.migrate.title)}</h2>
      <p class="lead">${esc(c.migrate.lead)}</p>
      <div class="measured">${timeline(c)}
      </div>
      <ol class="cards" style="--cols:4">${c.migrate.steps.map((s, i) => `
        <li class="card"><span class="step">0${i + 1}</span><h3>${esc(s.title)}</h3><p>${esc(s.body)}</p><p class="fail">${esc(s.fail)}</p></li>`).join('')}
      </ol>
      <h3 style="margin-top:3.5rem;font-size:1.25rem;font-weight:620">${esc(c.migrate.tableTitle)}</h3>
      <p class="lead">${esc(c.migrate.tableLead)}</p>${table(c.migrate.cols, c.migrate.rows, true)}
    </div>
  </section>

  <section class="band" id="security">
    <div class="band__inner">
      <p class="kicker">${esc(c.security.kicker)}</p>
      <h2>${esc(c.security.title)}</h2>
      <p class="lead">${esc(c.security.lead)}</p>
      <ul class="cards" style="--cols:4">${c.security.cards.map((s) => `
        <li class="card"><h3>${esc(s.title)}</h3><p>${esc(s.body)}</p></li>`).join('')}
      </ul>${probe(c)}
    </div>
  </section>

  <section class="band band--tinted" id="status">
    <div class="band__inner">
      <p class="kicker">${esc(c.status.kicker)}</p>
      <h2>${esc(c.status.title)}</h2>
      <p class="lead">${esc(c.status.lead)}</p>
      <div class="split">
        <div>
          <h3>${esc(c.status.doneTitle)}</h3>
          <ul class="points">${c.status.done.map((p) => `
            <li>${esc(p)}</li>`).join('')}
          </ul>
        </div>
        <div>
          <h3>${esc(c.status.openTitle)}</h3>
          <ul class="points points--open">${c.status.open.map((p) => `
            <li>${esc(p)}</li>`).join('')}
          </ul>
        </div>
      </div>
    </div>
  </section>

  <section class="band" id="roadmap">
    <div class="band__inner">
      <p class="kicker">${esc(c.roadmap.kicker)}</p>
      <h2>${esc(c.roadmap.title)}</h2>
      <p class="lead">${esc(c.roadmap.lead)}</p>
      <ol class="cards" style="--cols:4">${c.roadmap.phases.map((s, i) => `
        <li class="card"><span class="step">P${i}</span><h3>${esc(s.title)}</h3><p>${esc(s.body)}</p></li>`).join('')}
      </ol>
    </div>
  </section>

  <section class="band band--dots closing" id="start">
    <div class="band__inner">
      <h2>${esc(c.closing.title[0])}<br>${esc(c.closing.title[1])}</h2>
      <p class="lead">${esc(c.closing.body)}</p>${codePanel('Terminal', START, 'sh', c, true)}
    </div>
  </section>
</main>

<footer class="footer">
  <div class="footer__inner">
    <span>${esc(c.footer.line)}</span>
    <span>${esc(c.footer.docs)}</span>
    <span class="footer__end"><a href="${GITHUB}">GitHub</a> · <a href="https://nsh.dev">nsh.dev</a></span>
  </div>
</footer>
<script type="module" src="${up}assets/site.js"></script>
</body>
</html>
`;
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

await mkdir(here('dist/zh-CN/'), { recursive: true });
await cp(here('assets/'), here('dist/assets/'), { recursive: true });
await writeFile(here('dist/index.html'), page(copy.en, 'en'));
await writeFile(here('dist/zh-CN/index.html'), page(copy['zh-CN'], 'zh-CN'));
// What the entry answers for a path the site does not have. Paths are absolute:
// the page is served under whatever address was asked for.
await writeFile(here('dist/404.html'), `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Not found · NSH Cloud</title>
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
  <p><a href="/">NSH Cloud</a> · <a href="/zh-CN/">简体中文</a></p>
</main>
</body>
</html>
`);
console.log('built dist/index.html, dist/zh-CN/index.html and dist/404.html');
