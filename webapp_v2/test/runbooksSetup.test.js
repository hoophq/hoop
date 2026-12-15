import { beforeEach, describe, expect, it, vi } from 'vitest'

const runbooksService = {
  list: vi.fn(),
  getConfiguration: vi.fn(),
  updateConfiguration: vi.fn(),
  listRules: vi.fn(),
  getRule: vi.fn(),
}
vi.mock('@/services/runbooks', () => ({ runbooksService }))
vi.mock('@/services/userGroups', () => ({ userGroupsService: { list: vi.fn() } }))
const authListeners = []
vi.mock('@/stores/useAuthStore', () => ({
  useAuthStore: { subscribe: (listener) => authListeners.push(listener) },
}))

const {
  apiRepoToForm,
  configurationToForm,
  emptyRepository,
  formRepoToApi,
  formToConfigurationPayload,
  formToRulePayload,
  needsSecretAgain,
  rowsAfterSave,
  ruleToForm,
  rulesForConnection,
  runbookOptions,
  runbookValue,
} = await import('@/pages/Features/RunbooksSetup/helpers')
const { useRunbooksSetupStore } = await import('@/pages/Features/RunbooksSetup/store')

const row = (patch) => ({ ...emptyRepository(), ...patch })

describe('configuration payload (PUT /runbooks/configurations)', () => {
  it('sends only git_url for a public repository', () => {
    const payload = formToConfigurationPayload([
      row({ gitUrl: 'https://github.com/acme/runbooks', httpUser: 'left', sshKey: 'left' }),
    ])
    expect(payload).toEqual({ repositories: [{ git_url: 'https://github.com/acme/runbooks' }] })
  })

  it('sends the user and token of a private HTTP repository', () => {
    expect(
      formRepoToApi(
        row({
          gitUrl: 'https://github.com/acme/private',
          repositoryType: 'private',
          credentialType: 'http',
          httpUser: 'oauth2',
          httpToken: 'ghp_new',
          sshKey: 'ignored',
        }),
      ),
    ).toEqual({ git_url: 'https://github.com/acme/private', git_user: 'oauth2', git_password: 'ghp_new' })
  })

  it('leaves empty HTTP fields out, as CLJS does', () => {
    expect(
      formRepoToApi(row({ gitUrl: 'u', repositoryType: 'private', credentialType: 'http' })),
    ).toEqual({ git_url: 'u' })
  })

  it('sends the SSH fields of a private SSH repository', () => {
    expect(
      formRepoToApi(
        row({
          gitUrl: 'git@github.com:acme/ops.git',
          repositoryType: 'private',
          credentialType: 'ssh',
          sshKey: 'KEY',
          sshUser: 'git',
          sshKeyPassword: 'pass',
          sshKnownHosts: 'github.com ssh-ed25519 AAAA',
          httpToken: 'ignored',
          gitHookTtl: 600,
        }),
      ),
    ).toEqual({
      git_url: 'git@github.com:acme/ops.git',
      ssh_key: 'KEY',
      ssh_user: 'git',
      ssh_keypass: 'pass',
      ssh_known_hosts: 'github.com ssh-ed25519 AAAA',
      git_hook_ttl: 600,
    })
  })

  it('keeps git_hook_ttl on every repository type', () => {
    expect(formRepoToApi(row({ gitUrl: 'u', gitHookTtl: 300 }))).toEqual({ git_url: 'u', git_hook_ttl: 300 })
  })
})

