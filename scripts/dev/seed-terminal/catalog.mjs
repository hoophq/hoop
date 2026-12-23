// What the terminal seed writes: five database containers with fixtures, the
// roles on them, plain roles for Parallel Mode, a role with required
// metadata, an access request rule, an AI session analyzer rule on the stub
// model, an optional Jira issue template, and three users.
import { fileURLToPath } from 'node:url'
import { AGENTS_FLAG, PASSWORD } from '../seed-runbooks/catalog.mjs'

export { AGENTS_FLAG, PASSWORD }
export const TERMINAL_FLAG = 'experimental.new_web_terminal'
export const REQUESTERS_GROUP = 'seed-term-requesters'
export const APPROVERS_GROUP = 'seed-term-approvers'
export const REVIEW_RULE = 'seed-term-review'
export const ANALYZER_RULE = 'seed-term-analyzer'
export const FIXTURES_DIR = fileURLToPath(new URL('./fixtures', import.meta.url))

// adminGroup is the gateway's ADMIN_USERNAME. The admin is the runbooks
// seed's admin, so both seeds run on one stack.
export function users({ adminGroup = 'admin' } = {}) {
  return {
    admin: { email: 'admin@seed.example.com', name: 'Seed Admin', groups: [adminGroup] },
    requester: { email: 'requester@seed.example.com', name: 'Seed Requester', groups: [REQUESTERS_GROUP] },
    approver: { email: 'approver@seed.example.com', name: 'Seed Approver', groups: [APPROVERS_GROUP] },
  }
}

