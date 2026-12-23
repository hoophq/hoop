#!/usr/bin/env node
// Seeds a dev stack for the Web Terminal, through the API only. It
// runs a database container per engine, an agent container that has every
// client CLI, and the runbooks seed's stub model. See README.md.
//
//   node scripts/dev/seed-terminal/seed.mjs            start what is down, write the seed (again)
//   node scripts/dev/seed-terminal/seed.mjs stop       stop the containers and the stub model it started
//   node scripts/dev/seed-terminal/seed.mjs snapshot   print the seeded objects as the API reads them
import { spawn, spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { chmodSync, existsSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { connect } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { API_URL, api, fail } from '../seed-sessions/seed.mjs'
import {
  AGENTS_FLAG, AGENT_NEEDS, ANALYZER_RULE, ENGINES, ENGINE_NAMES, FIXTURES_DIR, JIRA_CMDB_VARS, JIRA_TEMPLATE, JIRA_VARS,
  PASSWORD, REVIEW_RULE, TERMINAL_FLAG, analyzerRule, jiraTemplate, parseEngines, reviewRule, roles, roomShortfall, users,
} from './catalog.mjs'

const env = process.env
const ROOT = fileURLToPath(new URL('../../..', import.meta.url))
const DIR = env.SEED_DIR || join(tmpdir(), 'hoop-seed-terminal')
const NETWORK = 'hoop-seed-terminal'
const MODEL_PORT = Number(env.SEED_MODEL_PORT || 18781)
const MODEL_HOST = env.SEED_MODEL_HOST || '127.0.0.1'
const BIND = env.SEED_BIND || '127.0.0.1'
const PROBE = BIND === '0.0.0.0' ? '127.0.0.1' : BIND
const MODEL_STUB = fileURLToPath(new URL('../seed-runbooks/model-stub.mjs', import.meta.url))
// The seed's own agent runs in a container, from an image with psql, mysql,
// sqlcmd, mongo and sqlplus. SEED_AGENT names another agent instead.
const AGENT = {
  name: 'seed-terminal-agent',
  container: 'hoop-seed-terminal-agent',
  image: env.SEED_AGENT_IMAGE || 'hoophq/hoopdev:latest',
  bin: env.SEED_AGENT_BIN,
  gatewayHost: env.SEED_AGENT_GATEWAY_HOST || 'host.docker.internal',
  external: env.SEED_AGENT,
}
const DB_HOST = env.SEED_DB_HOST || '127.0.0.1'
const DB_BIND = dbBind(env.SEED_DB_BIND || '127.0.0.1')
// An admin that can create the seed admin when the organization has users
// already. The default is the one scripts/dev/run-sandbox.sh registers.
const BOOTSTRAP = {
  email: env.SEED_BOOTSTRAP_EMAIL || 'admin@example.com',
  password: env.SEED_BOOTSTRAP_PASSWORD || 'Sandbox-Passw0rd',
}
const SEED_USERS = users({ adminGroup: env.ADMIN_USERNAME || 'admin' })

const b64 = (v) => Buffer.from(v).toString('base64')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const log = (msg) => console.log(`seed: ${msg}`)

function engines() {
  try {
    return parseEngines(env.SEED_ENGINES)
  } catch (err) {
    return fail(err.message)
  }
}

const hostPort = (name) => Number(env[`SEED_${name.toUpperCase()}_PORT`] || ENGINES[name].hostPort)

// Where the agent reaches each database: the container on the seed's network,
// or SEED_DB_HOST and the host port for another agent.
const reach = () => (AGENT.external
  ? { host: () => DB_HOST, port: hostPort }
  : { host: (name) => ENGINES[name].container, port: (name) => ENGINES[name].port })

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: 'utf8', maxBuffer: 1 << 26, ...opts })
  if (r.error) fail(`cannot run ${cmd}: ${r.error.message}`)
  if (r.status !== 0 && !opts.allowFail) fail(`${cmd} ${args.join(' ')} exited ${r.status}:\n${r.stderr}`)
  return r
}

const docker = (...args) => run('docker', args, { allowFail: true })

