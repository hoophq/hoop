// node --test scripts/dev/seed-terminal/seed.test.mjs
//
// The catalog tests run anywhere. The others need a seeded stack: set API_URL,
// and SEED_ENGINES as the seed ran.
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import {
  ANALYZER_RULE, APPROVERS_GROUP, ENGINES, ENGINE_NAMES, FIXTURES_DIR, JIRA_TEMPLATE, PASSWORD, PLAIN_ROLES, REVIEW_RULE,
  analyzerRule, jiraTemplate, parseEngines, reviewRule, roles, roomShortfall, users,
} from './catalog.mjs'
import { containerKey, dbBind, probeHost, publishArg } from './seed.mjs'

const SEED = fileURLToPath(new URL('./seed.mjs', import.meta.url))
const AT = { host: (n) => `${n}.db`, port: (n) => ENGINES[n].port }

// What agent/controller/agent.go parseConnectionEnvVars requires per subtype.
const REQUIRED = {
  postgres: ['HOST', 'USER', 'PASS'],
  mysql: ['HOST', 'USER', 'PASS'],
  mssql: ['HOST', 'USER', 'PASS'],
  oracledb: ['HOST', 'USER', 'PASS', 'SID'],
  mongodb: ['CONNECTION_STRING'],
}

test('SEED_ENGINES picks engines in catalog order', () => {
  assert.deepEqual(parseEngines(''), ENGINE_NAMES)
  assert.deepEqual(parseEngines(undefined), ENGINE_NAMES)
  assert.deepEqual(parseEngines('oracle, postgres'), ['postgres', 'oracle'])
  assert.throws(() => parseEngines('postgres,db2'), /unknown engine db2/)
})

test('roles name what the Terminal needs', () => {
  const all = roles(ENGINE_NAMES, AT)
  const names = all.map((r) => r.name)
  assert.equal(new Set(names).size, names.length, 'role names are unique')
  assert.deepEqual(all.filter((r) => r.type === 'database').map((r) => r.subtype).sort(),
    ['mongodb', 'mssql', 'mysql', 'oracledb', 'postgres'])
  for (const r of all.filter((r) => r.type === 'database')) {
    for (const key of REQUIRED[r.subtype]) assert.ok(r.secret[key], `${r.name} has ${key}`)
    assert.ok(r.schema, `${r.name} shows the schema`)
    assert.deepEqual(r.command, [], `${r.name} takes the gateway's command`)
  }
  assert.ok(PLAIN_ROLES.length >= 2 && PLAIN_ROLES.every((n) => names.includes(n)), 'plain roles for Parallel Mode')
  assert.ok(all.some((r) => r.mandatoryMetadata?.length))
  assert.ok(all.some((r) => r.jira))
  assert.deepEqual(roles(['mysql'], AT).filter((r) => r.type === 'database').map((r) => r.name), ['seed-term-mysql'])
  assert.match(roles(['mongodb'], AT)[0].secret.CONNECTION_STRING, /^mongodb:\/\/seed:seed-pass@mongodb\.db:27017\/shop\?/)
})

test('rules and the template name seeded roles and groups', () => {
  const names = roles(ENGINE_NAMES, AT).map((r) => r.name)
  const review = reviewRule()
  assert.equal(review.name, REVIEW_RULE)
  assert.ok(review.connection_names.every((c) => names.includes(c)))
  assert.deepEqual(review.reviewers_groups, [APPROVERS_GROUP])
  assert.equal(review.min_approvals, 1)
  const u = users()
  assert.ok(u.approver.groups.includes(APPROVERS_GROUP))
  assert.ok(!u.requester.groups.includes('admin') && !u.requester.groups.includes(APPROVERS_GROUP))
  const analyzer = analyzerRule()
  assert.ok(analyzer.connection_names.every((c) => names.includes(c)))
  assert.equal(analyzer.risk_evaluation.medium_risk.access_request_rule_name, REVIEW_RULE)
  const env = { JIRA_PROJECT_KEY: 'P', JIRA_REQUEST_TYPE_ID: '1' }
  assert.equal(jiraTemplate(env).name, JIRA_TEMPLATE)
  assert.ok(jiraTemplate(env).prompt_types.items.length >= 1)
  assert.deepEqual(jiraTemplate(env).cmdb_types.items, [])
  const cmdb = jiraTemplate({ ...env, JIRA_CMDB_FIELD: 'customfield_1', JIRA_CMDB_OBJECT_TYPE: 'Service' }).cmdb_types.items
  assert.deepEqual(cmdb.map((i) => [i.jira_field, i.jira_object_type]), [['customfield_1', 'Service']])
})