// One container per engine. port is the port in the container; hostPort the
// default port on 127.0.0.1. secret(host, port) is the role's credentials as
// the agent reaches the database.
export const ENGINES = {
  postgres: {
    container: 'hoop-seed-terminal-postgres',
    image: 'postgres:17-alpine',
    port: 5432,
    hostPort: 25501,
    memory: '256m',
    needs: { memMB: 48, imageGB: 0.3 },
    env: { POSTGRES_USER: 'seed', POSTGRES_PASSWORD: 'seed-pass', POSTGRES_DB: 'shop' },
    fixture: 'postgres.sql',
    role: 'seed-term-postgres',
    subtype: 'postgres',
    secret: (host, port) => ({ HOST: host, PORT: String(port), USER: 'seed', PASS: 'seed-pass', DB: 'shop', SSLMODE: 'disable' }),
    query: 'SELECT id, name, country, active FROM customers ORDER BY id LIMIT 3;',
    tables: { database: 'shop', table: 'customers', schema: 'public' },
  },
  mysql: {
    container: 'hoop-seed-terminal-mysql',
    image: 'mysql:8.4',
    port: 3306,
    hostPort: 25502,
    memory: '512m',
    needs: { memMB: 160, imageGB: 0.8 },
    env: { MYSQL_ROOT_PASSWORD: 'seed-root-pass', MYSQL_USER: 'seed', MYSQL_PASSWORD: 'seed-pass', MYSQL_DATABASE: 'shop' },
    // Small buffers: the Docker Desktop VM is shared.
    args: ['--performance-schema=OFF', '--innodb-buffer-pool-size=32M', '--innodb-redo-log-capacity=8M',
      '--innodb-log-buffer-size=1M', '--table-open-cache=128', '--skip-name-resolve'],
    fixture: 'mysql.sql',
    role: 'seed-term-mysql',
    subtype: 'mysql',
    secret: (host, port) => ({ HOST: host, PORT: String(port), USER: 'seed', PASS: 'seed-pass', DB: 'shop' }),
    query: 'SELECT id, name, country, active FROM customers ORDER BY id LIMIT 3;',
    tables: { database: 'shop', table: 'customers' },
  },
  mssql: {
    container: 'hoop-seed-terminal-mssql',
    // No arm64 build: it runs under Rosetta on Apple Silicon.
    image: 'mcr.microsoft.com/mssql/server:2022-latest',
    platform: 'linux/amd64',
    port: 1433,
    hostPort: 25503,
    // SQL Server refuses to start under a 2 GB limit; MSSQL_MEMORY_LIMIT_MB
    // caps what it takes.
    memory: '2g',
    needs: { memMB: 900, imageGB: 1.7 },
    env: { ACCEPT_EULA: 'Y', MSSQL_SA_PASSWORD: 'Seed-Pass-1234', MSSQL_PID: 'Developer', MSSQL_MEMORY_LIMIT_MB: '512' },
    fixture: 'mssql.sql',
    role: 'seed-term-mssql',
    subtype: 'mssql',
    secret: (host, port) => ({ HOST: host, PORT: String(port), USER: 'seed', PASS: 'Seed-Pass-1234', DB: 'shop' }),
    query: 'SELECT TOP 3 id, name, country, active FROM customers ORDER BY id;',
    tables: { database: 'shop', table: 'customers', schema: 'dbo' },
  },
  mongodb: {
    container: 'hoop-seed-terminal-mongodb',
    image: 'mongo:7.0',
    port: 27017,
    hostPort: 25504,
    memory: '512m',
    needs: { memMB: 180, imageGB: 0.9 },
    env: { MONGO_INITDB_ROOT_USERNAME: 'seed', MONGO_INITDB_ROOT_PASSWORD: 'seed-pass' },
    args: ['--wiredTigerCacheSizeGB', '0.25'],
    fixture: 'mongodb.js',
    role: 'seed-term-mongodb',
    subtype: 'mongodb',
    secret: (host, port) => ({ CONNECTION_STRING: `mongodb://seed:seed-pass@${host}:${port}/shop?authSource=admin` }),
    query: 'db.customers.find({}, { _id: 0, name: 1, country: 1 }).sort({ name: 1 }).limit(3).toArray()',
    tables: { database: 'shop', table: 'customers' },
  },
  oracle: {
    container: 'hoop-seed-terminal-oracle',
    image: 'gvenzl/oracle-free:23-slim-faststart',
    port: 1521,
    hostPort: 25505,
    memory: '2g',
    needs: { memMB: 1500, imageGB: 4.9 },
    env: { ORACLE_PASSWORD: 'seed-pass', APP_USER: 'seed', APP_USER_PASSWORD: 'seed-pass' },
    fixture: 'oracle.sql',
    role: 'seed-term-oracle',
    subtype: 'oracledb',
    secret: (host, port) => ({ HOST: host, PORT: String(port), USER: 'seed', PASS: 'seed-pass', SID: 'FREEPDB1' }),
    query: 'SELECT id, name, country FROM customers WHERE id <= 3 ORDER BY id;',
    tables: { table: 'CUSTOMERS', schema: 'SEED' },
  },
}

export const ENGINE_NAMES = Object.keys(ENGINES)

export const AGENT_NEEDS = { memMB: 160, imageGB: 3.6 }

// starts: [{ what, memMB, imageGB, local }]; free: { memMB, diskGB } of the
// Docker VM. A pulled image needs its size on disk, plus 1 GB to spare; the
// containers need their memory, plus 256 MB. Returns why it does not fit.
export function roomShortfall(starts, free) {
  const memMB = starts.reduce((n, s) => n + s.memMB, 0) + 256
  const diskGB = starts.reduce((n, s) => n + (s.local ? 0 : s.imageGB), 0) + 1
  const short = []
  if (free.memMB < memMB) short.push(`${memMB} MB of memory, the VM has ${free.memMB} MB available`)
  if (free.diskGB < diskGB) short.push(`${diskGB.toFixed(1)} GB of disk, the VM has ${free.diskGB.toFixed(1)} GB free`)
  return short.length ? `starting ${starts.map((s) => s.what).join(', ')} needs ${short.join(', and ')}` : null
}

// SEED_ENGINES: a comma list of ENGINE_NAMES; empty means all.
export function parseEngines(value) {
  const names = (value ?? '').split(',').map((s) => s.trim()).filter(Boolean)
  if (!names.length) return [...ENGINE_NAMES]
  const unknown = names.filter((n) => !ENGINES[n])
  if (unknown.length) throw new Error(`unknown engine ${unknown.join(', ')} in SEED_ENGINES; use ${ENGINE_NAMES.join(', ')}`)
  return ENGINE_NAMES.filter((n) => names.includes(n))
}

