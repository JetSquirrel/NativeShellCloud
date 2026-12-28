// What the docs pages show that is not prose: commands, code, output and the
// code columns of reference tables. The same in every language; the words
// around them are in copy/<lang>.json under "docs".
//
// The commands were run on local stand-ins on 2026-12-24 and 25, the ones with
// a _REMOTE switch on real accounts (docs/verification.md), and every output is as printed, shortened only where "..." says so. When nshc
// changes, run them again and paste what comes back.

// One document a service, the way a cloud's own documentation is laid out: the
// index lists the services by category, and each has a document with a sidebar
// of its own. What belongs to one service is written in its document only.
// A page is '<document>' for the first ("What is ...?") or '<document>/<page>'.
export const CATEGORIES = [
  ['begin', ['start']],
  ['backend', ['auth', 'data', 'storage', 'hosting', 'protocol']],
  ['operate', ['deploy', 'migration']],
  ['quality', ['farm', 'watch']],
  ['tools', ['cloud-ts', 'client', 'cli']],
];
export const GUIDES = {
  start: ['services'],
  auth: ['start', 'members', 'reference', 'limits'],
  data: ['start', 'databases', 'changes', 'reference', 'limits'],
  storage: ['start', 'reference', 'limits'],
  hosting: ['start', 'reference', 'limits'],
  protocol: ['start', 'browsers', 'conformance', 'reference'],
  deploy: ['start', 'cloudflare', 'aws', 'docker', 'previews', 'reference', 'limits'],
  migration: ['start', 'entry', 'failure', 'after', 'reference', 'limits'],
  farm: ['start', 'aws', 'reference', 'limits'],
  watch: ['start', 'cloudwatch', 'grepdash', 'reference', 'limits'],
  'cloud-ts': ['targets'],
  client: ['errors'],
  cli: ['local', 'files'],
};
export const pagesOf = (guide) => [guide, ...GUIDES[guide].map((p) => `${guide}/${p}`)];
export const PAGES = CATEGORIES.flatMap(([, guides]) => guides).flatMap(pagesOf);

// The document about each service of services.json. The build fails for a service
// that has none, so what cloud.ts learns to declare is documented here too.
export const FEATURES = { auth: 'auth', collection: 'data', storage: 'storage', site: 'hosting', api: 'protocol' };

// key: [bar title, language, text, copy button]
// One real run of `nshc farm` (docs/verification.md): the Todo template's three
// tests on four devices. What each device printed while it ran is left out.
export const FARM_OUT = `$ NSHC_AWS_REMOTE=1 nshc farm --on headless,linux,windows,android
Bundle      5 KB of the app's sources, the same for every device
Backend     one for each device, next to it: the members of the project, no records, gone after the run
Sign-in     code 123456, for every member
Device      headless  this machine
Device      linux     a virtual machine (AWS EC2), deleted after
Device      windows   a virtual machine (AWS EC2), deleted after
Device      android   a phone of AWS Device Farm

✓ headless  passed  6s     this machine
✓ linux     passed  2m26s  a virtual machine (AWS EC2), deleted after
✓ windows   passed  2m39s  a virtual machine (AWS EC2), deleted after
✓ android   passed  2m20s  a phone of AWS Device Farm`;

// The first test of the Todo app the farm runs were made with, shortened.
export const FARM_TEST = `import { expect, open, test } from "nsh/test";

test("signs in with an email code, then adds a todo", async () => {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", "a@example.com");
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", "123456");
  await app.press("sign-in");
  await app.waitFor("who");
  expect(app.texts()).toContain("a@example.com");

  await app.type("title", "Ship the first NSH app");
  await app.press("add");
  await app.waitFor("id:toggle:Ship the first NSH app");
  expect(app.texts()).toContain("☐");
});`;