test('each fixture holds the rows the seed checks and a second database or schema', () => {
  const second = { postgres: /billing[\s\S]*analytics/, mysql: /analytics/, mssql: /billing[\s\S]*analytics/, mongodb: /analytics/, oracle: /./ }
  for (const name of ENGINE_NAMES) {
    const file = join(FIXTURES_DIR, ENGINES[name].fixture)
    assert.ok(existsSync(file), file)
    const text = readFileSync(file, 'utf8')
    assert.match(text, /Ana Silva/, `${name}: the row the seed's query finds`)
    assert.match(text, second[name], `${name}: a second database or schema`)
  }
})

test('a start that does not fit is refused', () => {
  const pg = { what: 'postgres', memMB: 48, imageGB: 0.3, local: true }
  const oracle = { what: 'oracle', memMB: 1500, imageGB: 4.9, local: false }
  assert.equal(roomShortfall([pg], { memMB: 900, diskGB: 2 }), null)
  assert.match(roomShortfall([pg, oracle], { memMB: 900, diskGB: 2 }),
    /^starting postgres, oracle needs 1804 MB of memory, the VM has 900 MB available, and 5\.9 GB of disk/)
  assert.equal(roomShortfall([{ ...oracle, local: true }], { memMB: 2000, diskGB: 2 }), null)
})

test('the agent container reaches a local gateway on the host', () => {
  const key = 'grpc://seed-terminal-agent:secret@127.0.0.1:8010?mode=standard'
  assert.equal(containerKey(key, 'host.docker.internal'), 'grpc://seed-terminal-agent:secret@host.docker.internal:8010?mode=standard')
  const remote = 'grpcs://a:s@gw.example.com:443?mode=standard'
  assert.equal(containerKey(remote, 'host.docker.internal'), remote)
})

test('SEED_DB_BIND gives Docker an address it publishes on', () => {
  const at = (bind) => [publishArg(dbBind(bind), 5432, 5432), probeHost(dbBind(bind))]
  assert.deepEqual(at('127.0.0.1'), ['127.0.0.1:5432:5432', '127.0.0.1'])
  assert.deepEqual(at('localhost'), ['127.0.0.1:5432:5432', '127.0.0.1'])
  assert.deepEqual(at('::1'), ['[::1]:5432:5432', '::1'])
  assert.deepEqual(at('[::1]'), ['[::1]:5432:5432', '::1'])
  assert.deepEqual(at('0.0.0.0'), ['0.0.0.0:5432:5432', '127.0.0.1'])
  assert.deepEqual(at('::'), ['[::]:5432:5432', '::1'])
})

