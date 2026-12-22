// node --test scripts/dev/seed-runbooks/seed.test.mjs
//
// The catalog tests run anywhere. The others need a stack: set API_URL. The
// sleep 60 run also needs SEED_TEST_SLOW=1.
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import {
  ANALYZER_RULE, APPROVAL_RULE, BROKEN, PASSWORD, PLAIN_ROLES, REPOS, REPOS_DIR, repoFiles, roles, runbookRules, users,
} from './catalog.mjs'
import { completion, riskOf } from './model-stub.mjs'

const SEED = fileURLToPath(new URL('./seed.mjs', import.meta.url))
const PG = { host: '127.0.0.1', port: 5432, user: 'u', password: 'p', db: 'd' }
const HOST = process.env.SEED_GIT_HOST || '127.0.0.1'

const runbooks = REPOS.flatMap((repo) => repoFiles(repo).filter((f) => f.includes('.runbook.')).map((file) => ({
  repo, file, text: readFileSync(join(REPOS_DIR, repo, file), 'utf8'),
})))
const actions = runbooks.flatMap((r) => [...r.text.matchAll(/\{\{([^}]*)\}\}/g)].map((m) => m[1]))

// common/runbooks/template_funcs.go defaultInputTypes.
const INPUT_TYPES = ['text', 'number', 'tel', 'time', 'date', 'url', 'email', 'select', 'textarea', 'password', 'file']
const ATTRIBUTES = ['required', 'default', 'order', 'minlength', 'maxlength', 'placeholder', 'description', 'options', 'asenv']

test('the repositories hold what ENG-1313 lists', () => {
  assert.equal(REPOS.length, 2)
  const types = new Set(actions.flatMap((a) => [...a.matchAll(/\| type "(\w+)"/g)].map((m) => m[1])))
  assert.deepEqual([...types].sort(), [...INPUT_TYPES].sort())
  for (const attr of ATTRIBUTES) assert.ok(actions.some((a) => a.includes(`| ${attr} `)), `an input with ${attr}`)
  assert.ok(runbooks.some((r) => r.file.split('/').length >= 4), 'a runbook three folders deep')
  assert.ok(runbooks.some((r) => !r.text.includes('{{')), 'a runbook with no inputs')
  assert.ok(runbooks.some((r) => r.file.endsWith('.sh') && /^sleep 60$/m.test(r.text)), 'a sleep 60 shell runbook')
  assert.ok(runbooks.some((r) => r.file.endsWith('.sql')), 'a SQL runbook')
  for (const r of runbooks) {
    const opened = r.text.split('{{').length
    const closed = r.text.split('}}').length
    const broken = r.repo === BROKEN.repo && r.file === BROKEN.file
    assert.equal(opened !== closed, broken, `${r.repo}/${r.file} ${broken ? 'is' : 'is not'} broken`)
  }
  const names = REPOS.map((repo) => runbooks.filter((r) => r.repo === repo).map((r) => r.file))
  assert.ok(names[0].some((n) => names[1].includes(n)), 'one path in both repositories')
})

test('roles and rules name what the seed has', () => {
  const all = roles(PG)
  const names = all.map((r) => r.name)
  assert.equal(new Set(names).size, names.length, 'role names are unique')
  assert.ok(PLAIN_ROLES.length >= 2 && PLAIN_ROLES.every((n) => names.includes(n)), 'two plain roles or more')
  assert.ok(all.some((r) => r.subtype === 'postgres'))
  assert.ok(all.some((r) => r.mandatoryMetadata?.length))
  assert.ok(all.some((r) => r.jira))
  assert.ok(all.some((r) => r.access.runbooks === 'disabled'))
  for (const rule of runbookRules(HOST)) {
    for (const c of rule.connections) assert.ok(names.includes(c), `${rule.name}: role ${c}`)
    for (const rb of rule.runbooks) {
      const repo = REPOS.find((r) => `${HOST}/${r}` === rb.repository)
      assert.ok(repo, `${rule.name}: repository ${rb.repository}`)
      assert.ok(runbooks.some((r) => r.repo === repo && r.file.startsWith(rb.name)), `${rule.name}: ${rb.name}`)
    }
  }
})

test('the stub model answers the risk the script names, else high', () => {
  assert.equal(riskOf('echo hi'), 'high')
  assert.equal(riskOf("hoop_stub_risk='low'"), 'low')
  assert.equal(riskOf('hoop_stub_risk=medium'), 'medium')
  const call = (tools, content) => completion({ tools: tools.map((name) => ({ function: { name } })),
    messages: [{ role: 'user', content }] }).choices[0].message.tool_calls[0].function
  assert.equal(call(['LowRiskAISessionAnalyzer', 'HighRiskAISessionAnalyzer'], 'x').name, 'HighRiskAISessionAnalyzer')
  assert.equal(call(['report_low_risk', 'report_high_risk'], "hoop_stub_risk='low'").name, 'report_low_risk')
  assert.deepEqual(Object.keys(JSON.parse(call([], 'x').arguments)), ['title', 'explanation'])
})

