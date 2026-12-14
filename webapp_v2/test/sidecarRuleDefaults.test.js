import { describe, expect, it, vi } from 'vitest'

// The editor module reaches the stores and services on import; the form
// helpers under test are pure.
vi.mock('@/services/users', () => ({ usersService: { listGroups: vi.fn() } }))
vi.mock('@/services/accessRequests', () => ({ accessRequestsService: {} }))
vi.mock('@/services/aiSessionAnalyzer', () => ({ aiSessionAnalyzerService: {} }))
vi.mock('@/services/attributes', () => ({ attributesService: {} }))
vi.mock('@/services/dataMasking', () => ({ dataMaskingService: {} }))
vi.mock('@/services/guardrails', () => ({ guardrailsService: {} }))
vi.mock('@/services/reviews', () => ({ reviewsService: {} }))
vi.mock('@/services/sidecars', () => ({ sidecarsService: {} }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar: vi.fn() }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))
vi.mock('@/stores/useSidecarStore', () => ({ useSidecarStore: () => [] }))

const { recommendedForm, formToSpec, humanLevelsWithoutMode, rulePayload } = await import(
  '@/pages/Features/AiSessionAnalyzer/Create/useSidecarAiAnalyzerEditor'
)

// journeys/sidecar-with-ai-analyzer.md, "Defaults and why". A change here is a
// change to that journey: update its table in the same PR.
describe('a new sidecar rule', () => {
  it('saves the journey defaults with only a name', () => {
    const form = recommendedForm()
    expect(humanLevelsWithoutMode(form)).toEqual([])
    const spec = formToSpec(form, 'new-rule')
    expect(spec.low).toBe('allow')
    expect(spec.medium).toBe('ai-handoff')
    expect(spec.high).toBe('require_review')
    expect(spec.handoffs.medium.allowed_actions).toEqual(['allow', 'warn', 'block', 'require_approval'])
    expect(spec.approvers.medium.type).toBe('ai_agent')
    // A person approves, the AI routes (`routing` is set), Slack notifies in a
    // channel and by direct message.
    expect(spec.approvers.high).toEqual({ type: 'human', routing: { notify: { slack: { delivery: 'both' } } } })
    expect(spec.message).toBe('Refused by risk analysis')
    expect(spec.prompt).toBeUndefined()
  })
})

// The rule form and the sidecar Create wizard send this body.
describe('a sidecar rule payload', () => {
  it('carries the sidecar half and empty gateway fields', () => {
    const spec = formToSpec(recommendedForm(), 'r')
    const targets = [{ sidecar_id: 's', listener_name: 'postgres' }]
    expect(rulePayload({ name: 'r', description: '', spec, targets })).toEqual({
      name: 'r',
      description: null,
      connection_names: [],
      risk_evaluation: {
        low_risk_action: 'allow_execution',
        medium_risk_action: 'allow_execution',
        high_risk_action: 'allow_execution',
      },
      agentic: false,
      sidecar_spec: spec,
      sidecar_targets: targets,
      pending_ttl_sec: undefined,
      approval_ttl_sec: undefined,
    })
  })
})
