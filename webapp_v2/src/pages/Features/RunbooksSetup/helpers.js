// Payload helpers for the Runbooks Setup page. Request bodies match the CLJS
// panels (webapp/src/webapp/features/runbooks/setup/).

export const SETUP_PATH = '/features/runbooks/setup'
export const NEW_RULE_PATH = '/features/runbooks/rules/new'
export const editRulePath = (id) => `/features/runbooks/rules/edit/${encodeURIComponent(id)}`

export const repoShortName = (repository) =>
  typeof repository === 'string' ? repository.split('/').filter(Boolean).pop() : undefined

let nextRowKey = 0
const rowKey = () => `repo-${(nextRowKey += 1)}`

export const emptyRepository = () => ({
  key: rowKey(),
  gitUrl: '',
  repositoryType: 'public',
  credentialType: 'http',
  httpUser: '',
  httpToken: '',
  sshKey: '',
  sshUser: '',
  sshKeyPassword: '',
  sshKnownHosts: '',
  gitHookTtl: undefined,
  saved: { gitUrl: '', gitPassword: '', sshKey: '', sshKeyPassword: '' },
})

// The gateway returns saved secrets in clear. They stay in `saved`, never in
// an input value, and go back to the gateway when their field is left empty.
export function apiRepoToForm(repo) {
  const hasSsh = Boolean(repo.ssh_key)
  const hasHttp = Boolean(repo.git_password || repo.git_user)
  return {
    ...emptyRepository(),
    gitUrl: repo.git_url ?? '',
    repositoryType: hasSsh || hasHttp ? 'private' : 'public',
    credentialType: hasSsh ? 'ssh' : 'http',
    httpUser: repo.git_user ?? '',
    sshUser: repo.ssh_user ?? '',
    sshKnownHosts: repo.ssh_known_hosts ?? '',
    gitHookTtl: repo.git_hook_ttl || undefined,
    saved: {
      gitUrl: repo.git_url ?? '',
      gitPassword: repo.git_password ?? '',
      sshKey: repo.ssh_key ?? '',
      sshKeyPassword: repo.ssh_keypass ?? '',
    },
  }
}

// The response holds the repositories in Go map order, which changes per call.
export const configurationToForm = (configuration) => {
  const repos = [...(configuration?.repositories ?? [])].sort((a, b) =>
    (a.repository ?? a.git_url ?? '').localeCompare(b.repository ?? b.git_url ?? ''),
  )
  return repos.length ? repos.map(apiRepoToForm) : [emptyRepository()]
}

const setIf = (target, key, value) => {
  if (value) target[key] = value
  return target
}

// A saved secret goes back only to the Git URL it was saved for.
export const keepsSavedSecrets = (row) => row.gitUrl === row.saved.gitUrl

export function needsSecretAgain(row) {
  if (row.repositoryType !== 'private' || keepsSavedSecrets(row)) return false
  return row.credentialType === 'ssh'
    ? Boolean(row.saved.sshKey && !row.sshKey)
    : Boolean(row.saved.gitPassword && !row.httpToken)
}

export function formRepoToApi(row) {
  const payload = { git_url: row.gitUrl }
  const saved = keepsSavedSecrets(row) ? row.saved : {}
  if (row.repositoryType === 'private' && row.credentialType === 'http') {
    setIf(payload, 'git_user', row.httpUser)
    setIf(payload, 'git_password', row.httpToken || saved.gitPassword)
  }
  if (row.repositoryType === 'private' && row.credentialType === 'ssh') {
    setIf(payload, 'ssh_key', row.sshKey || saved.sshKey)
    setIf(payload, 'ssh_user', row.sshUser)
    // A new key comes with its own password, or with none.
    setIf(payload, 'ssh_keypass', row.sshKeyPassword || (row.sshKey ? '' : saved.sshKeyPassword))
    setIf(payload, 'ssh_known_hosts', row.sshKnownHosts)
  }
  return setIf(payload, 'git_hook_ttl', row.gitHookTtl)
}

export const formToConfigurationPayload = (rows) => ({
  repositories: rows.map(formRepoToApi),
})

// The rows as the gateway now stores them, in the order the admin left them.
export const rowsAfterSave = (rows) =>
  rows.map((row) => ({ ...apiRepoToForm(formRepoToApi(row)), key: row.key }))

// A runbook option's value must be a string for MultiSelect.
export const runbookValue = ({ repository, name }) => JSON.stringify([repository, name])

export const runbookFromValue = (value) => {
  const [repository, name] = JSON.parse(value)
  return { name, repository }
}

// 'a/b/file.sql' -> ['a/', 'a/b/']
const folderPrefixes = (name) => {
  const parts = typeof name === 'string' ? name.split('/') : []
  return parts.slice(0, -1).map((_, i) => `${parts.slice(0, i + 1).join('/')}/`)
}

// Each folder of each file, then the file, as the CLJS rule form lists them.
// Two repositories with one short name show their full name instead.
export function runbookOptions(repositories = [], selected = []) {
  const allRepositories = new Set([
    ...repositories.map((repo) => repo.repository),
    ...selected.map((runbook) => runbook.repository),
  ])
  const shortNameCount = {}
  allRepositories.forEach((repository) => {
    const short = repoShortName(repository)
    shortNameCount[short] = (shortNameCount[short] ?? 0) + 1
  })
  const repoLabel = (repository) => {
    const short = repoShortName(repository)
    return shortNameCount[short] > 1 ? repository : short
  }

  const seen = new Set()
  const options = []
  const add = (repository, name) => {
    const value = runbookValue({ repository, name })
    if (seen.has(value)) return
    seen.add(value)
    options.push({ value, label: `@${repoLabel(repository)}/${name}` })
  }
  for (const repo of repositories) {
    for (const item of repo.items ?? []) {
      folderPrefixes(item.name).forEach((folder) => add(repo.repository, folder))
      add(repo.repository, item.name)
    }
  }
  // A saved runbook that left its repository still shows, so the admin can remove it.
  selected.forEach((runbook) => add(runbook.repository, runbook.name))
  return options
}

export const ruleToForm = (rule) => ({
  name: rule?.name ?? '',
  description: rule?.description ?? '',
  connections: rule?.connections ?? [],
  userGroups: rule?.user_groups ?? [],
  runbooks: (rule?.runbooks ?? []).map(runbookValue),
})

export function formToRulePayload(form, id) {
  const payload = {
    name: form.name,
    description: form.description,
    connections: form.connections,
    user_groups: form.userGroups,
    runbooks: form.runbooks.map(runbookFromValue),
  }
  return id ? { ...payload, id } : payload
}

// A rule with no Resource Role applies to all of them, as the gateway reads it.
export const rulesForConnection = (rules, connectionName) =>
  connectionName
    ? rules.filter((rule) => !rule.connections?.length || rule.connections.includes(connectionName))
    : rules
