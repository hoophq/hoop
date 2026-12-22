import { beforeEach, describe, expect, it, vi } from 'vitest'

const storage = new Map()
vi.stubGlobal('localStorage', {
  getItem: (k) => (storage.has(k) ? storage.get(k) : null),
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
})
vi.stubGlobal('window', new EventTarget())

const api = { get: vi.fn(), post: vi.fn() }
vi.mock('@/services/api', () => ({ default: api }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))
const showSnackbar = vi.fn()
vi.mock('@/utils/snackbar', () => ({ showSnackbar }))

const helpers = {
  ...(await import('@/pages/Runbooks/helpers')),
  ...(await import('@/features/RunWorkspace/helpers')),
}
const { useRunbooksRunnerStore, SELECTED_ROLE_KEY } = await import('@/pages/Runbooks/store')
const { OTHER_MIN, clampPane } = await import('@/features/RunWorkspace/usePaneSize')
const { canRunRunbooks } = await import('@/utils/connectionPolicy')
const { useActivationStore } = await import('@/features/ActivationJourney/store')

const ok = (data) => Promise.resolve({ data })
const notFound = () => Promise.reject(Object.assign(new Error('nf'), { response: { status: 404 } }))

const shellRole = { name: 'shell-a', type: 'custom', subtype: 'bash', access_mode_runbooks: 'enabled' }
const repos = [
  {
    repository: 'github.com/acme/ops',
    commit: 'abc123',
    items: [{ name: 'ops/db/backup.runbook.sh' }, { name: 'hello.runbook.sh' }, { name: 'ops/clean.runbook.sh' }],
  },
  { repository: 'github.com/acme/empty', commit: 'def', items: [] },
]

describe('library tree', () => {
  it('puts folders before files, each sorted by name', () => {
    const tree = helpers.buildTree(repos[0].items)
    expect(tree.map((n) => `${n.type}:${n.name}`)).toEqual(['folder:ops', 'file:hello.runbook.sh'])
    expect(tree[0].children.map((n) => `${n.type}:${n.path}`)).toEqual(['folder:ops/db', 'file:ops/clean.runbook.sh'])
  })

  it('hides empty repositories and keeps only the matches while searching', () => {
    expect(helpers.visibleRepositories(repos, '').map((r) => r.repository)).toEqual(['github.com/acme/ops'])
    const found = helpers.visibleRepositories(repos, ' BACKUP ')
    expect(found[0].items.map((i) => i.name)).toEqual(['ops/db/backup.runbook.sh'])
    expect(helpers.visibleRepositories(repos, 'nothing')).toEqual([])
  })

  it('names the folders that lead to a runbook', () => {
    expect(helpers.ancestorPaths('ops/db/backup.runbook.sh')).toEqual(['ops', 'ops/db'])
    expect(helpers.ancestorPaths('hello.runbook.sh')).toEqual([])
    expect(helpers.repoName('github.com/acme/ops')).toBe('ops')
  })

  it('reads the role kind as CLJS does: subtype, then icon name, then type', () => {
    expect(helpers.roleKind({ subtype: 'postgres', type: 'database' })).toBe('postgres')
    expect(helpers.roleKind({ subtype: '', icon_name: 'mysql', type: 'database' })).toBe('mysql')
    expect(helpers.roleKind({ subtype: ' ', type: 'database' })).toBe('database')
    expect(helpers.roleKind(null)).toBeUndefined()
  })
})

describe('params', () => {
  const metadata = {
    name: { type: 'text', order: 2, minlength: '3' },
    env: { type: 'select', order: 1, options: ['dev', 'prod'], default: 'dev' },
    note: { type: 'textarea', required: 'false', maxlength: '5' },
  }

  it('sorts by order with unordered params last', () => {
    expect(helpers.sortedParams(metadata)).toEqual(['env', 'name', 'note'])
  })

  it('treats a missing required as required, as CLJS does', () => {
    expect(helpers.isRequired({})).toBe(true)
    expect(helpers.isRequired({ required: false })).toBe(false)
    expect(helpers.isRequired({ required: 'false' })).toBe(false)
  })

  it('reports required, min and max length', () => {
    const values = helpers.initialValues(metadata)
    expect(values).toEqual({ name: '', env: 'dev', note: '' })
    expect(helpers.paramErrors(metadata, values)).toEqual({ name: 'name is required.' })
    expect(helpers.paramErrors(metadata, { ...values, name: 'ab' })).toEqual({ name: 'Minimum length is 3 characters.' })
    expect(helpers.paramErrors(metadata, { ...values, name: 'abc', note: 'too long' })).toEqual({
      note: 'Maximum length is 5 characters.',
    })
  })
})

