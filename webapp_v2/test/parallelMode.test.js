import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const storage = new Map()
vi.stubGlobal('localStorage', {
  getItem: (k) => (storage.has(k) ? storage.get(k) : null),
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
})

vi.stubGlobal('window', new EventTarget())

const api = { get: vi.fn() }
vi.mock('@/services/api', () => ({ default: api }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))
const showSnackbar = vi.fn()
vi.mock('@/utils/snackbar', () => ({ showSnackbar }))

const {
  useParallelModeStore,
  isParallelActive,
  newBatchId,
  namesFromEdn,
  selectionToEdn,
  PROMOTION_SEEN_KEY,
  SELECTION_KEY,
} = await import('@/features/ParallelMode/store')
const { CLJS_READY_EVENT } = await import('@/utils/clojureDispatch')
const { SOURCES, STATUS, validForParallel, resultOf, progress, filterItems, isSuccess, isFailure } = await import(
  '@/features/ParallelMode/helpers'
)

const role = (name, extra = {}) => ({
  name,
  type: 'custom',
  subtype: 'bash',
  status: 'online',
  access_mode_runbooks: 'enabled',
  access_mode_exec: 'enabled',
  ...extra,
})

describe('validForParallel', () => {
  it('needs an online role open to the source access mode', () => {
    expect(validForParallel(role('a'), SOURCES.RUNBOOK)).toBe(true)
    expect(validForParallel(role('a', { status: 'offline' }), SOURCES.RUNBOOK)).toBe(false)
    expect(validForParallel(role('a', { access_mode_runbooks: 'disabled' }), SOURCES.RUNBOOK)).toBe(false)
    expect(validForParallel(role('a', { access_mode_runbooks: 'disabled' }), SOURCES.TERMINAL)).toBe(true)
    for (const subtype of ['tcp', 'httpproxy', 'grafana', 'kibana', 'ssh', 'ssh-local', 'git', 'github']) {
      expect(validForParallel(role('a', { subtype }), SOURCES.RUNBOOK)).toBe(false)
    }
    for (const subtype of ['claude-code', 'mcp', 'mcpproxy']) {
      expect(validForParallel(role('a', { subtype }), SOURCES.RUNBOOK)).toBe(false)
      expect(validForParallel(role('a', { subtype }), SOURCES.TERMINAL)).toBe(true)
    }
  })
})

describe('resultOf', () => {
  it('sorts each gateway reply into success or error', () => {
    expect(resultOf({ session_id: 's', output_status: 'success' })).toEqual({
      sessionId: 's',
      status: STATUS.COMPLETED,
      stillRunning: false,
    })
    expect(resultOf({ session_id: 's', has_review: true }).status).toBe(STATUS.WAITING_REVIEW)
    expect(resultOf({ output_status: 'running' }).stillRunning).toBe(true)
    expect(resultOf({ output_status: 'failed', exit_code: 2 })).toMatchObject({
      status: STATUS.ERROR,
      errorMessage: 'Failed with exit code 2',
    })
    expect(resultOf({ ai_analysis: { action: 'block_execution', title: 'Drops a table' } })).toMatchObject({
      status: STATUS.ERROR,
      errorMessage: 'Drops a table',
    })
  })
})

describe('summary helpers', () => {
  const items = [
    { name: 'pg-prod', subtype: 'postgres', status: STATUS.COMPLETED },
    { name: 'shell', subtype: 'bash', status: STATUS.WAITING_REVIEW },
    { name: 'jira-role', subtype: 'bash', status: STATUS.ERROR_JIRA },
    { name: 'slow', subtype: 'bash', status: STATUS.RUNNING },
  ]

  it('counts finished items and splits success from failure', () => {
    expect(progress(items)).toEqual({ total: 4, completed: 3, running: 1, percentage: 75 })
    expect(items.filter(isSuccess).map((i) => i.name)).toEqual(['pg-prod', 'shell'])
    expect(items.filter(isFailure).map((i) => i.name)).toEqual(['jira-role'])
    expect(filterItems(items, 'POSTGRES').map((i) => i.name)).toEqual(['pg-prod'])
  })

  it('makes a UUID without crypto.randomUUID', () => {
    const original = crypto.randomUUID
    try {
      Object.defineProperty(crypto, 'randomUUID', { value: undefined, configurable: true })
      expect(newBatchId()).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    } finally {
      Object.defineProperty(crypto, 'randomUUID', { value: original, configurable: true })
    }
  })
})

