import catalog from '@guardrail-templates'
import { protocolLabel } from '@/pages/Sidecars/schema'

// sidecar/guardrails/templates.json: the guardrail templates Hoop recommends,
// one default per sidecar protocol. The control plane binds the default to a
// new listener and the TUI writes it into a new config file, from the same
// file. The gallery does not tag the default: a tag says what a template
// protects against (purpose) or which compliance framework it serves.
//
// A template carries a `sidecar` half (the rules a listener runs) and an
// `agent` half (input and output rules a gateway agent runs), or both.

export const FRAMEWORKS = catalog.frameworks
export const PURPOSES = catalog.purposes
export const TEMPLATES = catalog.templates

export const frameworkLabel = (id) => FRAMEWORKS.find((f) => f.id === id)?.label ?? id
export const purposeLabel = (id) => PURPOSES.find((p) => p.id === id)?.label ?? id

// Agent connection subtypes whose catalog key is the sidecar protocol's name.
const PROTOCOL_OF_SUBTYPE = { oracledb: 'oracle', 'web-application': 'http' }

export const protocolOfSubtype = (subtype) => PROTOCOL_OF_SUBTYPE[subtype] ?? subtype

// Agent-only kinds the sidecar schema does not label.
const AGENT_LABELS = {
  dynamodb: 'DynamoDB',
  cassandra: 'Cassandra',
  bigquery: 'BigQuery',
  redis: 'Redis',
  'claude-code': 'Claude Code',
  'aws-cli': 'AWS CLI',
  kubernetes: 'Kubernetes',
  'kubernetes-eks': 'Amazon EKS',
  git: 'Git',
  github: 'GitHub',
  'ruby-on-rails': 'Ruby on Rails',
  python: 'Python',
  'php-artisan': 'PHP Artisan',
  elixir: 'Elixir',
  clojure: 'Clojure',
  nodejs: 'Node.js',
  rdp: 'RDP',
}

export const catalogProtocolLabel = (p) => AGENT_LABELS[p] ?? protocolLabel(p)

// A template's old names (aliases) still resolve: ?template= links and rules
// made before it covered more than one protocol carry them.
const namesOf = (t) => [t.id, ...(t.aliases ?? [])]

export const findTemplate = (id) => (id ? (TEMPLATES.find((t) => namesOf(t).includes(id)) ?? null) : null)

// What the gallery offers. Agent-only templates show only when the org runs
// agents: a sidecar-only org cannot bind them anywhere.
export const availableTemplates = ({ agents }) => TEMPLATES.filter((t) => t.sidecar || agents)

// The protocols the filter lists, in the order the catalog first names them.
export function catalogProtocols(templates) {
  const seen = []
  for (const t of templates) for (const p of t.protocols) if (!seen.includes(p)) seen.push(p)
  return seen
}

// search matches title, summary, protocol and the tags; protocols, purposes
// and frameworks are OR within a list and AND across them.
export function filterTemplates(templates, { search = '', protocols = [], purposes = [], frameworks = [] }) {
  const q = search.trim().toLowerCase()
  return templates.filter((t) => {
    if (protocols.length > 0 && !t.protocols.some((p) => protocols.includes(p))) return false
    if (purposes.length > 0 && !purposes.includes(t.purpose)) return false
    if (frameworks.length > 0 && !(t.compliance ?? []).some((f) => frameworks.includes(f))) return false
    if (!q) return true
    const tags = [purposeLabel(t.purpose), ...(t.compliance ?? []).map(frameworkLabel)]
    const text = [t.title, t.summary, t.why, ...tags, ...t.protocols.map(catalogProtocolLabel)].join(' ').toLowerCase()
    return text.includes(q)
  })
}

// Templates for the preferred protocols first (what a sidecar's listeners
// run), defaults first within each group, then the catalog order.
export function sortTemplates(templates, preferred = []) {
  const rank = (t) =>
    (preferred.length > 0 && !t.protocols.some((p) => preferred.includes(p)) ? 2 : 0) + (t.default ? 0 : 1)
  return [...templates].sort((a, b) => rank(a) - rank(b))
}

// A template as the guardrail editor's `guardrail` prop: the shape a stored
// guardrail has, so the editor's loader reads it like any other.
export function templateToGuardrail(t, extra = {}) {
  return {
    name: t.id,
    description: t.description ?? t.summary,
    input: t.agent?.input ?? { rules: [] },
    output: t.agent?.output ?? { rules: [] },
    sidecar_spec: t.sidecar ?? null,
    connection_ids: [],
    attributes: [],
    ...extra,
  }
}

// A SidecarTargetPicker listenerBlocked for a template: a listener of a
// protocol the template does not run on is offered disabled, with the reason.
export const templateListenerBlocked = (t) => {
  const runsOn = t.protocols.map(catalogProtocolLabel).join(', ')
  return (_sc, l) => (t.protocols.includes(l.protocol) ? null : `This template runs on ${runsOn}`)
}

