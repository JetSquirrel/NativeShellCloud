// Theme switch, copy buttons, the timeline's readout, the menu and the docs sidebar. The page reads without this file.

const root = document.documentElement;

function applyTheme(choice) {
  const dark = choice === 'dark' || (choice !== 'light' && matchMedia('(prefers-color-scheme: dark)').matches);
  root.classList.toggle('light', !dark);
  for (const b of document.querySelectorAll('[data-theme]')) {
    b.setAttribute('aria-pressed', String(b.dataset.theme === (choice || 'system')));
  }
}

function storedTheme() {
  try { return localStorage.getItem('theme'); } catch { return null; }
}

applyTheme(storedTheme());
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => applyTheme(storedTheme()));
for (const b of document.querySelectorAll('[data-theme]')) {
  b.addEventListener('click', () => {
    const choice = b.dataset.theme === 'system' ? null : b.dataset.theme;
    try { choice ? localStorage.setItem('theme', choice) : localStorage.removeItem('theme'); } catch {}
    applyTheme(choice);
  });
}

for (const b of document.querySelectorAll('[data-copy]')) {
  b.addEventListener('click', async () => {
    const pre = b.closest('.panel')?.querySelector('pre');
    if (!pre) return;
    const label = b.textContent;
    try {
      await navigator.clipboard.writeText(pre.textContent);
      b.textContent = b.dataset.done;
    } catch {
      b.textContent = b.dataset.failed;
    }
    setTimeout(() => { b.textContent = label; }, 1400);
  });
}

// The timeline reads as a slider: pointing at it, dragging a finger over it or
// the arrow keys pick the nearest second that has an answer, and say what it was.
for (const t of document.querySelectorAll('[data-timeline]')) {
  const readout = t.querySelector('[data-readout]'), strip = t.querySelector('[data-cells]');
  const idle = readout.textContent;
  const cells = [...strip.querySelectorAll('i[data-k]')];
  let at = 0;
  const show = (i) => {
    cells.forEach((c, n) => c.classList.toggle('is-on', n === i));
    if (i < 0) { readout.textContent = idle; return; }
    at = i;
    const { t: second, say } = cells[i].dataset, b = document.createElement('b');
    b.textContent = second;
    readout.replaceChildren(b, ' ', say);
    strip.setAttribute('aria-valuenow', String(i + 1));
    strip.setAttribute('aria-valuetext', `${second}: ${say}`);
  };
  const nearest = (x) => {
    let best = 0, gap = Infinity;
    cells.forEach((c, i) => {
      const r = c.getBoundingClientRect(), d = Math.abs(r.left + r.width / 2 - x);
      if (d < gap) { gap = d; best = i; }
    });
    return best;
  };
  strip.setAttribute('role', 'slider');
  strip.tabIndex = 0;
  strip.setAttribute('aria-valuemin', '1');
  strip.setAttribute('aria-valuemax', String(cells.length));
  strip.setAttribute('aria-valuenow', '1');
  strip.setAttribute('aria-valuetext', `${cells[0].dataset.t}: ${cells[0].dataset.say}`);
  readout.removeAttribute('aria-live');
  for (const type of ['pointermove', 'pointerdown']) strip.addEventListener(type, (e) => show(nearest(e.clientX)));
  // A mouse that leaves clears the reading; after a tap it stays, or nobody could read it.
  strip.addEventListener('pointerleave', (e) => { if (e.pointerType === 'mouse') show(-1); });
  strip.addEventListener('focus', () => { if (strip.matches(':focus-visible')) show(at); });
  strip.addEventListener('blur', () => show(-1));
  strip.addEventListener('keydown', (e) => {
    const to = { ArrowRight: at + 1, ArrowUp: at + 1, ArrowLeft: at - 1, ArrowDown: at - 1, Home: 0, End: cells.length - 1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    show(Math.max(0, Math.min(cells.length - 1, to)));
  });
}

// The menu of a narrow screen closes on a choice, on Escape and on a press outside it.
for (const menu of document.querySelectorAll('[data-menu]')) {
  menu.addEventListener('click', (e) => { if (e.target.closest('a')) menu.open = false; });
  document.addEventListener('pointerdown', (e) => { if (!menu.contains(e.target)) menu.open = false; });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && menu.open) { menu.open = false; menu.querySelector('summary').focus(); }
  });
}

// A panel of the top navigation opens on a press, and on hover where there is
// a mouse. It closes on a choice, on Escape and on a press outside it.
{
  const drops = [...document.querySelectorAll('[data-drop]')];
  const hover = matchMedia('(hover: hover) and (pointer: fine)').matches;
  let closing;
  for (const d of drops) {
    d.addEventListener('click', (e) => { if (e.target.closest('a')) d.open = false; });
    if (!hover) continue;
    d.addEventListener('mouseenter', () => {
      clearTimeout(closing);
      for (const other of drops) other.open = other === d;
    });
    d.addEventListener('mouseleave', () => { closing = setTimeout(() => { d.open = false; }, 140); });
    // Hover has already opened it: a press with the mouse must not close it again.
    d.querySelector('summary').addEventListener('click', (e) => { if (e.detail > 0 && d.open) e.preventDefault(); });
  }
  if (drops.length) {
    document.addEventListener('pointerdown', (e) => { for (const d of drops) if (!d.contains(e.target)) d.open = false; });
    document.addEventListener('keydown', (e) => {
      if (e.key !== 'Escape') return;
      for (const d of drops) if (d.open) { d.open = false; d.querySelector('summary').focus(); }
    });
  }
}

