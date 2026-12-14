import { describe, expect, it, vi } from 'vitest'

// The wizard reaches the analyzer editor module, which reaches the stores and
// services on import; the helpers under test are pure.
vi.mock('@/services/users', () => ({ usersService: { listGroups: vi.fn() } }))
vi.mock('@/services/accessRequests', () => ({ accessRequestsService: {} }))
const api = vi.hoisted(() => ({
  sidecars: { create: vi.fn(), get: vi.fn(), patch: vi.fn() },
  analyzer: { createRule: vi.fn(), getProvider: vi.fn(), listRules: vi.fn(), getRule: vi.fn(), updateRule: vi.fn() },
  guardrails: { list: vi.fn() },
}))
vi.mock('@/services/aiSessionAnalyzer', () => ({ aiSessionAnalyzerService: api.analyzer }))
vi.mock('@/services/attributes', () => ({ attributesService: {} }))
vi.mock('@/services/dataMasking', () => ({ dataMaskingService: {} }))
vi.mock('@/services/guardrails', () => ({ guardrailsService: api.guardrails }))
vi.mock('@/services/reviews', () => ({ reviewsService: {} }))
vi.mock('@/services/sidecars', () => ({ sidecarsService: api.sidecars }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar: vi.fn() }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))
vi.mock('@/stores/useSidecarStore', () => ({ useSidecarStore: () => [] }))

const { ANALYZER_PROFILES, PRESETS, findPreset } = await import('@/pages/Sidecars/Setup/presets')
const { useSidecarCreateStore } = await import('@/pages/Sidecars/Setup/store')
const {
  analyzerChoiceProblem,
  analyzerLanes,
  analyzerRule,
  analyzerSection,
  newAnalyzerRule,
  ownRuleChoice,
  specSummary,
  newAnalyzerChoice,
  freeGuardrailSlot,
  guardrailChanges,
  initialGuardrails,
  planeDefaults,
  runningAnalyzer,
  runningListeners,
} = await import('@/pages/Sidecars/Setup/wizard')

// Listeners named after their protocol, as the sidecar reports them.
const lanes = (...specs) => specs.map(([protocol]) => ({ name: protocol, protocol }))

// journeys/sidecar-guided-setup.md. A change here is a change to that
// journey: update its tables in the same PR.
describe('what the sidecar runs', () => {
  const doc = {
    listeners: [{ name: 'pg', protocol: 'postgres', listen: '0.0.0.0:15432', upstream: 'db:5432' }],
    analyzer: { provider: 'openai' },
  }

  it('reads the listeners from Hoop, or from the file the sidecar reported while the file owns them', () => {
    const pg = { name: 'pg', protocol: 'postgres', upstream: 'db:5432' }
    expect(runningListeners({ configuration: doc })).toEqual([pg])
    expect(runningListeners({ configuration: { load_from_disk: true }, reported_configuration: doc })).toEqual([pg])
    expect(runningListeners({ configuration: { load_from_disk: true } })).toEqual([])
  })

  it('keeps an analyzer section that names a model, and only that', () => {
    expect(runningAnalyzer({ configuration: doc })).toEqual({ provider: 'openai' })
    expect(runningAnalyzer({ configuration: { ...doc, analyzer: { model: 'x' } } })).toBe(null)
  })
})

describe('the analyzer section', () => {
  const listeners = lanes(['postgres'], ['http'])

  it('names the model Hoop hosts explicitly, as a served document must', () => {
    expect(analyzerSection({ mode: 'hoop' }, analyzerLanes(listeners))).toEqual({ use_hoop_llm_provider: true })
  })

  it('points an own provider at a key file on the host', () => {
    const analyzer = { mode: 'own', provider: 'openai', model: ' gpt-5-mini ' }
    expect(analyzerSection(analyzer, analyzerLanes(listeners))).toEqual({
      provider: 'openai',
      model: 'gpt-5-mini',
      credentials_file: '/etc/hoop-inspect/openai.key',
    })
  })

  it('writes none when no listener can run one', () => {
    expect(analyzerSection({ mode: 'hoop' }, analyzerLanes(lanes(['mcp'])))).toBe(null)
  })
})