// The free plan's one Guardrail: a default the control plane bound to a new
// listener, unedited, does not count (the API marks it catalog_default).
export const countsTowardFreePlan = (guardrail) => !guardrail.catalog_default

// The POST /guardrails payload that adds a template as it is.
export function templatePayload(t, { targets = [], connectionIds = [] } = {}) {
  return {
    id: '',
    name: t.id,
    description: t.description ?? t.summary,
    connection_ids: connectionIds,
    attributes: [],
    input: t.agent?.input ?? { rules: [] },
    output: t.agent?.output ?? { rules: [] },
    sidecar_spec: t.sidecar ?? null,
    sidecar_targets: targets,
  }
}

// The activation cards' shape, per agent connection subtype.
export function agentTemplatesForSubtype(subtype) {
  const protocol = protocolOfSubtype(subtype)
  return TEMPLATES.filter((t) => t.agent && t.protocols.includes(protocol)).map((t) => ({
    name: t.id,
    names: namesOf(t),
    title: t.title,
    cardDescription: t.summary,
  }))
}

const list = (items) => {
  const xs = items.map((x) => String(x))
  if (xs.length <= 1) return xs.join('')
  return `${xs.slice(0, -1).join(', ')} and ${xs[xs.length - 1]}`
}
const upper = (xs) => list(xs.map((x) => String(x).toUpperCase()))
const quoted = (xs) => list(xs.map((x) => `"${x}"`))

// describeRule turns a rule into one sentence a person reads without knowing
// the rule vocabulary: "Blocks DROP and TRUNCATE". An agent rule reads the
// same way; `direction` says whether it checks results.
// null while the rule names nothing yet (a new rule in the editor).
// A deferred match denies nothing by itself: it reports a finding and the
// Rego policy decides, so the sentence says that instead of "Blocks".
export function describeRule(rule) {
  const sentence = sentenceOf(rule)
  if (!sentence || rule.action !== 'defer') return sentence
  return `${sentence.replace(/^Blocks /, 'Flags ')}, and the Rego policy decides`
}

function sentenceOf(rule) {
  const subject = {
    operation: rule.operations,
    table: rule.tables,
    deny_words_list: rule.words,
    pattern_match: rule.pattern_regex ? [rule.pattern_regex] : [],
    pii: rule.entities,
    http_resource: rule.resources,
    http_status: rule.statuses,
    grpc_status: rule.statuses,
    mcp_tool: [...(rule.tools ?? []), ...(rule.allow ?? [])],
    mcp_resource: [...(rule.resources ?? []), ...(rule.allow ?? [])],
    mcp_prompt: [...(rule.prompts ?? []), ...(rule.allow ?? [])],
  }[rule.type]
  if (subject && subject.length === 0) return null
  const scope = rule.type !== 'operation' && rule.operations?.length ? ` in ${upper(rule.operations)}` : ''
  const results = rule.direction === 'output' ? ' in results' : ''
  switch (rule.type) {
    case 'operation':
      return `Blocks ${upper(rule.operations ?? [])}`
    case 'table': {
      const access = rule.access === 'write' ? 'writes to' : rule.access === 'read' ? 'reads of' : 'access to'
      return `Blocks ${access} ${list(rule.tables ?? [])}`
    }
    case 'deny_words_list':
      return `Blocks ${quoted(rule.words ?? [])}${scope}${results}`
    case 'pattern_match':
      return `Blocks text that matches a pattern${scope}${results}`
    case 'pii':
      return `Blocks ${list(rule.entities ?? [])}${scope}`
    case 'http_resource': {
      const methods = rule.methods?.length ? `${upper(rule.methods)} ` : ''
      return `Blocks ${methods}requests to ${list(rule.resources ?? [])}`
    }
    case 'http_status':
      return `Hides ${list(rule.statuses ?? [])} responses`
    case 'grpc_status':
      return `Hides ${upper(rule.statuses ?? [])} errors`
    case 'mcp_tool':
      return rule.allow?.length
        ? `Allows only the tools ${list(rule.allow)}`
        : `Blocks the tools ${list(rule.tools ?? [])}`
    case 'mcp_resource':
      return rule.allow?.length
        ? `Allows only the resources ${list(rule.allow)}`
        : `Blocks the resources ${list(rule.resources ?? [])}`
    case 'mcp_prompt':
      return rule.allow?.length
        ? `Allows only the prompts ${list(rule.allow)}`
        : `Blocks the prompts ${list(rule.prompts ?? [])}`
    default:
      return `A ${rule.type} rule`
  }
}

// Every sentence a template's rules make, sidecar half first.
export function describeTemplate(t) {
  const out = (t.sidecar?.rules ?? []).map(describeRule)
  if (out.length === 0) {
    for (const r of t.agent?.input?.rules ?? []) out.push(describeRule(r))
    for (const r of t.agent?.output?.rules ?? []) out.push(describeRule({ ...r, direction: 'output' }))
  }
  return out.filter(Boolean)
}
