// What the runbooks seed writes: users, roles, two runbook repositories, the
// runbook rules, an access request rule, an AI session analyzer rule on a stub
// model, and an optional Jira issue template.
import { readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

export const PASSWORD = 'hoop-seed-1234'
export const AGENTS_FLAG = 'experimental.agents'
export const RUNNER_FLAG = 'experimental.new_runbooks_runner'
export const OPERATORS_GROUP = 'seed-rb-operators'
export const REPOS_DIR = fileURLToPath(new URL('./repos', import.meta.url))

// adminGroup and auditorGroup are the gateway's ADMIN_USERNAME and AUDITOR_USERNAME.
export function users({ adminGroup = 'admin', auditorGroup = 'auditor' } = {}) {
  return {
    admin: { email: 'admin@seed.example.com', name: 'Seed Admin', groups: [adminGroup] },
    member: { email: 'member@seed.example.com', name: 'Seed Member', groups: [OPERATORS_GROUP] },
    auditor: { email: 'auditor@seed.example.com', name: 'Seed Auditor', groups: [auditorGroup] },
  }
}

export const REPOS = ['seed-runbooks-ops', 'seed-runbooks-data']

// The files of a repository directory, as repository paths.
export function repoFiles(repo) {
  const root = join(REPOS_DIR, repo)
  const walk = (dir) => readdirSync(dir).sort().flatMap((name) => {
    const path = join(dir, name)
    return statSync(path).isDirectory() ? walk(path) : [relative(root, path)]
  })
  return walk(root)
}

export const BROKEN = { repo: 'seed-runbooks-ops', file: 'ops/broken/unclosed-action.runbook.sh' }

// git_url as the gateway reaches the daemon; the gateway keys a repository by
// host and path (common/runbooks Config.GetNormalizedGitURL).
export const gitUrl = (host, port, repo) => `git://${host}:${port}/${repo}.git`
export const repoKey = (host, repo) => `${host}/${repo}`

const SHELL = { type: 'custom', subtype: '', command: ['bash'], resource: 'seed-rb-shell' }
const ON = { runbooks: 'enabled', exec: 'enabled', connect: 'enabled' }

export const APPROVAL_RULE = 'seed-rb-approval'
export const ANALYZER_RULE = 'seed-rb-analyzer'

// pg: { host, port, user, password, db } as the agent reaches the database.
export function roles(pg) {
  return [
    { name: 'seed-rb-shell-a', ...SHELL, access: ON, what: 'Plain bash. Parallel Mode.' },
    { name: 'seed-rb-shell-b', ...SHELL, access: ON, what: 'Plain bash. Parallel Mode.' },
    { name: 'seed-rb-shell-c', ...SHELL, access: ON, what: 'Plain bash. Parallel Mode.' },
    {
      name: 'seed-rb-postgres', type: 'database', subtype: 'postgres', resource: 'seed-rb-postgres', access: ON,
      secret: { HOST: pg.host, PORT: String(pg.port), USER: pg.user, PASS: pg.password, DB: pg.db },
      what: 'Postgres: SQL runbooks, tabular output.',
    },
    {
      name: 'seed-rb-metadata', ...SHELL, access: ON, mandatoryMetadata: ['ticket_id', 'reason'],
      what: 'Requires metadata ticket_id and reason. Parallel Mode pre-fails it.',
    },
    { name: 'seed-rb-approval', ...SHELL, access: ON, what: `Access request rule ${APPROVAL_RULE}: every run needs a review.` },
    {
      name: 'seed-rb-analyzer', ...SHELL, access: ON,
      what: `AI session analyzer rule ${ANALYZER_RULE} on the stub model: low runs, medium needs a review, high is blocked.`,
    },
    { name: 'seed-rb-jira', ...SHELL, access: ON, jira: true, what: 'Jira issue template when JIRA_* is set; else plain.' },
    {
      name: 'seed-rb-runbooks-off', ...SHELL, access: { ...ON, runbooks: 'disabled' },
      what: 'Runbooks disabled: the runner hides it.',
    },
    {
      name: 'seed-rb-tcp', type: 'application', subtype: 'tcp', resource: 'seed-rb-tcp', access: ON,
      secret: { HOST: '127.0.0.1', PORT: '9' }, what: 'TCP with runbooks enabled: the runner hides the subtype.',
    },
  ]
}

export const PLAIN_ROLES = ['seed-rb-shell-a', 'seed-rb-shell-b', 'seed-rb-shell-c']

export const accessRequestRule = () => ({
  name: APPROVAL_RULE,
  description: 'Every runbook on seed-rb-approval needs one approval from admin.',
  access_type: 'command',
  connection_names: ['seed-rb-approval'],
  attributes: [],
  approval_required_groups: [],
  all_groups_must_approve: false,
  reviewers_groups: ['admin'],
  force_approval_groups: ['admin'],
  min_approvals: 1,
})

export const analyzerRule = () => ({
  name: ANALYZER_RULE,
  description: 'Stub model: low runs, medium needs a review, high is blocked.',
  connection_names: ['seed-rb-analyzer'],
  risk_evaluation: {
    low_risk: { action: 'allow_execution' },
    medium_risk: { action: 'require_access_request', access_request_rule_name: APPROVAL_RULE },
    high_risk: { action: 'block_execution' },
  },
  agentic: false,
})

// What a member of OPERATORS_GROUP may run. Admins run everything; a user
// in no rule runs nothing once a rule exists.
export function runbookRules(host) {
  const ops = repoKey(host, 'seed-runbooks-ops')
  const data = repoKey(host, 'seed-runbooks-data')
  return [
    {
      name: 'seed-rb-operators-ops',
      description: 'Operators run hello, ops/ and ai/ of seed-runbooks-ops on the shell roles.',
      user_groups: [OPERATORS_GROUP],
      connections: [...PLAIN_ROLES, 'seed-rb-metadata', 'seed-rb-approval', 'seed-rb-analyzer', 'seed-rb-jira'],
      runbooks: [
        { repository: ops, name: 'hello.runbook.sh' },
        { repository: ops, name: 'ops/' },
        { repository: ops, name: 'ai/' },
      ],
    },
    {
      name: 'seed-rb-operators-sql',
      description: 'Operators run sql/customers/ of seed-runbooks-data on seed-rb-postgres; not sql/reports/.',
      user_groups: [OPERATORS_GROUP],
      connections: ['seed-rb-postgres'],
      runbooks: [{ repository: data, name: 'sql/customers/' }],
    },
  ]
}

// Jira, only with every variable set.
export const JIRA_VARS = ['JIRA_URL', 'JIRA_USER', 'JIRA_API_TOKEN', 'JIRA_PROJECT_KEY', 'JIRA_REQUEST_TYPE_ID']
export const JIRA_TEMPLATE = 'seed-rb-jira'

export function jiraTemplate(env) {
  return {
    name: JIRA_TEMPLATE,
    description: 'Runbooks on seed-rb-jira open an issue.',
    project_key: env.JIRA_PROJECT_KEY,
    request_type_id: env.JIRA_REQUEST_TYPE_ID,
    issue_transition_name_on_close: 'done',
    mapping_types: { items: [] },
    prompt_types: {
      items: [{ description: 'Why you run it', jira_field: 'summary', field_type: 'text', label: 'Summary', required: true }],
    },
    cmdb_types: { items: [] },
  }
}
