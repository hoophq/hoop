import { TRAFFIC_AGENT, TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

// The empty state's line on what a rule reaches, for the traffics an admin can create.
export function ruleHint(traffics) {
  const targets = [
    traffics.includes(TRAFFIC_SIDECAR) && 'sidecar listeners',
    traffics.includes(TRAFFIC_AGENT) && 'Resource Roles',
  ].filter(Boolean)
  if (targets.length === 0) return 'A rule tells AI Analyzer what to do with risky commands.'
  return `A rule tells AI Analyzer what to do with risky commands on your ${targets.join(' and ')}.`
}

// True when every rule the admin can create is an agent rule, which needs the
// gateway provider. A sidecar rule carries its own.
export function needsProviderFirst(traffics) {
  return traffics.length > 0 && traffics.every((t) => t === TRAFFIC_AGENT)
}

const LEVEL_ACTIONS = {
  [TRAFFIC_SIDECAR]: 'allow, warn, hold for approval or block',
  [TRAFFIC_AGENT]: 'allow, block or require an access request',
}

// The actions one traffic offers; Warn is sidecar only, so two traffics name none.
export function levelActionsHint(traffics) {
  const only = traffics.length === 1 ? LEVEL_ACTIONS[traffics[0]] : null
  return only
    ? `Set the action for each risk level: ${only}.`
    : 'Set the action for each risk level, from allowing a command to blocking it.'
}

// The three risk tiers, in render order. `recommended` is pre-selected on a new
// rule and carries the "Recommended" badge.
export const RISK_LEVELS = [
  {
    key: 'low',
    field: 'low_risk',
    legacyField: 'low_risk_action',
    label: 'Low risk',
    description:
      'Activities that appear unlikely to cause significant system, data, or security impact based on intent and structure.',
    recommended: 'allow_execution',
  },
  {
    key: 'medium',
    field: 'medium_risk',
    legacyField: 'medium_risk_action',
    label: 'Medium risk',
    description:
      'Activities that may modify data, configuration, or runtime behavior in a scoped or limited way.',
    recommended: 'require_access_request',
  },
  {
    key: 'high',
    field: 'high_risk',
    legacyField: 'high_risk_action',
    label: 'High risk',
    description:
      'Activities that suggest potentially destructive, irreversible, privilege-altering, or security-sensitive behavior.',
    recommended: 'block_execution',
  },
]

export const REQUIRE_ACCESS_REQUEST = 'require_access_request'

export const FREE_LICENSE_LIMIT_MESSAGE =
  'Your organization has reached AI Analyzer free usage limits. Upgrade to Enterprise to keep your sensitive data protected.'

// The API still returns the deprecated flat `<tier>_risk_action` alongside the
// nested `<tier>_risk`, so both are read, newest shape first.
export function tierFromRisk(riskEvaluation, level) {
  const tier = riskEvaluation?.[level.field]
  return {
    action: tier?.action ?? riskEvaluation?.[level.legacyField] ?? level.recommended,
    ruleName: tier?.access_request_rule_name ?? null,
  }
}

// Every tier of a rule, keyed for the form: { low: {action, ruleName}, ... }.
export function riskFromRule(rule) {
  return Object.fromEntries(
    RISK_LEVELS.map((level) => [level.key, tierFromRisk(rule?.risk_evaluation, level)]),
  )
}

// The rule name only belongs to the payload when the tier actually waits for an
// approval; the other two actions carry no rule.
function buildTier({ action, ruleName }) {
  return action === REQUIRE_ACCESS_REQUEST && ruleName
    ? { action, access_request_rule_name: ruleName }
    : { action }
}

// A require_access_request tier without a rule would be saved as an approval
// gate pointing at nothing, so the form blocks the save until one is picked.
export function hasIncompleteTier(risk) {
  return RISK_LEVELS.some((level) => {
    const tier = risk[level.key]
    return tier.action === REQUIRE_ACCESS_REQUEST && !tier.ruleName
  })
}

export function formToPayload({
  name,
  description,
  connectionNames,
  attributes,
  customPrompt,
  agentic,
  risk,
}) {
  const prompt = customPrompt.trim()
  return {
    name: name.trim(),
    // Both optional fields are sent as null rather than "" when left empty, so
    // the gateway stores an absent value instead of an empty string.
    description: description || null,
    connection_names: connectionNames,
    attributes,
    risk_evaluation: Object.fromEntries(
      RISK_LEVELS.map((level) => [level.field, buildTier(risk[level.key])]),
    ),
    custom_prompt: prompt || null,
    agentic,
  }
}

// The roles a rule reaches: the ones it lists, then the ones that carry one of
// its attributes.
export function rolesInScope(connectionNames, attributeNames, attributes) {
  const selected = new Set(attributeNames)
  const byAttribute = (attributes ?? [])
    .filter((attribute) => selected.has(attribute.name))
    .flatMap((attribute) => attribute.connection_names ?? [])
  return [...new Set([...(connectionNames ?? []), ...byAttribute])]
}

// Access request types the gateway checks on a command, before the analyzer
// runs (accessrequest.OnReceive, models.expandAccessTypes). A "jit" rule gates
// opening a connection, not a command, so it does not take a command first.
const COMMAND_ACCESS_TYPES = new Set(['command', 'jit_command'])

// For each selected resource role, the access request rules that take its
// commands before the analyzer does. A rule covers a role when it names the
// role or shares an attribute with it, as services.GetRuleForConnection reads
// it. Returns [{ connectionName, rules: [{ rule, byName, attributes }] }] in
// selection order, only for covered roles, rules sorted by name. `byName` and
// `attributes` (the shared ones) tell the admin what to remove from the rule.
export function accessRequestOverlap(connectionNames, accessRequestRules, attributes) {
  const commandRules = (accessRequestRules ?? []).filter((rule) =>
    COMMAND_ACCESS_TYPES.has(rule.access_type),
  )
  if (commandRules.length === 0) return []

  const attributesByConnection = new Map()
  for (const attribute of attributes ?? []) {
    for (const name of attribute.connection_names ?? []) {
      if (!attributesByConnection.has(name)) attributesByConnection.set(name, new Set())
      attributesByConnection.get(name).add(attribute.name)
    }
  }

  return [...new Set(connectionNames ?? [])]
    .map((connectionName) => {
      const roleAttributes = attributesByConnection.get(connectionName) ?? new Set()
      const rules = commandRules
        .map((rule) => ({
          rule,
          byName: (rule.connection_names ?? []).includes(connectionName),
          attributes: (rule.attributes ?? []).filter((name) => roleAttributes.has(name)),
        }))
        .filter((match) => match.byName || match.attributes.length > 0)
        .sort((a, b) => a.rule.name.localeCompare(b.rule.name))
      return { connectionName, rules }
    })
    .filter((entry) => entry.rules.length > 0)
}
