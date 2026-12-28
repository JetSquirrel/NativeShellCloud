// Runs the generated Cloudflare Worker (worker.ts) on a local D1 stand-in:
// the SQLite file of a target that `nshc deploy --target cf` made.
// Started by `nshc serve`; not part of what is deployed.
// Usage: node cf_serve.mjs <generated/cf dir> <sqlite file> <port>
// Environment: DEV_CODE=<6 digits> makes every sign-in code that code;
// SITE_ORIGIN=<origin> is where the app's static files are served, the way
// Cloudflare's asset layer serves them next to a deployed Worker;
// FILES_DIR=<directory> stands in for the R2 bucket, laid out as
// internal/files.Dir has it, so nshc reads and migrates the same files.
import { DatabaseSync } from 'node:sqlite'
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'
import { join, resolve, sep } from 'node:path'
import { createHash, randomUUID } from 'node:crypto'
import { mkdirSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from 'node:fs'

const [dir, file, port] = process.argv.slice(2)
const raw = new DatabaseSync(file)
raw.exec('PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000')

class Stmt {
  constructor(sql, args = []) { this.sql = sql; this.args = args }
  bind(...a) { return new Stmt(this.sql, a) }
  exec() { return raw.prepare(this.sql).run(...this.args) }
  async first() { return raw.prepare(this.sql).get(...this.args) ?? null }
  async all() { return { results: raw.prepare(this.sql).all(...this.args) } }
  async run() { return { meta: { changes: Number(this.exec().changes) } } }
}
const DB = {
  prepare: sql => new Stmt(sql),
  async batch(stmts) {
    raw.exec('BEGIN')
    try { const r = stmts.map(s => s.exec()); raw.exec('COMMIT'); return r } catch (e) { raw.exec('ROLLBACK'); throw e }
  },
}
const fixed = process.env.DEV_CODE
const env = {
  DB, MAIL_FROM: 'login@localhost', APP_NAME: process.env.APP_NAME ?? 'app', DEV_ORIGINS: 'loopback',
  // No mail service locally: the code goes where the operator sees it.
  EMAIL: { async send(m) {
    if (fixed) raw.prepare('UPDATE _nshc_flows SET code_hash = ? WHERE email = ?').run(createHash('sha256').update(m.to + ':' + fixed).digest('hex'), m.to)
    else console.error('sign-in code for ' + m.to + ': ' + /[0-9]{6}/.exec(m.text)[0])
  } },
}
const bucket = process.env.FILES_DIR
if (bucket) {
  const root = resolve(bucket)
  const keyRe = /^[a-z][a-z0-9_]{0,39}\/[0-9a-f-]{36}$/
  const at = key => {
    if (!keyRe.test(key)) throw new Error('invalid file key')
    const p = resolve(root, ...key.split('/'))
    if (!p.startsWith(root + sep)) throw new Error('file key escapes storage root')
    return p
  }
  const size = key => { try { return statSync(at(key)).size } catch { return null } }
  env.FILES = {
    async put(key, body, o) {
      const target = at(key)
      const bytes = Buffer.from(await new Response(body).arrayBuffer())
      if (createHash('sha256').update(bytes).digest('hex') !== o.sha256) throw new Error('put: The SHA-256 checksum you specified did not match what we received. (10037)')
      mkdirSync(join(target, '..'), { recursive: true, mode: 0o700 })
      const tmp = join(root, '.put-' + randomUUID())
      try {
        writeFileSync(tmp, bytes, { mode: 0o600 })
        renameSync(tmp, target)
      } catch (e) {
        rmSync(tmp, { force: true })
        throw e
      }
    },
    async head(key) { const n = size(key); return n === null ? null : { size: n } },
    async get(key, o) {
      const n = size(key)
      if (n === null) return null
      const from = o?.range.offset ?? 0
      return { size: n, body: readFileSync(at(key)).subarray(from, from + (o?.range.length ?? n)) }
    },
    async delete(key) { rmSync(at(key), { force: true }) },
  }
}
const site = process.env.SITE_ORIGIN
if (site) env.ASSETS = {
  fetch: r => {
    const u = new URL(r.url)
    return fetch(site + u.pathname + u.search, { method: r.method, redirect: 'manual' })
  },
}
const { default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)

const maxBodyBytes = 64 * 1024 * 1024
createServer(async (req, res) => {
  try {
    const host = req.headers.host || ('127.0.0.1:' + port)
    const url = new URL(req.url, 'http://' + host)
    const chunks = []
    let total = 0
    for await (const c of req) {
      total += c.length
      if (total > maxBodyBytes) {
        res.writeHead(413, { 'content-type': 'application/json' })
        res.end(JSON.stringify({ error: 'invalid', detail: 'body too large' }))
        req.destroy()
        return
      }
      chunks.push(c)
    }
    const body = Buffer.concat(chunks)
    const headers = new Headers()
    for (const [k, v] of Object.entries(req.headers)) if (typeof v === 'string') headers.set(k, v)
    const out = await worker.fetch(new Request(url, { method: req.method, headers, body: body.length ? body : undefined }), env)
    const h = Object.fromEntries(out.headers)
    delete h['content-encoding']; delete h['content-length']; delete h['transfer-encoding']
    res.writeHead(out.status, h)
    res.end(Buffer.from(await out.arrayBuffer()))
  } catch (e) {
    console.error('cf_serve error:', e)
    res.writeHead(500, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ error: 'internal' }))
  }
}).listen(Number(port), '127.0.0.1', () => console.log('listening ' + port))
