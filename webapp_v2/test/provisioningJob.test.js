import { beforeEach, describe, expect, it, vi } from 'vitest'

const resourcesService = {
  list: vi.fn(),
  get: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  planBatch: vi.fn(),
  applyBatch: vi.fn(),
  plan: vi.fn(),
  apply: vi.fn(),
}
const sessionsService = { get: vi.fn() }
vi.mock('@/services/resources', () => ({ resourcesService }))
vi.mock('@/services/sessions', () => ({ sessionsService }))
const authListeners = []
vi.mock('@/stores/useAuthStore', () => ({
  useAuthStore: { subscribe: (listener) => authListeners.push(listener) },
}))

const { jobBadge, jobSummary, jobView, STATUS } = await import('@/pages/Provisioning/planJob')
const { useProvisioningStore } = await import('@/pages/Provisioning/store')

const store = () => useProvisioningStore.getState()
const statuses = () => store().job.items.map((i) => i.status)
const roles = (n) =>
  Array.from({ length: n }, (_, i) => ({
    resource: { name: `pg-${i}` },
    role: { type: 'managed', role: 'ro', scopes: ['public'], privileges: ['SELECT'], sourceRole: '' },
  }))
const deferred = () => {
  let resolve
  const promise = new Promise((r) => (resolve = r))
  return { promise, resolve }
}
const answer = (status, prefix) => (items) =>
  Promise.resolve({ data: { results: items.map((_, i) => ({ status, sid: `${prefix}-${i}`, role: 'hoop_ro' })) } })
const httpError = (message) => Object.assign(new Error('Request failed'), { response: { data: { message } } })

beforeEach(() => {
  vi.resetAllMocks()
  resourcesService.list.mockResolvedValue({ data: { data: [], pages: { total: 0 } } })
  store().reset()
})

describe('plan', () => {
  it('sends chunks of 50 in order and takes the status of each result', async () => {
    resourcesService.planBatch.mockImplementation(answer('out-of-sync', 'plan'))
    await store().startPlan(roles(60))
    expect(resourcesService.planBatch.mock.calls.map(([items]) => items.length)).toEqual([50, 10])
    expect(resourcesService.planBatch.mock.calls[0][0][0]).toEqual({
      resource_name: 'pg-0',
      type: 'managed',
      role: 'ro',
      scopes: ['public'],
      privileges: ['SELECT'],
    })
    const view = jobView(store().job)
    expect(view).toMatchObject({ ready: 60, planning: false, busy: false, done: false, progress: 100 })
    expect(jobBadge(view).label).toBe('Ready to apply')
  })

  it('sends source_role for an external role only', async () => {
    resourcesService.planBatch.mockImplementation(answer('in-sync', 'plan'))
    await store().startPlan([
      { resource: { name: 'pg' }, role: { type: 'external', role: 'rw', scopes: [], privileges: [], sourceRole: 'owner' } },
    ])
    expect(resourcesService.planBatch.mock.calls[0][0]).toEqual([
      { resource_name: 'pg', type: 'external', role: 'rw', scopes: [], privileges: [], source_role: 'owner' },
    ])
  })

  it('fails the roles of a chunk whose request fails, and goes on', async () => {
    resourcesService.planBatch
      .mockRejectedValueOnce(httpError('no agent'))
      .mockImplementation(answer('in-sync', 'plan'))
    await store().startPlan(roles(51))
    expect(store().job.items[0]).toMatchObject({ status: STATUS.FAILED, message: 'no agent' })
    expect(statuses().at(-1)).toBe(STATUS.IN_SYNC)
  })

  it('fails a role the gateway sent no result for', async () => {
    resourcesService.planBatch.mockResolvedValue({ data: { results: [{ status: 'in-sync' }] } })
    await store().startPlan(roles(2))
    expect(statuses()).toEqual([STATUS.IN_SYNC, STATUS.FAILED])
  })

  it('cancels the roles not sent yet and keeps the chunk in flight', async () => {
    const first = deferred()
    resourcesService.planBatch.mockReturnValueOnce(first.promise)
    const run = store().startPlan(roles(51))
    store().cancelPlanning()
    expect(jobView(store().job).planning).toBe(true)
    expect(jobSummary(jobView(store().job))).toBe('Planned 0 of 51 roles · 1 cancelled')
    first.resolve(await answer('out-of-sync', 'plan')(Array(50).fill()))
    await run
    expect(resourcesService.planBatch).toHaveBeenCalledTimes(1)
    const view = jobView(store().job)
    expect(view).toMatchObject({ ready: 50, cancelled: 1, busy: false })
    expect(jobBadge(view).label).toBe('Cancelled')
  })

  it('ignores the answer of a job that was replaced', async () => {
    const old = deferred()
    resourcesService.planBatch.mockReturnValueOnce(old.promise).mockImplementation(answer('in-sync', 'new'))
    const first = store().startPlan(roles(1))
    await store().startPlan(roles(1))
    old.resolve({ data: { results: [{ status: 'failed', message: 'old' }] } })
    await first
    expect(statuses()).toEqual([STATUS.IN_SYNC])
  })

  it('plans one failed role again', async () => {
    resourcesService.planBatch.mockImplementation(answer('failed', 'plan'))
    await store().startPlan(roles(1))
    resourcesService.plan.mockResolvedValue({ data: { status: 'out-of-sync', sid: 'again' } })
    await store().retryPlan('0')
    expect(resourcesService.plan.mock.calls[0][0]).toBe('pg-0')
    expect(store().job.items[0]).toMatchObject({ status: STATUS.READY, sid: 'again', message: '' })
  })
})

