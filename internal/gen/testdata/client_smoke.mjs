// Runs the generated client (cloud.ts) in Node with a Storage and a fetch of
// its own, to see which entry each request goes to and which token it carries.
// Usage: node client_smoke.mjs <dir with cloud.ts and node_modules/nsh>
import { pathToFileURL } from 'node:url'
import { join } from 'node:path'

const dir = process.argv[2]
const { Storage } = await import(pathToFileURL(join(dir, 'node_modules', 'nsh', 'index.js')).href)
const { auth, db, configure, CloudError } = await import(pathToFileURL(join(dir, 'cloud.ts')).href)

let n = 0
function expect(name, cond, got) {
  if (!cond) { console.error('FAIL', name, JSON.stringify(got)); process.exit(1) }
  n++
}
// Each entry issues its own token and takes only that one.
const sent = []
let hold = null // when set, the next answer waits for it
globalThis.fetch = async (url, init = {}) => {
  const u = new URL(url)
  const token = (init.headers?.authorization ?? '').replace('Bearer ', '')
  sent.push({ origin: u.origin, path: u.pathname, token, query: u.search, body: init.body ? JSON.parse(init.body) : null })
  if (hold) { const h = hold; hold = null; await h }
  const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
  const mine = 'token-of-' + u.host
  if (u.pathname === '/api/auth/start') return json(200, { ok: true })
  if (u.pathname === '/api/auth/verify') return json(200, { token: mine, email: JSON.parse(init.body).email, expires_at: Date.now() + 3600e3 })
  if (u.pathname === '/api/auth/signout') return json(200, { ok: true })
  if (token !== mine) return json(401, { error: 'unauthenticated' })
  if (u.searchParams.get('after') === '1_a') return json(200, { items: [{ id: 'second page' }], next: null })
  return json(200, { items: [{ id: u.host }], next: '1_a' })
}
const last = () => sent[sent.length - 1]
const code = async f => { try { await f(); return 'none' } catch (e) { return e instanceof CloudError ? e.code : String(e) } }

// the entry the file was generated for
await auth.start('a@x.io')
expect('the built-in entry is used until configured', last().origin === 'https://built.example', last())
const flow = last().body.flow
await auth.start(' A@x.io ')
expect('asking again for an address stays in its flow', /^[0-9a-f-]{36}$/.test(flow) && last().body.flow === flow, last())
await auth.verify('a@x.io', '123456')
expect('the code goes back with the flow it was asked for in', last().body.flow === flow, last())
await auth.start('a@x.io')
expect('a sign-in ends the flow', last().body.flow !== flow, last())
await auth.start('b@x.io'); await auth.verify('a@x.io', '123456')
expect('a flow is of one address', !('flow' in last().body), last())
let rows = await db.todos.list()
const first = await db.todos.page({ limit: 1 }), second = await db.todos.page({ limit: 1, after: first.next })
expect('page says where the next one starts', first.next === '1_a' && first.items.length === 1 && last().query === '?limit=1&after=1_a', last())
expect('and that the last one is', second.next === null && second.items[0].id === 'second page', second)
expect('signed in at the built-in entry', rows[0].id === 'built.example' && last().token === 'token-of-built.example', last())
expect('its session is kept under the name it always had', Storage.dump()['nshc.session']?.includes('token-of-built.example'), Storage.dump())

// another entry: no session there yet, and the first token does not travel
configure({ endpoint: 'https://home.example:8443/' })
expect('no user at an entry not signed in to', await auth.currentUser() === null)
const before = sent.length
expect('a call there is refused before anything is sent', await code(() => db.todos.list()) === 'unauthenticated' && sent.length === before, sent.slice(before))
await auth.verify('b@x.io', '123456')
rows = await db.todos.list()
expect('requests go to the configured entry with its own token', last().origin === 'https://home.example:8443' && last().token === 'token-of-home.example:8443' && rows[0].id === 'home.example:8443', last())
expect('each entry has its own stored session', Object.keys(Storage.dump()).sort().join() === 'nshc.session,nshc.session@https://home.example:8443', Storage.dump())
expect('no token was sent to an entry that did not issue it', sent.every(s => s.token === '' || s.token === 'token-of-' + new URL(s.origin).host), sent)

// back: the first session is still there
configure({ endpoint: '' })
expect('the built-in entry kept its user', (await auth.currentUser())?.email === 'a@x.io')
rows = await db.todos.list()
expect('and its token', last().origin === 'https://built.example' && last().token === 'token-of-built.example', last())