describe('saved secrets', () => {
  const httpRepo = {
    repository: 'github.com/acme/private',
    git_url: 'https://github.com/acme/private',
    git_user: 'oauth2',
    git_password: 'ghp_saved',
  }
  const sshRepo = {
    repository: 'github.com/acme/ops',
    git_url: 'git@github.com:acme/ops.git',
    ssh_key: 'SAVED KEY',
    ssh_keypass: 'saved pass',
    ssh_user: 'git',
    ssh_known_hosts: 'hosts',
    git_hook_ttl: 600,
  }

  it('never puts a saved secret in an input value', () => {
    const http = apiRepoToForm(httpRepo)
    expect(http).toMatchObject({ repositoryType: 'private', credentialType: 'http', httpUser: 'oauth2', httpToken: '' })
    const ssh = apiRepoToForm(sshRepo)
    expect(ssh).toMatchObject({ repositoryType: 'private', credentialType: 'ssh', sshKey: '', sshKeyPassword: '' })
    expect(ssh).toMatchObject({ sshUser: 'git', sshKnownHosts: 'hosts', gitHookTtl: 600 })
  })

  it('sends the saved secret back when its field stays empty', () => {
    expect(formRepoToApi(apiRepoToForm(httpRepo))).toEqual({
      git_url: 'https://github.com/acme/private',
      git_user: 'oauth2',
      git_password: 'ghp_saved',
    })
    expect(formRepoToApi(apiRepoToForm(sshRepo))).toEqual({
      git_url: 'git@github.com:acme/ops.git',
      ssh_key: 'SAVED KEY',
      ssh_user: 'git',
      ssh_keypass: 'saved pass',
      ssh_known_hosts: 'hosts',
      git_hook_ttl: 600,
    })
  })

  it('sends a typed secret in place of the saved one', () => {
    const form = { ...apiRepoToForm(httpRepo), httpToken: 'ghp_new' }
    expect(formRepoToApi(form).git_password).toBe('ghp_new')
  })

  it('never sends a saved secret to a changed Git URL', () => {
    const http = { ...apiRepoToForm(httpRepo), gitUrl: 'https://other.example/acme/private' }
    expect(formRepoToApi(http)).toEqual({ git_url: http.gitUrl, git_user: 'oauth2' })
    expect(needsSecretAgain(http)).toBe(true)
    expect(needsSecretAgain({ ...http, httpToken: 'ghp_new' })).toBe(false)

    const ssh = { ...apiRepoToForm(sshRepo), gitUrl: 'git@other.example:acme/ops.git' }
    expect(formRepoToApi(ssh)).not.toHaveProperty('ssh_key')
    expect(formRepoToApi(ssh)).not.toHaveProperty('ssh_keypass')
    expect(needsSecretAgain(ssh)).toBe(true)
    expect(needsSecretAgain(apiRepoToForm(sshRepo))).toBe(false)
  })

  it('sends a new SSH key without the saved key password', () => {
    const form = { ...apiRepoToForm(sshRepo), sshKey: 'NEW KEY' }
    expect(formRepoToApi(form)).toMatchObject({ ssh_key: 'NEW KEY' })
    expect(formRepoToApi(form)).not.toHaveProperty('ssh_keypass')
    expect(formRepoToApi({ ...form, sshKeyPassword: 'new pass' }).ssh_keypass).toBe('new pass')
  })

  it('drops the secrets when the repository turns public', () => {
    const form = { ...apiRepoToForm(sshRepo), repositoryType: 'public' }
    expect(formRepoToApi(form)).toEqual({ git_url: 'git@github.com:acme/ops.git', git_hook_ttl: 600 })
  })

  it('reads a public repository and an empty configuration', () => {
    expect(apiRepoToForm({ git_url: 'https://github.com/acme/runbooks' })).toMatchObject({
      repositoryType: 'public',
      credentialType: 'http',
    })
    const rows = configurationToForm(null)
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ gitUrl: '', repositoryType: 'public' })
  })

  it('keeps the row order after a save and clears the typed secret', () => {
    const rows = [
      row({ gitUrl: 'https://github.com/zeta/runbooks' }),
      row({ gitUrl: 'https://github.com/acme/private', repositoryType: 'private', httpToken: 'ghp_new' }),
    ]
    const after = rowsAfterSave(rows)
    expect(after.map((r) => r.gitUrl)).toEqual(rows.map((r) => r.gitUrl))
    expect(after.map((r) => r.key)).toEqual(rows.map((r) => r.key))
    expect(after[1]).toMatchObject({ repositoryType: 'private', httpToken: '', saved: { gitPassword: 'ghp_new' } })
  })

  it('orders the repositories by name, since the gateway returns map order', () => {
    const rows = configurationToForm({ repositories: [sshRepo, httpRepo] })
    expect(rows.map((r) => r.gitUrl)).toEqual([sshRepo.git_url, httpRepo.git_url])
    const reversed = configurationToForm({ repositories: [httpRepo, sshRepo] })
    expect(reversed.map((r) => r.gitUrl)).toEqual([sshRepo.git_url, httpRepo.git_url])
  })
})