const SHELL = { type: 'custom', subtype: '', command: ['bash'], resource: 'seed-term-shell' }

export const PLAIN_ROLES = ['seed-term-shell-a', 'seed-term-shell-b', 'seed-term-shell-c']

// host(engine) and port(engine) say where the agent reaches each database.
export function roles(engines, { host, port }) {
  return [
    ...engines.map((name) => {
      const e = ENGINES[name]
      return {
        name: e.role, type: 'database', subtype: e.subtype, resource: e.role, command: [],
        secret: e.secret(host(name), port(name)), schema: true,
        what: `${name} in container ${e.container}.`,
      }
    }),
    ...PLAIN_ROLES.map((name) => ({ name, ...SHELL, what: 'Plain bash. Parallel Mode.' })),
    {
      name: 'seed-term-metadata', ...SHELL, mandatoryMetadata: ['ticket_id', 'reason'],
      what: 'Requires metadata ticket_id and reason.',
    },
    { name: 'seed-term-review', ...SHELL, what: `Access request rule ${REVIEW_RULE}: one approval from ${APPROVERS_GROUP}.` },
    { name: 'seed-term-analyzer', ...SHELL, what: `AI session analyzer rule ${ANALYZER_RULE} on the stub model.` },
    { name: 'seed-term-jira', ...SHELL, jira: true, what: 'Jira issue template when JIRA_* is set; else plain.' },
  ]
}

export const reviewRule = () => ({
  name: REVIEW_RULE,
  description: `Every run on seed-term-review needs one approval from ${APPROVERS_GROUP}.`,
  access_type: 'command',
  connection_names: ['seed-term-review'],
  attributes: [],
  approval_required_groups: [],
  all_groups_must_approve: false,
  reviewers_groups: [APPROVERS_GROUP],
  force_approval_groups: [],
  min_approvals: 1,
})

export const analyzerRule = () => ({
  name: ANALYZER_RULE,
  description: 'Stub model: low runs, medium needs a review, high is blocked.',
  connection_names: ['seed-term-analyzer'],
  risk_evaluation: {
    low_risk: { action: 'allow_execution' },
    medium_risk: { action: 'require_access_request', access_request_rule_name: REVIEW_RULE },
    high_risk: { action: 'block_execution' },
  },
  agentic: false,
})

// Jira, only with every variable set. The CMDB field also needs
// JIRA_CMDB_FIELD and JIRA_CMDB_OBJECT_TYPE: they name a custom field and an
// Assets object type of that Jira.
export const JIRA_VARS = ['JIRA_URL', 'JIRA_USER', 'JIRA_API_TOKEN', 'JIRA_PROJECT_KEY', 'JIRA_REQUEST_TYPE_ID']
export const JIRA_CMDB_VARS = ['JIRA_CMDB_FIELD', 'JIRA_CMDB_OBJECT_TYPE']
export const JIRA_TEMPLATE = 'seed-term-jira'

export function jiraTemplate(env) {
  const cmdb = JIRA_CMDB_VARS.every((k) => env[k])
  return {
    name: JIRA_TEMPLATE,
    description: 'Runs on seed-term-jira open an issue.',
    project_key: env.JIRA_PROJECT_KEY,
    request_type_id: env.JIRA_REQUEST_TYPE_ID,
    issue_transition_name_on_close: 'done',
    mapping_types: { items: [] },
    prompt_types: {
      items: [
        { description: 'Why you run it', jira_field: 'summary', field_type: 'text', label: 'Summary', required: true },
        {
          description: 'Goes to the issue description', jira_field: 'description', field_type: 'select',
          label: 'Environment', required: false, field_options: ['staging', 'production'],
        },
      ],
    },
    cmdb_types: {
      items: cmdb
        ? [{
          description: 'Service', jira_field: env.JIRA_CMDB_FIELD, jira_object_type: env.JIRA_CMDB_OBJECT_TYPE,
          required: true, value: 'seed-term-jira',
        }]
        : [],
    },
  }
}
