#!/usr/bin/env node
// Seeds a dev stack for the runbooks runner and Parallel Mode, through the API
// only, so it also runs on a PGlite sandbox. It serves two runbook
// repositories with git daemon, runs a stub model and a Postgres container.
// See README.md.
//
//   node scripts/dev/seed-runbooks/seed.mjs            start what is down, write the seed (again)
//   node scripts/dev/seed-runbooks/seed.mjs stop       stop the git daemon, the stub model and Postgres
//   node scripts/dev/seed-runbooks/seed.mjs snapshot   print the seeded objects as the API reads them
import { spawn, spawnSync } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { API_URL, api, fail } from '../seed-sessions/seed.mjs'
import {
  AGENTS_FLAG, ANALYZER_RULE, APPROVAL_RULE, BROKEN, JIRA_TEMPLATE, JIRA_VARS, PASSWORD, REPOS, REPOS_DIR, RUNNER_FLAG,
  accessRequestRule, analyzerRule, gitUrl, jiraTemplate, repoKey, roles, runbookRules, users,
} from './catalog.mjs'

const env = process.env
const DIR = env.SEED_DIR || join(tmpdir(), 'hoop-seed-runbooks')
const GIT_PORT = Number(env.SEED_GIT_PORT || 19418)
const GIT_HOST = env.SEED_GIT_HOST || '127.0.0.1'
const MODEL_PORT = Number(env.SEED_MODEL_PORT || 18781)
const MODEL_HOST = env.SEED_MODEL_HOST || '127.0.0.1'
// Where the git daemon, the stub model and Postgres listen; PROBE is where this script checks them.
const BIND = env.SEED_BIND || '127.0.0.1'
const PROBE = BIND === '0.0.0.0' ? '127.0.0.1' : BIND
const PG = {
  container: env.SEED_PG_CONTAINER || 'hoop-seed-runbooks-pg',
  image: env.SEED_PG_IMAGE || 'postgres:15',
  port: Number(env.SEED_PG_PORT || 25491),
  host: env.SEED_PG_HOST || '127.0.0.1',
  user: 'seed',
  password: 'seed-pass',
  db: 'shop',
}
// An admin that can create the seed admin when the organization has users
// already. The default is the one scripts/dev/run-sandbox.sh registers.
const BOOTSTRAP = {
  email: env.SEED_BOOTSTRAP_EMAIL || 'admin@example.com',
  password: env.SEED_BOOTSTRAP_PASSWORD || 'Sandbox-Passw0rd',
}
const SEED_USERS = users({ adminGroup: env.ADMIN_USERNAME || 'admin', auditorGroup: env.AUDITOR_USERNAME || 'auditor' })
const AT = '2026-09-01T00:00:00Z'
const MODEL_STUB = fileURLToPath(new URL('./model-stub.mjs', import.meta.url))
const FIXTURES = fileURLToPath(new URL('./fixtures.sql', import.meta.url))

const b64 = (v) => Buffer.from(v).toString('base64')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const log = (msg) => console.log(`seed: ${msg}`)

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: 'utf8', ...opts })
  if (r.error) fail(`cannot run ${cmd}: ${r.error.message}`)
  if (r.status !== 0 && !opts.allowFail) fail(`${cmd} ${args.join(' ')} exited ${r.status}:\n${r.stderr}`)
  return r
}

const portOpen = (port, host = PROBE) => new Promise((resolve) => {
  const s = connect({ port, host }, () => { s.destroy(); resolve(true) })
  s.on('error', () => resolve(false))
  s.setTimeout(1000, () => { s.destroy(); resolve(false) })
})

async function waitFor(what, check, seconds = 30) {
  for (let i = 0; i < seconds * 2; i++) {
    if (await check()) return
    await sleep(500)
  }
  fail(`${what} did not come up in ${seconds} s`)
}

// A pid file counts only while its process still runs this helper's command line.
const helperPid = (name) => {
  const file = join(DIR, `${name}.pid`)
  if (!existsSync(file)) return false
  const pid = Number(readFileSync(file, 'utf8').trim())
  if (!Number.isInteger(pid) || pid <= 1) return false
  const marker = name === 'git-daemon' ? `--base-path=${join(DIR, 'git')}` : MODEL_STUB
  const ps = spawnSync('ps', ['-p', String(pid), '-o', 'command='], { encoding: 'utf8' })
  return ps.status === 0 && ps.stdout.includes(marker) ? pid : false
}

