// Gives nsh apps their updates. Written by `nshc deploy`, which replaces it.
// It holds no key and changes nothing: it picks one of the packages whose
// manifests were signed before they got here, and the app checks what it is
// given. FILES is the private bucket: for each app <app id>/index.json, and
// the files of all its builds under <app id>/o/<sha256>.
//
//   GET /v1/<app id>/<build>/<runtime>/<group>/<file>
//
// build is that of the code the app runs, runtime the version of its nsh, and
// group a number from 0 to 99 that the app drew once. They are in the path
// because an app resolves the names in a manifest next to it, and drops a
// query. build and group choose nothing yet; every app sends them, so that a
// rollout by group needs no new app.
const PATH = /^\/v1\/([A-Za-z0-9][A-Za-z0-9._-]{0,199})\/(\d{1,15})\/(\d{1,6}(?:\.\d{1,6}){0,2})(?:[-+][0-9A-Za-z.+-]{1,64})?\/(\d{1,2})\/([A-Za-z0-9][A-Za-z0-9._-]{0,199})$/

const atLeast = (have, needs) => {
  const a = have.split('.').map(Number), b = needs.split(/[-+]/)[0].split('.').map(Number)
  for (let i = 0; i < 3; i++) if ((a[i] ?? 0) !== (b[i] ?? 0)) return (a[i] ?? 0) > (b[i] ?? 0)
  return true
}

// The newest released build, up to the current one, that this runtime runs.
// Builds above the current one were withdrawn. A runtime that runs none gets
// the current one, which its nsh turns down by itself.
const pick = (index, runtime) => {
  const out = index.builds.filter(r => r.released && r.build <= index.current).sort((a, b) => b.build - a.build)
  return out.find(r => atLeast(runtime, r.minRuntime)) ?? out[0]
}

const TYPES = { json: 'application/json', md: 'text/markdown; charset=utf-8', sig: 'text/plain; charset=utf-8' }

const no = (status, extra) => new Response(null, { status, headers: { 'cache-control': 'no-store', 'nshc-packages': '1', ...extra } })

export default {
  async fetch(req, env) {
    if (req.method !== 'GET' && req.method !== 'HEAD') return no(405, { allow: 'GET, HEAD' })
    const m = PATH.exec(new URL(req.url).pathname)
    if (!m) return no(404)
    const [, app, , runtime, , name] = m
    const stored = await env.FILES.get(`${app}/index.json`)
    if (!stored) return no(404)
    const index = await stored.json()
    const of = r => (r && Object.hasOwn(r.files, name) ? r.files[name] : undefined)
    // An app that read its manifest just before a release still finds its files
    // by name. By its SHA-256 a file is given out before its build is released:
    // that is how nshc sees that it arrives before any app is told of it. The
    // manifest is only ever the one picked.
    const file = of(pick(index, runtime)) ??
      (name.startsWith('latest.json') ? undefined
        : index.builds.filter(r => r.released).map(of).findLast(f => f) ??
          index.builds.flatMap(r => Object.values(r.files)).find(f => f.sha256 === name))
    if (!file) return no(404)

    const headers = {
      'content-type': TYPES[name.split('.').pop()] ?? 'application/octet-stream',
      'x-content-type-options': 'nosniff',
      // One address gives another file after the next release, so nothing
      // may be kept.
      'cache-control': 'no-store',
      'accept-ranges': 'bytes',
      etag: `"${file.sha256}"`,
    }
    // Downloads go on where they stopped: bytes=<from>-[<to>].
    // One that names the file it began with (If-Range) starts over when that
    // is not the file any more.
    const same = (req.headers.get('if-range') ?? headers.etag) === headers.etag
    const range = same && /^bytes=(\d{1,15})-(\d{0,15})$/.exec(req.headers.get('range') ?? '')
    let from = 0, to = file.size - 1
    if (range) {
      from = Number(range[1])
      if (range[2] !== '') to = Math.min(to, Number(range[2]))
      if (from >= file.size || to < from) return no(416, { 'content-range': `bytes */${file.size}` })
      headers['content-range'] = `bytes ${from}-${to}/${file.size}`
    }
    headers['content-length'] = String(to - from + 1)
    if (req.method === 'HEAD') return new Response(null, { status: range ? 206 : 200, headers })
    const object = await env.FILES.get(`${app}/o/${file.sha256}`, range ? { range: { offset: from, length: to - from + 1 } } : {})
    if (!object) return no(502)
    return new Response(object.body, { status: range ? 206 : 200, headers })
  },
}