describe('apply', () => {
  const plan = async (n) => {
    resourcesService.planBatch.mockImplementation(answer('out-of-sync', 'plan'))
    await store().startPlan(roles(n))
  }

  it('applies every ready role with its plan session, then reads the Resources again', async () => {
    await plan(2)
    resourcesService.applyBatch.mockImplementation(answer('success', 'apply'))
    await store().applyAll()
    expect(resourcesService.applyBatch.mock.calls[0][0]).toEqual([
      { sid: 'plan-0', resource_name: 'pg-0' },
      { sid: 'plan-1', resource_name: 'pg-1' },
    ])
    expect(store().job.items.map((i) => i.sid)).toEqual(['apply-0', 'apply-1'])
    expect(resourcesService.list).toHaveBeenCalledTimes(1)
    const view = jobView(store().job)
    expect(view).toMatchObject({ applied: 2, done: true, progress: 100 })
    expect(jobBadge(view).label).toBe('Complete')
  })

  it('reports partial failure with the reason of each role', async () => {
    await plan(2)
    resourcesService.applyBatch.mockResolvedValue({
      data: { results: [{ status: 'success', sid: 'a' }, { status: 'failed', message: 'permission denied' }] },
    })
    await store().applyAll()
    const view = jobView(store().job)
    expect(store().job.items[1]).toMatchObject({ status: STATUS.FAILED, message: 'permission denied', sid: 'plan-1' })
    expect(jobBadge(view).label).toBe('Completed with errors')
    expect(jobSummary(view)).toBe('2 roles · 1 applied · 1 failed')
  })

  it('applies one role and leaves the others ready', async () => {
    await plan(2)
    resourcesService.apply.mockResolvedValue({ data: { status: 'success', sid: 'one' } })
    await store().applyRole('1')
    expect(resourcesService.apply).toHaveBeenCalledWith('pg-1', { sid: 'plan-1', resource_name: 'pg-1' })
    expect(statuses()).toEqual([STATUS.READY, STATUS.APPLIED])
  })

  it('stops after the chunk in flight when cancelled', async () => {
    await plan(51)
    const first = deferred()
    resourcesService.applyBatch.mockReturnValueOnce(first.promise)
    const run = store().applyAll()
    store().cancelApplying()
    first.resolve(await answer('success', 'apply')(Array(50).fill()))
    await run
    expect(resourcesService.applyBatch).toHaveBeenCalledTimes(1)
    expect(jobView(store().job)).toMatchObject({ applied: 50, cancelled: 1, done: true })
  })
})