export const CODE = {
  // ---- getting started ----
  'start.build': ['Terminal', 'sh', `git clone https://github.com/JetSquirrel/NativeShellCloud
cd NativeShellCloud
make build                       # writes bin/nshc
export PATH="$PWD/bin:$PATH"
nshc help`, true],

  'start.init': ['Terminal', 'sh', `nshc init todo --owner you@example.com
cd todo`, true],

  'start.files': ['todo/', 'plain', `App.tsx              the Native Shell app: screens, calling the generated auth and db
cloud.ts             the backend: sign-in, collections, fields
cloud.members.json   who may sign in
nsh.json             app metadata; its network allowlist names the endpoint's host
nshc.lock            the nshc and template versions the project was made with
tsconfig.json
.gitignore           generated/  .nshc/  .nsh/`],

  'start.deploy': ['Terminal', 'sh', `nshc deploy --target cf`, true],

  'start.deployOut': ['Output', 'plain', `LOCAL SIMULATION — no cloud account is used
Target       cf-01  D1 (local SQLite stand-in)  · new
Allow        you@example.com
Access       members only · owner-scoped records
Continue? [y/N] y
✓ Schema applied · write gate open
Invite       you@example.com
✓ Members synced from cloud.members.json
✓ Anonymous access rejected
Ready        cf-01 · on this machine. \`nshc serve\` runs its entry at http://127.0.0.1:8787`],

  'start.serve': ['Terminal', 'sh', `nshc serve --dev-code 123456`, true],

  'start.serveOut': ['Output', 'plain', `warning: every sign-in code is 123456; never expose this listener
nshc serve: Worker of cf-01 (cf) on http://127.0.0.1:8787/api/`],

  'start.signin': ['Terminal', 'sh', `# in another terminal
API=http://127.0.0.1:8787/api

curl -s $API/health
# {"ok":true,"write_state":"open"}

curl -s -X POST $API/auth/start \\
  -H 'content-type: application/json' -d '{"email":"you@example.com"}'
# {"ok":true}

TOKEN=$(curl -s -X POST $API/auth/verify \\
  -H 'content-type: application/json' \\
  -d '{"email":"you@example.com","code":"123456"}' \\
  | sed -E 's/.*"token":"([^"]*)".*/\\1/')

curl -s $API/auth/me -H "authorization: Bearer $TOKEN"
# {"email":"you@example.com"}`, true],

  'start.write': ['Terminal', 'sh', `curl -s -X POST $API/todos \\
  -H "authorization: Bearer $TOKEN" -H 'content-type: application/json' \\
  -d '{"request_id":"first-write-1","fields":{"title":"  Read the docs  "}}'

curl -s $API/todos -H "authorization: Bearer $TOKEN"`, true],

  'start.writeOut': ['Output', 'plain', `{"id":"35b52c79-3f47-4c5c-b00c-b79806787607","title":"Read the docs","done":false,"request_id":"first-write-1","created_at":1798043552967,"updated_at":1798043552967}

{"items":[{"id":"35b52c79-3f47-4c5c-b00c-b79806787607","title":"Read the docs","done":false,"request_id":"first-write-1","created_at":1798043552967,"updated_at":1798043552967}]}`],

  'start.conformance': ['Terminal', 'sh', `nshc conformance http://127.0.0.1:8787 --email you@example.com --code 123456 --write`, true],

  'start.conformanceOut': ['Output', 'plain', `...
✓ update of a record that is not the member's is 404 not_found_or_forbidden
✓ delete answers 200 {ok}
✓ delete again is 404 not_found_or_forbidden
✓ signout answers 200 {ok}
✓ the token is dead after signout

32 passed, 0 failed, 0 not run`],

  'start.next': ['Terminal', 'sh', `nshc migrate --to aws --dry-run     # the plan; creates nothing
nshc migrate --to aws               # to PostgreSQL in a local container
nshc status
nshc serve                          # the same API, now from the other entry`, true],

  // ---- build a backend: one page a feature ----
  // The app code below ran as one nsh test on 2026-12-25, against the Worker
  // (cf) and against the entry function on DynamoDB (aws), on this machine.
  'build.full': ['cloud.ts', 'ts', `import { app, auth, collection, field, site, storage } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),                                              // Auth
  todos: collection({                                                 // Data
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner(),
  photos: storage({ types: ['image/*'], maxSize: '20MB' }).owner(),   // Storage
  site: site.static('dist')                                           // Hosting
})`],

  'build.use': ['App.tsx', 'ts', `import { auth, db, files } from './generated/cloud'`],

  'build.loop': ['Terminal', 'sh', `nshc check                       # which clouds can run this cloud.ts
nshc dev                         # run it on this machine, code 123456
nshc deploy --target cf          # or aws, or docker`, true],

  'auth.declare': ['cloud.ts', 'ts', `import { app, auth, collection, field } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  todos: collection({ title: field.string().min(1).max(200) }).owner()
})`],

  'auth.members': ['Terminal', 'sh', `nshc members add b@example.com
nshc deploy                      # the list takes effect with a deploy`, true],

  'auth.use': ['App.tsx', 'ts', `import { auth } from './generated/cloud'

await auth.start('you@example.com')                           // mails a code
const user = await auth.verify('you@example.com', '123456')   // { email }

const again = await auth.currentUser()     // on the next launch: no request
await auth.signOut()`],

  'data.declare': ['cloud.ts', 'ts', `import { app, auth, collection, field } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false)
  }).owner()
})`],

  'data.use': ['App.tsx', 'ts', `import { db, type Todos } from './generated/cloud'

const todo = await db.todos.create({ title: 'Read the docs' })
await db.todos.update(todo.id, { done: true })
const todos: Todos[] = await db.todos.list()     // the signed-in member's own
await db.todos.delete(todo.id)`],

  'data.enforce': ['cloud.ts', 'ts', `audit_notes: collection({
  text: field.string().min(1).max(500)
}).owner({ enforce: 'database' })`],

  'storage.declare': ['cloud.ts', 'ts', `import { app, auth, storage } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  photos: storage({ types: ['image/*'], maxSize: '20MB' }).owner()
})`],

  'storage.use': ['App.tsx', 'ts', `import { Picker } from 'nsh'
import { files } from './generated/cloud'

const [picked] = await Picker.pickImages()
if (picked) {
  const photo = await files.photos.upload(picked.file)   // { id, name, type, size, ... }
  const address = await files.photos.url(photo.id)       // <Image src={address} />, 15 minutes
}

const photos = await files.photos.list()
if (photos[0]) await files.photos.delete(photos[0].id)`],

  'storage.manifest': ['nsh.json', 'plain', `"capabilities": {
  "picker": true,
  "network": { "hosts": ["todo.example.com", "*.amazonaws.com"] }
}`],

  'hosting.declare': ['cloud.ts', 'ts', `import { app, auth, site } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),
  site: site.static('site')
})`],

  'hosting.run': ['Terminal', 'sh', `nshc init mysite --site --owner you@example.com
cd mysite
nshc dev                         # http://127.0.0.1:8787`, true],

  // ---- cloud.ts ----
  'cloud.full': ['cloud.ts', 'ts', `import { app, auth, collection, field, site, storage } from 'nsh-cloud'

export default app({
  auth: auth.emailOTP(),

  // optional: a directory of built files, served outside /api
  site: site.static('dist'),

  // optional: other web origins whose pages may call the API from a browser
  origins: ['https://app.example.com'],

  // every other key is a collection or a storage; the key is its name and its route
  photos: storage({ types: ['image/*'], maxSize: '20MB' }).owner(),

  todos: collection({
    title: field.string().trim().min(1).max(200),
    note: field.string().max(2000),
    done: field.boolean(false)
  }).owner(),

  audit_notes: collection({
    text: field.string().min(1).max(500)
  }).owner({ enforce: 'database' })
})`],

  'cloud.errors': ['nshc check', 'plain', `error: cloud.ts:2:11: unsupported syntax "=": cloud.ts allows only declarations, not code
error: cloud.ts:2:68: unknown identifier "field": only names imported from 'nsh-cloud' are allowed
error: cloud.ts:2:65: string field title needs .max(n); unbounded text is not portable
error: cloud.ts:2:110: unknown field type "number"; supported: string, boolean
error: cloud.ts:2:99: access policy "publicRead" is reserved and not implemented; only owner() is available
error: cloud.ts:2:45: collection name "session" is reserved: /api/session is a built-in route`],

  'cloud.check': ['Terminal', 'sh', `nshc check
nshc check --targets aws,docker`, true],

  'cloud.checkOut': ['Output', 'plain', `✓ cloud.ts compiled · model 3d9a234d5fc5 · 3 collection(s)
✗ cf: missing data.owner.database (audit_notes.owner({ enforce: 'database' }) at cloud.ts:21:3) — D1 has no row-level security; isolation on CF is enforced by the generated Worker only
✓ aws/postgres: all required capabilities available
✓ docker: all required capabilities available
migration blocked; nothing was written`],

  'cloud.grow': ['cloud.ts', 'ts', `export default app({
  auth: auth.emailOTP(),
  todos: collection({
    title: field.string().trim().min(1).max(200),
    done: field.boolean(false),
    note: field.string().max(500),        // new: a string that may be empty
    starred: field.boolean(false)         // new: a boolean
  }).owner(),
  tags: collection({                      // new: a collection
    name: field.string().trim().min(1).max(40)
  }).owner()
})`],

  'cloud.growOut': ['nshc deploy', 'plain', `Target       aws-02  PostgreSQL (local postgres:16 stand-in)  · update
Allow        you@example.com, b@example.com
Access       members only · owner-scoped records
Model        + field todos.note
Model        + field todos.starred
Model        + collection tags
Add these to aws-02? An addition cannot be taken back. [y/N] y
✓ Model updated · 3 addition(s); existing rows have the defaults
✓ Schema applied · write gate open`],

  'cloud.refusedOut': ['nshc deploy', 'plain', `error: the model can only grow on a deployed app:
  - field todos.title changed its definition
  - new field todos.note has no default: existing rows and installed builds would not have a value for it (a string needs .min(0), which is the default)
aws-02 keeps its model; nothing was changed`],

  // ---- client ----
  'client.gen': ['Terminal', 'sh', `nshc gen                                         # writes generated/
nshc gen --endpoint https://todo.example.com     # and sets the address compiled into the client`, true],

  'cloud.origins': ['cloud.ts', 'ts', `export default app({
  auth: auth.emailOTP(),
  origins: [
    'https://app.example.com',     // the web build, hosted somewhere else
    'https://admin.example.com',
    'http://localhost:5173'        // plain http: this machine only
  ],
  todos: collection({ title: field.string().min(1).max(200) }).owner()
})`],

  'client.configure': ['App.tsx', 'ts', `import { Storage } from 'nsh'
import { auth, configure, CloudError, type SessionStorage } from './generated/cloud'

// optional: plug in a platform keychain/keystore wrapper (defaults to nsh Storage)
configure({ storage: myKeychain as SessionStorage })

// the address the owner typed on the sign-in screen
async function signIn(server: string, email: string) {
  try {
    configure({ endpoint: server })        // 'https://cloud.example.com'
  } catch (e) {
    if (e instanceof CloudError && e.code === 'invalid') return showError('Not a server address')
    throw e
  }
  await Storage.setItem('server', server)
  await auth.start(email)                  // goes to that server
}

// on the next launch: configure first, then the session of that server is found
configure({ endpoint: await Storage.getItem('server') ?? '' })
const user = await auth.currentUser()`],

  'client.types': ['generated/cloud.ts', 'ts', `export class CloudError extends Error {
  code: string
  status: number
  location?: string
  detail?: string
}

export interface User { email: string }
export interface ListOptions { after?: string; limit?: number }
export interface SessionStorage {
  getItem(key: string): Promise<string | null> | string | null
  setItem(key: string, value: string): Promise<void> | void
  removeItem(key: string): Promise<void> | void
}

export function configure(opts: { endpoint?: string; storage?: SessionStorage }): void

export const auth: {
  start(email: string): Promise<void>
  verify(email: string, code: string): Promise<User>
  currentUser(): Promise<User | null>
  signOut(): Promise<void>
}

// one block like this per collection of cloud.ts
export interface Todos {
  readonly id: string
  title: string
  done: boolean
  readonly created_at: number
  readonly updated_at: number
}
export interface TodosCreate {
  title: string
  done?: boolean
}
export type TodosUpdate = Partial<TodosCreate>

export const db: {
  todos: {
    list(opts?: ListOptions): Promise<Todos[]>
    create(v: TodosCreate): Promise<Todos>
    update(id: string, v: TodosUpdate): Promise<Todos>
    delete(id: string): Promise<void>
  }
}`],

  'client.use': ['App.tsx', 'ts', `import { auth, CloudError, db, type Todos, type User } from './generated/cloud'

// sign in: ask for a code, then trade it for a session kept on the device
await auth.start('you@example.com')
const user: User = await auth.verify('you@example.com', '123456')

// on the next launch: no request, just what the device kept
const again = await auth.currentUser()        // { email } or null

// data: rows are always the signed-in user's own
const todo = await db.todos.create({ title: 'Read the docs' })
await db.todos.update(todo.id, { done: true })
const todos: Todos[] = await db.todos.list()
await db.todos.delete(todo.id)

await auth.signOut()`],

  'client.page': ['App.tsx', 'ts', `const all: Todos[] = []
let after: string | undefined
for (;;) {
  const page = await db.todos.page({ limit: 200, after })
  all.push(...page.items)
  if (!page.next) break
  after = page.next
}`],

  'client.errors': ['App.tsx', 'ts', `try {
  await db.todos.create({ title })
} catch (e) {
  if (!(e instanceof CloudError)) throw e
  switch (e.code) {
    case 'unauthenticated':   // the session is gone; the client already forgot it
      showSignIn()
      break
    case 'frozen':            // a migration is copying; reads still work
      showReadOnly()
      break
    case 'moved':             // this address was migrated away; e.location is the new one
      showUpdateNotice(e.location)
      break
    case 'invalid':           // e.detail says which field, e.g. "title: length 0 outside [1, 200] code points"
      showFieldError(e.detail)
      break
    default:
      showError(e.message)
  }
}`],

  // ---- CLI ----
  'cli.global': ['Terminal', 'sh', `nshc -C path/to/project status      # -C goes before the command
nshc                                # in a project: the same as nshc deploy
nshc help`],
  'cli.init': ['Synopsis', 'sh', `nshc init [<dir>] [--owner <email>] [--site] [--endpoint <origin>]`],
  'cli.initAdoptOut': ['Output', 'plain', `$ cd my-nsh-app && nshc init --owner you@example.com --endpoint https://api.example.com
✓ Backend added to the nsh app in .: cloud.ts, cloud.members.json, nshc.lock (local files only; the app's own files are untouched)
  cloud.ts starts with one collection, notes: replace it with what the app stores, then use it from the app:
    import { auth, db } from "./generated/cloud"
  nsh.json does not let the app reach api.example.com yet: add it to capabilities.network.hosts
Next: nshc dev      (run it on this machine)
      nshc          (deploy it)`],
  'cli.check': ['Synopsis', 'sh', `nshc check [--targets cf,aws,docker]`],
  'cli.gen': ['Synopsis', 'sh', `nshc gen [--endpoint <origin>] [--members-file <path>]`],
  'cli.genOut': ['Output', 'plain', `✓ cloud/history/02cc69533f53e379.json
✓ generated/aws/migrations/0001_init.sql
✓ generated/cf/schema.sql
✓ generated/cf/worker.ts
✓ generated/cf/wrangler.jsonc
✓ generated/cloud.ts
✓ generated/model.json
✓ generated/nsh-cloud.d.ts`],
  'cli.deploy': ['Synopsis', 'sh', `nshc deploy [--target cf|aws|docker] [--preview [<label>]] [--yes] [--entry <origin>] [--members-file <path>]`],
  'cli.previewOut': ['Output', 'plain', `$ nshc deploy --preview pr-12 --yes
LOCAL SIMULATION — no cloud account is used
Target       cf-02  D1 (local SQLite stand-in)  · new preview pr-12
Write end    cf-01  · not touched
Allow        you@example.com
Access       members only · owner-scoped records
Continue? [y/N] y (--yes)
✓ Schema applied · write gate open
Invite       you@example.com
✓ Members synced from cloud.members.json
✓ Anonymous access rejected
Ready        cf-02 · on this machine. \`nshc serve --target cf-02\` runs its entry at http://127.0.0.1:8787
$ nshc status
Write end   cf-01
Endpoint    https://todo.example.com

TARGET  KIND  STATUS                  WRITE STATE  RECORDS  ENTRY
cf-01   cf    active                  open         1        http://127.0.0.1:8787/t/cf-01/
cf-02   cf    preview pr-12 · 0d old  open         0        http://127.0.0.1:8787/t/cf-02/`],
  'cli.dev': ['Synopsis', 'sh', `nshc dev [--addr 127.0.0.1:8787] [--code <6 digits>] [--target cf|aws] [--members-file <path>] [--watch] [--greptime <url>|off]`],
  'cli.devOut': ['Output', 'plain', `Kind        cf  (chosen from cloud.ts; --target aws|cf|docker to choose)
Local       cf-01  D1 (local SQLite stand-in)  · as cloud.ts declares it; its data is its own
Members     you@example.com
Sign-in     code 123456, for every member
Address     http://127.0.0.1:8787
warning: every sign-in code is 123456; never expose this listener
nshc serve: Worker of cf-01 (cf) on http://127.0.0.1:8787/api/`],
  'cli.farm': ['Synopsis', 'sh', `nshc farm [--on <devices>] [--here] [--show] [--device <name>] [--code <6 digits>]
          [--members-file <path>] [-- <nsh test flags>]`],
  'cli.farmOut': ['Output', 'plain', FARM_OUT],
  'cli.members': ['Synopsis', 'sh', `nshc members list
nshc members add <email> [--role member|owner]
nshc members remove <email>`],
  'cli.membersOut': ['Output', 'plain', `$ nshc members add b@example.com
✓ b@example.com added in cloud.members.json · run \`nshc deploy\` to sync the write end
$ nshc members list
EMAIL            ROLE    LIVE
you@example.com  owner   active on cf-01
b@example.com    member  not synced
$ nshc deploy
...
Invite       b@example.com
✓ Members synced from cloud.members.json`],
  'cli.setup': ['Synopsis', 'sh', `nshc setup [cf|aws|docker] [--policy] [--json]`],
  'cli.setupOut': ['Output', 'plain', `$ nshc setup aws
aws  arn:aws:iam::000000000000:user/deployer · ap-east-1
  ✓ Credentials                account 000000000000, region ap-east-1
  ✓ Default VPC                vpc-0a1b2c3d
  ✓ RDS database               3 of 3 actions allowed
  ✓ EC2 security group         5 of 5 actions allowed
  ✓ Lambda function            9 of 9 actions allowed
  ✗ IAM role of the function   not allowed: iam:CreateRole, iam:PassRole
  ✓ CloudWatch log group       1 of 1 actions allowed
  · Sign-in mail               NSHC_MAIL_FROM is not set: the entry cannot mail sign-in codes
error: 1 thing(s) missing; nothing was created or changed`],
  'cli.status': ['Synopsis', 'sh', `nshc status`],
  'cli.statusOut': ['Output', 'plain', `Write end   aws-02
Endpoint    https://todo.example.com

TARGET  KIND  STATUS    WRITE STATE                              RECORDS  ENTRY
cf-01   cf    retained  moved → http://127.0.0.1:8787/t/aws-02/  1        http://127.0.0.1:8787/t/cf-01/
aws-01  aws   isolated  frozen                                   0        http://127.0.0.1:8787/t/aws-01/
aws-02  aws   active    open                                     1        http://127.0.0.1:8787/t/aws-02/

MIGRATION        FROM   TO      PHASE    RECORDS  ERROR
m-1798043571069  cf-01  aws-01  aborted  0        target does not match the source snapshot
m-1798043571169  cf-01  aws-02  done     1`],
  'cli.migrate': ['Synopsis', 'sh', `nshc migrate --to cf|aws|docker [--dry-run] [--keep-sessions] [--yes]
             [--entry-cmd <cmd>] [--entry-check <origin>] [--switch-cmd <cmd>]
             [--entry <origin>] [--members-file <path>]
nshc migrate --abort`],
  'cli.destroy': ['Synopsis', 'sh', `nshc destroy <target> [--write-end] [--yes]`],
  'cli.destroyOut': ['Output', 'plain', `$ nshc destroy cf-01
Destroy      cf-01  D1 (local SQLite stand-in)  · retained · unknown number of records
Delete       the local database file .nshc/cf-01.sqlite
! cf-01 is the end the app was last migrated from. Without it there is no copy of the data as it was before that migration.
Delete cf-01? This cannot be undone. [y/N] y
✓ cf-01 destroyed`],
  'cli.api': ['Synopsis', 'sh', `nshc api --as <email> signin
nshc api --as <email> [--target <name>] [--json] <collection> list
nshc api --as <email> [--request-id <id>] <collection> add key=value ...
nshc api --as <email> <collection> set <id> key=value ...
nshc api --as <email> <collection> rm <id>`],
  'cli.apiOut': ['Output', 'plain', `$ nshc api --as you@example.com signin
✓ you@example.com signed in on cf-01
$ nshc api --as you@example.com todos add title="Write the docs"
ID                                    TITLE           DONE
937a6ad5-282f-4d85-90a8-2e58fa76f95e  Write the docs  false
$ nshc api todos list
error: 401 unauthenticated`],
  'cli.entryRole': ['Synopsis', 'sh', `nshc entry-role [--target <name>]`],
  'cli.serve': ['Synopsis', 'sh', `nshc serve [--target <name>] [--addr 127.0.0.1:8787] [--dev-code <6 digits>] [--watch] [--greptime <url>|off]`],
  'cli.conformance': ['Synopsis', 'sh', `nshc conformance <origin>
nshc -C <project> conformance <origin> --email <member> [--code <6 digits>] [--write]
nshc -C <project> conformance <origin> --token <token> [--collection <name>] [--write]`],
  'cli.files': ['Project', 'plain', `cloud.ts                 you write it
cloud.members.json       you write it, or nshc members does
.nsh_version             optional: pins the nsh version nshc farm installs on remote hosts
cloud/history/           one file per model that was generated; commit it
generated/               rewritten by nshc gen and nshc deploy; not committed
.nshc/state.json         targets, the write end, migrations, the endpoint; not committed
.nshc/<target>.sqlite    the database of a local Cloudflare stand-in
.nshc/entry-<target>.pw  persistent entry DB password reused across updates; mode 0600
.nshc/lock               OS-locked while a command changes the project`],

  // ---- protocol ----
  'protocol.error': ['Any error', 'plain', `HTTP/1.1 409 Conflict
content-type: application/json

{"error":"moved","location":"https://todo.example.com"}`],
  'protocol.record': ['A record', 'plain', `{
  "id": "35b52c79-3f47-4c5c-b00c-b79806787607",
  "title": "Read the docs",
  "done": true,
  "request_id": "first-write-1",
  "created_at": 1798043552967,
  "updated_at": 1798043552987
}`],
  'protocol.session': ['Terminal', 'sh', `API=http://127.0.0.1:8787/api
AUTH="authorization: Bearer $TOKEN"
JSON='content-type: application/json'

curl -s -X POST $API/todos -H "$AUTH" -H "$JSON" \\
  -d '{"request_id":"first-write-1","fields":{"title":"Read the docs"}}'
# 201  the record

curl -s -X POST $API/todos -H "$AUTH" -H "$JSON" \\
  -d '{"request_id":"first-write-1","fields":{"title":"Read the docs"}}'
# 201  the same record, not a second one

curl -s -X POST $API/todos -H "$AUTH" -H "$JSON" \\
  -d '{"request_id":"first-write-1","fields":{"title":"other"}}'
# 409  {"error":"request_conflict"}

curl -s -X PATCH $API/todos/$ID -H "$AUTH" -H "$JSON" -d '{"done":true}'
# 200  the record, done is true

curl -s -X POST $API/todos -H "$AUTH" -H "$JSON" \\
  -d '{"request_id":"second","fields":{"title":""}}'
# 400  {"error":"invalid","detail":"title: length 0 outside [1, 200] code points"}

curl -s "$API/todos?limit=1" -H "$AUTH"
# 200  {"items":[ ... ]}

curl -s -X DELETE $API/todos/$ID -H "$AUTH"
# 200  {"ok":true}

curl -s -X DELETE $API/todos/$ID -H "$AUTH"
# 404  {"error":"not_found_or_forbidden"}

curl -s $API/todos
# 401  {"error":"unauthenticated"}`],
  'protocol.conformance': ['Terminal', 'sh', `nshc conformance https://todo.example.com                    # anonymous checks; stores nothing
nshc -C <project> conformance https://todo.example.com --email you@example.com --write`],

  // ---- migration ----
  'migrate.run': ['Terminal', 'sh', `nshc migrate --to aws --dry-run     # Plan only
nshc migrate --to aws               # asks twice: before Prepare, before Switch
nshc status

# when the old end is no longer needed
nshc destroy cf-01`, true],
  'migrate.out': ['nshc migrate --to aws', 'plain', `LOCAL SIMULATION — no cloud account is used
Source       cf-01     D1 (local SQLite stand-in)
Target       aws-01    DynamoDB (local stand-in)
Source code  unchanged  sha256:b5b863e7bfca
Identities   1 active member(s) · same mailbox signs in on aws/dynamodb
Data         1 records · 1 users · ~1 KB
Prepare aws-01 and freeze writes on cf-01? [y/N] y
✓ Prepared aws-01 · business writes closed (import)
Write lock   cf-01  (gate proven: a test write was rejected)
Snapshot     1 records · 1 owners
Compare      1 / 1 identical · users and identities match
Probe        9 checks passed on aws-01 · probe rows and users removed
Switch? [y/N] y
Sessions     not copied · members sign in again (--keep-sessions copies them)
Active       aws-01    http://127.0.0.1:8787/t/aws-01/
Old end      cf-01 closed · every request answers 409 moved → http://127.0.0.1:8787/t/aws-01/
Retain       cf-01 kept read-only; migration credentials revoked (simulated)`],
  'migrate.blocked': ['nshc migrate --to aws --dry-run', 'plain', `Source       cf-01     D1 (local SQLite stand-in)
Target       aws-01    PostgreSQL (local postgres:16 stand-in)
Source code  unchanged  sha256:24a087fc5c8d
Identities   1 active member(s) · same mailbox signs in on aws
Data         1 records · 1 users · ~1 KB
✗ cloud.members.json is out of sync with members on cf-01; run \`nshc deploy --target cf\` first
Writes       cf-01 stays writable
migration blocked; nothing was written`],
  'migrate.hooks': ['Terminal', 'sh', `nshc migrate --to aws \\
  --entry-cmd  ./deploy-entry.sh \\
  --entry-check https://new-entry.example.net \\
  --switch-cmd ./repoint-hostname.sh`],
  'migrate.failed': ['nshc migrate --to cf --entry-cmd ...', 'plain', `Prepare cf-02 and freeze writes on aws-01? [y/N] y
✓ Prepared cf-02 · business writes closed (import)
✗ entry command: exit status 3
Rollback     cf-02 isolated · aws-01 writable again
migration rolled back; source is the write end`],
  'migrate.verifyFailed': ['A failed comparison', 'plain', `Snapshot     1 records · 1 owners
Compare      1 difference(s)
             todos 937a6ad5-282f-4d85-90a8-2e58fa76f95e missing on target
✗ target does not match the source snapshot
Rollback     aws-01 isolated · cf-01 writable again
migration rolled back; source is the write end`],
  'migrate.abort': ['Terminal', 'sh', `nshc status               # which phase, and what each end reports
nshc migrate --abort`],

  // ---- deploy ----
  'deploy.cf': ['Terminal', 'sh', `export CLOUDFLARE_API_TOKEN=...
export CLOUDFLARE_ACCOUNT_ID=...

NSHC_CF_REMOTE=1 NSHC_MAIL_FROM=login@example.com nshc deploy --target cf`, true],
  'deploy.aws': ['Terminal', 'sh', `NSHC_AWS_REMOTE=1 NSHC_AWS_REGION=ap-east-1 \\
  NSHC_MAIL_FROM=login@example.com nshc deploy --target aws`, true],
  'deploy.docker': ['Terminal', 'sh', `export NSHC_PG_URL=postgres://admin:...@db.example.com:5432/postgres
export NSHC_SMTP_URL=smtp://user:...@mail.example.com:587

NSHC_MAIL_FROM=login@example.com nshc deploy --target docker`, true],

  // ---- farm ----
  'farm.test': ['App.test.tsx', 'ts', FARM_TEST],
  'farm.local': ['Terminal', 'sh', `nshc farm                                # headless, on this machine
nshc farm --on headless,web,tui,macos    # the devices this machine has`, true],

  // ---- watch: run on 2026-12-25 against a local cf target ----
  'watch.out': ['Terminal', 'plain', `$ nshc watch --url http://127.0.0.1:8791
Watch       http://127.0.0.1:8791
✓ the backend answers and takes writes  17 ms
✓ a caller without a session is refused  6 ms
✓ the home page opens  6 ms`],
  'watch.down': ['Output', 'plain', `Watch       http://127.0.0.1:8791
✗ the backend answers and takes writes
    GET /api/health answered HTTP 404
✗ a caller without a session is refused
    GET /api/auth/me without a token answered HTTP 404, want 401
✓ the home page opens  8 ms
error: http://127.0.0.1:8791 is not up`],
  'watch.every': ['Terminal', 'sh', `nshc watch --every 30s`, true],
  'watch.cloud': ['Terminal', 'sh', `NSHC_AWS_REMOTE=1 nshc watch enable    # prints the cost, then asks
nshc watch status
nshc watch disable                     # deletes all of it`, true],
  'cli.watch': ['Synopsis', 'sh', `nshc watch [--url <origin>] [--every 30s] [--greptime <url>|off]
nshc watch enable [--url <origin>] [--every 5m] [--region <aws region>] [--email <address>]
           [--days <n>] [--max-monthly <usd>] [--members-file <path>] [--yes]
nshc watch status | disable | dashboard`],
};