describe('the AI Analyzer', () => {
  it('skips MCP, gRPC and Spanner listeners', () => {
    const ls = [...lanes(['postgres', 'db:5432'], ['mcp', 'https://m/mcp'], ['grpc', 'api:50051'])]
    expect(analyzerLanes(ls)).toEqual(['postgres'])
  })

  it('needs an Enterprise admin to pick how it runs', () => {
    expect(analyzerChoiceProblem({ mode: null, model: '' }, ['postgres'])).toBe('Select how the AI Analyzer runs.')
    expect(analyzerChoiceProblem({ mode: 'own', model: ' ' }, ['postgres'])).toBe(
      'Type the model the AI Analyzer calls.',
    )
    expect(analyzerChoiceProblem({ mode: null, model: '' }, [])).toBe(null)
  })

  it('starts Balanced: high risk waits for a person when an agent calls', () => {
    const rule = analyzerRule({ id: 'sc-1', name: 'pg-prod' }, newAnalyzerRule(findPreset('agent').caller), [
      'postgres',
    ])
    expect(rule.name).toBe('pg-prod-analyzer')
    expect(rule.sidecar_targets).toEqual([{ sidecar_id: 'sc-1', listener_name: 'postgres' }])
    expect(specSummary(rule.sidecar_spec)).toBe(
      'Low risk runs. Medium risk goes to an AI agent. High risk waits for a person.',
    )
  })

  it('blocks, and holds nothing, when an app calls', () => {
    const app = findPreset('app').caller
    for (const { id } of ANALYZER_PROFILES) {
      const rule = analyzerRule({ id: 'x', name: 'x' }, { ...newAnalyzerRule(app), choice: id }, ['postgres'])
      expect(rule.sidecar_spec.approvers).toBeUndefined()
      expect(rule.sidecar_spec.approval_rule).toBeUndefined()
    }
    const balanced = analyzerRule({ id: 'x', name: 'x' }, newAnalyzerRule(app), ['postgres'])
    expect(balanced.sidecar_spec).toMatchObject({ high: 'block', medium: 'warn', low: 'allow' })
  })

  it('goes from tight to open', () => {
    const summary = (choice) =>
      specSummary(analyzerRule({ id: 'x', name: 'x' }, { ...newAnalyzerRule('wait'), choice }, ['p']).sidecar_spec)
    expect(summary('strict')).toBe('Low risk runs. Medium risk waits for a person. High risk is blocked.')
    expect(summary('permissive')).toBe('Low risk runs. Medium risk runs. High risk runs with a warning.')
  })

  it('takes the levels the person changed, on top of the profile', () => {
    const custom = { ...newAnalyzerRule('wait'), levels: { high: 'block' } }
    const rule = analyzerRule({ id: 'x', name: 'x' }, custom, ['postgres'])
    expect(rule.sidecar_spec).toMatchObject({ low: 'allow', medium: 'ai-handoff', high: 'block' })
  })

  it("creates nothing for one of the org's own rules: that one is bound", () => {
    const own = { ...newAnalyzerRule('wait'), choice: ownRuleChoice('team-rule') }
    expect(analyzerRule({ id: 'x', name: 'x' }, own, ['postgres'])).toBe(null)
  })

  it('names a rule every use case can start with', () => {
    for (const p of PRESETS) {
      const rule = analyzerRule({ id: 'x', name: 'x' }, newAnalyzerRule(p.caller), ['postgres'])
      expect(rule.sidecar_spec.high).toBeTruthy()
    }
  })
})

describe('the AI Analyzer model a new sidecar starts with', () => {
  const mode = (opts) => newAnalyzerChoice(opts).mode

  it('is the model Hoop hosts on multi-tenant Hoop with no provider, and on the free plan', () => {
    expect(mode({ isFree: false, multitenant: true, orgProvider: null })).toBe('hoop')
    expect(mode({ isFree: true, multitenant: false, orgProvider: null })).toBe('hoop')
  })

  it('is the own provider on self-hosted Enterprise, filled from the provider set in Hoop', () => {
    expect(newAnalyzerChoice({ isFree: false, multitenant: false, orgProvider: null })).toMatchObject({
      mode: 'own',
      provider: 'anthropic',
      fromOrg: false,
    })
    expect(
      newAnalyzerChoice({ isFree: false, multitenant: false, orgProvider: { provider: 'openai', model: 'gpt-x' } }),
    ).toMatchObject({ mode: 'own', provider: 'openai', model: 'gpt-x', fromOrg: true })
  })

  it('asks on multi-tenant Enterprise when the provider set in Hoop is not one the sidecar runs', () => {
    expect(mode({ isFree: false, multitenant: true, orgProvider: { provider: 'azure-openai', model: 'm' } })).toBe(null)
  })
})