describe('exec payload', () => {
  const runbook = { name: 'hello.runbook.sh', repository: 'github.com/acme/ops', commit: 'abc123' }

  it('sends the commit, the batch id and the Jira fields', () => {
    const payload = helpers.execPayload({
      runbook,
      connection: shellRole,
      params: { a: '1' },
      metadata: { ticket: 'T-1' },
      extra: { jira_fields: { summary: 'x' } },
      batchId: 'batch-1',
    })
    expect(payload).toEqual({
      file_name: 'hello.runbook.sh',
      connection_name: 'shell-a',
      repository: 'github.com/acme/ops',
      parameters: { a: '1' },
      env_vars: null,
      metadata: { ticket: 'T-1' },
      ref_hash: 'abc123',
      session_batch_id: 'batch-1',
      jira_fields: { summary: 'x' },
    })
  })

  it('passes the Web Terminal table to DynamoDB and the log group to CloudWatch', () => {
    expect(helpers.envVarsFor({ subtype: 'dynamodb' }, 'orders')).toEqual({ 'envvar:TABLE_NAME': btoa('orders') })
    expect(helpers.envVarsFor({ subtype: 'cloudwatch' }, '/aws/x')).toEqual({ 'envvar:LOG_GROUP_NAME': btoa('/aws/x') })
    expect(helpers.envVarsFor({ subtype: 'postgres' }, 'orders')).toBeNull()
  })
})

// R83: Run is busy while the Jira template loads, so a second click does not load it again.
// R8/R9: a pane never takes the other pane's last 30px, so nothing overflows.
describe('pane size', () => {
  const library = { min: 270, max: 1000 }
  it('keeps the fixed limits when there is room', () => {
    expect(clampPane(200, { ...library, room: 2000 })).toBe(270)
    expect(clampPane(1200, { ...library, room: 2000 })).toBe(1000)
    expect(clampPane(500, { ...library, room: 2000 })).toBe(500)
  })

  it('stops where the other pane keeps its minimum', () => {
    expect(OTHER_MIN).toBe(30)
    expect(clampPane(990, { ...library, room: 940 })).toBe(940)
    expect(clampPane(900, { min: 96, max: 900, room: 560 })).toBe(560)
  })

  it('gives way to the container when it is smaller than the minimum', () => {
    expect(clampPane(270, { ...library, room: 200 })).toBe(200)
  })
})

describe('run guard', () => {
  const deferred = () => {
    let resolve
    const promise = new Promise((r) => (resolve = r))
    return { promise, resolve }
  }

  it('ignores a run while one is preparing, and reports busy', async () => {
    const onBusy = vi.fn()
    const guard = helpers.createRunGuard(onBusy)
    const load = deferred()
    const first = guard.run(() => load.promise)
    const second = vi.fn()
    expect(await guard.run(second)).toBe(false)
    expect(second).not.toHaveBeenCalled()
    expect(guard.isBusy()).toBe(true)
    load.resolve()
    expect(await first).toBe(true)
    expect(guard.isBusy()).toBe(false)
    expect(onBusy.mock.calls).toEqual([[true], [false]])
  })

  it('frees Run on cancel, and the cancelled run does not free the next one', async () => {
    const guard = helpers.createRunGuard(() => {})
    const cancelled = deferred()
    const first = guard.run(() => cancelled.promise)
    guard.release()
    const next = deferred()
    const second = guard.run(() => next.promise)
    cancelled.resolve()
    await first
    expect(guard.isBusy()).toBe(true)
    next.resolve()
    await second
    expect(guard.isBusy()).toBe(false)
  })

  it('frees Run when the preparation fails', async () => {
    const guard = helpers.createRunGuard(() => {})
    await expect(guard.run(() => Promise.reject(new Error('x')))).rejects.toThrow('x')
    expect(guard.isBusy()).toBe(false)
  })

  it('blocks a new run while a run, a batch or a form is in progress', () => {
    const idle = { preparing: false, formOpen: false, execStatus: 'success', batchStatus: 'completed' }
    expect(helpers.runBlocked(idle)).toBe(false)
    expect(helpers.runBlocked({ ...idle, preparing: true })).toBe(true)
    expect(helpers.runBlocked({ ...idle, formOpen: true })).toBe(true)
    expect(helpers.runBlocked({ ...idle, execStatus: 'loading' })).toBe(true)
    expect(helpers.runBlocked({ ...idle, batchStatus: 'running' })).toBe(true)
  })
})

