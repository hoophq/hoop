import { beforeEach, describe, expect, it, vi } from 'vitest'

// ENG-939: /workflows/:correlationId (matrix §13, W).

const list = vi.fn()
const get = vi.fn()
vi.mock('@/services/sessions', () => ({
  sessionsService: { list: (...a) => list(...a), get: (...a) => get(...a) },
}))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))

const { formatDuration, sortByStart, stepDurationMs, stepStatus, workflowSummary } = await import(
  '@/pages/Workflows/helpers'
)
const { eachLimited } = await import('@/pages/Sessions/fetch')
const { useWorkflowStore } = await import('@/pages/Workflows/store')

const at = (minute) => `2026-12-01T10:${String(minute).padStart(2, '0')}:00.000Z`
const step = (id, minute, extra = {}) => ({ id, start_date: at(minute), end_date: at(minute + 1), ...extra })
const page = (data, more = false, total) => ({ data: { data, has_next_page: more, total } })
const many = (n, from = 0) => Array.from({ length: n }, (_, i) => step(`s${from + i}`, (from + i) % 50))

beforeEach(() => {
  list.mockReset()
  get.mockReset()
  get.mockImplementation((id) => Promise.resolve({ data: { id, script: { data: `select ${id}` } } }))
  useWorkflowStore.getState().reset()
})

describe('steps (W08, W12)', () => {
  it('runs until it ends, fails on a rejection or a non-zero exit code', () => {
    expect(stepStatus({ start_date: at(0) })).toBe('running')
    expect(stepStatus(step('a', 0, { review: { status: 'REJECTED' } }))).toBe('failed')
    expect(stepStatus(step('a', 0, { exit_code: 2 }))).toBe('failed')
    expect(stepStatus(step('a', 0, { exit_code: 0 }))).toBe('success')
    expect(stepStatus(step('a', 0))).toBe('success')
  })

  it('writes durations as the legacy timeline', () => {
    expect([null, 830, 4200, 252000, 3780000].map(formatDuration)).toEqual(['—', '830 ms', '4.2 s', '4m 12s', '1h 03m'])
    expect(stepDurationMs({ start_date: at(0) })).toBeNull()
    expect(stepDurationMs(step('a', 0))).toBe(60000)
  })

  it('orders by start time and sums the workflow (W07, W09)', () => {
    const sessions = sortByStart([step('b', 5, { exit_code: 1 }), step('a', 1), { id: 'c', start_date: at(9) }])
    expect(sessions.map((s) => s.id)).toEqual(['a', 'b', 'c'])
    expect(workflowSummary(sessions)).toEqual({
      count: 3,
      succeeded: 1,
      failed: 1,
      running: 1,
      startedAt: at(1),
      lastStartedAt: at(9),
    })
  })
})

