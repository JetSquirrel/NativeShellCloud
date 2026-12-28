// Runs the generated Cloudflare Worker (worker.ts) against a D1 shim backed by
// node:sqlite, using the generated D1 schema. Usage: node worker_smoke.mjs <dir>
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
const { handleApi, default: worker } = await import(pathToFileURL(join(dir, 'worker.ts')).href)
const env = { DB }
const A = { subject: 'cf-a', email: 'a@x.io' }, B = { subject: 'cf-b', email: 'b@x.io' }, C = { subject: 'cf-c', email: 'c@x.io' }
raw.prepare("INSERT INTO _nshc_app_users VALUES ('00000000-0000-4000-8000-00000000000a', 'a@x.io', 'invited', 0, 0)").run()
raw.prepare("INSERT INTO _nshc_app_users VALUES ('00000000-0000-4000-8000-00000000000b', 'b@x.io', 'invited', 0, 0)").run()

async function call(ident, method, path, body) {
  const r = await handleApi(new Request('https://w.example' + path, { method, body: body === undefined ? undefined : JSON.stringify(body) }), env, ident)
  return { status: r.status, body: await r.json() }
}
let n = 0
function expect(name, cond, got) {
  if (!cond) { console.error('FAIL', name, JSON.stringify(got)); process.exit(1) }
  n++
}