// key: rows of code cells. The copy gives the words for the remaining columns,
// one entry per row, and the build fails when the counts differ.
export const REF = {
  // cloud.ts
  'cloud.syntax': [
    ["import { ... } from 'nsh-cloud'"], ['export default app({ ... })'], ['{ key: value, ... }'], ['[ value, ... ]'], ['a.b  a.b()  a(...)'],
    ["'text'  \"text\""], ['200'], ['true  false'], ['// ...  /* ... */'],
  ],
  'cloud.string': [['field.string()'], ['.max(n)'], ['.min(n)'], ['.trim()']],
  'cloud.caps': [
    ['auth.email_otp', 'auth.emailOTP()'], ['data.owner.app', '.owner()'], ['data.owner.database', ".owner({ enforce: 'database' })"],
    ['field.string', 'field.string()'], ['field.boolean', 'field.boolean()'], ['storage.files', 'storage()'], ['hosting.static', 'site.static()'],
  ],
  // build a backend
  'data.targets': [['--target aws'], ['--target aws/dynamodb'], ['--target aws/postgres']],
  'storage.options': [["maxSize: '20MB'"], ["types: ['image/*']"]],
  'storage.calls': [['files.<storage>.upload(file, opts?)'], ['files.<storage>.list(opts?)'], ['files.<storage>.page(opts?)'], ['files.<storage>.url(id)'], ['files.<storage>.delete(id)']],
  'storage.http': [
    ['POST /api/<storage>', '{"request_id",\n"fields": {\n"name", "type",\n"size", "sha256"}}', '201 file + upload'], ['upload.method upload.url', '', '2xx'],
    ['POST /api/<storage>/<id>/ready', '', '200 file'], ['GET /api/<storage>?limit=&after=', '', '200 {"items": [file], "next"}'],
    ['GET /api/<storage>/<id>/url', '', '200 {"url", "expires_at"}'], ['DELETE /api/<storage>/<id>', '', '200 {"ok": true}'],
  ],
  // client
  'client.auth': [['auth.start(email)'], ['auth.verify(email, code)'], ['auth.currentUser()'], ['auth.signOut()']],
  'client.db': [['db.<collection>.list(opts?)'], ['db.<collection>.page(opts?)'], ['db.<collection>.create(fields)'], ['db.<collection>.update(id, fields)'], ['db.<collection>.delete(id)']],
  'client.codes': [
    ['network', '0'], ['unauthenticated', '401'], ['invalid_code', '401'], ['not_member', '403'], ['link_required', '403'],
    ['invalid', '400'], ['not_found', '404'], ['not_found_or_forbidden', '404'], ['frozen', '409'], ['moved', '409'],
    ['request_conflict', '409'], ['quota_exceeded', '402'], ['mail_not_configured', '503'], ['not_uploaded', '409'], ['upload_failed', ''],
    ['storage_not_configured', '503'], ['http_<status>', ''], ['rate_limited', '429'],
  ],
  // CLI flags
  'cli.global': [['-C <dir>'], ['--members-file <path>'], ['--yes'], ['help  -h  --help']],
  'cli.init': [['<dir>'], ['--owner <email>'], ['--endpoint <origin>'], ['--site']],
  'cli.dev': [['--addr <host:port>'], ['--code <6 digits>'], ['--target cf|aws'], ['--members-file <path>'], ['--watch'], ['--greptime <url>|off']],
  'cli.check': [['--targets <kinds>']],
  'cli.gen': [['--endpoint <origin>'], ['--endpoint ""']],
  'cli.deploy': [['--target cf|aws|docker'], ['--preview [<label>]'], ['--yes'], ['--entry <origin>'], ['--members-file <path>']],
  'cli.members': [['list'], ['add <email>'], ['remove <email>'], ['--role member|owner']],
  'cli.migrate': [
    ['--to cf|aws|docker'], ['--dry-run'], ['--keep-sessions'], ['--entry-cmd <cmd>'], ['--entry-check <origin>'], ['--switch-cmd <cmd>'],
    ['--entry <origin>'], ['--abort'], ['--yes'], ['--members-file <path>'], ['--simulate-drop'], ['--link'],
  ],
  'cli.setup': [['cf', 'aws', 'docker'], ['--policy'], ['--json']],
  'cli.destroy': [['<target>'], ['--write-end'], ['--yes']],
  'cli.api': [['--as <email>'], ['--target <name>'], ['--json'], ['--request-id <id>'], ['key=value']],
  'cli.entryRole': [['--target <name>']],
  'cli.farm': [['--on <devices>'], ['--here'], ['--show'], ['--device <name>'], ['--code <6 digits>'], ['--members-file <path>'], ['-- <nsh test flags>']],
  'cli.watch': [['--url <origin>'], ['--every <duration>'], ['--greptime <url>|off']],
  'cli.watchEnable': [['--url <origin>'], ['--every <duration>'], ['--region <region>'], ['--email <address>'], ['--days <n>'], ['--max-monthly <usd>'], ['--members-file <path>'], ['--yes']],
  'cli.serve': [['--target <name>'], ['--addr <host:port>'], ['--dev-code <6 digits>'], ['--watch'], ['--greptime <url>|off']],
  'cli.conformance': [['<origin>'], ['--email <member>'], ['--code <6 digits>'], ['--token <token>'], ['--collection <name>'], ['--write']],
  'cli.env': [
    ['NSHC_CF_REMOTE=1'], ['CLOUDFLARE_API_TOKEN', 'CLOUDFLARE_ACCOUNT_ID'], ['NSHC_AWS_REMOTE=1'], ['NSHC_AWS_REGION'], ['NSHC_PG_URL'],
    ['NSHC_MAIL_FROM'], ['NSHC_MAIL_REGION'], ['NSHC_SMTP_URL'], ['NSHC_DOCKER_PUBLISH'], ['NSHC_DOCKER_ORIGIN'], ['DOCKER_HOST'],
  ].map((r) => [r.join('\n')]),
  'cli.hookEnv': [['NSHC_PROJECT'], ['NSHC_TARGET'], ['NSHC_TARGET_KIND'], ['NSHC_TARGET_LOCATOR']],
  // protocol
  'protocol.auth': [
    ['POST /api/auth/start', '{"email", "flow"}', '200 {"ok": true}'],
    ['POST /api/auth/verify', '{"email", "code", "flow"}', '200 {"token", "email", "expires_at"}'],
    ['GET /api/auth/me', '', '200 {"email"}'],
    ['POST /api/auth/signout', '', '200 {"ok": true}'],
  ],
  'protocol.data': [
    ['GET /api/<collection>?limit=&after=', '', '200 {"items": [record], "next"}'],
    ['POST /api/<collection>', '{"request_id", "fields": {...}}', '201 record'],
    ['PATCH /api/<collection>/<id>', '{field: value, ...}', '200 record'],
    ['DELETE /api/<collection>/<id>', '', '200 {"ok": true}'],
    ['POST /api/session', '', '200 {"ok": true}'],
    ['GET /api/health', '', '200 {"ok": true, "write_state", "mail"}'],
  ],
  'protocol.cors': [['Access-Control-Allow-Origin'], ['Vary'], ['Access-Control-Allow-Methods'], ['Access-Control-Allow-Headers'], ['Access-Control-Max-Age']],
  'protocol.site': [['/', 'index.html'], ['/dir/', 'dir/index.html'], ['/dir', '307 → /dir/'], ['/page', 'page.html'], ['/page.html  /index.html', '307 → /page  /'], ['/assets/site.css', '200'], ['*', '404']],
  'protocol.errors': [
    ['400', 'invalid'], ['401', 'unauthenticated'], ['401', 'invalid_code'], ['402', 'quota_exceeded'], ['403', 'not_member'], ['403', 'link_required'],
    ['404', 'not_found'], ['404', 'not_found_or_forbidden'], ['405', 'method_not_allowed'], ['409', 'frozen'], ['409', 'moved'], ['409', 'request_conflict'],
    ['500', 'internal'], ['503', 'mail_not_configured'], ['429', 'rate_limited'],
  ],
  'protocol.states': [['open'], ['frozen'], ['import'], ['probe'], ['moved']],
  // migration
  'migrate.phases': [['Plan', ''], ['Prepare', 'prepare'], ['Entry', 'prepare'], ['Freeze', 'freeze'], ['Copy', 'copy'], ['Verify', 'verify'], ['Switch', 'switching → switched'], ['Retain', 'done']],
  'migrate.status': [['active'], ['retained'], ['isolated'], ['destroyed'], ['aborted'], ['failed-source-frozen']],
  'migrate.measured': [['2026-12-22', '26 s'], ['2026-12-22', '19 s'], ['2026-12-22', '28 s'], ['2026-12-23', '5 min 24 s'], ['2026-12-25', '46 s'], ['2026-12-25', '82 s'], ['2026-12-25', '1 min 56 s']],
};
