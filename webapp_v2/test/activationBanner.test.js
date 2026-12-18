import { beforeEach, describe, expect, it, vi } from 'vitest'

const storage = new Map()
vi.stubGlobal('localStorage', {
  getItem: (k) => (storage.has(k) ? storage.get(k) : null),
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
})

const guardrailsService = { list: vi.fn() }
const dataMaskingService = { list: vi.fn() }
const aiSessionAnalyzerService = { listRules: vi.fn(), getProvider: vi.fn() }
vi.mock('@/services/guardrails', () => ({ guardrailsService }))
vi.mock('@/services/dataMasking', () => ({ dataMaskingService }))
vi.mock('@/services/aiSessionAnalyzer', () => ({ aiSessionAnalyzerService }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))

const { terminalBanner, providerGates } = await import('@/features/ActivationJourney/activation')
const { useActivationStore, BANNER_SEEN_KEY } = await import('@/features/ActivationJourney/store')

const lists = { guardrails: [], masking: [], 'ai-analyzer': [] }
const gates = { guardrails: true, masking: true, 'ai-analyzer': true }
const base = {
  admin: true,
  free: false,
  executed: true,
  dismissed: false,
  ready: true,
  gates,
  lists,
  subtype: 'postgres',
  index: 0,
  connectionIds: ['c1'],
  connectionNames: ['pg-ro'],
}
const banner = (over = {}) => terminalBanner({ ...base, ...over })
const enabledEverywhere = {
  guardrails: [{ name: 'g', connection_ids: ['c1'] }],
  masking: [{ name: 'm', connection_ids: ['c1'] }],
  'ai-analyzer': [{ name: 'a', connection_names: ['pg-ro'] }],
}

describe('terminal banner model', () => {
  it('shows nothing to a non-admin', () => {
    expect(banner({ admin: false })).toBeNull()
    expect(banner({ admin: false, free: true })).toBeNull()
  })

  it('shows the free plan the unlock banner until a run', () => {
    expect(banner({ free: true, executed: false })).toEqual({ variant: 'unlock' })
    expect(banner({ free: true, ready: false })).toEqual({ variant: 'unlock' })
  })

  it('shows the free plan a template after a run, and ignores a dismiss', () => {
    expect(banner({ free: true, dismissed: true })).toMatchObject({
      variant: 'template',
      feature: 'guardrails',
      bannerCta: 'Apply Guardrail',
      secondary: 'see-all',
    })
  })

  it('skips a feature the free plan already configured', () => {
    const all = { guardrails: [{ name: 'x' }], masking: [{ name: 'y' }], 'ai-analyzer': [{ name: 'z' }] }
    expect(banner({ free: true, lists: all })).toEqual({ variant: 'unlock' })
  })

  it('shows enterprise nothing before a run, while loading, or once dismissed', () => {
    expect(banner({ executed: false })).toBeNull()
    expect(banner({ ready: false })).toBeNull()
    expect(banner({ dismissed: true })).toBeNull()
  })

  it('cycles the templates by run, in feature order', () => {
    const features = [0, 1, 2, 3].map((index) => banner({ index }).feature)
    expect(features).toEqual(['guardrails', 'masking', 'ai-analyzer', 'guardrails'])
    expect(banner()).toMatchObject({ secondary: 'not-now', templateId: 'sql-block-unsafe-write' })
  })

  it('skips a feature without its provider or already on for the role', () => {
    expect(banner({ gates: { ...gates, guardrails: false } }).feature).toBe('masking')
    const on = { ...lists, guardrails: [{ name: 'g', connection_ids: ['c1'] }] }
    expect(banner({ lists: on }).feature).toBe('masking')
  })

  it('falls back to protect while a feature is off for the role', () => {
    expect(banner({ gates: { guardrails: false, masking: false, 'ai-analyzer': false } })).toEqual({
      variant: 'protect',
    })
  })

  it('shows enterprise nothing when every feature is on for the role', () => {
    expect(banner({ lists: enabledEverywhere })).toBeNull()
  })

  it('reads the provider gates', () => {
    expect(providerGates({ hasRedactCredentials: true, redactProvider: 'gcp', providerOk: false })).toEqual({
      guardrails: true,
      masking: false,
      'ai-analyzer': false,
    })
  })
})

describe('activation store', () => {
  const store = () => useActivationStore.getState()

  beforeEach(() => {
    storage.clear()
    vi.clearAllMocks()
    store().reset()
    guardrailsService.list.mockResolvedValue({ data: [{ name: 'g' }] })
    dataMaskingService.list.mockResolvedValue({ data: [] })
    aiSessionAnalyzerService.listRules.mockResolvedValue({ data: { data: [{ name: 'a' }] } })
    aiSessionAnalyzerService.getProvider.mockResolvedValue({ data: {} })
  })

  it('loads the rule lists and the analyzer provider', async () => {
    await store().load()
    expect(store()).toMatchObject({
      ready: true,
      providerOk: true,
      lists: { guardrails: [{ name: 'g' }], masking: [], 'ai-analyzer': [{ name: 'a' }] },
    })
  })

  it('reads a failed request as nothing configured', async () => {
    guardrailsService.list.mockRejectedValue(new Error('boom'))
    aiSessionAnalyzerService.getProvider.mockRejectedValue(new Error('404'))
    await store().load()
    expect(store()).toMatchObject({ ready: true, providerOk: false, lists: { guardrails: [] } })
  })

  it('keeps only the newest load', async () => {
    let answer
    guardrailsService.list.mockReturnValueOnce(new Promise((resolve) => { answer = resolve }))
    const first = store().load()
    await store().load()
    answer({ data: [{ name: 'stale' }] })
    await first
    expect(store().lists.guardrails).toEqual([{ name: 'g' }])
  })

  it('writes the key the CLJS banner reads on dismiss, and reads it on load', async () => {
    store().dismiss()
    expect(storage.get(BANNER_SEEN_KEY)).toBe('true')
    store().reset()
    expect(store().dismissed).toBe(false)
    await store().load()
    expect(store().dismissed).toBe(true)
  })

  it('advances one feature per run', () => {
    store().advance()
    store().advance()
    expect(store().index).toBe(2)
  })
})