test('README names only what the seed has, and every role', () => {
  const readme = readFileSync(new URL('./README.md', import.meta.url), 'utf8').replace(/```[\s\S]*?```/g, '')
  const ticked = [...readme.matchAll(/`([^`]+)`/g)].map((m) => m[1])
  const all = roles(ENGINE_NAMES, AT)
  const known = new Set([...all.map((r) => r.name), REVIEW_RULE, ANALYZER_RULE, JIRA_TEMPLATE, 'seed-term-requesters',
    APPROVERS_GROUP, 'seed-term-shell'])
  for (const name of ticked.filter((t) => /^seed-term-[a-z-]+$/.test(t))) assert.ok(known.has(name), `README names ${name}`)
  for (const u of Object.values(users())) assert.ok(ticked.includes(u.email), `README names ${u.email}`)
  for (const r of all) assert.ok(ticked.includes(r.name), `README names ${r.name}`)
  for (const e of Object.values(ENGINES)) assert.ok(ticked.includes(e.container), `README names ${e.container}`)
})

// ─── On a stack ────────────────────────────────────────────────────────────

const stack = Boolean(process.env.API_URL)
const skip = !stack && 'set API_URL'
const SEEDED = stack ? parseEngines(process.env.SEED_ENGINES) : []

function seed(...args) {
  const r = spawnSync(process.execPath, [SEED, ...args], { encoding: 'utf8', maxBuffer: 1 << 26 })
  assert.equal(r.status, 0, r.stderr || r.stdout)
  return r.stdout
}

async function call(method, path, token, body) {
  const res = await fetch(`${process.env.API_URL.replace(/\/+$/, '')}/api${path}`, {
    method,
    headers: { 'content-type': 'application/json', ...(token && { authorization: `Bearer ${token}` }) },
    body: body && JSON.stringify(body),
  })
  const text = await res.text()
  return { status: res.status, json: text ? JSON.parse(text) : null, headers: res.headers }
}

const login = async (email) => (await call('POST', '/localauth/login', null, { email, password: PASSWORD })).headers.get('token')
const exec = (token, connection, script, metadata) => call('POST', '/sessions', token, { connection, script, metadata })

test('two runs write the same objects', { skip }, () => {
  seed()
  const first = seed('snapshot')
  seed()
  assert.equal(seed('snapshot'), first)
})

test('a run after edits writes the seed again', { skip }, async () => {
  seed()
  const first = seed('snapshot')
  const token = await login(users().admin.email)
  await call('DELETE', `/connections/${PLAIN_ROLES[2]}`, token)
  await call('DELETE', `/ai/session-analyzer/rules/${ANALYZER_RULE}`, token)
  const { requester } = users()
  await call('PUT', `/users/${requester.email}`, token, { email: requester.email, name: 'x', groups: ['admin'], status: 'active' })
  seed()
  assert.equal(seed('snapshot'), first)
})

for (const name of SEEDED) {
  const e = ENGINES[name]
  test(`${name}: exec returns rows and the schema routes the fixtures`, { skip }, async () => {
    const admin = await login(users().admin.email)
    const { status, json } = await exec(admin, e.role, e.query)
    assert.equal(status, 200)
    assert.equal(json.exit_code, 0, json.output)
    assert.match(json.output, /Ana Silva[\s\S]*Bruno Smith/)

    const t = e.tables
    if (name !== 'oracle') {
      const dbs = await call('GET', `/connections/${e.role}/databases`, admin)
      assert.equal(dbs.status, 200, JSON.stringify(dbs.json))
      for (const db of ['shop', 'analytics']) assert.ok(dbs.json.databases.includes(db), `${name} lists ${db}`)
    }
    const q = (extra) => new URLSearchParams({ ...(t.database && { database: t.database }), ...(t.schema && { schema: t.schema }), ...extra })
    const tables = await call('GET', `/connections/${e.role}/tables?${q()}`, admin)
    assert.equal(tables.status, 200, JSON.stringify(tables.json))
    const listed = tables.json.schemas.flatMap((s) => s.tables.map((x) => String(x).toLowerCase()))
    assert.ok(listed.includes('customers') && listed.includes('orders'), `${name} tables: ${listed}`)
    const cols = await call('GET', `/connections/${e.role}/columns?${q({ table: t.table })}`, admin)
    assert.equal(cols.status, 200, JSON.stringify(cols.json))
    const columns = cols.json.columns.map((c) => c.name.toLowerCase())
    for (const c of ['name', 'country', 'created_at']) assert.ok(columns.includes(c), `${name} columns: ${columns}`)
    assert.ok(new Set(cols.json.columns.map((c) => c.type)).size >= 4, `${name}: columns of different types`)
  })
}

test('roles run as README.md says', { skip }, async () => {
  const admin = await login(users().admin.email)
  const requester = await login(users().requester.email)
  const approver = await login(users().approver.email)

  const plain = await exec(requester, PLAIN_ROLES[0], 'echo plain')
  assert.equal(plain.json.output, 'plain\n')

  const review = await exec(requester, 'seed-term-review', 'echo reviewed')
  assert.equal(review.json.has_review, true)
  const { json: reviews } = await call('GET', '/reviews', approver)
  const pending = reviews.find((r) => r.session === review.json.session_id)
  assert.equal(pending?.status, 'PENDING')
  assert.deepEqual(pending.review_groups_data.map((g) => g.group), [APPROVERS_GROUP])

  const risk = (r) => exec(admin, 'seed-term-analyzer', `# hoop_stub_risk=${r}\necho risk: ${r}`)
  const high = await risk('high')
  assert.equal(high.json.ai_analysis.action, 'block_execution')
  assert.equal(high.json.output_status, 'blocked')
  const medium = await risk('medium')
  assert.equal(medium.status, 202)
  assert.equal(medium.json.has_review, true)
  const low = await risk('low')
  assert.equal(low.json.ai_analysis.action, 'allow_execution')
  assert.equal(low.json.output, 'risk: low\n')

  assert.equal((await exec(admin, 'seed-term-metadata', 'echo hi')).status, 422)
  assert.equal((await exec(admin, 'seed-term-metadata', 'echo hi', { ticket_id: 'OPS-1', reason: 'qa' })).status, 200)
})