// The docs sidebar marks the section being read.
{
  const side = document.querySelector('.docs__side');
  const links = side ? [...side.querySelectorAll('a[href^="#"]')] : [];
  const sections = links.map((a) => document.getElementById(a.hash.slice(1)));
  let now = -1, queued = false;
  const mark = () => {
    queued = false;
    const end = innerHeight + scrollY >= root.scrollHeight - 2;
    const i = end ? sections.length - 1 : sections.findLastIndex((s) => s.getBoundingClientRect().top < innerHeight * 0.3);
    if (i === now) return;
    links[now]?.removeAttribute('aria-current');
    now = i;
    const link = links[i];
    if (!link) return;
    link.setAttribute('aria-current', 'location');
    const box = side.getBoundingClientRect(), r = link.getBoundingClientRect();
    if (r.top < box.top + 40 || r.bottom > box.bottom - 40) side.scrollTop += r.top - box.top - box.height / 2;
  };
  if (links.length) {
    addEventListener('scroll', () => { if (!queued) { queued = true; requestAnimationFrame(mark); } }, { passive: true });
    mark();
  }
}

// The live demo: sign in with an emailed code, then keep notes in this site's
// own database. Everything goes through /api, the protocol every Native Shell Cloud
// entry speaks (docs/protocol.md). The token stays in this browser only.
for (const box of document.querySelectorAll('[data-demo]')) {
  const copy = JSON.parse(box.querySelector('[data-demo-copy]').textContent);
  const $ = (sel) => box.querySelector(sel);
  const wire = $('[data-demo-wire]'), errorBox = $('[data-demo-error]'), list = $('[data-demo-notes]');
  const KEY = 'nshc.demo.session';
  let session = null, email = '', notes = [];

  const store = (s) => {
    session = s;
    try { s ? localStorage.setItem(KEY, JSON.stringify(s)) : localStorage.removeItem(KEY); } catch {}
  };
  const fail = (code) => {
    errorBox.textContent = copy.errors[code] ?? copy.errors.other;
    errorBox.hidden = false;
  };
  const setState = (state, focus = true) => {
    box.dataset.state = state;
    const tag = $('[data-demo-tag]');
    tag.textContent = state === 'in' ? copy.tagIn : copy.tagOut;
    tag.classList.toggle('is-out', state !== 'in');
    if (focus) box.querySelector(`[data-step="${state}"] input`)?.focus({ preventScroll: true });
  };

  // One request. Shows it as it went over the wire; returns {status, body}.
  async function call(method, path, body) {
    errorBox.hidden = true;
    let res, data = null;
    try {
      res = await fetch('/api' + path, {
        method,
        headers: { 'content-type': 'application/json', ...(session ? { authorization: 'Bearer ' + session.token } : {}) },
        body: body === undefined ? undefined : JSON.stringify(body),
      });
      data = await res.json();
    } catch {
      if (!res) { wire.textContent = `${method} /api${path} → ×`; fail('offline'); return { status: 0, body: null }; }
    }
    const ok = res.status < 400;
    wire.replaceChildren(`${method} /api${path.split('/').map((p) => (/^[0-9a-f-]{36}$/.test(p) ? p.slice(0, 8) + '…' : p)).join('/')} → `);
    const b = document.createElement('b');
    b.textContent = res.status + (ok ? '' : ' ' + (data?.error ?? ''));
    b.classList.toggle('is-bad', !ok);
    wire.append(b);
    if (!ok) {
      if (res.status === 401 && session) { store(null); setState('out'); }
      fail(data?.error);
    }
    return { status: res.status, body: data };
  }

  function render() {
    list.replaceChildren();
    $('[data-demo-count]').textContent = notes.length;
    if (!notes.length) {
      const li = document.createElement('li');
      li.className = 'is-empty';
      li.textContent = copy.empty;
      list.append(li);
      return;
    }
    for (const n of [...notes].reverse()) {
      const li = document.createElement('li'), p = document.createElement('p'), meta = document.createElement('small'), rm = document.createElement('button');
      p.textContent = n.text;
      meta.textContent = `${n.id.slice(0, 8)} · ${new Date(n.created_at).toLocaleString()}`;
      rm.type = 'button'; rm.className = 'demo__link'; rm.textContent = copy.remove;
      rm.addEventListener('click', async () => {
        rm.disabled = true;
        const r = await call('DELETE', '/notes/' + n.id);
        if (r.status === 200 || r.status === 404) { notes = notes.filter((x) => x.id !== n.id); render(); } else rm.disabled = false;
      });
      li.append(p, rm, meta);
      list.append(li);
    }
  }

  async function load() {
    const r = await call('GET', '/notes?limit=100');
    if (r.status === 200) { notes = r.body.items; render(); }
  }

  const busy = (form, on) => { for (const el of form.querySelectorAll('button, input')) el.disabled = on; };

  $('[data-step="out"]').addEventListener('submit', async (e) => {
    e.preventDefault();
    const form = e.currentTarget;
    email = form.email.value.trim().toLowerCase();
    busy(form, true);
    const r = await call('POST', '/auth/start', { email });
    busy(form, false);
    if (r.status !== 200) return;
    $('[data-demo-sent]').textContent = copy.sent;
    setState('code');
  });
  $('[data-step="code"]').addEventListener('submit', async (e) => {
    e.preventDefault();
    const form = e.currentTarget;
    busy(form, true);
    const r = await call('POST', '/auth/verify', { email, code: form.code.value.trim() });
    busy(form, false);
    if (r.status !== 200) return;
    form.reset();
    store({ token: r.body.token, email: r.body.email });
    $('[data-demo-who]').textContent = r.body.email;
    setState('in');
    await load();
  });
  $('[data-demo-back]').addEventListener('click', () => { errorBox.hidden = true; setState('out'); });
  $('[data-demo-reload]').addEventListener('click', load);
  $('[data-demo-out]').addEventListener('click', async () => {
    await call('POST', '/auth/signout');
    store(null); notes = []; setState('out');
  });
  $('[data-demo-add]').addEventListener('submit', async (e) => {
    e.preventDefault();
    const form = e.currentTarget, text = form.text.value.trim();
    if (!text) return;
    // The id makes the request safe to send twice: the second one returns the same row.
    const request_id = crypto.randomUUID();
    busy(form, true);
    const r = await call('POST', '/notes', { request_id, fields: { text } });
    busy(form, false);
    if (r.status !== 201) return;
    form.reset(); form.text.focus({ preventScroll: true });
    notes.push(r.body); render();
  });

  // A session kept from an earlier visit is checked with the backend, not trusted.
  try { session = JSON.parse(localStorage.getItem(KEY)); } catch {}
  if (session?.token) {
    const r = await call('GET', '/auth/me');
    if (r.status === 200) { $('[data-demo-who]').textContent = r.body.email; setState('in', false); await load(); }
    else { store(null); errorBox.hidden = true; setState('out', false); }
  } else {
    setState('out', false);
  }
}