// ─── Helpers the stack reads ───────────────────────────────────────────────

// Each repository is one commit with fixed author and dates, so two runs push
// the same hash.
function buildRepos() {
  const git = (cwd, ...args) => run('git', ['-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null',
    '-c', 'core.autocrlf=false', ...args], {
    cwd,
    env: {
      ...env, GIT_AUTHOR_NAME: 'Hoop Seed', GIT_AUTHOR_EMAIL: 'seed@seed.example.com', GIT_AUTHOR_DATE: AT,
      GIT_COMMITTER_NAME: 'Hoop Seed', GIT_COMMITTER_EMAIL: 'seed@seed.example.com', GIT_COMMITTER_DATE: AT,
    },
  }).stdout.trim()
  const commits = {}
  for (const repo of REPOS) {
    const work = join(DIR, 'work', repo)
    const bare = join(DIR, 'git', `${repo}.git`)
    rmSync(work, { recursive: true, force: true })
    mkdirSync(work, { recursive: true })
    cpSync(join(REPOS_DIR, repo), work, { recursive: true })
    git(work, 'init', '-q', '-b', 'main')
    git(work, 'add', '-A')
    git(work, 'commit', '-q', '-m', `seed: ${repo}`)
    if (!existsSync(bare)) {
      mkdirSync(bare, { recursive: true })
      git(bare, 'init', '-q', '--bare', '-b', 'main')
    }
    git(work, 'push', '-q', '--force', bare, 'main:main')
    commits[repo] = git(work, 'rev-parse', 'HEAD')
  }
  return commits
}

async function ensureGitDaemon() {
  const pidFile = join(DIR, 'git-daemon.pid')
  if (helperPid('git-daemon') && await portOpen(GIT_PORT)) return
  if (await portOpen(GIT_PORT)) fail(`port ${GIT_PORT} is in use by another process; set SEED_GIT_PORT`)
  run('git', ['daemon', '--reuseaddr', '--export-all', `--base-path=${join(DIR, 'git')}`,
    `--listen=${BIND}`, `--port=${GIT_PORT}`, '--detach', `--pid-file=${pidFile}`, join(DIR, 'git')])
  await waitFor(`git daemon on port ${GIT_PORT}`, () => portOpen(GIT_PORT), 10)
}

const modelHealthy = async () => {
  try {
    return (await fetch(`http://${PROBE}:${MODEL_PORT}/healthz`)).ok
  } catch {
    return false
  }
}

async function ensureModelStub() {
  const pidFile = join(DIR, 'model-stub.pid')
  if (helperPid('model-stub') && await modelHealthy()) return
  if (await portOpen(MODEL_PORT)) fail(`port ${MODEL_PORT} is in use by another process; set SEED_MODEL_PORT`)
  const out = openSync(join(DIR, 'model-stub.log'), 'a')
  const child = spawn(process.execPath, [MODEL_STUB, String(MODEL_PORT), BIND], { detached: true, stdio: ['ignore', out, out] })
  child.unref()
  writeFileSync(pidFile, String(child.pid))
  await waitFor(`the stub model on port ${MODEL_PORT}`, modelHealthy, 10)
}

async function ensurePostgres() {
  const docker = (...args) => run('docker', args, { allowFail: true })
  const state = docker('inspect', '-f', '{{.State.Running}}', PG.container)
  if (state.error || (state.status !== 0 && /Cannot connect|daemon/i.test(state.stderr))) {
    fail(`docker is not available (${state.stderr.trim()}); the SQL runbooks need a Postgres container. Start Docker.`)
  }
  if (state.status !== 0) {
    if (await portOpen(PG.port)) fail(`port ${PG.port} is in use by another process; set SEED_PG_PORT`)
    // Data in tmpfs: no volume left behind, nothing written to the Docker VM disk.
    run('docker', ['run', '-d', '--name', PG.container, '--memory', '384m',
      '--tmpfs', '/var/lib/postgresql/data:rw,size=128m', '-p', `${BIND}:${PG.port}:5432`,
      '-e', `POSTGRES_USER=${PG.user}`, '-e', `POSTGRES_PASSWORD=${PG.password}`, '-e', `POSTGRES_DB=${PG.db}`, PG.image])
  } else if (state.stdout.trim() !== 'true') {
    run('docker', ['start', PG.container])
  }
  // The image restarts the server once after its first init: retry the load.
  const sql = readFileSync(FIXTURES, 'utf8')
  for (let i = 0; i < 60; i++) {
    const r = spawnSync('docker', ['exec', '-i', PG.container, 'psql', '-U', PG.user, '-d', PG.db, '-v',
      'ON_ERROR_STOP=1', '-q', '-f', '-'], { input: sql, encoding: 'utf8' })
    if (r.status === 0) return
    await sleep(1000)
  }
  fail(`could not load ${FIXTURES} into container ${PG.container}`)
}

