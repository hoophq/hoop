import { agentTemplatesForSubtype } from '@/features/GuardrailCatalog/catalog'
import { MASKING_TEMPLATES } from '@/pages/Features/DataMasking/templates'
import { AI_ANALYZER_TEMPLATES_BY_SUBTYPE } from '@/pages/Features/AiSessionAnalyzer/templates'

// Ported from webapp/src/webapp/features/activation_journey (templates.cljs,
// subs.cljs). The order is a product requirement: Guardrails, Live Data
// Masking, AI Session Analyzer.
export const FEATURES = [
  {
    feature: 'guardrails',
    label: 'Guardrails',
    bannerCta: 'Apply Guardrail',
    genericDescription: 'Create custom rules to guide and protect usage within your resources.',
    createPath: '/guardrails/new',
    listPath: '/guardrails',
    connectionsParam: 'ids',
  },
  {
    feature: 'masking',
    label: 'Live Data Masking',
    bannerCta: 'Activate Live Data Masking',
    genericDescription:
      'Matches PII in query results and redacts it before the response reaches the client.',
    createPath: '/features/data-masking/new',
    listPath: '/features/data-masking',
    connectionsParam: 'ids',
  },
  {
    feature: 'ai-analyzer',
    label: 'AI Analyzer',
    bannerCta: 'Activate AI Analyzer',
    genericDescription:
      'Reviews every session for suspicious activity. Stops operations that exceed your risk limit.',
    createPath: '/features/ai-session-analyzer/rules/new',
    listPath: '/features/ai-session-analyzer',
    connectionsParam: 'names',
  },
]

// Whether each feature can run here. A feature that cannot links to its list
// page, which explains what is missing.
export function providerGates({ hasRedactCredentials, redactProvider, providerOk }) {
  return {
    guardrails: Boolean(hasRedactCredentials),
    masking: redactProvider === 'mspresidio',
    'ai-analyzer': Boolean(providerOk),
  }
}

// Templates carry the ?template= id in `name`; masking keeps it in `id`.
function templatesFor(feature, subtype) {
  if (feature === 'guardrails') return agentTemplatesForSubtype(subtype)
  if (feature === 'ai-analyzer') return AI_ANALYZER_TEMPLATES_BY_SUBTYPE[subtype] ?? []
  return MASKING_TEMPLATES.map((t) => ({ ...t, name: t.id }))
}

function enabledForRoles(feature, rules, { connectionIds, connectionNames }) {
  if (feature === 'ai-analyzer') {
    const names = new Set(connectionNames)
    return rules.some((rule) => (rule.connection_names ?? []).some((n) => names.has(n)))
  }
  const ids = new Set(connectionIds)
  return rules.some((rule) => (rule.connection_ids ?? []).some((id) => ids.has(id)))
}

const configuredNamesOf = (rules) => new Set(rules.map((r) => r.name))

const nextTemplate = (templates, configuredNames) =>
  templates.find((t) => !(t.names ?? [t.name]).some((n) => configuredNames.has(n)))

// One card, decided in order:
// 1. feature already enabled for a created role → done card, links to the list
// 2. provider gate fails → list page, no template
// 3. free plan and the feature configured → locked, Talk to Sales
// 4. free plan → first recommended template
// 5. enterprise → next template not configured yet (by rule name)
// 6. enterprise, all configured → create page, no template
function buildCard({ feature, label, genericDescription }, templates, ctx) {
  const { free, gateOk, enabled, configured, configuredNames } = ctx
  if (enabled) {
    return {
      feature,
      enabled: true,
      badge: { label: 'Enabled', color: 'green' },
      title: label,
      description: 'Already enabled for this Resource Role.',
      cta: { kind: 'list', label: `Go to ${label}` },
    }
  }
  const template = free ? templates[0] : nextTemplate(templates, configuredNames)
  const locked = gateOk && free && configured
  let cta
  if (!gateOk) cta = { kind: 'list', label: `Go to ${label}` }
  else if (locked) cta = { kind: 'talk-to-sales', label: 'Talk to Sales' }
  else if (template) cta = { kind: 'create-with-template', label: `Go to ${label}`, templateId: template.name }
  else cta = { kind: 'create', label: `Go to ${label}` }
  let badge = null
  if (locked) badge = { label: 'Upgrade to unlock', color: 'gray' }
  else if (free) badge = { label: 'Included in free plan', color: 'green' }
  return {
    feature,
    locked,
    badge,
    title: template?.title ?? label,
    description: template?.cardDescription ?? genericDescription,
    cta,
  }
}

// lists: { guardrails, masking, 'ai-analyzer' } rule arrays; gates: same keys,
// whether the feature's provider is set up.
export function buildCards({ subtype, free, gates, lists, connectionIds, connectionNames }) {
  return FEATURES.map((info) => {
    const rules = lists[info.feature] ?? []
    return buildCard(info, templatesFor(info.feature, subtype), {
      free,
      gateOk: Boolean(gates[info.feature]),
      enabled: enabledForRoles(info.feature, rules, { connectionIds, connectionNames }),
      configured: rules.length > 0,
      configuredNames: configuredNamesOf(rules),
    })
  })
}

// The promotable templates in feature order, skipping a feature without its
// provider or already enabled for the role. On the free plan a configured
// feature is skipped too: its card is locked.
function templateBanner({ subtype, free, gates, lists, connectionIds, connectionNames, index }) {
  const candidates = FEATURES.flatMap(({ feature, label, bannerCta }) => {
    const rules = lists[feature] ?? []
    const templates = templatesFor(feature, subtype)
    const template = free
      ? rules.length === 0 && templates[0]
      : nextTemplate(templates, configuredNamesOf(rules))
    if (!gates[feature] || !template) return []
    if (enabledForRoles(feature, rules, { connectionIds, connectionNames })) return []
    return [
      {
        variant: 'template',
        feature,
        label,
        bannerCta,
        title: template.title,
        description: template.cardDescription,
        templateId: template.name,
      },
    ]
  })
  return candidates.length > 0 ? candidates[index % candidates.length] : null
}

// The banner above a run's output, or null. Admins only. The free plan always
// sees one: "unlock" until a run, then the templates in turn. Enterprise sees
// nothing before a run or once dismissed, then a template, or "protect" while
// a feature is still off for the role.
export function terminalBanner({ admin, free, executed, dismissed, ready, ...ctx }) {
  if (!admin) return null
  if (free) {
    const banner = executed && ready ? templateBanner({ ...ctx, free }) : null
    return banner ? { ...banner, secondary: 'see-all' } : { variant: 'unlock' }
  }
  if (!executed || dismissed || !ready) return null
  const banner = templateBanner({ ...ctx, free })
  if (banner) return { ...banner, secondary: 'not-now' }
  const allEnabled = FEATURES.every(({ feature }) =>
    enabledForRoles(feature, ctx.lists[feature] ?? [], ctx),
  )
  return allEnabled ? null : { variant: 'protect' }
}

// Where a card's button goes. The created roles ride along in ?connections=.
export function ctaPath(card, { connectionIds, connectionNames }) {
  const info = FEATURES.find((f) => f.feature === card.feature)
  if (card.cta.kind === 'list') return info.listPath
  if (card.cta.kind === 'create') return info.createPath
  const params = new URLSearchParams({ template: card.cta.templateId })
  const connections = info.connectionsParam === 'ids' ? connectionIds : connectionNames
  if (connections.length > 0) params.set('connections', connections.join(','))
  return `${info.createPath}?${params.toString()}`
}