describe('Guardrails', () => {
  const listeners = lanes(['postgres', 'db:5432'], ['http', 'http://api:8080'])

  it('expects the plane to bind each default, or the first only on the free plan', () => {
    expect(planeDefaults(listeners, false)).toEqual({
      postgres: 'sql-block-destructive-ddl',
      http: 'http-block-destructive-verbs',
    })
    expect(planeDefaults(listeners, true)).toEqual({ postgres: 'sql-block-destructive-ddl' })
  })

  it('adds the preset suggestions that run on each protocol, on Enterprise', () => {
    expect(initialGuardrails(listeners, findPreset('app'), false)).toEqual({
      postgres: ['sql-block-destructive-ddl', 'pii-block-secrets'],
      http: ['http-block-destructive-verbs', 'pii-block-secrets'],
    })
    expect(initialGuardrails(listeners, findPreset('app'), true)).toEqual({
      postgres: ['sql-block-destructive-ddl'],
      http: [],
    })
  })

  it('offers the free plan one Guardrail, swappable for a suggestion', () => {
    expect(freeGuardrailSlot(listeners)).toEqual({
      lane: 'postgres',
      options: ['sql-block-destructive-ddl', 'sql-block-unsafe-write', 'pii-block-secrets'],
    })
    expect(freeGuardrailSlot(lanes(['grpc', 'api:50051']))).toBe(null)
  })

  it('adds what the plane did not bind and removes a default the person dropped', () => {
    const bound = [
      { kind: 'guardrail', rule_name: 'sql-block-destructive-ddl', listener_name: 'postgres' },
      { kind: 'guardrail', rule_name: 'http-block-destructive-verbs', listener_name: 'http' },
    ]
    const desired = { postgres: ['sql-block-destructive-ddl', 'pii-block-secrets'], http: ['pii-block-secrets'] }
    expect(guardrailChanges(desired, bound)).toEqual({
      remove: [{ templateId: 'http-block-destructive-verbs', lanes: ['http'] }],
      add: [{ templateId: 'pii-block-secrets', lanes: ['postgres', 'http'] }],
    })
  })
})

describe('Custom', () => {
  const store = () => useSidecarCreateStore.getState()
  const withRows = (...specs) => {
    store().reset()
    store().openProtection({
      isFree: false,
      multitenant: false,
      sidecar: { configuration: { listeners: lanes(...specs) } },
    })
  }

  it('starts with no use case picked and nothing in Custom', () => {
    withRows(['postgres', 'db:5432'])
    expect(store().presetId).toBe(null)
    expect(store().custom).toBe(null)
  })

  it('opens Custom first as a copy of the first use case', () => {
    withRows(['postgres', 'db:5432'])
    store().pickPreset('custom', false)
    expect(store().protection(false).analyzer).toMatchObject({ caller: 'wait', choice: 'balanced' })
  })

  it('takes any edit, and keeps it while the person tries the presets', () => {
    withRows(['postgres', 'db:5432'])
    store().pickPreset('agent', false)
    store().editProtection(false, (p) => ({ ...p, analyzer: { ...p.analyzer, choice: 'strict' } }))
    expect(store().presetId).toBe('custom')
    expect(store().protection(false)).toMatchObject({
      analyzer: { choice: 'strict' },
      guardrails: { postgres: ['sql-block-destructive-ddl', 'sql-block-unsafe-write'] },
    })

    store().pickPreset('people', false)
    expect(store().protection(false)).toEqual({
      guardrails: { postgres: ['sql-block-destructive-ddl'] },
      analyzer: newAnalyzerRule('wait'),
    })

    store().pickPreset('custom', false)
    expect(store().protection(false).analyzer.choice).toBe('strict')
  })

  it('opens as a copy of the preset on screen when nothing was edited', () => {
    withRows(['postgres', 'db:5432'])
    store().pickPreset('app', false)
    store().pickPreset('custom', false)
    expect(store().protection(false)).toMatchObject({
      analyzer: { caller: 'app', choice: 'balanced' },
      guardrails: { postgres: ['sql-block-destructive-ddl', 'pii-block-secrets'] },
    })
  })
})