// ─── Gateway objects ───────────────────────────────────────────────────────

async function login(email, password) {
  const { res } = await api('POST', '/localauth/login', { body: { email, password }, allow: [401, 404] })
  return res.ok ? res.headers.get('token') : null
}

// The seed admin's token. On a new organization it registers the seed admin;
// on one with users it creates it with the bootstrap admin.
async function adminToken() {
  const { json: info } = await api('GET', '/publicserverinfo')
  if (info.auth_method !== 'local') {
    fail(`the gateway uses AUTH_METHOD=${info.auth_method}; the seed users log in with a local password. Run it with AUTH_METHOD=local.`)
  }
  const admin = SEED_USERS.admin
  let token = await login(admin.email, PASSWORD)
  if (token) return token
  const { res } = await api('POST', '/localauth/register', {
    body: { email: admin.email, password: PASSWORD, name: admin.name }, allow: [403, 409],
  })
  if (res.ok) return res.headers.get('token')
  const boot = await login(BOOTSTRAP.email, BOOTSTRAP.password)
  if (!boot) {
    fail(`cannot log in as ${admin.email} (password ${PASSWORD}) nor as the bootstrap admin ${BOOTSTRAP.email}. ` +
      'Set SEED_BOOTSTRAP_EMAIL and SEED_BOOTSTRAP_PASSWORD to an admin of this gateway.')
  }
  await upsertUser(boot, admin)
  token = await login(admin.email, PASSWORD)
  if (!token) fail(`${admin.email} exists with another password; delete it and run again`)
  return token
}

async function upsertUser(token, u) {
  const { res } = await api('GET', `/users/${encodeURIComponent(u.email)}`, { token, allow: [404] })
  const body = { email: u.email, name: u.name, groups: u.groups, status: 'active' }
  if (res.status === 404) await api('POST', '/users', { token, body: { ...body, password: PASSWORD } })
  else await api('PUT', `/users/${encodeURIComponent(u.email)}`, { token, body })
}

// GET says whether it exists; then POST or PUT the same body.
async function upsert(token, path, createPath, body, updatePath = path) {
  const { res } = await api('GET', path, { token, allow: [404] })
  return res.status === 404
    ? api('POST', createPath, { token, body })
    : api('PUT', updatePath, { token, body })
}

async function pickAgent(token) {
  const { json: agents } = await api('GET', '/agents', { token })
  const name = env.SEED_AGENT
  const agent = name ? agents.find((a) => a.name === name) : agents.length === 1 ? agents[0] : null
  if (!agent) {
    fail(name ? `no agent named "${name}"; agents: ${agents.map((a) => a.name).join(', ') || 'none'}`
      : `set SEED_AGENT to one of: ${agents.map((a) => a.name).join(', ') || 'none (start one)'}`)
  }
  if (agent.status !== 'CONNECTED') log(`warning: agent ${agent.name} is ${agent.status}; runbooks will not run until it connects`)
  return agent
}

function connectionBody(role, agentId, jiraTemplateId) {
  return {
    name: role.name,
    type: role.type,
    subtype: role.subtype,
    resource_name: role.resource,
    command: role.command ?? [],
    agent_id: agentId,
    secret: Object.fromEntries(Object.entries(role.secret ?? {}).map(([k, v]) => [`envvar:${k}`, b64(v)])),
    access_mode_runbooks: role.access.runbooks,
    access_mode_exec: role.access.exec,
    access_mode_connect: role.access.connect,
    access_schema: role.subtype === 'postgres' ? 'enabled' : 'disabled',
    mandatory_metadata_fields: role.mandatoryMetadata ?? [],
    jira_issue_template_id: role.jira ? jiraTemplateId ?? '' : '',
    reviewers: [],
    redact_types: [],
    guardrail_rules: [],
    tags: [],
  }
}

const jiraEnabled = () => JIRA_VARS.every((k) => env[k])

