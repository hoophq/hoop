import {
  AI_RULE_FEATURES,
  APPROVER_HUMAN,
  MCP_RULE_LISTS,
  appliesAIRules,
  isHandoffAction,
  isHoldAction,
  readLevelAIRules,
  readLevelApprover,
  readLevelHandoff,
} from '@/pages/sidecarRuleVocabulary'
import { FEATURES, FEATURE_ORDER } from './config'
import {
  SOURCE_DISTRIBUTED,
  SOURCE_INHERITED,
  SOURCE_LISTENER,
  guardrailMatchers,
  guardrailMode,
  laneAnalyzer,
  maskRules,
  resolveOPA,
} from './resolve'

// `listener` null reads the sidecar's defaults plus every distributed rule;
// a listener reads what that lane resolves to plus the rules bound to its name.

// The rule types of sidecar/policy a guardrail list can show. The agent runs
// only deny_words_list and pattern_match (utils/ruleSupport.js).
const RULE_TYPE_LABELS = {
  deny_words_list: 'Deny words',
  pattern_match: 'Pattern match',
  operation: 'Operation',
  table: 'Table',
  pii: 'PII',
  http_resource: 'HTTP resource',
  http_status: 'HTTP status',
  grpc_status: 'gRPC status',
  mcp_tool: 'MCP tool',
  mcp_resource: 'MCP resource',
  mcp_prompt: 'MCP prompt',
}

// LaneAnalyzerConfig.HighRisk/MediumRisk/LowRisk (sidecar/daemon/analyzer.go).
// An unset level allows, so a level nobody named is left out.
const RISK_ACTIONS = {
  allow: 'allows',
  warn: 'warns',
  block: 'blocks',
  defer: 'reports',
}

// How a level with groups tells its approvers (`approvers.<level>.notify`):
// "Slack direct message". A delivery the plane does not know is dm there.
const NOTIFY_LABELS = { slack: 'Slack', teams: 'Teams' }
const DELIVERY_LABELS = { channel: 'channel', both: 'direct message and channel' }
function notifyDetail(notify) {
  if (notify == null || typeof notify !== 'object' || Array.isArray(notify)) return ''
  return Object.entries(notify)
    .map(([key, route]) => `${NOTIFY_LABELS[key] ?? key} ${DELIVERY_LABELS[route?.delivery] ?? 'direct message'}`)
    .join(' and ')
}

// Who approves a hold: the block's approval rule, the AI agent, or the members
// of some groups, which an AI agent selects with AI routing (ENG-663). `sep`
// follows "Human": ": " in a level, " " inside a hand-off list.
function approverDetail(read, sep) {
  if (!read) return 'approval rule'
  if (read.approver !== APPROVER_HUMAN) return 'AI agent'
  const count = read.allGroupsMustApprove
    ? ', all groups'
    : Number(read.minApprovals) > 1
      ? `, min ${read.minApprovals}`
      : ''
  const esc =
    read.escalate?.after_sec && Array.isArray(read.escalate?.groups) && read.escalate.groups.length > 0
      ? `; escalates to ${read.escalate.groups.join(', ')} after ${Math.round(read.escalate.after_sec / 60)}m`
      : ''
  if (read.routing) {
    const candidates = Array.isArray(read.routing.candidates) ? read.routing.candidates : []
    return `Human${sep}AI routing from ${candidates.length > 0 ? candidates.join(', ') : 'all groups'}${count}${esc}`
  }
  const notify = notifyDetail(read.notify)
  const who = read.owners
    ? ['Sidecar owners', ...read.groups].join(', ')
    : read.groups.length > 0
      ? read.groups.join(', ')
      : 'administrators'
  return `Human${sep}${who}${count}${notify ? ` by ${notify}` : ''}${esc}`
}

// A held level names its approver in `approvers.<level>` (ENG-680). A hold
// with no entry is decided through the block's approval rule. A hand-off
// lists in `handoffs.<level>` the actions its agent may select (ENG-661).
function riskAction(spec, level) {
  const action = spec[level] ?? ''
  const read = readLevelApprover(spec, level)
  if (isHandoffAction(action)) {
    const { allowed } = readLevelHandoff(spec, level)
    const parts = allowed.map((a) => (isHoldAction(a) ? `hold: ${approverDetail(read, ' ')}` : a))
    return `hand-off (${parts.join(', ')})`
  }
  if (!isHoldAction(action)) return RISK_ACTIONS[action || 'allow'] ?? action
  return `hold (${approverDetail(read, ': ')})`
}