describe('the Policies step', () => {
  const store = () => useSidecarCreateStore.getState()
  const reported = { listeners: [{ name: 'postgres', protocol: 'postgres' }] }

  it('moves a file-owned configuration to Hoop alone, then the analyzer section before its rule', async () => {
    const calls = []
    const adopted = {
      id: 'sc1',
      name: 'pg',
      configuration: reported,
      bound_rules: [{ kind: 'guardrail', rule_name: 'sql-block-destructive-ddl', listener_name: 'postgres' }],
    }
    api.sidecars.patch.mockImplementation(async (id, body) => {
      calls.push(['patch', id, body])
      return { data: adopted }
    })
    api.analyzer.createRule.mockImplementation(async (body) => calls.push(['rule', body.name]))
    api.guardrails.list.mockResolvedValue({ data: [] })

    store().reset()
    store().openProtection({
      isFree: true,
      multitenant: true,
      sidecar: { id: 'sc1', name: 'pg', configuration: { load_from_disk: true }, reported_configuration: reported },
    })
    store().pickPreset('people', true)
    expect(await store().applyProtection(true)).toBe(true)
    expect(calls).toEqual([
      ['patch', 'sc1', { load_from_disk: false }],
      ['patch', 'sc1', { analyzer: { use_hoop_llm_provider: true } }],
      ['rule', 'pg-analyzer'],
    ])
    expect(store().tasks.map((t) => t.status)).toEqual(['done', 'done', 'done'])
  })

  it("binds one of the org's own rules to the chosen listeners instead of making one", async () => {
    const two = {
      listeners: [
        { name: 'a', protocol: 'postgres' },
        { name: 'b', protocol: 'postgres' },
      ],
    }
    const own = { name: 'team-rule', sidecar_spec: { high: 'block' }, sidecar_targets: [] }
    const sidecar = { id: 'sc2', name: 'two', configuration: two, bound_rules: [] }
    api.sidecars.get.mockResolvedValue({ data: sidecar })
    api.sidecars.patch.mockResolvedValue({ data: sidecar })
    api.analyzer.createRule.mockReset()
    api.analyzer.listRules.mockResolvedValue({ data: { data: [own] } })
    api.analyzer.getRule.mockResolvedValue({ data: own })
    api.analyzer.updateRule.mockResolvedValue({ data: own })
    api.guardrails.list.mockResolvedValue({ data: [] })

    store().reset()
    store().openProtection({ isFree: false, multitenant: true, sidecar })
    store().pickPreset('agent', false)
    store().setAnalyzer({ mode: 'hoop' })
    store().editProtection(false, (p) => ({
      ...p,
      analyzer: { ...p.analyzer, choice: ownRuleChoice('team-rule'), lanes: ['b'] },
    }))
    expect(await store().applyProtection(false)).toBe(true)
    expect(api.analyzer.createRule).not.toHaveBeenCalled()
    expect(api.analyzer.updateRule).toHaveBeenCalledWith(
      'team-rule',
      expect.objectContaining({ sidecar_targets: [{ sidecar_id: 'sc2', listener_name: 'b' }] }),
    )
    expect(store().tasks.find((t) => t.key === 'analyzer')).toMatchObject({ status: 'done' })
  })

  it('stays on the step, with the reason, when Hoop does not take the file over', async () => {
    api.sidecars.patch.mockRejectedValue({ response: { data: { message: 'over the free plan cap' } } })
    store().reset()
    store().openProtection({
      isFree: true,
      multitenant: true,
      sidecar: { id: 'sc1', name: 'pg', configuration: { load_from_disk: true }, reported_configuration: reported },
    })
    expect(await store().applyProtection(true)).toBe(false)
    expect(store().applyError).toMatch('over the free plan cap')
    expect(store().applied).toBe(false)
  })
})