describe('Parallel Mode store', () => {
  beforeEach(() => {
    storage.clear()
    api.get.mockReset()
    showSnackbar.mockReset()
    useParallelModeStore.getState().reset()
  })
  afterEach(() => vi.useRealTimers())

  it('seeds the host role, and Cancel restores the previous selection', () => {
    const store = useParallelModeStore.getState()
    store.openModal(SOURCES.RUNBOOK, role('host'))
    expect(useParallelModeStore.getState().selected.map((r) => r.name)).toEqual(['host'])
    store.toggle(role('b'))
    expect(isParallelActive(useParallelModeStore.getState())).toBe(true)
    store.confirm()
    expect(useParallelModeStore.getState().modal.opened).toBe(false)

    store.openModal(SOURCES.RUNBOOK, null)
    store.toggle(role('c'))
    store.cancel()
    expect(useParallelModeStore.getState().selected.map((r) => r.name)).toEqual(['host', 'b'])
  })

  it('does not seed a host role the batch cannot run, and needs two roles to confirm', () => {
    const store = useParallelModeStore.getState()
    store.openModal(SOURCES.RUNBOOK, role('tcp', { subtype: 'tcp' }))
    expect(useParallelModeStore.getState().selected).toEqual([])
    store.toggle(role('a'))
    store.confirm()
    expect(useParallelModeStore.getState().modal.opened).toBe(true)
  })

  it('reads each role again and fails Jira and required-metadata roles before the run', async () => {
    const fresh = {
      a: role('a'),
      jira: role('jira', { jira_issue_template_id: 'tpl' }),
      meta: role('meta', { mandatory_metadata_fields: ['reason'] }),
    }
    api.get.mockImplementation((url) => {
      if (url === '/integrations/jira') return Promise.resolve({ data: { status: 'enabled' } })
      return Promise.resolve({ data: fresh[decodeURIComponent(url.split('/').pop())] })
    })
    const store = useParallelModeStore.getState()
    for (const name of ['a', 'jira', 'meta']) store.toggle(role(name))
    const batch = await store.prepare()
    expect(batch.toExecute.map((r) => r.name)).toEqual(['a'])
    expect(batch.preFailed.map((f) => [f.connection.name, f.status])).toEqual([
      ['jira', STATUS.ERROR_JIRA],
      ['meta', STATUS.ERROR_METADATA],
    ])
  })

  it('skips the Jira check when the integration is off', async () => {
    api.get.mockImplementation((url) => {
      if (url === '/integrations/jira') return Promise.resolve({ data: { status: 'disabled' } })
      return Promise.resolve({ data: role('jira', { jira_issue_template_id: 'tpl' }) })
    })
    const store = useParallelModeStore.getState()
    store.toggle(role('jira'))
    const batch = await store.prepare()
    expect(batch.toExecute.map((r) => r.name)).toEqual(['jira'])
  })

  it('runs every role with one batch id and stops what is still running on cancel', async () => {
    vi.useFakeTimers()
    const calls = []
    let finishSlow
    const send = vi.fn((r, ctx) => {
      calls.push({ name: r.name, ...ctx })
      if (r.name === 'slow') return new Promise((resolve) => (finishSlow = resolve))
      return Promise.resolve({ session_id: `s-${r.name}`, output_status: 'failed', exit_code: 1 })
    })
    const store = useParallelModeStore.getState()
    store.start({ toExecute: [role('fast'), role('slow')], preFailed: [], send })
    await vi.advanceTimersByTimeAsync(100)

    expect(new Set(calls.map((c) => c.batchId)).size).toBe(1)
    const fast = useParallelModeStore.getState().execution.items.find((i) => i.name === 'fast')
    expect(fast).toMatchObject({ status: STATUS.ERROR, sessionId: 's-fast' })

    store.cancelPending()
    expect(calls.find((c) => c.name === 'slow').signal.aborted).toBe(true)
    finishSlow({ session_id: 'late' })
    await vi.runAllTimersAsync()
    const { execution } = useParallelModeStore.getState()
    expect(execution.items.find((i) => i.name === 'slow').status).toBe(STATUS.CANCELLED)
    expect(execution.status).toBe('completed')
  })

  it('adopts a selection the CLJS Terminal wrote, and writes its own in the same format', async () => {
    api.get.mockImplementation((url) => Promise.resolve({ data: role(decodeURIComponent(url.split('/').pop())) }))
    storage.set(SELECTION_KEY, '[{:name "term-a"} {:name "term \\"b\\""}]')
    await useParallelModeStore.getState().syncFromLegacy()
    expect(useParallelModeStore.getState().selected.map((r) => r.name)).toEqual(['term-a', 'term "b"'])

    api.get.mockClear()
    await useParallelModeStore.getState().syncFromLegacy()
    expect(api.get).not.toHaveBeenCalled()

    useParallelModeStore.getState().toggle(role('c'))
    useParallelModeStore.getState().confirm()
    expect(storage.get(SELECTION_KEY)).toBe('[{:name "term-a"} {:name "term \\"b\\""} {:name "c"}]')
    useParallelModeStore.getState().clearAll()
    expect(storage.get(SELECTION_KEY)).toBe('[]')
  })

  it('sends a selection made before the CLJS app boots once it boots', () => {
    const dispatched = []
    useParallelModeStore.getState().toggle(role('a'))
    useParallelModeStore.getState().toggle(role('b'))
    useParallelModeStore.getState().confirm()

    window.hoopDispatch = (event) => dispatched.push([event[0], event[1]?.name])
    window.dispatchEvent(new Event(CLJS_READY_EVENT))
    window.dispatchEvent(new Event(CLJS_READY_EVENT))
    delete window.hoopDispatch

    expect(dispatched).toEqual([
      ['parallel-mode/clear-all', undefined],
      ['parallel-mode/toggle-connection', 'a'],
      ['parallel-mode/toggle-connection', 'b'],
    ])
  })

  it('round-trips the EDN names', () => {
    const roles = [role('a'), role('with "quote"')]
    expect(namesFromEdn(selectionToEdn(roles))).toEqual(['a', 'with "quote"'])
    expect(namesFromEdn(null)).toEqual([])
  })

  it('reads the promotion again when the Terminal dismissed it', async () => {
    expect(useParallelModeStore.getState().promotionSeen).toBe(false)
    storage.set(PROMOTION_SEEN_KEY, 'true')
    await useParallelModeStore.getState().syncFromLegacy()
    expect(useParallelModeStore.getState().promotionSeen).toBe(true)
  })

  it('remembers the promotion in the key the CLJS app reads', () => {
    useParallelModeStore.getState().markPromotionSeen()
    expect(storage.get(PROMOTION_SEEN_KEY)).toBe('true')
    expect(useParallelModeStore.getState().promotionSeen).toBe(true)
  })
})
