// Runs the generated Worker and the generated client on an app with a
// storage. The Worker: whose files are whose, and what a frozen or moved end
// refuses. The client: what it sends to an address outside the entry.
// Usage: node files_smoke.mjs <dir with worker.ts, schema.sql, cloud.ts and node_modules/nsh>
import { DatabaseSync } from 'node:sqlite'
import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { join } from 'node:path'
import { createHash } from 'node:crypto'

const dir = process.argv[2]
const raw = new DatabaseSync(':memory:')
raw.exec(readFileSync(join(dir, 'schema.sql'), 'utf8'))
class Stmt {
  constructor(sql, args = []) { this.sql = sql; this.args = args }
  bind(...a) { return new Stmt(this.sql, a) }
  exec() { return raw.prepare(this.sql).run(...this.args) }
  async first() { return raw.prepare(this.sql).get(...this.args) ?? null }
  async all() { return { results: raw.prepare(this.sql).all(...this.args) } }
  async run() { return { meta: { changes: Number(this.exec().changes) } } }
}
const DB = { prepare: sql => new Stmt(sql), async batch(s) { return s.map(x => x.exec()) } }
const kept = new Map()
let during = null // runs while content is on its way
const FILES = {
  async put(k, body, o) {
    const b = Buffer.from(await new Response(body).arrayBuffer())
    if (during) { during(); during = null }
    if (createHash('sha256').update(b).digest('hex') !== o.sha256) throw new Error('put: checksum mismatch (10037)')
    kept.set(k, b)
  },
  async head(k) { return kept.has(k) ? { size: kept.get(k).length } : null },
  async get(k) { return kept.has(k) ? { size: kept.get(k).length, body: kept.get(k) } : null },
  async delete(k) { kept.delete(k) },
}
const { handleApi, default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)
const env = { DB, FILES }
const A = { subject: 'cf-a', email: 'a@x.io' }, B = { subject: 'cf-b', email: 'b@x.io' }
for (const [i, u] of [A, B].entries()) raw.prepare("INSERT INTO _nshc_app_users VALUES (?, ?, 'invited', 0, 0)").run('00000000-0000-4000-8000-00000000000' + i, u.email)
let n = 0
function expect(name, cond, got) {
  if (!cond) { console.error('FAIL', name, JSON.stringify(got)); process.exit(1) }
  n++
}
async function call(who, method, path, body, e = env) {
  const bytes = body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body)
  const headers = bytes === undefined ? {} : { 'content-length': String(Buffer.byteLength(bytes)) }
  const r = await handleApi(new Request('https://w.example' + path, { method, body: bytes, headers }), e, who)
  return { status: r.status, body: await r.json() }
}
for (const u of [A, B]) await call(u, 'POST', '/api/session')
const sha = s => createHash('sha256').update(s).digest('hex')
const create = (who, id, text, e) => call(who, 'POST', '/api/photos', { request_id: id, fields: { name: 'x.png', type: 'image/png', size: text.length, sha256: sha(text) } }, e)