describe('rule payload (POST and PUT /runbooks/rules)', () => {
  const rule = {
    id: 'r-1',
    org_id: 'o-1',
    name: 'operations-global',
    description: 'ops',
    connections: ['pg-prod'],
    user_groups: ['sre'],
    runbooks: [
      { repository: 'github.com/acme/runbooks', name: 'ops/' },
      { repository: 'github.com/acme/runbooks', name: 'ops/restart.runbook.sh' },
    ],
  }

  it('round-trips a rule to the CLJS update body', () => {
    expect(formToRulePayload(ruleToForm(rule), 'r-1')).toEqual({
      id: 'r-1',
      name: 'operations-global',
      description: 'ops',
      connections: ['pg-prod'],
      user_groups: ['sre'],
      runbooks: [
        { name: 'ops/', repository: 'github.com/acme/runbooks' },
        { name: 'ops/restart.runbook.sh', repository: 'github.com/acme/runbooks' },
      ],
    })
  })

  it('sends empty arrays, never null, on create', () => {
    const form = { ...ruleToForm(null), name: 'new-rule' }
    expect(formToRulePayload(form)).toEqual({
      name: 'new-rule',
      description: '',
      connections: [],
      user_groups: [],
      runbooks: [],
    })
  })
})

describe('runbook options', () => {
  const repositories = [
    {
      repository: 'github.com/acme/runbooks',
      items: [{ name: 'pg/queries/list.runbook.sql' }, { name: 'pg/vacuum.runbook.sql' }, { name: 'top.runbook.sh' }],
    },
    { repository: 'gitlab.com/other/runbooks', items: [{ name: 'pg/x.runbook.sql' }] },
  ]

  it('lists each folder once, then the file, with the short repository name', () => {
    const options = runbookOptions([repositories[0]])
    expect(options.map((o) => o.label)).toEqual([
      '@runbooks/pg/',
      '@runbooks/pg/queries/',
      '@runbooks/pg/queries/list.runbook.sql',
      '@runbooks/pg/vacuum.runbook.sql',
      '@runbooks/top.runbook.sh',
    ])
  })

  it('keeps two repositories with the same short name apart', () => {
    const options = runbookOptions(repositories)
    expect(options.map((o) => o.label)).toContain('@github.com/acme/runbooks/pg/')
    expect(options.map((o) => o.label)).toContain('@gitlab.com/other/runbooks/pg/')
    const values = options.map((o) => o.value)
    expect(values).toContain(runbookValue({ repository: 'github.com/acme/runbooks', name: 'pg/' }))
    expect(values).toContain(runbookValue({ repository: 'gitlab.com/other/runbooks', name: 'pg/' }))
  })

  it('keeps a saved runbook that is no longer in the repository', () => {
    const gone = { repository: 'github.com/acme/runbooks', name: 'removed.runbook.sh' }
    const options = runbookOptions([repositories[0]], [gone])
    expect(options.at(-1)).toEqual({ value: runbookValue(gone), label: '@runbooks/removed.runbook.sh' })
  })
})

describe('rules filter', () => {
  it('matches the Resource Role by name, and keeps rules for every role', () => {
    const rules = [
      { id: '1', connections: ['pg-prod'] },
      { id: '2', connections: ['mysql'] },
      { id: '3' },
      { id: '4', connections: [] },
    ]
    expect(rulesForConnection(rules, 'pg-prod').map((r) => r.id)).toEqual(['1', '3', '4'])
    expect(rulesForConnection(rules, null)).toHaveLength(4)
  })
})

