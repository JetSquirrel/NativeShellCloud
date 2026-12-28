// Runs the Worker of an app with open sign-up against a D1 shim backed by
// node:sqlite. Usage: node signup_smoke.mjs <dir>
import { DatabaseSync } from 'node:sqlite'
import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { join } from 'node:path'

const dir = process.argv[2]
const raw = new DatabaseSync(':memory:')
raw.exec('PRAGMA foreign_keys = ON')
raw.exec(readFileSync(join(dir, 'schema.sql'), 'utf8'))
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
const { default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)
const sent = []
const env = { DB, EMAIL: { async send(m) { sent.push(m) } }, MAIL_FROM: 'login@app.example', APP_NAME: 'Game', START_FLOOR_MS: '0' }
async function http(method, path, body, { token, ip } = {}) {
  const headers = {}
  if (token) headers.authorization = 'Bearer ' + token
  if (ip) headers['cf-connecting-ip'] = ip
  const res = await worker.fetch(new Request('https://w.example' + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) }), env)
  return { status: res.status, body: await res.json() }
}
const start = (email, ip) => http('POST', '/api/auth/start', { email }, { ip })
const count = (sql, ...a) => raw.prepare('SELECT count(*) AS c FROM ' + sql).get(...a).c
const codeOf = m => /[0-9]{6}/.exec(m.text)[0]
let n = 0
function expect(name, cond, got) {
  if (!cond) { console.error('FAIL', name, JSON.stringify(got)); process.exit(1) }
  n++
}

// an address nobody invited: code, then member, then its own records
let r = await start('New@X.io', '203.0.113.7')
expect('a stranger is mailed a code', r.status === 200 && sent.length === 1 && sent[0].to === 'new@x.io' && Object.keys(r.body).length === 1, { r, sent })
expect('asking for a code makes no member', count('_nshc_app_users') === 0, null)
const code = codeOf(sent[0]), wrong = code === '000000' ? '111111' : '000000'
r = await http('POST', '/api/auth/verify', { email: 'new@x.io', code: wrong })
expect('a wrong code makes no member', r.status === 401 && count('_nshc_app_users') === 0, r)
r = await http('POST', '/api/auth/verify', { email: 'new@x.io', code })
expect('the code signs the stranger in', r.status === 200 && r.body.email === 'new@x.io', r)
const token = r.body.token
expect('and makes one active member', count("_nshc_app_users WHERE email = 'new@x.io' AND status = 'active'") === 1, null)
r = await http('POST', '/api/todos', { request_id: 'save', fields: { title: 'mine' } }, { token })
expect('who writes', r.status === 201, r)
raw.exec('UPDATE _nshc_flows SET sent_at = 0'); sent.length = 0
await start('new@x.io'); r = await http('POST', '/api/auth/verify', { email: 'new@x.io', code: codeOf(sent[0]) })
const again = await http('GET', '/api/todos', undefined, { token: r.body.token })
expect('signing in again finds the same records', again.body.items.length === 1 && count('_nshc_app_users') === 1, again)

// invited and disabled members
raw.prepare("INSERT INTO _nshc_app_users VALUES ('00000000-0000-4000-8000-00000000000e', 'out@x.io', 'disabled', 0, 0)").run()
sent.length = 0
r = await start('out@x.io'); expect('a disabled member gets no code', r.status === 200 && sent.length === 0, r)

// one network
raw.exec('DELETE FROM _nshc_limits'); sent.length = 0
for (let i = 0; i < 20; i++) await start('n' + i + '@x.io', '198.51.100.1')
expect('20 codes from one network', sent.length === 20, sent.length)
r = await start('n20@x.io', '198.51.100.1'); expect('the 21st is refused, and says so', r.status === 429 && r.body.error === 'rate_limited' && sent.length === 20, r)
r = await start('n21@x.io', '198.51.100.2'); expect('another network is not affected', r.status === 200 && sent.length === 21, r)
expect('the network is not stored as it is', count("_nshc_limits WHERE key LIKE '%198.51%'") === 0, null)
raw.exec("UPDATE _nshc_limits SET window_start = window_start - 3600000")
r = await start('n22@x.io', '198.51.100.1'); expect('an hour later it may ask again', r.status === 200 && sent.length === 22, r)
raw.exec("DELETE FROM _nshc_limits")
for (const ip of ['2001:db8:1:2::1', '2001:db8:1:2:aaaa:bbbb:cccc:dddd']) await start('v6-' + ip.length + '@x.io', ip)
expect('one /64 is one network', count("_nshc_limits WHERE key LIKE 'net:%'") === 1, null)
await start('v6-other@x.io', '2001:db8:1:3::1')
expect('the next /64 is another', count("_nshc_limits WHERE key LIKE 'net:%'") === 2, null)

// the day's mail to new addresses
raw.exec("DELETE FROM _nshc_limits"); raw.exec('DELETE FROM _nshc_flows'); sent.length = 0
raw.prepare("INSERT INTO _nshc_limits VALUES ('new', ?, 499)").run(Date.now())
const quiet = console.error, logged = []; console.error = m => logged.push(m)
await start('last@x.io'); r = await start('late@x.io')
console.error = quiet
expect('the 501st new address gets the same answer and no mail', r.status === 200 && r.body.ok === true && sent.length === 1 && sent[0].to === 'last@x.io', { r, sent })
expect('it is logged, without the address', logged.length === 1 && !logged[0].includes('@'), logged)
await start('new@x.io'); expect('a member still gets a code', sent.length === 2 && sent[1].to === 'new@x.io', sent)
raw.exec("UPDATE _nshc_limits SET window_start = window_start - 86400000"); raw.exec('UPDATE _nshc_flows SET sent_at = 0'); await start('late@x.io')
expect('the next day new addresses do too', sent.length === 3, sent.length)

// a mail that fails because of what a stranger typed is no outage; any other is
{
  const send = env.EMAIL.send, mailState = async () => (await http('GET', '/api/health')).body.mail.state
  console.error = () => {}
  env.EMAIL.send = async () => { throw Object.assign(new Error('x'), { code: 'E_VALIDATION_ERROR' }) }
  await start('typo@x.invalid'); expect('a bad address of a stranger', await mailState() === 'ok', null)
  env.EMAIL.send = async () => { throw Object.assign(new Error('x'), { code: 'E_DAILY_LIMIT_EXCEEDED' }) }
  await start('other@x.io'); expect('a sender that is out of mail', await mailState() === 'failing', null)
  console.error = quiet; env.EMAIL.send = send
}

// what strangers leave behind goes
raw.exec('UPDATE _nshc_flows SET expires_at = 1'); await start('tidy@x.io')
expect('codes past their time are deleted', count('_nshc_flows') === 1, count('_nshc_flows'))
console.log('ok', n, 'checks')