test('README names only what the seed has, and every role', () => {
  const readme = readFileSync(new URL('./README.md', import.meta.url), 'utf8').replace(/```[\s\S]*?```/g, '')
  const ticked = [...readme.matchAll(/`([^`]+)`/g)].map((m) => m[1])
  const known = new Set([
    ...roles(PG).map((r) => r.name), ...runbookRules(HOST).map((r) => r.name), APPROVAL_RULE, ANALYZER_RULE,
    'seed-rb-shell', 'seed-rb-operators', 'seed-rb-jira',
  ])
  for (const name of ticked.filter((t) => /^seed-rb-[a-z-]+$/.test(t))) assert.ok(known.has(name), `README names ${name}`)
  for (const path of ticked.filter((t) => /\.runbook\.(sh|sql)$/.test(t))) {
    assert.ok(runbooks.some((r) => r.file === path), `README names ${path}`)
  }
  for (const u of Object.values(users())) assert.ok(ticked.includes(u.email), `README names ${u.email}`)
  for (const r of roles(PG)) assert.ok(ticked.includes(r.name), `README names ${r.name}`)
})

// ─── On a stack ────────────────────────────────────────────────────────────

const stack = Boolean(process.env.API_URL)
const skip = !stack && 'set API_URL'
const OPS = `${HOST}/seed-runbooks-ops`
const DATA = `${HOST}/seed-runbooks-data`

function seed(...args) {
  const r = spawnSync(process.execPath, [SEED, ...args], { encoding: 'utf8', maxBuffer: 1 << 26 })
  assert.equal(r.status, 0, r.stderr)
  return r.stdout
}

async function call(method, path, token, body, ok = true) {
  const res = await fetch(`${process.env.API_URL.replace(/\/+$/, '')}/api${path}`, {
    method,
    headers: { 'content-type': 'application/json', ...(token && { authorization: `Bearer ${token}` }) },
    body: body && JSON.stringify(body),
  })
  const text = await res.text()
  if (ok && !res.ok) assert.fail(`${method} ${path} answered ${res.status}: ${text}`)
  return { status: res.status, json: text ? JSON.parse(text) : null, headers: res.headers }
}

const login = async (email) => (await call('POST', '/localauth/login', null, { email, password: PASSWORD })).headers.get('token')

const exec = (token, connection, repository, file, parameters = {}, metadata = {}) => call('POST', '/runbooks/exec', token,
  { connection_name: connection, repository, file_name: file, parameters, metadata }, false)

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
  await call('DELETE', '/connections/seed-rb-shell-c', token)
  await call('DELETE', `/ai/session-analyzer/rules/${ANALYZER_RULE}`, token)
  const { json: rules } = await call('GET', '/runbooks/rules', token)
  const rule = rules.find((r) => r.name === 'seed-rb-operators-sql')
  await call('PUT', `/runbooks/rules/${rule.id}`, token, { ...rule, user_groups: ['someone-else'] })
  await call('PUT', '/users/member@seed.example.com', token, { email: 'member@seed.example.com', name: 'x', groups: [], status: 'active' })
  seed()
  assert.equal(seed('snapshot'), first)
})

test('runbooks run as README.md says', { skip }, async () => {
  seed()
  const admin = await login(users().admin.email)
  const member = await login(users().member.email)
  const auditor = await login(users().auditor.email)

  const plain = await exec(admin, PLAIN_ROLES[0], OPS, 'hello.runbook.sh')
  assert.equal(plain.status, 200)
  assert.match(plain.json.output, /hello from the seed-runbooks-ops repository/)
  assert.ok(plain.json.session_id)

  const sql = await exec(admin, 'seed-rb-postgres', DATA, 'sql/customers/list.runbook.sql', { limit: '3' })
  assert.equal(sql.status, 200)
  assert.match(sql.json.output, /^id\tname\temail\tcountry\tsince\n/)

  const approval = await exec(admin, 'seed-rb-approval', OPS, 'hello.runbook.sh')
  assert.equal(approval.json.has_review, true)

  const risk = (r) => exec(admin, 'seed-rb-analyzer', OPS, 'ai/risk-check.runbook.sh', { risk: r })
  const high = await risk('high')
  assert.equal(high.json.ai_analysis.action, 'block_execution')
  assert.equal(high.json.output_status, 'blocked')
  const medium = await risk('medium')
  assert.equal(medium.status, 202)
  assert.equal(medium.json.has_review, true)
  const low = await risk('low')
  assert.equal(low.json.ai_analysis.action, 'allow_execution')
  assert.match(low.json.output, /risk: low/)

  assert.equal((await exec(admin, 'seed-rb-metadata', OPS, 'hello.runbook.sh')).status, 422)
  const withMetadata = await exec(admin, 'seed-rb-metadata', OPS, 'hello.runbook.sh', {}, { ticket_id: 'OPS-1', reason: 'test' })
  assert.equal(withMetadata.status, 200)

  const { json: memberPg } = await call('GET', '/runbooks?connection_name=seed-rb-postgres', member)
  assert.deepEqual(memberPg.repositories.flatMap((r) => r.items.map((i) => i.name)).sort(),
    ['sql/customers/by-country.runbook.sql', 'sql/customers/list.runbook.sql'])
  assert.equal((await exec(member, 'seed-rb-postgres', DATA, 'sql/reports/orders-by-status.runbook.sql')).status, 403)
  const { json: auditorList } = await call('GET', `/runbooks?connection_name=${PLAIN_ROLES[0]}`, auditor)
  assert.equal(auditorList.repositories.flatMap((r) => r.items).length, 0)
})

test('sleep 60 answers 202 after 50 s', { skip: (!stack || !process.env.SEED_TEST_SLOW) && 'set API_URL and SEED_TEST_SLOW=1' }, async () => {
  const admin = await login(users().admin.email)
  const res = await exec(admin, PLAIN_ROLES[1], OPS, 'ops/long/sleep-60.runbook.sh')
  assert.equal(res.status, 202)
  assert.equal(res.json.output_status, 'running')
})