const portOpen = (port, host = '127.0.0.1') => new Promise((resolve) => {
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

const LOOPBACK = new Set(['127.0.0.1', '::1'])

// Docker's -p takes an IP address, not a name.
export function dbBind(value) {
  const ip = value.replace(/^\[(.*)\]$/, '$1')
  return ip === 'localhost' ? '127.0.0.1' : ip
}

export const publishArg = (bind, hostPort, containerPort) =>
  `${bind.includes(':') ? `[${bind}]` : bind}:${hostPort}:${containerPort}`

// A wildcard bind answers on loopback.
export const probeHost = (bind) => ({ '0.0.0.0': '127.0.0.1', '::': '::1' })[bind] ?? bind

// The PID in the file, only while it is still the stub: the OS reuses a PID once its process exits.
const stubPid = (file) => {
  if (!existsSync(file)) return false
  const pid = Number(readFileSync(file, 'utf8').trim())
  if (!Number.isInteger(pid) || pid <= 0) return false
  const ps = spawnSync('ps', ['-p', String(pid), '-o', 'command='], { encoding: 'utf8' })
  return ps.status === 0 && ps.stdout.includes(MODEL_STUB) ? pid : false
}

// ─── Containers ────────────────────────────────────────────────────────────

function dockerUp() {
  const r = docker('version', '--format', '{{.Server.Arch}}')
  if (r.status !== 0) fail(`docker is not available (${r.stderr.trim()}); the databases run in containers. Start Docker.`)
  return r.stdout.trim()
}

function ensureNetwork() {
  if (docker('network', 'inspect', NETWORK).status !== 0) {
    run('docker', ['network', 'create', '--label', 'hoop-seed=terminal', NETWORK])
  }
}

// state: running, stopped, or missing. label: the hoop-seed label, empty on a
// container this seed did not start.
function containerState(name) {
  const r = docker('inspect', '-f', '{{.State.Running}} {{with index .Config.Labels "hoop-seed"}}{{.}}{{end}}', name)
  if (r.status !== 0) return { state: 'missing' }
  const [running, label = ''] = r.stdout.trim().split(' ')
  return { state: running === 'true' ? 'running' : 'stopped', label }
}

// A container under a seed name that the seed did not start is never reused or removed.
function ownedState(name) {
  const s = containerState(name)
  if (s.state !== 'missing' && !s.label) fail(`a container named ${name} exists and this seed did not start it; rename or remove it`)
  return s
}

const imageLocal = (image) => docker('image', 'inspect', image).status === 0

// A full VM disk or an out-of-memory kill also stops containers the seed did
// not start, so a start that does not fit is refused.
function checkRoom(names) {
  const starts = names.filter((n) => containerState(ENGINES[n].container).state !== 'running')
    .map((n) => ({ what: n, image: ENGINES[n].image, ...ENGINES[n].needs }))
  if (!AGENT.external && containerState(AGENT.container).state !== 'running') {
    starts.push({ what: 'the agent', image: AGENT.image, ...AGENT_NEEDS })
  }
  if (!starts.length || env.SEED_SKIP_ROOM_CHECK) return
  for (const s of starts) s.local = imageLocal(s.image)
  const probe = [ENGINES.postgres.image, ...starts.map((s) => s.image)].find(imageLocal)
  if (!probe) return log('no local image to measure the Docker VM with; room not checked')
  const r = docker('run', '--rm', '--entrypoint', 'sh', probe, '-c',
    "df -Pk / | awk 'NR==2 {print $4}'; awk '/MemAvailable/ {print $2}' /proc/meminfo")
  const [diskKB, memKB] = r.stdout.trim().split('\n').map(Number)
  if (r.status !== 0 || !diskKB || !memKB) return log(`could not measure the Docker VM (${r.stderr.trim()}); room not checked`)
  const short = roomShortfall(starts, { memMB: Math.floor(memKB / 1024), diskGB: diskKB / 1024 / 1024 })
  if (short) {
    fail(`${short}. Start fewer engines with SEED_ENGINES (${ENGINE_NAMES.join(',')}), free room in Docker,` +
      ' or set SEED_SKIP_ROOM_CHECK=1.')
  }
}

// Data in the container's anonymous volume: `stop` removes it with the
// container. No tmpfs: it would count against the VM's memory.
async function ensureDatabase(name) {
  const e = ENGINES[name]
  const { state } = ownedState(e.container)
  if (state === 'missing') {
    const port = hostPort(name)
    if (await portOpen(port, probeHost(DB_BIND))) fail(`port ${port} is in use by another process; set SEED_${name.toUpperCase()}_PORT`)
    log(`starting ${e.container} (${e.image}, ${e.memory}) on ${DB_BIND}:${port}`)
    if (!LOOPBACK.has(DB_BIND)) log(`warning: SEED_DB_BIND=${DB_BIND} opens ${e.container} to your network`)
    run('docker', ['run', '-d', '--name', e.container, '--label', 'hoop-seed=terminal', '--network', NETWORK,
      '--memory', e.memory, ...(e.platform ? ['--platform', e.platform] : []),
      '-p', publishArg(DB_BIND, port, e.port), ...Object.entries(e.env).flatMap(([k, v]) => ['-e', `${k}=${v}`]),
      e.image, ...(e.args ?? [])])
  } else if (state === 'stopped') {
    run('docker', ['start', e.container])
  }
}

// The command that loads the fixture through the engine's own client, in its
// container. Each retries until the server takes it.
const LOADERS = {
  postgres: (e) => ['exec', '-i', e.container, 'psql', '-U', 'seed', '-d', 'shop', '-v', 'ON_ERROR_STOP=1', '-q', '-f', '-'],
  // TCP: the image's first-start server listens on the socket only, so the
  // load waits for the final server.
  mysql: (e) => ['exec', '-i', '-e', `MYSQL_PWD=${e.env.MYSQL_ROOT_PASSWORD}`, e.container, 'mysql', '-uroot',
    '--protocol=TCP', '-h127.0.0.1'],
  mssql: (e) => ['exec', '-i', e.container, '/opt/mssql-tools18/bin/sqlcmd', '-C', '-b', '-S', 'localhost', '-U', 'sa',
    '-P', e.env.MSSQL_SA_PASSWORD],
  mongodb: (e) => ['exec', '-i', e.container, 'mongosh', '--quiet', '-u', 'seed', '-p', 'seed-pass',
    '--authenticationDatabase', 'admin', '--file', '/dev/stdin'],
  oracle: (e) => ['exec', '-i', e.container, 'sqlplus', '-s', '-l', 'seed/seed-pass@localhost/FREEPDB1'],
}
const LOAD_SECONDS = { postgres: 60, mysql: 120, mssql: 180, mongodb: 90, oracle: 300 }

async function loadFixture(name) {
  const e = ENGINES[name]
  const input = readFileSync(join(FIXTURES_DIR, e.fixture), 'utf8')
  let last
  for (let i = 0; i < LOAD_SECONDS[name] / 2; i++) {
    last = spawnSync('docker', LOADERS[name](e), { input, encoding: 'utf8' })
    if (last.status === 0) return
    await sleep(2000)
  }
  fail(`could not load ${e.fixture} into ${e.container} in ${LOAD_SECONDS[name]} s:\n${last.stdout}${last.stderr}`)
}

// A linux build of this checkout, so the agent matches the gateway.
function agentBinary(arch) {
  if (AGENT.bin) return AGENT.bin
  const out = join(DIR, `hoop-linux-${arch}`)
  log(`building the agent for linux/${arch} (${out})`)
  run('go', ['build', '-o', out, './client'], {
    cwd: ROOT,
    env: {
      ...env, CGO_ENABLED: '0', GOOS: 'linux', GOARCH: arch,
      GOPRIVATE: env.GOPRIVATE || 'github.com/hoophq/libhoop,github.com/hoophq/libhoop-ica',
    },
  })
  return out
}

// The agent's key, kept in SEED_DIR: the API shows it once, at creation. An
// agent of that name with no key on file is replaced only on request.
async function agentKey(token) {
  const keyFile = join(DIR, 'agent.key')
  const { res } = await api('GET', `/agents/${AGENT.name}`, { token, allow: [404] })
  if (res.ok && existsSync(keyFile)) return readFileSync(keyFile, 'utf8').trim()
  if (res.ok && env.SEED_REPLACE_AGENT !== '1') {
    fail(`agent ${AGENT.name} exists, but its key is not in ${keyFile}. Set SEED_DIR to the directory that ` +
      `holds agent.key, or SEED_REPLACE_AGENT=1 to replace the agent (its current key stops working).`)
  }
  if (res.ok) await api('DELETE', `/agents/${AGENT.name}`, { token })
  const { json } = await api('POST', '/agents', { token, body: { name: AGENT.name, mode: 'standard' } })
  writeFileSync(keyFile, json.token)
  chmodSync(keyFile, 0o600)
  return json.token
}

// The key names the gateway as the host reaches it; the container reaches the
// host at AGENT.gatewayHost.
export function containerKey(key, gatewayHost) {
  const url = new URL(key)
  if (['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname)) url.hostname = gatewayHost
  return url.toString()
}

async function ensureAgent(token, arch) {
  if (AGENT.external) return
  const bin = agentBinary(arch)
  const key = containerKey(await agentKey(token), AGENT.gatewayHost)
  const label = createHash('sha256').update(readFileSync(bin)).update(key).digest('hex').slice(0, 16)
  const { state, label: current } = ownedState(AGENT.container)
  if (state !== 'missing' && current !== label) run('docker', ['rm', '-f', AGENT.container])
  if (state === 'missing' || current !== label) {
    log(`starting ${AGENT.container} (${AGENT.image}) with ${bin}`)
    run('docker', ['run', '-d', '--name', AGENT.container, '--label', `hoop-seed=${label}`, '--network', NETWORK,
      '--add-host', 'host.docker.internal:host-gateway', '--memory', '768m',
      '-v', `${bin}:/app/hoop:ro`, '-e', `HOOP_KEY=${key}`, AGENT.image])
  } else if (state === 'stopped') {
    run('docker', ['start', AGENT.container])
  }
}

async function pickAgent(token) {
  const name = AGENT.external || AGENT.name
  let agent
  await waitFor(`agent ${name} (CONNECTED)`, async () => {
    const { json: agents } = await api('GET', '/agents', { token })
    agent = agents.find((a) => a.name === name)
    if (!agent && AGENT.external) fail(`no agent named "${name}"; agents: ${agents.map((a) => a.name).join(', ') || 'none'}`)
    return agent?.status === 'CONNECTED'
  }, 60)
  return agent
}

const modelHealthy = async () => {
  try {
    return (await fetch(`http://${PROBE}:${MODEL_PORT}/healthz`)).ok
  } catch {
    return false
  }
}

// The runbooks seed's stub, on its port. A stub already up there is reused,
// and `stop` leaves it.
async function ensureModelStub() {
  if (await modelHealthy()) return
  if (await portOpen(MODEL_PORT, PROBE)) fail(`port ${MODEL_PORT} is in use by another process; set SEED_MODEL_PORT`)
  const out = openSync(join(DIR, 'model-stub.log'), 'a')
  const child = spawn(process.execPath, [MODEL_STUB, String(MODEL_PORT), BIND], { detached: true, stdio: ['ignore', out, out] })
  child.unref()
  writeFileSync(join(DIR, 'model-stub.pid'), String(child.pid))
  await waitFor(`the stub model on port ${MODEL_PORT}`, modelHealthy, 10)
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

export function connectionBody(role, agentId, jiraTemplateId) {
  return {
    name: role.name,
    type: role.type,
    subtype: role.subtype,
    resource_name: role.resource,
    command: role.command ?? [],
    agent_id: agentId,
    secret: Object.fromEntries(Object.entries(role.secret ?? {}).map(([k, v]) => [`envvar:${k}`, b64(v)])),
    access_mode_runbooks: 'enabled',
    access_mode_exec: 'enabled',
    access_mode_connect: 'enabled',
    access_schema: role.schema ? 'enabled' : 'disabled',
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
    log(`Jira skipped: set ${JIRA_VARS.join(', ')} to tie seed-term-jira to an issue template`)
    return null
  }
  if (!JIRA_CMDB_VARS.every((k) => env[k])) log(`the Jira template has no CMDB field: set ${JIRA_CMDB_VARS.join(', ')}`)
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

async function setFlags(token) {
  await api('PUT', `/feature-flags/${AGENTS_FLAG}`, { token, body: { enabled: true } })
  const { json: flags } = await api('GET', '/feature-flags', { token })
  if (flags.some((f) => f.name === TERMINAL_FLAG)) {
    await api('PUT', `/feature-flags/${TERMINAL_FLAG}`, { token, body: { enabled: true } })
  } else {
    log(`${TERMINAL_FLAG} is not in this gateway's build: the CLJS terminal shows`)
  }
}

// One query per engine role: it proves the agent reaches the database with
// the role's credentials and CLI.
export async function execOn(token, connection, script, metadata) {
  const { res, json } = await api('POST', '/sessions', {
    token, body: { connection, script, ...(metadata && { metadata }) }, allow: [400, 403, 422, 500],
  })
  return { status: res.status, ...json }
}

async function checkEngines(token, names) {
  for (const name of names) {
    const e = ENGINES[name]
    const out = await execOn(token, e.role, e.query)
    if (out.exit_code !== 0 || !/Ana Silva/.test(out.output ?? '')) {
      fail(`${e.role} did not return the fixture rows (status ${out.status}, exit ${out.exit_code}):\n${out.output}`)
    }
  }
}

async function seed() {
  mkdirSync(DIR, { recursive: true })
  const names = engines()
  const arch = dockerUp()
  const token = await adminToken()
  for (const u of Object.values(SEED_USERS)) await upsertUser(token, u)
  await setFlags(token)

  checkRoom(names)
  ensureNetwork()
  for (const name of names) await ensureDatabase(name)
  await ensureAgent(token, arch)
  await ensureModelStub()
  for (const name of names) await loadFixture(name)
  const agent = await pickAgent(token)

  const jiraTemplateId = await seedJira(token)
  const all = roles(names, reach())
  for (const role of all) {
    await upsert(token, `/connections/${role.name}`, '/connections', connectionBody(role, agent.id, jiraTemplateId))
  }
  await upsert(token, `/access-requests/rules/${REVIEW_RULE}`, '/access-requests/rules', reviewRule())
  await api('POST', '/ai/session-analyzer/providers', {
    token,
    body: { provider: 'custom', api_url: `http://${MODEL_HOST}:${MODEL_PORT}/v1`, api_key: 'seed-stub', model: 'seed-stub' },
  })
  await upsert(token, `/ai/session-analyzer/rules/${ANALYZER_RULE}`, '/ai/session-analyzer/rules', analyzerRule())

  await checkEngines(token, names)
  for (const [key, u] of Object.entries(SEED_USERS)) {
    if (!await login(u.email, PASSWORD)) fail(`${key} ${u.email} does not log in with ${PASSWORD}; delete it and run again`)
  }
  log(`${all.length} roles on agent ${agent.name}; engines ${names.map((n) => `${n} 127.0.0.1:${hostPort(n)}`).join(', ')};` +
    ` stub model http://${MODEL_HOST}:${MODEL_PORT}/v1. Users: ${Object.values(SEED_USERS).map((u) => u.email).join(', ')}` +
    ` (password ${PASSWORD}). Open /client in the web app of ${API_URL}.`)
}

async function stop() {
  const pid = stubPid(join(DIR, 'model-stub.pid'))
  if (pid) process.kill(pid)
  rmSync(join(DIR, 'model-stub.pid'), { force: true })
  const containers = [AGENT.container, ...Object.values(ENGINES).map((e) => e.container)]
    .map((name) => ({ name, ...containerState(name) }))
    .filter((c) => c.state !== 'missing')
  for (const c of containers.filter((c) => !c.label)) log(`left ${c.name}: this seed did not start it`)
  const owned = containers.filter((c) => c.label).map((c) => c.name)
  if (owned.length) run('docker', ['rm', '-f', '-v', ...owned], { allowFail: true })
  const network = docker('network', 'inspect', '-f', '{{with index .Labels "hoop-seed"}}{{.}}{{end}}', NETWORK)
  if (network.status === 0 && network.stdout.trim() === 'terminal') run('docker', ['network', 'rm', NETWORK], { allowFail: true })
  else if (network.status === 0) log(`left network ${NETWORK}: this seed did not create it`)
  log('stopped the agent and database containers and the stub model it started; the gateway keeps running')
}

// The seeded objects through the API, without ids and times, for a diff.
async function snapshot() {
  const token = await login(SEED_USERS.admin.email, PASSWORD)
  if (!token) fail(`cannot log in as ${SEED_USERS.admin.email}; run the seed first`)
  const strip = (o, keys) => Object.fromEntries(Object.entries(o).filter(([k]) => !keys.includes(k)))
  const out = { users: [], connections: [], flags: {} }
  for (const u of Object.values(SEED_USERS)) {
    const { json } = await api('GET', `/users/${encodeURIComponent(u.email)}`, { token })
    out.users.push({ email: json.email, name: json.name, status: json.status, groups: [...json.groups].sort() })
  }
  for (const role of roles(engines(), reach())) {
    const { json } = await api('GET', `/connections/${role.name}`, { token })
    out.connections.push(strip(json, ['id', 'agent_id', 'status', 'secrets_updated_at', 'jira_issue_template_id',
      'effective_features', 'created_at', 'updated_at']))
  }
  out.review_rule = strip((await api('GET', `/access-requests/rules/${REVIEW_RULE}`, { token })).json,
    ['id', 'org_id', 'created_at', 'updated_at'])
  out.analyzer_rule = strip((await api('GET', `/ai/session-analyzer/rules/${ANALYZER_RULE}`, { token })).json,
    ['id', 'org_id', 'created_at', 'updated_at'])
  out.provider = strip((await api('GET', '/ai/session-analyzer/providers', { token })).json, ['id', 'created_at', 'updated_at'])
  const { json: flags } = await api('GET', '/feature-flags', { token })
  for (const f of flags.filter((f) => [AGENTS_FLAG, TERMINAL_FLAG].includes(f.name))) out.flags[f.name] = f.enabled
  process.stdout.write(`${JSON.stringify(out, null, 2)}\n`)
}

if (import.meta.url === pathToFileURL(process.argv[1]).href) {
  const command = process.argv[2] ?? 'seed'
  if (command === 'seed') await seed()
  else if (command === 'stop') await stop()
  else if (command === 'snapshot') await snapshot()
  else fail(`unknown command "${command}"; use seed, stop or snapshot`)
}