// sign-out ends one entry's session only
configure({ endpoint: 'https://home.example:8443' })
await auth.signOut()
expect('sign-out goes to the entry signed in to', last().origin === 'https://home.example:8443' && last().path === '/api/auth/signout' && last().token === 'token-of-home.example:8443', last())
expect('and removes that session alone', Object.keys(Storage.dump()).join() === 'nshc.session', Storage.dump())

// an answer that arrives after the entry changed is not this entry's
configure({ endpoint: '' })
let release
hold = new Promise(r => { release = r })
const late = code(() => db.todos.list())
configure({ endpoint: 'https://home.example:8443' })
release()
expect('a list answered after configure is refused', await late === 'unauthenticated', await late)
hold = new Promise(r => { release = r })
const lateVerify = code(() => auth.verify('c@x.io', '123456'))
configure({ endpoint: 'https://other.example' })
release()
expect('a sign-in answered after configure is not kept', await lateVerify === 'unauthenticated' && await auth.currentUser() === null && !Object.keys(Storage.dump()).some(k => k.includes('other.example')), Storage.dump())
configure({ endpoint: '' })
expect('the built-in session survived all of it', (await auth.currentUser())?.email === 'a@x.io')

// what is not an origin
for (const bad of ['home.example', 'ftp://home.example', 'https://home.example/api', 'https://home.example?x=1', 'https://u:p@home.example', 'not a url']) {
  expect('refused: ' + bad, await code(async () => configure({ endpoint: bad })) === 'invalid', bad)
}
rows = await db.todos.list()
expect('a refused endpoint changes nothing', last().origin === 'https://built.example', last())

// pluggable session storage (e.g. platform keychain/keystore, sync or async)
const vault = new Map()
const secureStore = {
  getItem: k => vault.get(k) ?? null,
  setItem: (k, v) => { vault.set(k, v) },
  removeItem: k => { vault.delete(k) },
}
expect('invalid storage is refused', await code(async () => configure({ storage: {} })) === 'invalid', null)
expect('null is not a storage', await code(async () => configure({ storage: null })) === 'invalid', null)
configure({ storage: secureStore })
expect('switching storage clears cached default session', await auth.currentUser() === null)
await auth.verify('sec@x.io', '123456')
expect('session saved into custom storage only', vault.get('nshc.session')?.includes('sec@x.io') && !Storage.dump()['nshc.session']?.includes('sec@x.io'), { vault: [...vault.entries()], def: Storage.dump() })
expect('custom storage preserves endpoint on configure({ storage })', (await db.todos.list())[0].id === 'built.example', last())
await auth.signOut()
expect('signOut removes from custom storage', !vault.has('nshc.session') && Storage.dump()['nshc.session']?.includes('a@x.io'), { vault: [...vault.entries()], def: Storage.dump() })
configure({ storage: Storage })
expect('switching back to default Storage restores prior session', (await auth.currentUser())?.email === 'a@x.io')

// a device that cannot write (nsh 0.12: Storage rejects when the disk refuses the change)
let refuse = null
const full = {
  getItem: k => vault.get(k) ?? null,
  setItem: async (k, v) => { vault.set(k, v); if (refuse) throw Object.assign(new Error('no space left on device'), { code: 'ENOSPC' }) },
  removeItem: async k => { vault.delete(k); if (refuse) throw Object.assign(new Error('permission denied'), { code: 'EACCES' }) },
}
vault.clear()
configure({ storage: full })
refuse = true
let err = await auth.verify('full@x.io', '123456').catch(e => e)
expect('a session the device cannot keep is no sign-in', err instanceof CloudError && err.code === 'session_storage' && err.detail.includes('no space') && await auth.currentUser() === null && !vault.has('nshc.session'), { err: String(err), vault: [...vault.entries()] })
expect('and the entry is told to end it', last().path === '/api/auth/signout' && last().token === 'token-of-built.example', last())
refuse = null
await auth.verify('full@x.io', '123456')
refuse = true
err = await auth.signOut().catch(e => e)
expect('signOut says that the device kept the session', err instanceof CloudError && err.code === 'session_storage', String(err))
expect('after it told the entry, and ended it for this run', last().path === '/api/auth/signout' && last().token === 'token-of-built.example' && await code(() => db.todos.list()) === 'unauthenticated', last())
refuse = null
await auth.verify('full@x.io', '123456')
vault.set('nshc.session', vault.get('nshc.session').replace('token-of-built.example', 'stale'))
configure({ storage: secureStore }); configure({ storage: full }) // read it again
refuse = true
expect('a refused token is refused, whatever the device says', await code(() => db.todos.list()) === 'unauthenticated' && await auth.currentUser() === null, last())
refuse = null
configure({ storage: Storage })
console.log('ok', n, 'checks')