// The template is created before the role and tied to it after: the role
// holds its id.
async function seedJira(token) {
  if (!jiraEnabled()) {
    log(`Jira skipped: set ${JIRA_VARS.join(', ')} to tie seed-rb-jira to an issue template`)
    return null
  }
  const { json: current } = await api('GET', '/integrations/jira', { token })
  const integration = { url: env.JIRA_URL, user: env.JIRA_USER, api_token: env.JIRA_API_TOKEN, status: 'enabled' }
  await api(current ? 'PUT' : 'POST', '/integrations/jira', { token, body: integration })
  const { json: templates } = await api('GET', '/integrations/jira/issuetemplates', { token })
  const found = templates.find((t) => t.name === JIRA_TEMPLATE)
  const body = jiraTemplate(env)
  const { json: saved } = found
    ? await api('PUT', `/integrations/jira/issuetemplates/${found.id}`, { token, body })
    : await api('POST', '/integrations/jira/issuetemplates', { token, body })
  return saved?.id ?? found.id
}

async function seedRunbookRules(token) {
  const wanted = runbookRules(GIT_HOST)
  const { json: rules } = await api('GET', '/runbooks/rules', { token })
  for (const rule of wanted) {
    const same = rules.filter((r) => r.name === rule.name)
    for (const extra of same.slice(1)) await api('DELETE', `/runbooks/rules/${extra.id}`, { token })
    if (same.length) await api('PUT', `/runbooks/rules/${same[0].id}`, { token, body: rule })
    else await api('POST', '/runbooks/rules', { token, body: rule })
  }
}

// GET /runbooks for a role: both repositories, the broken template with its
// error, nothing else failing. The first call clones; on PGlite it can take
// about 45 s.
async function checkRunbooks(token, connection) {
  const { json: list } = await api('GET', `/runbooks?connection_name=${connection}`, { token })
  if (list.errors.length) fail(`GET /runbooks?connection_name=${connection} reports errors: ${list.errors.join('; ')}`)
  const got = list.repositories.map((r) => r.repository).sort()
  const want = REPOS.map((r) => repoKey(GIT_HOST, r)).sort()
  if (JSON.stringify(got) !== JSON.stringify(want)) fail(`GET /runbooks lists repositories ${got}, want ${want}`)
  const ops = list.repositories.find((r) => r.repository === repoKey(GIT_HOST, BROKEN.repo))
  const broken = ops.items.find((i) => i.name === BROKEN.file)
  if (!broken?.error) fail(`${BROKEN.file} is listed without its parse error`)
  const others = list.repositories.flatMap((r) => r.items).filter((i) => i.error && i !== broken)
  if (others.length) fail(`runbooks with errors: ${others.map((i) => `${i.name}: ${i.error}`).join('; ')}`)
  return list
}

async function seed() {
  mkdirSync(DIR, { recursive: true })
  const token = await adminToken()
  for (const u of Object.values(SEED_USERS)) await upsertUser(token, u)
  await api('PUT', `/feature-flags/${AGENTS_FLAG}`, { token, body: { enabled: true } })
  const { json: flags } = await api('GET', '/feature-flags', { token })
  if (flags.some((f) => f.name === RUNNER_FLAG)) {
    await api('PUT', `/feature-flags/${RUNNER_FLAG}`, { token, body: { enabled: true } })
  } else {
    log(`${RUNNER_FLAG} is not in this gateway's build: the CLJS runner shows`)
  }
  const agent = await pickAgent(token)

  const commits = buildRepos()
  await ensureGitDaemon()
  await ensureModelStub()
  await ensurePostgres()

  const jiraTemplateId = await seedJira(token)
  for (const role of roles(PG)) {
    await upsert(token, `/connections/${role.name}`, '/connections', connectionBody(role, agent.id, jiraTemplateId))
  }
  const rule = accessRequestRule()
  await upsert(token, `/access-requests/rules/${APPROVAL_RULE}`, '/access-requests/rules', rule)
  await api('POST', '/ai/session-analyzer/providers', {
    token,
    body: { provider: 'custom', api_url: `http://${MODEL_HOST}:${MODEL_PORT}/v1`, api_key: 'seed-stub', model: 'seed-stub' },
  })
  await upsert(token, `/ai/session-analyzer/rules/${ANALYZER_RULE}`, '/ai/session-analyzer/rules', analyzerRule())

  await api('PUT', '/runbooks/configurations', {
    token, body: { repositories: REPOS.map((r) => ({ git_url: gitUrl(GIT_HOST, GIT_PORT, r), git_hook_ttl: 0 })) },
  })
  await seedRunbookRules(token)

  await checkRunbooks(token, 'seed-rb-shell-a')
  for (const [key, u] of Object.entries(SEED_USERS)) {
    if (!await login(u.email, PASSWORD)) fail(`${key} ${u.email} does not log in with ${PASSWORD}; delete it and run again`)
  }
  log(`${roles(PG).length} roles on agent ${agent.name}, repositories ${REPOS.map((r) => `${r}@${commits[r].slice(0, 8)}`).join(', ')}` +
    ` (git://${GIT_HOST}:${GIT_PORT}), stub model http://${MODEL_HOST}:${MODEL_PORT}/v1, Postgres ${PG.container}` +
    ` on ${PG.port}. Users: ${Object.values(SEED_USERS).map((u) => u.email).join(', ')} (password ${PASSWORD}).` +
    ` Open ${API_URL}/runbooks.`)
}