// The hero: which cloud answers this very page, asked from its own backend.
for (const fig of document.querySelectorAll('[data-tree]')) {
  try {
    const res = await fetch('/api/health');
    const state = (await res.json()).write_state;
    const cloud = res.headers.get('cf-ray') ? 'Cloudflare' : res.headers.get('x-amzn-requestid') || res.headers.get('x-amz-cf-id') ? 'AWS' : null;
    if (res.ok && state && cloud) {
      fig.dataset.home = cloud === 'AWS' ? 'aws' : 'cf';
      const line = fig.querySelector('[data-live-line]');
      const [before, mid, after] = fig.dataset.live.split(/\{cloud\}|\{state\}/);
      const b1 = document.createElement('b'), b2 = document.createElement('b');
      b1.textContent = cloud; b2.textContent = state;
      line.replaceChildren(before, b1, mid, b2, after);
      line.hidden = false;
    }
  } catch {}
}

// The security section's check: the visitor's own browser sends the requests
// a stranger could send, and each answer is put next to what the protocol says.
for (const box of document.querySelectorAll('[data-probe]')) {
  const run = box.querySelector('[data-probe-run]');
  const made = () => Array.from(crypto.getRandomValues(new Uint8Array(43)), (b) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'[b % 64]).join('');
  run.hidden = false;
  run.addEventListener('click', async () => {
    run.disabled = true;
    for (const li of box.querySelectorAll('li')) {
      const got = li.querySelector('[data-got]');
      li.classList.remove('is-pass', 'is-fail');
      got.textContent = '…';
      const { method, path, token, status } = li.dataset;
      let text = box.dataset.offline, ok = false;
      try {
        const res = await fetch(path.replace('<id>', crypto.randomUUID()), {
          method,
          headers: { 'content-type': 'application/json', ...(token === 'made-up' ? { authorization: 'Bearer ' + made() } : {}) },
          body: method === 'POST' ? JSON.stringify({ request_id: crypto.randomUUID(), fields: { text: 'from a stranger' } }) : undefined,
        });
        const body = await res.json().catch(() => ({}));
        ok = res.status === Number(status);
        text = `${res.status}${body.error ? ' ' + body.error : ''} · ${ok ? box.dataset.pass : box.dataset.fail}`;
      } catch {}
      li.classList.add(ok ? 'is-pass' : 'is-fail');
      got.textContent = text;
    }
    run.disabled = false;
    run.textContent = box.dataset.again;
  });
}
