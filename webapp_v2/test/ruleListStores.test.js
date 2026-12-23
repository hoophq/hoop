import { beforeEach, describe, expect, it, vi } from 'vitest'

const guardrailsService = { list: vi.fn() }
const dataMaskingService = { list: vi.fn() }

vi.mock('@/services/guardrails', () => ({ guardrailsService }))
vi.mock('@/services/dataMasking', () => ({ dataMaskingService }))
vi.mock('@/services/attributes', () => ({ attributesService: {} }))

const { useGuardrailsStore } = await import('@/pages/Guardrails/store')
const { useDataMaskingStore } = await import('@/pages/Features/DataMasking/store')

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe.each([
  ['guardrails', useGuardrailsStore, guardrailsService],
  ['data masking', useDataMaskingStore, dataMaskingService],
])('the %s rule list', (_, store, service) => {
  beforeEach(() => {
    vi.clearAllMocks()
    store.setState({ list: [], listStatus: 'idle' })
  })

  it('keeps the newer list when an older request answers last', async () => {
    const older = deferred()
    const newer = deferred()
    service.list.mockReturnValueOnce(older.promise).mockReturnValueOnce(newer.promise)
    const first = store.getState().fetchList()
    const second = store.getState().fetchList()
    newer.resolve({ data: [{ name: 'hoop-default' }] })
    await second
    older.resolve({ data: [] })
    await first
    expect(store.getState().list).toEqual([{ name: 'hoop-default' }])
    expect(store.getState().listStatus).toBe('success')
  })

  it('keeps the newer list when an older request fails last', async () => {
    const older = deferred()
    const newer = deferred()
    service.list.mockReturnValueOnce(older.promise).mockReturnValueOnce(newer.promise)
    const first = store.getState().fetchList()
    const second = store.getState().fetchList()
    newer.resolve({ data: [{ name: 'hoop-default' }] })
    await second
    older.reject(new Error('network'))
    await first
    expect(store.getState().list).toEqual([{ name: 'hoop-default' }])
    expect(store.getState().listStatus).toBe('success')
  })

  it('says the newest request failed', async () => {
    service.list.mockRejectedValueOnce(new Error('network'))
    await store.getState().fetchList()
    expect(store.getState().listStatus).toBe('error')
  })
})
