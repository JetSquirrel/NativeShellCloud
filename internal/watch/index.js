// The checks of `nshc watch`: is the app up for someone outside? The same
// file runs under Node on a developer's machine (`node index.js run`) and as
// a CloudWatch Synthetics canary (exports.handler), so both say the same.
//
// It sends anonymous GET requests only: nothing is stored, no mail is sent,
// and it holds no credential. Three requests a run, side by side, each cut
// off after REQUEST_MS, so a run is short even when the app hangs: a canary
// is billed for its time too.
//
// Environment: NSHC_WATCH_URL, the app's origin; NSHC_WATCH_SITE=1 when the
// entry also serves the app's pages.
'use strict'

const REQUEST_MS = 8000

async function get(url, redirect) {
  const res = await fetch(url, { redirect, headers: { 'user-agent': 'nshc-watch' }, signal: AbortSignal.timeout(REQUEST_MS) })
  return { status: res.status, type: res.headers.get('content-type') ?? '', text: await res.text() }
}

function parse(text) {
  try { return JSON.parse(text) ?? {} } catch { return {} }
}

// Each returns '' when all is well, or what is wrong. health is the answer of
// /api/health, asked for once a run.
const checks = {
  async 'the backend answers and takes writes'(origin, health) {
    const r = await health
    const b = parse(r.text)
    if (r.status !== 200 || b.ok !== true) return 'GET /api/health answered HTTP ' + r.status
    // frozen: a migration stopped halfway. moved: the address still leads to the old end.
    return b.write_state === 'open' ? '' : 'the backend refuses writes (write state ' + String(b.write_state).slice(0, 20) + ')'
  },
  async 'sign-in codes are mailed'(origin, health) {
    const m = parse((await health).text).mail // an entry of an earlier nshc does not say
    return m?.state === 'failing' ? 'mail has failed since ' + new Date(Number(m.since) || 0).toISOString() + ': nobody can sign in' : ''
  },
  async 'a caller without a session is refused'(origin) {
    const r = await get(origin + '/api/auth/me', 'manual')
    if (r.status === 409 && parse(r.text).error === 'moved') return '' // the first check says so
    return r.status === 401 && parse(r.text).error === 'unauthenticated' ? '' : 'GET /api/auth/me without a token answered HTTP ' + r.status + ', want 401'
  },
}
const siteChecks = {
  async 'the home page opens'(origin) {
    const r = await get(origin + '/', 'follow')
    return r.status === 200 && r.type.startsWith('text/html') && r.text.length > 0 ? '' : 'GET / answered HTTP ' + r.status + ' ' + r.type
  },
}

async function run(origin, site) {
  const all = Object.entries(site ? { ...checks, ...siteChecks } : checks)
  const health = get(origin + '/api/health', 'manual')
  health.catch(() => {}) // each check that waits for it reports it
  const results = await Promise.all(all.map(async ([name, check]) => {
    const began = performance.now()
    let got
    try { got = await check(origin, health) } catch (e) {
      got = e?.name === 'TimeoutError' ? 'no answer in ' + REQUEST_MS / 1000 + ' s' : 'no answer: ' + (e?.cause?.code ?? e?.message ?? String(e))
    }
    return { name, ok: got === '', ms: Math.round(performance.now() - began), got }
  }))
  return { ok: results.every((r) => r.ok), checks: results }
}

const fromEnv = () => run(process.env.NSHC_WATCH_URL, process.env.NSHC_WATCH_SITE === '1')

// A canary run fails when its handler throws.
exports.handler = async () => {
  const r = await fromEnv()
  console.log(JSON.stringify(r))
  if (!r.ok) throw new Error(r.checks.filter((c) => !c.ok).map((c) => c.name + ': ' + c.got).join('; '))
}

if (process.argv[2] === 'run') fromEnv().then((r) => console.log(JSON.stringify(r)))