async function stop() {
  for (const name of ['git-daemon', 'model-stub']) {
    const pid = helperPid(name)
    if (pid) process.kill(pid)
    rmSync(join(DIR, `${name}.pid`), { force: true })
  }
  run('docker', ['rm', '-f', '-v', PG.container], { allowFail: true })
  log('stopped the git daemon, the stub model and the Postgres container; the gateway keeps running')
}

// The seeded objects through the API, without ids and times, for a diff.
async function snapshot() {
  const token = await login(SEED_USERS.admin.email, PASSWORD)
  if (!token) fail(`cannot log in as ${SEED_USERS.admin.email}; run the seed first`)
  const strip = (o, keys) => Object.fromEntries(Object.entries(o).filter(([k]) => !keys.includes(k)))
  const out = { users: [], connections: [], access_request_rule: null, analyzer_rule: null, provider: null }
  for (const u of Object.values(SEED_USERS)) {
    const { json } = await api('GET', `/users/${encodeURIComponent(u.email)}`, { token })
    out.users.push({ email: json.email, name: json.name, status: json.status, groups: [...json.groups].sort() })
  }
  for (const role of roles(PG)) {
    const { json } = await api('GET', `/connections/${role.name}`, { token })
    out.connections.push(strip(json, ['id', 'agent_id', 'status', 'secrets_updated_at', 'jira_issue_template_id',
      'effective_features', 'created_at', 'updated_at']))
  }
  out.access_request_rule = strip((await api('GET', `/access-requests/rules/${APPROVAL_RULE}`, { token })).json,
    ['id', 'org_id', 'created_at', 'updated_at'])
  out.analyzer_rule = strip((await api('GET', `/ai/session-analyzer/rules/${ANALYZER_RULE}`, { token })).json,
    ['id', 'org_id', 'created_at', 'updated_at'])
  out.provider = strip((await api('GET', '/ai/session-analyzer/providers', { token })).json, ['id', 'created_at', 'updated_at'])
  const { json: config } = await api('GET', '/runbooks/configurations', { token })
  out.repositories = config.repositories.sort((a, b) => a.repository.localeCompare(b.repository))
  const { json: rules } = await api('GET', '/runbooks/rules', { token })
  out.runbook_rules = rules.filter((r) => r.name.startsWith('seed-rb-'))
    .map((r) => strip(r, ['id', 'org_id', 'created_at', 'updated_at'])).sort((a, b) => a.name.localeCompare(b.name))
  const { json: list } = await api('GET', '/runbooks?connection_name=seed-rb-shell-a&list_connections=true', { token })
  out.runbooks = list.repositories.map((r) => ({
    repository: r.repository, commit: r.commit,
    items: r.items.map((i) => ({ name: i.name, error: i.error, metadata: i.metadata, connections: i.connections?.sort() }))
      .sort((a, b) => a.name.localeCompare(b.name)),
  })).sort((a, b) => a.repository.localeCompare(b.repository))
  process.stdout.write(`${JSON.stringify(out, null, 2)}\n`)
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  const command = process.argv[2] ?? 'seed'
  if (command === 'seed') await seed()
  else if (command === 'stop') await stop()
  else if (command === 'snapshot') await snapshot()
  else fail(`unknown command "${command}"; use seed, stop or snapshot`)
}
