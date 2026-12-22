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
