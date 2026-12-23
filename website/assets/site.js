// Theme switch, copy buttons and the timeline's readout. The page works without this file.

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

// Hovering or focusing a cell says what that second's write got back.
for (const t of document.querySelectorAll('[data-timeline]')) {
  const readout = t.querySelector('[data-readout]');
  const idle = readout.innerHTML;
  const cells = [...t.querySelectorAll('.timeline__cells i[data-k]')];
  const show = (cell) => {
    for (const c of cells) c.classList.toggle('is-on', c === cell);
    readout.innerHTML = cell ? `<b>${cell.dataset.t}</b> · ${cell.dataset.say}` : idle;
  };
  for (const c of cells) {
    c.addEventListener('pointerenter', () => show(c));
    c.addEventListener('focus', () => show(c));
    c.addEventListener('blur', () => show(null));
  }
  t.querySelector('.timeline__cells').addEventListener('pointerleave', () => show(null));
}

// The live demo: sign in with an emailed code, then keep notes in this site's
// own database. Everything goes through /api, the protocol every NSH Cloud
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

// The hero's picture replays the measured migration: the cell under the
// pointer, or the one the replay has reached, decides where the bead is.
for (const fig of document.querySelectorAll('[data-move]')) {
  const cells = [...fig.querySelectorAll('.move__cells i')];
  const readout = fig.querySelector('[data-readout]'), play = fig.querySelector('[data-play]');
  const freeze = Number(fig.dataset.freeze), cut = Number(fig.dataset.switch);
  const rest = readout.textContent;
  let home = 'cf', timer = 0;

  const show = (cell) => {
    for (const c of cells) c.classList.toggle('is-now', c === cell);
    if (!cell) {
      fig.dataset.phase = home;
      fig.style.setProperty('--p', home === 'aws' ? 1 : 0);
      readout.textContent = rest;
      return;
    }
    const t = Number(cell.dataset.t);
    fig.dataset.phase = t < freeze ? 'cf' : t < cut ? 'frozen' : 'aws';
    fig.style.setProperty('--p', Math.min(1, Math.max(0, (t - freeze) / (cut - freeze))));
    readout.replaceChildren();
    const b = document.createElement('b');
    b.textContent = t + ' s';
    readout.append(b, cell.dataset.say ? ' · ' + cell.dataset.say : '');
  };
  const stop = () => { clearInterval(timer); timer = 0; };

  for (const c of cells) {
    c.addEventListener('pointerenter', () => { stop(); show(c); });
  }
  fig.querySelector('.move__cells').addEventListener('pointerleave', () => { if (!timer) show(null); });

  play.hidden = false;
  play.addEventListener('click', () => {
    stop();
    let i = 0;
    play.textContent = fig.dataset.again;
    show(cells[0]);
    // 74 seconds of log in about 9.
    timer = setInterval(() => {
      i += 1;
      if (i >= cells.length) { stop(); setTimeout(() => { if (!timer) show(null); }, 2200); return; }
      show(cells[i]);
    }, 120);
  });

  // Where this very page's data is now, asked from its own backend.
  try {
    const res = await fetch('/api/health');
    const state = (await res.json()).write_state;
    const cloud = res.headers.get('cf-ray') ? 'Cloudflare' : res.headers.get('x-amzn-requestid') || res.headers.get('x-amz-cf-id') ? 'AWS' : null;
    if (res.ok && state && cloud) {
      home = cloud === 'AWS' ? 'aws' : 'cf';
      if (!timer && !fig.querySelector('.is-now')) show(null);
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