describe('store', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useRunbooksSetupStore.getState().reset()
  })

  it('reads a 404 configuration as no configuration', async () => {
    runbooksService.getConfiguration.mockRejectedValue({ response: { status: 404 } })
    await useRunbooksSetupStore.getState().fetchConfiguration()
    expect(useRunbooksSetupStore.getState()).toMatchObject({
      configuration: null,
      configurationStatus: 'success',
    })
  })

  it('reports any other configuration error', async () => {
    runbooksService.getConfiguration.mockRejectedValue({ response: { status: 500 } })
    await useRunbooksSetupStore.getState().fetchConfiguration()
    expect(useRunbooksSetupStore.getState().configurationStatus).toBe('error')
  })

  it('reads a 404 Runbooks list as an empty picker', async () => {
    runbooksService.list.mockRejectedValue({ response: { status: 404 } })
    await useRunbooksSetupStore.getState().fetchRunbooks()
    expect(useRunbooksSetupStore.getState()).toMatchObject({
      runbookRepositories: [],
      runbooksStatus: 'success',
    })
  })

  it('keeps the saved configuration from the PUT answer', async () => {
    const saved = { repositories: [{ repository: 'github.com/acme/runbooks', git_url: 'u' }] }
    runbooksService.updateConfiguration.mockResolvedValue({ data: saved })
    const result = await useRunbooksSetupStore.getState().saveConfiguration({ repositories: [{ git_url: 'u' }] })
    expect(runbooksService.updateConfiguration).toHaveBeenCalledWith({ repositories: [{ git_url: 'u' }] })
    expect(result).toEqual({ ok: true, configuration: saved })
    expect(useRunbooksSetupStore.getState().configuration).toBe(saved)
  })

  it('drops the configuration, and its secrets, on logout', () => {
    useRunbooksSetupStore.setState({ configuration: { repositories: [{ git_password: 'x' }] } })
    authListeners.forEach((listener) => listener({ isAuthenticated: false }, { isAuthenticated: true }))
    expect(useRunbooksSetupStore.getState().configuration).toBeNull()
  })

  it('drops a configuration that answers after the logout', async () => {
    let answer
    runbooksService.getConfiguration.mockReturnValue(new Promise((resolve) => (answer = resolve)))
    const pending = useRunbooksSetupStore.getState().fetchConfiguration()
    authListeners.forEach((listener) => listener({ isAuthenticated: false }, { isAuthenticated: true }))
    answer({ data: { repositories: [{ git_password: 'x' }] } })
    await pending
    expect(useRunbooksSetupStore.getState()).toMatchObject({ configuration: null, configurationStatus: 'idle' })
  })

  it('keeps the rule the form asked for last', async () => {
    const answers = {}
    runbooksService.getRule.mockImplementation((id) => new Promise((resolve) => (answers[id] = resolve)))
    const { fetchRule, clearActive } = useRunbooksSetupStore.getState()
    const first = fetchRule('a')
    clearActive()
    const second = fetchRule('b')
    answers.a({ data: { id: 'a' } })
    await first
    expect(useRunbooksSetupStore.getState()).toMatchObject({ active: null, activeStatus: 'loading' })
    answers.b({ data: { id: 'b' } })
    await second
    expect(useRunbooksSetupStore.getState()).toMatchObject({ active: { id: 'b' }, activeStatus: 'success' })
  })

  it('reads the configuration only after a pending save answers', async () => {
    const after = { repositories: [{ git_url: 'new' }] }
    let answerPut
    runbooksService.updateConfiguration.mockReturnValue(new Promise((resolve) => (answerPut = resolve)))
    runbooksService.getConfiguration.mockResolvedValue({ data: after })
    const { saveConfiguration, fetchConfiguration } = useRunbooksSetupStore.getState()
    const save = saveConfiguration(after)
    const reopen = fetchConfiguration()
    await Promise.resolve()
    expect(runbooksService.getConfiguration).not.toHaveBeenCalled()
    expect(useRunbooksSetupStore.getState().configurationStatus).toBe('loading')
    answerPut({ data: after })
    await Promise.all([save, reopen])
    expect(runbooksService.getConfiguration).toHaveBeenCalledTimes(1)
    expect(useRunbooksSetupStore.getState()).toMatchObject({ configuration: after, configurationStatus: 'success' })
  })

  it('drops a configuration read that started before a save answered', async () => {
    const saved = { repositories: [{ git_url: 'new' }] }
    let answerGet
    runbooksService.getConfiguration.mockReturnValue(new Promise((resolve) => (answerGet = resolve)))
    runbooksService.updateConfiguration.mockResolvedValue({ data: saved })
    const { saveConfiguration, fetchConfiguration } = useRunbooksSetupStore.getState()
    const read = fetchConfiguration()
    await saveConfiguration(saved)
    answerGet({ data: { repositories: [{ git_url: 'old' }] } })
    await read
    expect(useRunbooksSetupStore.getState()).toMatchObject({ configuration: saved, configurationStatus: 'success' })
  })
})