describe('output table', () => {
  it('parses the table only for Tabular or an output the client can download', async () => {
    const { CLIENT_DOWNLOAD_LIMIT } = await import('@/features/SessionDetails/viewers/exec/output')
    const small = 'a\tb\n1\t2'
    const large = 'x'.repeat(CLIENT_DOWNLOAD_LIMIT + 1)
    expect(helpers.needsMatrix({ sql: true, output: small, tabularTab: false })).toBe(true)
    expect(helpers.needsMatrix({ sql: true, output: large, tabularTab: false })).toBe(false)
    expect(helpers.needsMatrix({ sql: true, output: large, tabularTab: true })).toBe(true)
    expect(helpers.needsMatrix({ sql: false, output: small, tabularTab: true })).toBe(false)
    expect(helpers.needsMatrix({ sql: true, output: '', tabularTab: true })).toBe(false)
  })
})

describe('run result', () => {
  it('names review, still running, failure and success', () => {
    expect(helpers.execSnackbar({ has_review: true }, 'x').text).toBe('Runbook sent for approval')
    expect(helpers.execSnackbar({ has_review: true }, 'x').description).not.toMatch(/AI Analyzer/)
    expect(helpers.execSnackbar({ has_review: true, ai_analysis: {} }, 'x').description).toMatch(/AI Analyzer/)
    expect(helpers.execSnackbar({ output_status: 'running' }, 'x').text).toBe('Runbook is still running')
    expect(helpers.execSnackbar({ output_status: 'failed' }, 'x').level).toBe('error')
    expect(helpers.execSnackbar({ ai_analysis: { action: 'block_execution' } }, 'x')).toBeNull()
    expect(helpers.execSnackbar({ output_status: 'success' }, 'x').text).toBe('Runbook "x" executed.')
  })

  it('formats the elapsed time as CLJS does', () => {
    expect(helpers.timeElapsed(300)).toBe('less than a second')
    expect(helpers.timeElapsed(1000)).toBe('1 second')
    expect(helpers.timeElapsed(4200)).toBe('4 seconds')
    expect(helpers.timeElapsed(120000)).toBe('2 minutes')
    expect(helpers.timeElapsed(7380000)).toBe('2 hours and 3 minutes')
  })
})

describe('role eligibility', () => {
  it('needs runbooks enabled and refuses TCP, SSH and HTTP proxy', () => {
    expect(canRunRunbooks(shellRole)).toBe(true)
    expect(canRunRunbooks({ ...shellRole, access_mode_runbooks: 'disabled' })).toBe(false)
    for (const subtype of ['tcp', 'ssh', 'ssh-local', 'httpproxy']) {
      expect(canRunRunbooks({ ...shellRole, subtype })).toBe(false)
    }
  })
})

