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

// The path of a request: which cloud answers this very page, asked from its own backend.
for (const path of document.querySelectorAll('[data-path]')) {
  try {
    const res = await fetch('/api/health');
    const state = (await res.json()).write_state;
    const home = res.headers.get('cf-ray') ? 'cf' : res.headers.get('x-amzn-requestid') || res.headers.get('x-amz-cf-id') ? 'aws' : null;
    if (res.ok && state && home) path.dataset.home = home;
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