let r = await create(A, 'none', 'abc', { DB })
expect('without a bucket a storage says so', r.status === 503 && r.body.error === 'storage_not_configured', r)
r = await create(A, 'r1', 'abc'); expect('create', r.status === 201 && r.body.upload.url === '/api/photos/' + r.body.id + '/content', r)
const at = '/api/photos/' + r.body.id
for (const [m, p, b] of [['PUT', '/content', 'abc'], ['POST', '/ready'], ['GET', '/url'], ['DELETE', '']]) {
  r = await call(B, m, at + p, b); expect('B: ' + m + p, r.status === 404, r)
}
expect('and nothing of B was kept', kept.size === 0, [...kept.keys()])
r = await call(A, 'PUT', at + '/content', 'abd'); expect('other content', r.status === 400 && kept.size === 0, r)
r = await call(A, 'PUT', at + '/content', 'abc'); expect('content', r.status === 200, r)
const state = (s, to = '') => { raw.prepare("UPDATE _nshc_meta SET value = ? WHERE key = 'write_state'").run(s); raw.prepare("UPDATE _nshc_meta SET value = ? WHERE key = 'moved_to'").run(to) }
state('frozen')
r = await call(A, 'POST', at + '/ready'); expect('ready while frozen', r.status === 409 && r.body.error === 'frozen', r)
r = await call(A, 'PUT', at + '/content', 'abc'); expect('content while frozen', r.status === 409, r)
state('moved', 'https://new.example')
r = await call(A, 'POST', at + '/ready'); expect('ready after a move', r.status === 409 && r.body.location === 'https://new.example', r)
state('open')
r = await call(A, 'POST', at + '/ready'); expect('ready', r.status === 200 && r.body.size === 3 && !('ready' in r.body), r)
r = await call(B, 'GET', at + '/url'); expect('B has no address of it', r.status === 404, r)
r = await call(A, 'GET', at + '/url'); expect('A has', r.status === 200, r)
let res = await worker.fetch(new Request('https://w.example' + r.body.url), env)
expect('and it reads the file with no session', res.status === 200 && await res.text() === 'abc', res.status)
state('moved', 'https://new.example')
res = await worker.fetch(new Request('https://w.example' + r.body.url), env)
expect('nor does its address work once the app has moved', res.status === 409 && (await res.json()).location === 'https://new.example', res.status)
state('open')
const old = new URL('https://w.example' + r.body.url); old.searchParams.set('e', String(Date.now() - 1))
res = await worker.fetch(new Request(old), env); expect('an expired address', res.status === 403, res.status)

r = await create(A, 'r2', 'xyz')
const gone = r.body.id
during = () => raw.prepare('DELETE FROM photos WHERE id = ?').run(gone)
r = await call(A, 'PUT', '/api/photos/' + gone + '/content', 'xyz')
expect('content of a file deleted meanwhile is not kept', r.status === 404 && !kept.has('photos/' + gone), r)

// ---------- the client, when the entry sends it to another service ----------
const { files, configure, CloudError } = await import(pathToFileURL(join(dir, 'cloud.ts')).href)
const { Storage } = await import(pathToFileURL(join(dir, 'node_modules', 'nsh', 'index.js')).href)
await Storage.setItem('nshc.session', JSON.stringify({ token: 'secret-token', email: 'a@x.io', expires_at: Date.now() + 1e6 }))
let sent = [], put = []
globalThis.fetch = async (url, init = {}) => {
  const u = new URL(url)
  sent.push({ host: u.host, method: init.method, path: u.pathname, headers: init.headers ?? {} })
  if (u.host === 'bucket.example') {
    const next = put.shift()
    if (next === 'drop') throw new TypeError('connection lost')
    return new Response(null, { status: next })
  }
  const file = { id: 'f1', name: 'n', type: 'image/png', size: 3, sha256: sha('abc'), created_at: 1, updated_at: 1 }
  if (init.method === 'POST' && u.pathname === '/api/photos') return Response.json({ ...file, upload: { url: 'https://bucket.example/k?sig=1', method: 'PUT', headers: { 'if-none-match': '*' } } }, { status: 201 })
  return Response.json(u.pathname.endsWith('/url') ? { url: 'https://bucket.example/k?read', expires_at: 1 } : file)
}
const blob = new Blob(['abc'], { type: 'image/png' })
put = ['drop', 412]
let f = await files.photos.upload(blob, { name: 'n' })
expect('a lost answer is tried again, and 412 means it had arrived', f.id === 'f1' && sent.map(s => s.method + s.path).join() === 'POST/api/photos,PUT/k,PUT/k,POST/api/photos/f1/ready', sent)
expect('the session never goes to the other service', sent.every(s => s.host === 'bucket.example' ? !('authorization' in s.headers) && s.headers['if-none-match'] === '*' : s.headers.authorization === 'Bearer secret-token'), sent)
expect('an address of another service is given as it is', await files.photos.url('f1') === 'https://bucket.example/k?read')
sent = []; put = [403]
const code = await files.photos.upload(blob).then(() => 'none', e => e instanceof CloudError ? e.code + e.status : String(e))
expect('a refused upload fails and takes its record back', code === 'upload_failed403' && sent.at(-1).method === 'DELETE', { code, sent })
console.log('ok', n, 'checks')