describe('runner store', () => {
  beforeEach(() => {
    storage.clear()
    api.get.mockReset()
    api.post.mockReset()
    showSnackbar.mockReset()
    useRunbooksRunnerStore.getState().reset()
    api.get.mockImplementation((url) => {
      if (url === '/runbooks') return ok({ repositories: repos, errors: [] })
      if (url.endsWith('/ai-session-analyzer-rule')) return notFound()
      if (url.startsWith('/connections/')) return ok(shellRole)
      throw new Error(`unexpected GET ${url}`)
    })
  })

  it('opens with the role saved by either runner', async () => {
    storage.set(SELECTED_ROLE_KEY, 'shell-a')
    await useRunbooksRunnerStore.getState().init()
    await vi.waitFor(() => expect(useRunbooksRunnerStore.getState().list.status).toBe('success'))
    expect(useRunbooksRunnerStore.getState().role.name).toBe('shell-a')
    expect(api.get).toHaveBeenCalledWith('/runbooks', { params: { connection_name: 'shell-a' } })
  })

  it('forgets a saved role that no longer runs runbooks, and a legacy JSON value', async () => {
    api.get.mockImplementation((url) =>
      url === '/runbooks' ? ok({ repositories: [] }) : ok({ ...shellRole, access_mode_runbooks: 'disabled' }),
    )
    storage.set(SELECTED_ROLE_KEY, 'shell-a')
    await useRunbooksRunnerStore.getState().init()
    expect(useRunbooksRunnerStore.getState().role).toBeNull()
    expect(storage.has(SELECTED_ROLE_KEY)).toBe(false)

    storage.set(SELECTED_ROLE_KEY, '{"name":"old"}')
    await useRunbooksRunnerStore.getState().init()
    expect(storage.has(SELECTED_ROLE_KEY)).toBe(false)
  })

  it('tells a missing configuration (404) from a failed list', async () => {
    api.get.mockImplementation(() => notFound())
    await useRunbooksRunnerStore.getState().loadList()
    expect(useRunbooksRunnerStore.getState().list).toMatchObject({ status: 'error', notConfigured: true })

    api.get.mockImplementation(() => Promise.reject(Object.assign(new Error('down'), { response: { status: 502 } })))
    await useRunbooksRunnerStore.getState().loadList()
    expect(useRunbooksRunnerStore.getState().list).toMatchObject({ status: 'error', notConfigured: false })
  })

  it('runs with the metadata rows, clears them, and announces the session', async () => {
    const executed = vi.fn()
    window.addEventListener('hoop:session-executed', executed)
    api.post.mockReturnValue(ok({ session_id: 's-1', output: 'hi', output_status: 'success' }))
    const store = useRunbooksRunnerStore.getState()
    store.selectRole(shellRole)
    store.openRunbook({ name: 'hello.runbook.sh', repository: 'github.com/acme/ops', commit: 'abc123' })
    store.setMetadataDraft('key', 'ticket')
    store.setMetadataDraft('value', 'T-1')

    await useRunbooksRunnerStore.getState().run({ params: {}, requiredMetadata: { reason: 'fix' } })

    const [url, body, config] = api.post.mock.calls[0]
    expect(url).toBe('/runbooks/exec')
    expect(config.headers).toEqual({ 'User-Client': 'webapp.core' })
    expect(body.metadata).toEqual({ ticket: 'T-1', reason: 'fix' })
    expect(body.ref_hash).toBe('abc123')
    const state = useRunbooksRunnerStore.getState()
    expect(state.exec.status).toBe('success')
    expect(state.metadataDraft).toEqual({ key: '', value: '' })
    expect(executed).toHaveBeenCalledTimes(1)
  })

  it('keeps the metadata when asked, and shows the gateway message on failure', async () => {
    api.post.mockReturnValue(Promise.reject(Object.assign(new Error('x'), { response: { data: { message: 'denied' } } })))
    const store = useRunbooksRunnerStore.getState()
    store.selectRole(shellRole)
    store.openRunbook({ name: 'hello.runbook.sh', repository: 'github.com/acme/ops' })
    store.setMetadataDraft('key', 'ticket')
    store.setMetadataDraft('value', 'T-1')
    store.addMetadata()
    store.toggleKeepMetadata()

    await useRunbooksRunnerStore.getState().run({ params: {} })

    const state = useRunbooksRunnerStore.getState()
    expect(state.exec.status).toBe('failure')
    expect(state.metadataRows).toEqual([{ key: 'ticket', value: 'T-1' }])
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'error', text: 'Failed to execute runbook', description: 'denied' })
  })

  it('marks a run past the gateway timeout as still running', async () => {
    api.post.mockReturnValue(ok({ session_id: 's-2', output_status: 'running' }))
    const store = useRunbooksRunnerStore.getState()
    store.selectRole(shellRole)
    store.openRunbook({ name: 'ops/long.runbook.sh', repository: 'github.com/acme/ops' })
    await useRunbooksRunnerStore.getState().run({ params: {} })
    expect(useRunbooksRunnerStore.getState().exec.status).toBe('running')
  })

  it('moves the activation banner to the next feature after each run, failed or not', async () => {
    const before = useActivationStore.getState().index
    const store = useRunbooksRunnerStore.getState()
    store.selectRole(shellRole)
    store.openRunbook({ name: 'hello.runbook.sh', repository: 'github.com/acme/ops' })
    api.post.mockReturnValueOnce(ok({ session_id: 's-3', output_status: 'success' }))
    await useRunbooksRunnerStore.getState().run({ params: {} })
    api.post.mockReturnValueOnce(Promise.reject(new Error('x')))
    await useRunbooksRunnerStore.getState().run({ params: {} })
    expect(useActivationStore.getState().index).toBe(before + 2)
  })
})
