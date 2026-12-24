// Runs the generated Cloudflare Worker (worker.ts) on a local D1 stand-in:
// the SQLite file of a target that `nshc deploy --target cf` made.
// Started by `nshc serve`; not part of what is deployed.
// Usage: node cf_serve.mjs <generated/cf dir> <sqlite file> <port>
// Environment: DEV_CODE=<6 digits> makes every sign-in code that code;
// SITE_ORIGIN=<origin> is where the app's static files are served, the way
// Cloudflare's asset layer serves them next to a deployed Worker.
import { DatabaseSync } from 'node:sqlite'
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'
import { join } from 'node:path'
import { createHash } from 'node:crypto'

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
    if (fixed) raw.prepare('UPDATE _nshc_otp SET code_hash = ? WHERE email = ?').run(createHash('sha256').update(m.to + ':' + fixed).digest('hex'), m.to)
    else console.error('sign-in code for ' + m.to + ': ' + /[0-9]{6}/.exec(m.text)[0])
  } },
}
const site = process.env.SITE_ORIGIN
if (site) env.ASSETS = { fetch: r => fetch(site + new URL(r.url).pathname, { redirect: 'manual' }) }
const { default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)

createServer(async (req, res) => {
  try {
    const url = new URL(req.url, 'http://' + req.headers.host)
    const chunks = []
    for await (const c of req) chunks.push(c)
    const body = Buffer.concat(chunks)
    const headers = new Headers()
    for (const [k, v] of Object.entries(req.headers)) if (typeof v === 'string') headers.set(k, v)
    const out = await worker.fetch(new Request(url, { method: req.method, headers, body: body.length ? body : undefined }), env)
    const h = Object.fromEntries(out.headers)
    delete h['content-encoding']; delete h['content-length']; delete h['transfer-encoding']
    res.writeHead(out.status, h)
    res.end(Buffer.from(await out.arrayBuffer()))
  } catch (e) {
    res.writeHead(500, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ error: 'internal', detail: String(e) }))
  }
}).listen(Number(port), '127.0.0.1', () => console.log('listening ' + port))