// The AI rule features `ai_rules.<level>` sets (ENG-662), named as their keys.
// A block or defer level ignores them, so they are not shown there.
function aiRuleKeys(spec, level) {
  if (!appliesAIRules(spec[level])) return []
  const ai = readLevelAIRules(spec, level)
  return AI_RULE_FEATURES.map(({ key }) => key).filter((key) => ai[key])
}

function riskDetail(spec, level) {
  const ai = aiRuleKeys(spec, level)
  const action = riskAction(spec, level)
  return ai.length > 0 ? `${action} + AI rules (${ai.join(', ')})` : action
}

const MASK_STRATEGY_LABELS = {
  redact: 'Redact',
  mask: 'Mask',
  partial: 'Partial',
  hash: 'Hash',
}

const FEATURE_KIND = {
  'ai-analyzer': 'analyzer',
  'data-masking': 'datamasking',
  guardrails: 'guardrail',
}

const join = (v) => (Array.isArray(v) && v.length > 0 ? v.join(', ') : null)

// The part of a rule that says what it matches. Each type reads its own
// fields and ignores the rest (policy.Rule is one struct for all nine).
function ruleMatcher(rule) {
  switch (rule.type) {
    case 'operation':
      return join(rule.operations)
    case 'table': {
      const tables = join(rule.tables)
      if (!tables) return null
      return rule.access ? `${tables} (${rule.access})` : tables
    }
    case 'deny_words_list':
      return join(rule.words)
    case 'pattern_match':
      return rule.pattern_regex || null
    case 'pii':
      return join(rule.entities)
    case 'http_resource':
      return [join(rule.methods), join(rule.resources)].filter(Boolean).join(' ') || null
    case 'http_status':
    case 'grpc_status':
      return [join(rule.methods), join(rule.statuses)].filter(Boolean).join(' ') || null
    case 'mcp_tool':
    case 'mcp_resource':
    case 'mcp_prompt': {
      if (join(rule.allow)) return `allow only ${join(rule.allow)}`
      const denied = join(rule[MCP_RULE_LISTS[rule.type].deny])
      return denied ? `deny ${denied}` : null
    }
    default:
      return null
  }
}

function guardrailDetail(rule) {
  return [RULE_TYPE_LABELS[rule.type] ?? rule.type, ruleMatcher(rule)].filter(Boolean).join(' · ')
}

function maskDetail(rule) {
  const target = join(rule.columns) || join(rule.entities) || rule.entity || null
  const strategy = MASK_STRATEGY_LABELS[rule.strategy] ?? MASK_STRATEGY_LABELS.redact
  // keep_last only means anything to the partial strategy; its default is 4.
  const keepLast = rule.strategy === 'partial' ? `keep last ${rule.keep_last ?? 4}` : null
  return [target, strategy, keepLast].filter(Boolean).join(' · ')
}

// A lane's `analyzer` block and a deprecated `ai_analysis` rule carry the same
// six keys (specFromRule, sidecar/daemon/analyzer.go), so one reader serves both.
function analyzerDetail(spec) {
  const any = spec.trigger?.any?.length
  const exclude = spec.trigger?.exclude?.length
  const trigger = [spec.trigger?.operations, spec.trigger?.tables, spec.trigger?.resources]
    .map(join)
    .concat(any ? `${any} combined condition${any > 1 ? 's' : ''}` : null)
    .filter(Boolean)
    .join(', ')
  const excluded = exclude ? `${exclude} exclusion${exclude > 1 ? 's' : ''}` : null
  const risks = ['high', 'medium', 'low']
    .filter((level) => spec[level] || aiRuleKeys(spec, level).length > 0)
    .map((level) => `${level}: ${riskDetail(spec, level)}`)
  const prompt = spec.prompt ? 'custom prompt' : null
  // An omitted trigger is not "nothing": declaring the analyzer is the opt-in.
  return [trigger || 'Every statement', excluded, ...risks, prompt].filter(Boolean).join(' · ')
}

// Where distributed rules are read from: the whole sidecar when there is no
// listener, that lane's name otherwise. A lane with no name gets none — the
// name is the only handle a binding has, so nothing can be bound to it — and
// must not fall through to the sidecar-wide list.
const scopeOf = (listener) => (listener == null ? null : listener.name || '')

// Seen from the sidecar itself, its top-level rules are its own, not inherited.
export const SOURCE_SIDECAR = 'sidecar'
const sourceOf = (listener, source) => (listener == null && source === SOURCE_INHERITED ? SOURCE_SIDECAR : source)

