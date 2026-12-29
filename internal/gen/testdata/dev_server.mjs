// Serves the generated Cloudflare Worker (worker.ts) over HTTP on a D1 shim
// backed by node:sqlite, for end-to-end tests of nsh clients.
// Usage: node dev_server.mjs <dir with worker.ts and schema.sql> <port> <member email>...
// Test-only, outside the Worker: with TEST_CODE=<6 digits> the stored hash of each
// mailed code is replaced by that code's, because an nsh test cannot read mail;
// GET /__test/code?email= returns the last mailed code; POST /__test/state
// {write_state, moved_to} sets the write gate; TEST_CORS=1 is for `nsh test --target web`,
// whose page is served from another port: the Worker then takes pages of this
// machine, as under `nshc serve` (DEV_ORIGINS), and so do the /__test/ routes.
import { DatabaseSync } from 'node:sqlite'
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'
import { join } from 'node:path'
import { createHash, randomUUID } from 'node:crypto'

const [dir, port, ...members] = process.argv.slice(2)
// D1_FILE=<sqlite file> serves an existing database (one `nshc deploy --target cf`
// or `nshc migrate --to cf` made) instead of a fresh in-memory one.
const raw = new DatabaseSync(process.env.D1_FILE ?? ':memory:')
raw.exec('PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000')
if (!process.env.D1_FILE) {
  raw.exec(readFileSync(join(dir, 'schema.sql'), 'utf8'))
  for (const m of members) raw.prepare("INSERT INTO _nshc_app_users VALUES (?, ?, 'invited', 0, 0)").run(randomUUID(), m.toLowerCase())
}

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
const codes = new Map() // email -> last mailed code
const env = { DB, MAIL_FROM: 'login@app.example', APP_NAME: 'Todo', START_FLOOR_MS: '0', EMAIL: { async send(m) {
  codes.set(m.to, /[0-9]{6}/.exec(m.text)[0])
  const fixed = process.env.TEST_CODE
  if (fixed) raw.prepare('UPDATE _nshc_flows SET code_hash = ? WHERE email = ?').run(createHash('sha256').update(m.to + ':' + fixed).digest('hex'), m.to)
} } }
if (process.env.TEST_CORS) env.DEV_ORIGINS = 'loopback'
const { default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)

createServer(async (req, res) => {
  try {
    const url = new URL(req.url, 'http://' + req.headers.host)
    const chunks = []
    for await (const c of req) chunks.push(c)
    const body = Buffer.concat(chunks)
    const test = url.pathname.startsWith('/__test/')
    const cors = process.env.TEST_CORS && test ? { 'access-control-allow-origin': '*', 'access-control-allow-headers': 'authorization, content-type', 'access-control-allow-methods': 'GET, POST, PATCH, DELETE' } : {}
    if (req.method === 'OPTIONS' && process.env.TEST_CORS && test) { res.writeHead(204, cors); res.end(); return }
    let out
    if (url.pathname === '/__test/code') {
      out = Response.json({ code: codes.get(url.searchParams.get('email')) ?? null })
    } else if (url.pathname === '/__test/state') {
      const s = JSON.parse(body.toString())
      raw.prepare("UPDATE _nshc_meta SET value = ? WHERE key = 'write_state'").run(s.write_state)
      raw.prepare("UPDATE _nshc_meta SET value = ? WHERE key = 'moved_to'").run(s.moved_to ?? '')
      out = Response.json({ ok: true })
    } else {
      const headers = new Headers()
      for (const [k, v] of Object.entries(req.headers)) if (typeof v === 'string') headers.set(k, v)
      out = await worker.fetch(new Request(url, { method: req.method, headers, body: body.length ? body : undefined }), env)
    }
    res.writeHead(out.status, { ...Object.fromEntries(out.headers), ...cors })
    res.end(Buffer.from(await out.arrayBuffer()))
  } catch (e) {
    res.writeHead(500, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ error: 'internal', detail: String(e) }))
  }
}).listen(Number(port), '127.0.0.1', () => console.log('listening', port))
