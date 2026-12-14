import { aiSessionAnalyzerService } from '@/services/aiSessionAnalyzer'
import { dataMaskingService } from '@/services/dataMasking'
import { guardrailsService } from '@/services/guardrails'
import { templatePayload } from '@/features/GuardrailCatalog/catalog'
import { analyzerBlocked, laneFeatureBlocked } from './config'

// Guardrail and masking rules are addressed by id, analyzer rules by name.
export const RULE_APIS = {
  guardrails: {
    kind: 'guardrail',
    list: async () => (await guardrailsService.list()).data ?? [],
    get: (rule) => guardrailsService.get(rule.id),
    update: (rule, body) => guardrailsService.update(rule.id, body),
  },
  'data-masking': {
    kind: 'datamasking',
    list: async () => (await dataMaskingService.list()).data ?? [],
    get: (rule) => dataMaskingService.get(rule.id),
    update: (rule, body) => dataMaskingService.update(rule.id, body),
  },
  'ai-analyzer': {
    kind: 'analyzer',
    // The analyzer list answers a paginated envelope.
    list: async () => (await aiSessionAnalyzerService.listRules()).data?.data ?? [],
    get: (rule) => aiSessionAnalyzerService.getRule(rule.name),
    update: (rule, body) => aiSessionAnalyzerService.updateRule(rule.name, body),
  },
}

// A rule binds to listeners, never to a sidecar, so the sidecar level fans out.
export function targetLanes(sidecar, listener, featureKey) {
  const config = sidecar.configuration
  if (featureKey === 'ai-analyzer' && analyzerBlocked(config)) return []
  return (listener ? [listener] : (config?.listeners ?? []))
    .filter((l) => l?.name && !laneFeatureBlocked(l.protocol, featureKey))
    .map((l) => l.name)
}

// Why Add is not offered for a feature, or null: no section for the analyzer,
// or no lane in reach that can carry the feature.
export function addBlocked(sidecar, listener, featureKey) {
  if (featureKey === 'ai-analyzer' && analyzerBlocked(sidecar.configuration)) {
    return analyzerBlocked(sidecar.configuration)
  }
  if (targetLanes(sidecar, listener, featureKey).length > 0) return null
  const lanes = listener ? [listener] : (sidecar.configuration?.listeners ?? [])
  return lanes.map((l) => laneFeatureBlocked(l?.protocol, featureKey)).find(Boolean) ?? null
}

export const lanesAsTargets = (sidecar, lanes) =>
  lanes.map((listener_name) => ({ sidecar_id: sidecar.id, listener_name }))

// The lanes in scope that run one of the template's protocols. A sidecar-wide
// add on a mixed sidecar binds the Postgres template to its Postgres lanes only.
export function lanesFor(template, sidecar, lanes) {
  const byName = new Map((sidecar.configuration?.listeners ?? []).map((l) => [l.name, l]))
  return lanes.filter((name) => template.protocols.includes(byName.get(name)?.protocol))
}

export function boundCount(boundRules, kind, ruleName, lanes) {
  const on = new Set(
    (boundRules ?? []).filter((b) => b.kind === kind && b.rule_name === ruleName).map((b) => b.listener_name),
  )
  return lanes.filter((l) => on.has(l)).length
}

// Targets on other sidecars are kept: the API replaces the whole set.
function withLanes(targets, sidecar, lanes, on) {
  const kept = (targets ?? []).filter((t) => !(t.sidecar_id === sidecar.id && lanes.includes(t.listener_name)))
  return on ? [...kept, ...lanesAsTargets(sidecar, lanes)] : kept
}

// Adds a catalog template to `lanes`: binds the org's rule of the template's
// name when there is one (`existing`, which an admin may have edited), or
// creates the rule from the catalog. The error, or null.
export async function addTemplate(template, sidecar, lanes, existing) {
  if (existing) {
    const failed = await applyBindings(RULE_APIS.guardrails, sidecar, lanes, [{ rule: existing, on: true }])
    return failed[0]?.error ?? null
  }
  try {
    await guardrailsService.create(templatePayload(template, { targets: lanesAsTargets(sidecar, lanes) }))
    return null
  } catch (err) {
    return err
  }
}

export const ruleErrorMessage = (error) =>
  error?.response?.data?.message || error?.message || 'Hoop refused the change.'

// The record read back whole plus the new targets, since PUT replaces every
// field it names. One request per rule, nothing atomic; failures are returned.
export async function applyBindings(api, sidecar, lanes, changes) {
  const failed = []
  // Unbinds first: a listener runs one analyzer, so a replacement is refused
  // while the old one is still bound.
  const ordered = [...changes].sort((a, b) => Number(a.on) - Number(b.on))
  for (const { rule, on } of ordered) {
    try {
      const { data: stored } = await api.get(rule)
      await api.update(rule, {
        ...stored,
        // Required by the analyzer API even when empty; the read can answer null.
        ...(api.kind === 'analyzer' ? { connection_names: stored.connection_names ?? [] } : {}),
        sidecar_targets: withLanes(stored.sidecar_targets, sidecar, lanes, on),
      })
    } catch (error) {
      failed.push({ rule, error })
    }
  }
  return failed
}