// The binding carries no rule body, so a row is the name and where it goes.
function distributedRules(boundRules, listener, kind) {
  const scope = scopeOf(listener)
  if (scope === '') return []
  const rows = (boundRules ?? []).filter((b) => b.kind === kind && (scope === null || b.listener_name === scope))
  if (scope !== null) {
    return rows.map((b) => ({ id: `cp-${b.rule_name}`, name: b.rule_name, source: SOURCE_DISTRIBUTED }))
  }
  const lanes = new Map()
  for (const b of rows) {
    if (!lanes.has(b.rule_name)) lanes.set(b.rule_name, [])
    lanes.get(b.rule_name).push(b.listener_name)
  }
  return [...lanes].map(([name, names]) => ({
    id: `cp-${name}`,
    name,
    source: SOURCE_DISTRIBUTED,
    detail: `On ${names.join(', ')}`,
  }))
}

function guardrailRows(listener, config, boundRules) {
  const own = guardrailMatchers(listener, config).map((entry, i) => ({
    id: `${entry.rule.name}-${i}`,
    name: entry.rule.name,
    detail: guardrailDetail(entry.rule),
    source: sourceOf(listener, entry.source),
    // action: "defer" reports a finding instead of denying.
    flag: entry.rule.action === 'defer' ? 'Report only' : null,
  }))
  return [...distributedRules(boundRules, listener, FEATURE_KIND.guardrails), ...own]
}

function maskRows(listener, config, boundRules) {
  const own = maskRules(listener, config).map((entry, i) => ({
    id: `${entry.rule.name}-${i}`,
    name: entry.rule.name,
    detail: maskDetail(entry.rule),
    source: sourceOf(listener, entry.source),
  }))
  return [...distributedRules(boundRules, listener, FEATURE_KIND['data-masking']), ...own]
}

function analyzerRows(listener, config, boundRules) {
  const { block, deprecated } = laneAnalyzer(listener, config)
  const rows = distributedRules(boundRules, listener, FEATURE_KIND['ai-analyzer'])
  if (block) {
    rows.push({ id: 'analyzer-block', name: 'Analyzer', detail: analyzerDetail(block), source: SOURCE_LISTENER })
  }
  for (const [i, entry] of deprecated.entries()) {
    rows.push({
      id: `${entry.rule.name}-${i}`,
      name: entry.rule.name,
      detail: analyzerDetail(entry.rule),
      source: sourceOf(listener, entry.source),
      // Still runs, through the same builder the block does. Marked because
      // the rule form carries no per-lane overrides and the block does.
      flag: 'Deprecated',
    })
  }
  return rows
}

const ROWS = {
  'ai-analyzer': analyzerRows,
  'data-masking': maskRows,
  guardrails: guardrailRows,
}

function summary(key, rules) {
  if (rules.length === 0) return 'No rule configured'
  if (key === 'ai-analyzer' && rules.length === 1 && rules[0].id === 'analyzer-block') return 'Configured'
  return `${rules.length} ${rules.length === 1 ? 'rule' : 'rules'}`
}

// The rules each listener writes for itself, as rows of the sidecar-level
// card, "On <listener>". A document Hoop owns keeps them too: POST and PUT
// store it as sent, and only an adopted file is split into rule items.
function laneRows(key, config) {
  const rows = []
  for (const lane of config?.listeners ?? []) {
    // A lane's guardrails.mode overrides the card's mode for its rules, so a row says so.
    const laneMode = key === 'guardrails' ? guardrailMode(lane, config) : null
    const mode = laneMode !== guardrailMode(null, config) ? laneMode : null
    for (const row of ROWS[key](lane, config, [])) {
      if (row.source !== SOURCE_LISTENER) continue
      rows.push({ ...row, id: `${lane.name}-${row.id}`, detail: `On ${lane.name}`, mode })
    }
  }
  return rows
}

// A rule an attribute on the sidecar reaches (a Compliance Pack). The gateway
// resolves where it runs; a row says why it does not run somewhere.
export const SOURCE_ATTRIBUTE = 'attribute'

export const ATTRIBUTE_SKIP_LABELS = {
  agent_only: 'Gateway only',
  config_file: 'Config file',
  not_for_protocol: 'Other protocol',
  refused_on_listener: 'Not supported here',
  analyzer_conflict: 'Analyzer already set',
  over_plan_limit: 'Over plan limit',
  mask_in_config: 'Own masking',
  needs_upgrade: 'Needs upgrade',
  no_ai_model: 'Needs AI model',
  mask_overlap: 'Already masked',
}