let r = await call(A, 'POST', '/api/session'); expect('A first sign-in consumes invite', r.status === 200, r)
r = await call(B, 'POST', '/api/session'); expect('B first sign-in', r.status === 200, r)
r = await call(C, 'POST', '/api/session'); expect('stranger link_required', r.status === 403 && r.body.error === 'link_required', r)
r = await call(null, 'GET', '/api/todos'); expect('anonymous 401', r.status === 401, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r1', fields: { title: '\u3000 发布第一个 NSH 应用 \t' } })
expect('A creates, title trimmed with JS set', r.status === 201 && r.body.title === '发布第一个 NSH 应用' && r.body.done === false, r)
const t1 = r.body.id
r = await call(A, 'POST', '/api/todos', { request_id: 'r1', fields: { title: '发布第一个 NSH 应用' } }); expect('retry returns same row', r.status === 201 && r.body.id === t1, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r1', fields: { title: 'different' } }); expect('request_id reuse with other content 409', r.status === 409, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r2', fields: { title: 'x', owner_id: 'b' } }); expect('owner_id rejected', r.status === 400, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r3', fields: { title: '😀'.repeat(200) } }); expect('200 emoji ok', r.status === 201, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r4', fields: { title: '😀'.repeat(201) } }); expect('201 emoji 400', r.status === 400, r)
r = await call(B, 'GET', '/api/todos'); expect('B sees none of A', r.status === 200 && r.body.items.length === 0, r)
r = await call(B, 'PATCH', '/api/todos/' + t1, { done: true }); expect('B cannot update A', r.status === 404, r)
r = await call(B, 'DELETE', '/api/todos/' + t1); expect('B cannot delete A', r.status === 404, r)
r = await call(A, 'PATCH', '/api/todos/' + t1, { done: true }); expect('A toggles', r.status === 200 && r.body.done === true, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r1', fields: { title: '发布第一个 NSH 应用' } }); expect('retry after update returns the current row', r.status === 201 && r.body.id === t1 && r.body.done === true, r)
r = await call(A, 'POST', '/api/todos', { request_id: 'r1', fields: { title: 'different' } }); expect('still a conflict for other content', r.status === 409, r)
expect('request_hash is not exposed', !('request_hash' in r.body) && !('request_hash' in (await call(A, 'GET', '/api/todos')).body.items[0]), r)
const stored = raw.prepare('SELECT request_hash AS h FROM todos WHERE id = ?').get(t1).h
expect('request_hash matches the Go canonical form', stored === process.argv[3], { stored, want: process.argv[3] })
for (const p of ['constructor', '__proto__', 'toString', 'hasOwnProperty']) { r = await call(A, 'GET', '/api/' + p); expect('/api/' + p + ' is 404', r.status === 404, r) }
raw.exec("UPDATE _nshc_meta SET value = 'frozen' WHERE key = 'write_state'")
r = await call(A, 'POST', '/api/todos', { request_id: 'r5', fields: { title: 'late' } }); expect('frozen 409', r.status === 409 && r.body.error === 'frozen', r)
raw.exec("UPDATE _nshc_meta SET value = CASE key WHEN 'write_state' THEN 'moved' ELSE 'https://new.example/' END WHERE key IN ('write_state', 'moved_to')")
r = await call(A, 'DELETE', '/api/todos/' + t1); expect('moved 409 with location', r.status === 409 && r.body.error === 'moved' && r.body.location === 'https://new.example/', r)

// ---- sign-in through fetch(): email code -> bearer token (fresh database) ----
raw.exec("UPDATE _nshc_meta SET value = CASE key WHEN 'write_state' THEN 'open' ELSE '' END WHERE key IN ('write_state', 'moved_to')")
raw.prepare("INSERT INTO _nshc_app_users VALUES ('00000000-0000-4000-8000-00000000000d', 'd@x.io', 'invited', 0, 0)").run()
raw.prepare("INSERT INTO _nshc_app_users VALUES ('00000000-0000-4000-8000-00000000000e', 'e@x.io', 'disabled', 0, 0)").run()
const sent = []
const mail = { DB, EMAIL: { async send(m) { sent.push(m) } }, MAIL_FROM: 'login@app.example', APP_NAME: 'Todo', START_FLOOR_MS: '0' }
async function http(e, method, path, body, token, ip) {
  const headers = token ? { authorization: 'Bearer ' + token } : {}
  if (ip) headers['cf-connecting-ip'] = ip
  const res = await worker.fetch(new Request('https://w.example' + path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) }), e)
  return { status: res.status, body: await res.json() }
}
const codeOf = m => /[0-9]{6}/.exec(m.text)[0]
r = await http({ DB }, 'POST', '/api/auth/start', { email: 'd@x.io' }); expect('no mailer: 503 for everyone', r.status === 503, r)
r = await http(mail, 'POST', '/api/auth/start', { email: 'nobody@x.io' }); expect('stranger gets the same answer', r.status === 200 && r.body.ok === true && !('dev_code' in r.body), r)
expect('stranger costs no mail', sent.length === 0, sent)
r = await http(mail, 'POST', '/api/auth/start', { email: 'e@x.io' }); expect('disabled member gets no mail', r.status === 200 && sent.length === 0, r)
r = await http(mail, 'POST', '/api/auth/start', { email: ' D@X.io ' }); expect('member is mailed a code', r.status === 200 && sent.length === 1 && sent[0].to === 'd@x.io' && !('dev_code' in r.body), { r, sent })
const stored2 = raw.prepare("SELECT code_hash AS h FROM _nshc_flows WHERE email = 'd@x.io'").get().h
expect('code is stored hashed', stored2.length === 64 && !stored2.includes(codeOf(sent[0])), stored2)
r = await http(mail, 'POST', '/api/auth/start', { email: 'd@x.io' }); expect('second code within a minute is not sent', r.status === 200 && sent.length === 1, sent)
const code = codeOf(sent[0]), wrong = code === '000000' ? '111111' : '000000'
r = await http(mail, 'POST', '/api/auth/verify', { email: 'd@x.io', code: wrong }); expect('wrong code 401', r.status === 401 && r.body.error === 'invalid_code', r)
r = await http(mail, 'POST', '/api/auth/verify', { email: 'nobody@x.io', code }); expect('code is bound to its email', r.status === 401, r)
r = await http(mail, 'POST', '/api/auth/verify', { email: 'd@x.io', code }); expect('right code returns a token', r.status === 200 && r.body.token.length === 43 && r.body.email === 'd@x.io', r)
const tok = r.body.token
expect('token is stored hashed', raw.prepare('SELECT count(*) AS c FROM _nshc_sessions WHERE token_hash = ?').get(tok).c === 0, null)
r = await http(mail, 'POST', '/api/auth/verify', { email: 'd@x.io', code }); expect('a code signs in once', r.status === 401, r)
r = await http(mail, 'GET', '/api/auth/me', undefined, tok); expect('me', r.status === 200 && r.body.email === 'd@x.io', r)
r = await http(mail, 'GET', '/api/todos'); expect('no token 401', r.status === 401, r)
r = await http(mail, 'GET', '/api/todos', undefined, 'x'.repeat(43)); expect('unknown token 401', r.status === 401, r)
r = await http(mail, 'POST', '/api/todos', { request_id: 'd1', fields: { title: 'D 的待办' } }, tok); expect('token creates', r.status === 201, r)
r = await http(mail, 'GET', '/api/todos', undefined, tok); expect('token lists only its owner rows', r.status === 200 && r.body.items.length === 1 && r.body.items[0].title === 'D 的待办', r)
r = await http(mail, 'GET', '/api/todos?limit=-1', undefined, tok); expect('limit=-1 is 400', r.status === 400, r)
r = await http(mail, 'GET', '/api/todos?after=junk', undefined, tok); expect('bad cursor is 400', r.status === 400, r)
// a list longer than one page says so, and next leads to what was added last
for (let i = 2; i <= 101; i++) {
  if (i === 101) await new Promise(r => setTimeout(r, 5)) // records of one millisecond are ordered by id
  await http(mail, 'POST', '/api/todos', { request_id: 'd' + i, fields: { title: 'todo ' + i } }, tok)
}
r = await http(mail, 'GET', '/api/todos', undefined, tok)
expect('101 records: the first page has 100 and says there is more', r.body.items.length === 100 && r.body.next === r.body.items[99].created_at + '_' + r.body.items[99].id, r.body.next)
expect('the newest is not on it', !r.body.items.some(x => x.request_id === 'd101'), null)
r = await http(mail, 'GET', '/api/todos?after=' + r.body.next, undefined, tok)
expect('next leads to the rest, and ends', r.body.items.length === 1 && r.body.next === null, r)
r = await http(mail, 'GET', '/api/todos?limit=101', undefined, tok)
expect('a page that is just full is the last', r.body.items.length === 101 && r.body.next === null, r.body.next)
// 5 wrong guesses lock the code, even if the 6th guess is right
const clear = () => raw.exec('DELETE FROM _nshc_flows; DELETE FROM _nshc_limits')
const echo = { DB, DEV_OTP: 'echo', START_FLOOR_MS: '0' }
const start = (e, flow, ip) => http(e, 'POST', '/api/auth/start', { email: 'd@x.io', flow }, undefined, ip)
const verify = (code, flow) => http(mail, 'POST', '/api/auth/verify', { email: 'd@x.io', code, flow })
clear()
r = await start(echo); expect('dev echo returns the code', r.status === 200 && /^[0-9]{6}$/.test(r.body.dev_code), r)
const c2 = r.body.dev_code, w2 = c2 === '000000' ? '111111' : '000000'
for (let i = 0; i < 5; i++) await verify(w2)
r = await verify(c2); expect('locked after 5 wrong guesses', r.status === 401, r)
// expiry
clear()
r = await start(echo)
raw.exec("UPDATE _nshc_flows SET expires_at = 1")
r = await verify(r.body.dev_code); expect('expired code 401', r.status === 401, r)
// someone who knows the address cannot keep its owner out: not by guessing ...
clear()
const mine = 'owner-0123456789abcdef', theirs = 'other-0123456789abcdef', ME = '198.51.100.1', THEM = '203.0.113.9'
r = await start(echo, mine, ME)
const c3 = r.body.dev_code, w3 = c3 === '000000' ? '111111' : '000000'
await start(echo, theirs, THEM)
for (let i = 0; i < 6; i++) { await verify(w3, theirs); await verify(w3); await verify(w3, 'flow-nobody-ever-opened') }
r = await verify(c3, theirs); expect('a code is no good in another flow', r.status === 401, r)
r = await verify(c3, mine); expect('wrong guesses in other flows do not lock the code', r.status === 200, r)
// ... and not by asking for codes
clear(); sent.length = 0
for (let i = 0; i < 5; i++) r = await start(mail, 'other-0123456789abcde' + i, THEM)
expect('5 codes an hour from one network', r.status === 200 && sent.length === 5, { r, n: sent.length })
r = await start(mail, 'other-0123456789abcde6', THEM); expect('the 6th is refused, and says so', r.status === 429 && r.body.error === 'rate_limited' && sent.length === 5, r)
r = await start(mail, mine, ME); expect('the owner still gets one', r.status === 200 && sent.length === 6, r)
r = await verify(codeOf(sent[5]), mine); expect('and it signs in', r.status === 200, r)
clear(); sent.length = 0
for (let i = 0; i < 6; i++) r = await http(mail, 'POST', '/api/auth/start', { email: 'nobody@x.io' }, undefined, THEM)
expect('a stranger address is refused after as many', r.status === 429 && sent.length === 0, r)
// a flow gets one code a minute; asking again keeps the first
clear(); sent.length = 0
await start(mail, mine); await start(mail, mine)
expect('one code a minute for a flow', sent.length === 1, sent.length)
r = await verify(codeOf(sent[0]), mine); expect('and the first one still works', r.status === 200, r)
clear(); sent.length = 0
for (let i = 0; i < 21; i++) r = await start(mail, 'flow-0123456789abc-' + i)
expect('at most 20 codes an hour for a mailbox', r.status === 429 && sent.length === 20, sent.length)
for (const bad of ['short', 'x'.repeat(65), 'has a space in it!', 7, {}]) { r = await start(mail, bad); expect('not a flow: ' + JSON.stringify(bad), r.status === 400, r) }
expect('no network or address is kept as it is', raw.prepare("SELECT count(*) AS c FROM _nshc_limits WHERE key LIKE '%@%' OR key LIKE '%.%'").get().c === 0, null)
clear()
// an end the app has left answers nothing but its health
raw.exec("UPDATE _nshc_meta SET value = CASE key WHEN 'write_state' THEN 'moved' ELSE 'https://new.example/' END WHERE key IN ('write_state', 'moved_to')")
sent.length = 0
for (const [m, path, b] of [['GET', '/api/todos'], ['GET', '/api/auth/me'], ['POST', '/api/session'], ['POST', '/api/auth/signout'], ['POST', '/api/auth/start', { email: 'd@x.io' }],
  ['POST', '/api/auth/verify', { email: 'd@x.io', code: '123456' }], ['POST', '/api/todos', { request_id: 'late', fields: { title: 'late' } }]]) {
  for (const t of [tok, undefined]) {
    r = await http(mail, m, path, b, t)
    expect('moved: ' + m + ' ' + path, r.status === 409 && r.body.error === 'moved' && r.body.location === 'https://new.example/' && !('items' in r.body), r)
  }
}
expect('and mails no code', sent.length === 0, sent)
r = await http(mail, 'GET', '/api/health'); expect('health still answers', r.status === 200 && r.body.write_state === 'moved', r)
raw.exec("UPDATE _nshc_meta SET value = CASE key WHEN 'write_state' THEN 'open' ELSE '' END WHERE key IN ('write_state', 'moved_to')")
r = await http(mail, 'GET', '/api/auth/me', undefined, tok); expect('the session was not touched', r.status === 200, r)
// removal takes effect on the next request; sign-out kills the token
raw.exec("UPDATE _nshc_app_users SET status = 'disabled' WHERE email = 'd@x.io'")
r = await http(mail, 'GET', '/api/todos', undefined, tok); expect('disabled member 403 with a live token', r.status === 403 && r.body.error === 'not_member', r)
raw.exec("UPDATE _nshc_app_users SET status = 'active' WHERE email = 'd@x.io'")
r = await http(mail, 'POST', '/api/auth/signout', undefined, tok); expect('signout', r.status === 200, r)
r = await http(mail, 'GET', '/api/todos', undefined, tok); expect('token dead after signout', r.status === 401, r)
// a code request takes the same time for members and strangers, and a mail that fails looks the same
clear()
// The mail takes 200 ms of a 300 ms floor: adding the two would differ by 200 ms, far more than a busy machine moves one.
const slow = { ...mail, START_FLOOR_MS: '300', EMAIL: { async send() { await new Promise(r => setTimeout(r, 200)); sent.push(1) } } }
const timed = async (e, email) => { const t = Date.now(); const r = await http(e, 'POST', '/api/auth/start', { email }); return { r, ms: Date.now() - t } }
const ts = await timed(slow, 'nobody@x.io'), tm = await timed(slow, 'd@x.io')
expect('stranger and member both wait for the floor', ts.ms >= 295 && tm.ms >= 295 && Math.abs(ts.ms - tm.ms) < 120 && ts.r.status === 200 && tm.r.status === 200, { stranger: ts.ms, member: tm.ms })
clear()
r = await http({ ...mail, EMAIL: { async send() { throw new Error('mail down') } } }, 'POST', '/api/auth/start', { email: 'd@x.io' })
expect('a failed mail answers like any other request', r.status === 200 && r.body.ok === true && Object.keys(r.body).length === 1, r)
// ... and health says so, until a mail goes out again
const health = async e => (await http(e, 'GET', '/api/health')).body.mail
const failing = code => ({ ...mail, EMAIL: { async send() { throw Object.assign(new Error('down'), { code }) } } })
let h = await health(mail)
expect('health says mail fails, and since when', h.state === 'failing' && Math.abs(Date.now() - h.since) < 60000, h)
raw.exec("UPDATE _nshc_meta SET value = '1000' WHERE key IN ('mail_failing_since', 'mail_failed_at')")
clear(); await start(failing('E_INTERNAL_SERVER_ERROR'), mine); h = await health(mail)
expect('since is the first failure, not the last', h.since === 1000 && raw.prepare("SELECT value AS v FROM _nshc_meta WHERE key = 'mail_failed_at'").get().v !== '1000', h)
clear(); await start(mail, mine); h = await health(mail)
expect('a mail that goes out ends it', h.state === 'ok' && Object.keys(h).length === 1, h)
const before = JSON.stringify(await http(mail, 'GET', '/api/health'))
clear(); await new Promise(r => setTimeout(r, 5)); await start(mail, mine)
expect('health does not change with a mail: it would tell who is a member', JSON.stringify(await http(mail, 'GET', '/api/health')) === before, before)
clear(); await start(failing('E_RECIPIENT_SUPPRESSED'), mine); h = await health(mail)
expect('an address that takes no mail is not a failure of the sender', h.state === 'ok', h)
h = await health({ DB }); expect('no mailer', h.state === 'not_configured', h)
const dflt = await timed({ DB, EMAIL: mail.EMAIL, MAIL_FROM: 'login@app.example', START_FLOOR_MS: 'junk' }, 'nobody@x.io')
expect('default floor applies when the setting is not a number', dflt.ms >= 1450, dflt.ms)
clear()
r = await http(mail, 'GET', '/api/health'); expect('health reports the write state without a token', r.status === 200 && r.body.ok === true && r.body.write_state === 'open', r)
raw.exec("UPDATE _nshc_meta SET value = 'import' WHERE key = 'write_state'")
r = await http(mail, 'GET', '/api/health'); expect('health follows the database', r.body.write_state === 'import' && Object.keys(r.body).length === 3, r)
raw.exec("UPDATE _nshc_meta SET value = 'open' WHERE key = 'write_state'")
r = await call(A, 'GET', '/api/todos/123/extra'); expect('4-segment path is 404', r.status === 404, r)
// Simulate write_state flipping to frozen between writeGate() and D1 INSERT trigger
const raceDB = {
  prepare(sql) {
    const s = DB.prepare(sql)
    if (sql.startsWith('INSERT INTO')) {
      return {
        bind(...a) {
          const bound = s.bind(...a)
          return {
            async run() {
              raw.exec("UPDATE _nshc_meta SET value = 'frozen' WHERE key = 'write_state'")
              return bound.run()
            }
          }
        }
      }
    }
    return s
  },
  batch: DB.batch,
}
r = await handleApi(new Request('https://w.example/api/todos', { method: 'POST', body: JSON.stringify({ request_id: 'r-race', fields: { title: 'race' } }) }), { DB: raceDB }, A)
expect('trigger abort during write returns 409 frozen', r.status === 409 && (await r.json()).error === 'frozen', r.status)
raw.exec("UPDATE _nshc_meta SET value = 'open' WHERE key = 'write_state'")
raw.exec("UPDATE _nshc_sessions SET expires_at = 1")
// pages of other origins: the ones cloud.ts lists, and nobody else
const cross = async (e, method, path, origin, preflight) => {
  const headers = {}
  if (origin) headers.origin = origin
  if (preflight) { headers['access-control-request-method'] = 'POST'; headers['access-control-request-headers'] = 'authorization,content-type' }
  const res = await worker.fetch(new Request('https://w.example' + path, { method, headers }), e)
  return { status: res.status, allow: res.headers.get('access-control-allow-origin'), vary: res.headers.get('vary'), headers: Object.fromEntries(res.headers), body: res.status === 204 ? null : await res.json() }
}
r = await cross(mail, 'OPTIONS', '/api/todos', 'https://app.example.com', true)
expect('preflight from a listed origin', r.status === 204 && r.allow === 'https://app.example.com' && r.headers['access-control-allow-headers'].includes('authorization') && r.headers['access-control-allow-methods'].includes('PATCH') && !('access-control-allow-credentials' in r.headers) && r.vary === 'Origin', r)
r = await cross(mail, 'GET', '/api/todos', 'https://app.example.com')
expect('a listed origin may read the answer, and still needs a token', r.status === 401 && r.allow === 'https://app.example.com' && r.body.error === 'unauthenticated' && r.headers['cache-control'] === 'no-store', r)
for (const o of ['https://evil.example', 'https://app.example.com.evil.example', 'http://app.example.com', 'http://localhost:5173', 'null']) {
  r = await cross(mail, 'OPTIONS', '/api/todos', o, true)
  const g = await cross(mail, 'GET', '/api/health', o)
  expect('no header for ' + o, r.status !== 204 && r.allow === null && g.status === 200 && g.allow === null && g.vary === 'Origin', { r, g })
}
r = await cross(mail, 'GET', '/api/health')
expect('a request without an origin is answered as before', r.status === 200 && r.allow === null, r)
r = await cross({ ...mail, DEV_ORIGINS: 'loopback' }, 'OPTIONS', '/api/todos', 'http://localhost:5173', true)
expect('a local run takes pages of this machine', r.status === 204 && r.allow === 'http://localhost:5173', r)
r = await cross({ ...mail, DEV_ORIGINS: 'loopback' }, 'OPTIONS', '/api/todos', 'http://localhost.evil.example', true)
expect('and only of this machine', r.status !== 204 && r.allow === null, r)
if (process.argv[4]) {
  // the same Worker generated from a model without origins
  const { default: bare } = await import(pathToFileURL(process.argv[4]).href)
  const res = await bare.fetch(new Request('https://w.example/api/todos', { method: 'OPTIONS', headers: { origin: 'https://app.example.com', 'access-control-request-method': 'POST' } }), mail)
  expect('an app that lists no origins sends no such header', res.status !== 204 && res.headers.get('access-control-allow-origin') === null && res.headers.get('vary') === null, { status: res.status, headers: Object.fromEntries(res.headers) })
}
console.log('ok', n, 'checks')