describe('session output', () => {
  beforeEach(async () => {
    resourcesService.planBatch.mockImplementation(answer('out-of-sync', 'plan'))
    await store().startPlan(roles(1))
  })

  it('reads the text and the duration once', async () => {
    sessionsService.get.mockResolvedValue({
      data: { event_stream: ['diff'], start_date: '2026-01-01T00:00:00Z', end_date: '2026-01-01T00:00:02Z' },
    })
    await store().fetchOutput('plan-0')
    await store().fetchOutput('plan-0')
    expect(sessionsService.get).toHaveBeenCalledTimes(1)
    expect(sessionsService.get).toHaveBeenCalledWith('plan-0', { expand: 'event_stream', event_stream: 'utf8' })
    expect(store().outputs['plan-0']).toEqual({ status: 'ready', text: 'diff', durationMs: 2000 })
  })

  it('keeps the error, and a later read tries again', async () => {
    sessionsService.get.mockRejectedValueOnce(httpError('gone')).mockResolvedValue({ data: { event_stream: 'x' } })
    await store().fetchOutput('plan-0')
    expect(store().outputs['plan-0']).toEqual({ status: 'error', error: 'gone' })
    await store().fetchOutput('plan-0')
    expect(store().outputs['plan-0'].text).toBe('x')
  })
})

describe('bulk saves', () => {
  it('creates and updates in order, and goes on after a failure', async () => {
    resourcesService.create.mockRejectedValueOnce(httpError('already exists')).mockResolvedValue({})
    resourcesService.get.mockResolvedValue({ data: { name: 'b', type: 'database', subtype: 'postgres', env_vars: {} } })
    const progress = vi.fn()
    const row = (name, status) => ({ name, status, type: 'postgres', host: 'h', port: '1' })
    const results = await store().importRows([row('a', 'new'), row('b', 'update'), row('c', 'new')], progress)
    expect(results.map((r) => [r.item.name, r.ok, r.error])).toEqual([
      ['a', false, 'already exists'],
      ['b', true, undefined],
      ['c', true, undefined],
    ])
    expect(resourcesService.update.mock.calls[0][0]).toBe('b')
    expect(progress.mock.calls.map(([n]) => n)).toEqual([1, 2, 3])
  })

  it('stops the queue on logout and clears the store', async () => {
    const first = deferred()
    resourcesService.create.mockReturnValueOnce(first.promise)
    const row = { name: 'a', status: 'new', type: 'postgres', host: 'h', port: '1' }
    const run = store().importRows([row, row], vi.fn())
    authListeners.forEach((listener) => listener({ isAuthenticated: false }, { isAuthenticated: true }))
    first.resolve({})
    await run
    expect(resourcesService.create).toHaveBeenCalledTimes(1)
    expect(store()).toMatchObject({ resources: [], loaded: false, job: null })
  })
})

describe('list', () => {
  it('reads every page and keeps only catalog Resources', async () => {
    const mark = { 'envvar:RESOURCE_CATALOG': 'dHJ1ZQ==' }
    resourcesService.list
      .mockResolvedValueOnce({ data: { data: [{ id: 1, name: 'a', env_vars: mark }, { id: 2, name: 'b' }], pages: { total: 3 } } })
      .mockResolvedValueOnce({ data: { data: [{ id: 3, name: 'c', env_vars: mark }], pages: { total: 3 } } })
    await store().fetchResources()
    expect(resourcesService.list.mock.calls.map(([p]) => p)).toEqual([
      { page: 1, page_size: 100 },
      { page: 2, page_size: 100 },
    ])
    expect(store().resources.map((r) => r.name)).toEqual(['a', 'c'])
  })
})