const ATTRIBUTE_SKIP_DETAILS = {
  agent_only: 'Runs on gateway connections only',
  config_file: 'This Sidecar runs its config file',
  not_for_protocol: 'Written for another protocol',
  refused_on_listener: 'The Sidecar cannot run it on this listener',
  analyzer_conflict: 'The listener runs another analyzer rule',
  over_plan_limit: 'Your plan runs one rule of this kind per Sidecar',
  mask_in_config: 'The listener masks with its own rules',
  needs_upgrade: 'Upgrade the Sidecar to run it',
  no_ai_model: 'Add an AI model to this Sidecar to run it',
  mask_overlap: 'Other masking rules on the listener already mask this data',
}

const skipDetail = (reason) => ATTRIBUTE_SKIP_DETAILS[reason] ?? reason

// Each reason once, with the listeners it applies to: "Not on api: Written
// for another protocol".
function skippedByReason(skipped) {
  const byReason = new Map()
  for (const s of skipped) byReason.set(s.reason, [...(byReason.get(s.reason) ?? []), s.listener])
  return [...byReason].map(([reason, listeners]) => `Not on ${listeners.join(', ')}: ${skipDetail(reason)}`).join('. ')
}

function attributeRows(attributeRules, listener, kind) {
  const scope = scopeOf(listener)
  if (scope === '') return []
  const rows = []
  for (const r of attributeRules ?? []) {
    if (r.kind !== kind) continue
    const runs = scope === null ? r.listeners : r.listeners.filter((l) => l === scope)
    // A rule for another protocol does not concern that listener, so it is
    // left out, not flagged: the pack panel counts these.
    const skipped = (scope === null ? r.skipped : r.skipped.filter((s) => s.listener === scope)).filter(
      (s) => s.reason !== 'not_for_protocol',
    )
    if (runs.length === 0 && skipped.length === 0) continue
    const reason = runs.length === 0 ? skipped[0].reason : null
    const oneReason = skipped.every((s) => s.reason === skipped[0]?.reason)
    let detail = null
    if (scope !== null) detail = reason ? skipDetail(reason) : null
    else if (runs.length === 0) detail = oneReason ? skipDetail(reason) : skippedByReason(skipped)
    else detail = [`On ${runs.join(', ')}`, skipped.length > 0 && skippedByReason(skipped)].filter(Boolean).join('. ')
    rows.push({
      id: `attr-${r.attribute_name}-${r.rule_name}`,
      name: r.rule_name,
      detail,
      flag: reason ? (ATTRIBUTE_SKIP_LABELS[reason] ?? reason) : null,
      source: SOURCE_ATTRIBUTE,
      attribute: r.attribute_name,
    })
  }
  return rows
}

// defaultsOnly leaves the lanes' own rules out: what a new listener inherits.
// attributeRules are the sidecar's `attribute_rules`.
export function featureList(listener, config, boundRules, { defaultsOnly = false, attributeRules = [] } = {}) {
  return FEATURE_ORDER.map((key) => {
    const rules = ROWS[key](listener, config, boundRules)
    if (!defaultsOnly) rules.push(...attributeRows(attributeRules, listener, FEATURE_KIND[key]))
    if (listener == null && !defaultsOnly) rules.push(...laneRows(key, config))
    return {
      ...FEATURES[key],
      rules,
      summary: summary(key, rules),
      mode: key === 'guardrails' ? guardrailMode(listener, config) : null,
    }
  })
}

export { resolveOPA }

export function opaSummary(opa) {
  return [opa.url, opa.fail_open ? 'allows on failure' : 'denies on failure', opa.gate && 'gates the analyzer']
    .filter(Boolean)
    .join(' · ')
}

// Whether a lane writes its own `opa` key. Null inherits like an absent key
// (resolve.js); `{}` is the opt-out, so it counts as the lane's own.
export const overridesOPA = (listener) => listener?.opa !== undefined && listener?.opa !== null

// Chips only when the lane has a rule of its own or a distributed one; a lane
// running nothing but the sidecar's defaults reads "Inherited policy".
export function listenerPolicies(listener, config, boundRules) {
  const on = featureList(listener, config, boundRules).filter((f) => f.rules.length > 0)
  const own = on.some((f) => f.rules.some((r) => r.source !== SOURCE_INHERITED))
  return { features: own ? on.map((f) => f.key) : [], inheritedOnly: on.length > 0 && !own }
}