describe('loading (W02, W10, W13)', () => {
  it('reads two pages of 100 and stops at 200, with the total', async () => {
    const oldest = { id: 'first', start_date: '2026-12-01T09:00:00.000Z' }
    list
      .mockResolvedValueOnce(page(many(100), true, 210))
      .mockResolvedValueOnce(page(many(100, 100), true))
      .mockResolvedValueOnce(page([oldest], false))
    await useWorkflowStore.getState().load('run-1')
    expect(list.mock.calls.map((c) => c[0])).toEqual([
      { correlation_id: 'run-1', limit: 100, offset: 0, count: 'exact' },
      { correlation_id: 'run-1', limit: 100, offset: 100, count: 'none' },
      { correlation_id: 'run-1', limit: 1, offset: 209, count: 'none' },
    ])
    const state = useWorkflowStore.getState()
    expect(state.sessions).toHaveLength(200)
    expect(state.total).toBe(210)
    expect(state.firstStartedAt).toBe(oldest.start_date)
    expect(state.expanded).toHaveLength(200)
    const summary = workflowSummary(state.sessions, { total: state.total, firstStartedAt: state.firstStartedAt })
    expect(summary.count).toBe(210)
    expect(summary.startedAt).toBe(oldest.start_date)
  })

  it('skips the oldest-step read past the 10,000 offset limit, and leaves Started unknown', async () => {
    list.mockResolvedValueOnce(page(many(100), true, 10_002)).mockResolvedValueOnce(page(many(100, 100), true))
    await useWorkflowStore.getState().load('run-1')
    expect(list).toHaveBeenCalledTimes(2)
    const state = useWorkflowStore.getState()
    expect(state.firstStartedAt).toBeNull()
    expect(workflowSummary(state.sessions, { total: state.total, firstStartedAt: null }).startedAt).toBeNull()
  })

  it('writes the step details in batches, not one write per step', async () => {
    list.mockResolvedValueOnce(page(many(30), false, 30))
    let writes = 0
    const stop = useWorkflowStore.subscribe((s, prev) => {
      if (s.details !== prev.details) writes += 1
    })
    await useWorkflowStore.getState().load('run-1')
    await vi.waitFor(() => expect(Object.values(useWorkflowStore.getState().details).every((d) => d.status === 'ready')).toBe(true))
    stop()
    expect(writes).toBeLessThanOrEqual(3)
  })

  it('stops the step reads when the user leaves the page', async () => {
    list.mockResolvedValueOnce(page(many(30), false, 30))
    let release
    get.mockImplementation((id) => new Promise((resolve) => (release ??= []).push(() => resolve({ data: { id } }))))
    await useWorkflowStore.getState().load('run-1')
    expect(get).toHaveBeenCalledTimes(6)
    useWorkflowStore.getState().reset()
    release.forEach((r) => r())
    await new Promise((r) => setTimeout(r, 0))
    expect(get).toHaveBeenCalledTimes(6)
  })

  it('reads one page when the workflow fits in it', async () => {
    list.mockResolvedValueOnce(page([step('b', 2), step('a', 1)], false, 2))
    await useWorkflowStore.getState().load('run-1')
    expect(list).toHaveBeenCalledTimes(1)
    expect(useWorkflowStore.getState().sessions.map((s) => s.id)).toEqual(['a', 'b'])
  })

  it('reads the step details 6 at a time, with their input', async () => {
    let running = 0
    let peak = 0
    get.mockImplementation(async (id) => {
      running += 1
      peak = Math.max(peak, running)
      await new Promise((resolve) => setTimeout(resolve, 1))
      running -= 1
      return { data: { id } }
    })
    list.mockResolvedValueOnce(page(many(15), false, 15))
    await useWorkflowStore.getState().load('run-1')
    await vi.waitFor(() => expect(get).toHaveBeenCalledTimes(15))
    await vi.waitFor(() =>
      expect(Object.values(useWorkflowStore.getState().details).every((d) => d.status === 'ready')).toBe(true),
    )
    expect(peak).toBe(6)
    expect(get.mock.calls[0][1]).toEqual({ expand: 'session_input' })
  })

  it('marks a step whose details fail, and keeps the others', async () => {
    get.mockImplementation((id) => (id === 'b' ? Promise.reject(new Error('x')) : Promise.resolve({ data: { id } })))
    list.mockResolvedValueOnce(page([step('a', 1), step('b', 2)]))
    await useWorkflowStore.getState().load('run-1')
    await vi.waitFor(() => expect(useWorkflowStore.getState().details.b?.status).toBe('error'))
    expect(useWorkflowStore.getState().details.a.status).toBe('ready')
  })

  it('shows an error for a failed read (W03)', async () => {
    list.mockRejectedValueOnce({ response: { data: { message: 'nope' } } })
    await useWorkflowStore.getState().load('run-1')
    expect(useWorkflowStore.getState()).toMatchObject({ status: 'error', error: 'nope' })
  })

  it('drops the answer of a workflow the user left', async () => {
    let first
    list.mockImplementationOnce(() => new Promise((resolve) => (first = resolve)))
    list.mockResolvedValueOnce(page([step('b', 1)]))
    const stale = useWorkflowStore.getState().load('run-1')
    await useWorkflowStore.getState().load('run-2')
    first(page([step('a', 1)]))
    await stale
    expect(useWorkflowStore.getState()).toMatchObject({ correlationId: 'run-2' })
    expect(useWorkflowStore.getState().sessions.map((s) => s.id)).toEqual(['b'])
  })

  it('reads again in place after the details change a session (L15)', async () => {
    list.mockResolvedValueOnce(page([step('a', 1), step('b', 2)]))
    await useWorkflowStore.getState().load('run-1')
    useWorkflowStore.getState().toggleExpanded('a')
    list.mockResolvedValueOnce(page([step('a', 1), step('b', 2), step('c', 3)]))
    const reading = useWorkflowStore.getState().load('run-1', { keep: true })
    expect(useWorkflowStore.getState().status).toBe('ready')
    await reading
    expect(useWorkflowStore.getState().expanded).toEqual(['b', 'c'])
  })
})

describe('eachLimited', () => {
  it('runs every item', async () => {
    const seen = []
    await eachLimited([1, 2, 3], 2, async (n) => seen.push(n))
    expect(seen.sort()).toEqual([1, 2, 3])
    await eachLimited([], 6, async () => seen.push('never'))
    expect(seen).toHaveLength(3)
  })
})
