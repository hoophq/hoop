// The sidecar's own rule vocabulary, for the three sidecar rule forms.
//
// It is NOT the gateway's. The two products share three feature names and
// nothing under them: the gateway masks through a DLP provider with entity
// groups and a score threshold, a sidecar masks a decoded response frame with
// entities or column names and a strategy; the gateway knows two guardrail
// rule types, a sidecar knows seven; the gateway's analyzer answers
// allow_execution / block_execution, a sidecar's answers allow / warn / block
// / defer. The docs say so outright:
// hoop.dev/docs/features/data-masking — "That is a different implementation".
//
// Source of truth, in order: the daemon's own Go types, then
// hoop.dev/docs/setup/configuration/hoop-sidecar/{policy-rules,config-file,
// risk-analysis} and protocols/ssh/configuration. The gateway validates every
// save against those same Go types, so anything wrong here is refused with the
// daemon's own message rather than saved.

// ---------------------------------------------------------------------------
// Guardrails
// ---------------------------------------------------------------------------

// The rule types, with the fields each one reads. `protocols` narrows
// which lanes may carry it: a sidecar REFUSES a rule its lane cannot read,
// at startup, rather than skipping it at evaluation.
//
// No prose here. What each type matches on is the docs' job, and the form
// links to them — a paragraph per type made the page unreadable and still
// said less than the reference does.
export const GUARDRAIL_RULE_TYPES = [
  {
    value: 'operation',
    label: 'Operation',
    fields: ['operations'],
  },
  {
    value: 'table',
    label: 'Table',
    fields: ['tables', 'access', 'require_table_match'],
    deniedOn: ['ssh'],
  },
  {
    value: 'deny_words_list',
    label: 'Deny words',
    fields: ['words'],
  },
  {
    value: 'pattern_match',
    label: 'Pattern match',
    fields: ['pattern_regex'],
  },
  {
    value: 'pii',
    label: 'PII',
    fields: ['entities'],
  },
  {
    value: 'http_resource',
    label: 'HTTP resource',
    fields: ['resources', 'methods'],
    protocols: ['http'],
  },
  {
    value: 'http_status',
    label: 'HTTP status',
    fields: ['statuses', 'methods'],
    protocols: ['http'],
  },
  {
    // The gRPC twin of http_status, and it reads a trailer rather than a
    // header: a gRPC call answers 200 and carries its real outcome in
    // grpc-status, so http_status matches nothing on these lanes. Spanner is
    // here too — it is GoogleSQL over the same gRPC transport, so the same
    // status metadata is on its statements.
    value: 'grpc_status',
    label: 'gRPC status',
    fields: ['statuses'],
    protocols: ['grpc', 'spanner'],
  },
  {
    // Sets one of the two: `tools` denies, `allow` lets only those through.
    // It matches a tools/call only, so `call` is its one operations scope.
    value: 'mcp_tool',
    label: 'MCP tool',
    fields: ['tools', 'allow'],
    protocols: ['mcp'],
    scope: ['call'],
  },
  {
    // A resources/read, by URI.
    value: 'mcp_resource',
    label: 'MCP resource',
    fields: ['resources', 'allow'],
    protocols: ['mcp'],
    scope: ['get'],
  },
  {
    // A prompts/get, by prompt name.
    value: 'mcp_prompt',
    label: 'MCP prompt',
    fields: ['prompts', 'allow'],
    protocols: ['mcp'],
    scope: ['get'],
  },
]

// Every operations value, by the protocol that produces it. The field is the
// whole match on an `operation` rule and a SCOPE on every other type — which
// is load-bearing on an SSH lane, where exec_line's text is a command,
// env_set's is a variable name and every sftp_*'s is a path.
export const OPERATIONS = {
  sql: [
    'select', 'insert', 'update', 'delete', 'merge', 'create', 'drop', 'alter',
    'truncate', 'grant', 'revoke', 'copy', 'call', 'show', 'set', 'begin',
    'commit', 'rollback', 'explain', 'other', 'unknown',
  ],
  http: ['get', 'post', 'put', 'patch', 'head', 'options', 'connect', 'trace'],
  ssh: [
    'exec_line', 'env_set', 'sftp_read', 'sftp_write', 'sftp_remove',
    'sftp_rename', 'sftp_mkdir', 'sftp_rmdir', 'sftp_list', 'sftp_stat',
    'sftp_setstat', 'sftp_symlink',
  ],
  // call is a tools/call, get a resources/read or prompts/get, show a list.
  mcp: ['call', 'get', 'show'],
}

// Which operations family a listener protocol produces.
export function operationsFor(protocol) {
  const p = (protocol ?? '').toLowerCase()
  if (p === 'ssh') return OPERATIONS.ssh
  if (p === 'mcp') return OPERATIONS.mcp
  if (p === 'http' || p === 'grpc') return OPERATIONS.http
  return OPERATIONS.sql
}

export const TABLE_ACCESS = [
  { value: '', label: 'Read or write' },
  { value: 'read', label: 'Read only' },
  { value: 'write', label: 'Write only' },
]

export const GUARDRAIL_ACTIONS = [
  { value: '', label: 'Deny the statement' },
  { value: 'defer', label: 'Report a finding, let Rego decide' },
]

// The two lists of each MCP rule type: `deny` names the key that denies,
// `allow` lets only its globs through.
export const MCP_RULE_LISTS = {
  mcp_tool: {
    deny: 'tools',
    label: 'Tools',
    names: 'Tool names',
    lists: [
      { value: 'deny', label: 'Deny these tools' },
      { value: 'allow', label: 'Allow only these tools' },
    ],
    placeholder: { deny: '*delete*', allow: 'get_*' },
    description:
      '* matches any run of characters; case counts. A tool the rule refuses is also left out of tools/list; when Rego decides, it stays.',
  },
  mcp_resource: {
    deny: 'resources',
    label: 'Resources',
    names: 'Resource URIs',
    lists: [
      { value: 'deny', label: 'Deny these resources' },
      { value: 'allow', label: 'Allow only these resources' },
    ],
    placeholder: { deny: 'file:///etc/*', allow: 'file:///srv/public/*' },
    description:
      '* matches any run of characters; case counts. A URI is also judged with its escapes decoded and its dot segments resolved. A resource the rule refuses is also left out of resources/list; when Rego decides, it stays.',
  },
  mcp_prompt: {
    deny: 'prompts',
    label: 'Prompts',
    names: 'Prompt names',
    lists: [
      { value: 'deny', label: 'Deny these prompts' },
      { value: 'allow', label: 'Allow only these prompts' },
    ],
    placeholder: { deny: '*secret*', allow: 'review_*' },
    description:
      '* matches any run of characters; case counts. A prompt the rule refuses is also left out of prompts/list; when Rego decides, it stays.',
  },
}

// The rule key a picked MCP list edits.
export const mcpListKey = (type, list) => (list === 'allow' ? 'allow' : MCP_RULE_LISTS[type]?.deny)

// The sidecar refuses an MCP rule whose picked list is empty.
export const mcpListFilled = (rule) => (rule[mcpListKey(rule.type, rule.mcpList)] ?? []).some((v) => v.trim() !== '')

// ---------------------------------------------------------------------------
// Data masking
// ---------------------------------------------------------------------------

// The `help` here stays, unlike the guardrail types': a before/after on a real
// value is what an operator picks a strategy on, and no label can carry it.
export const MASK_STRATEGIES = [
  { value: 'redact', label: 'Redact' },
  { value: 'mask', label: 'Mask' },
  { value: 'partial', label: 'Partial' },
  { value: 'hash', label: 'Hash' },
]

// The value every preview rewrites: a card number, because it is what an
// operator pictures, and sixteen digits make a keep_last of four read at a
// glance.
const MASK_SAMPLE = '4111111111111111'

// The real first 16 hex digits of sha256(MASK_SAMPLE). A made-up digest in a
// field that invites the reader to check it is worse than no example.
const MASK_SAMPLE_DIGEST = '9bbef19476623ca5'

// The daemon's own defaults (sidecar/pii/alcatraz/masker.go), for the two
// fields the form leaves empty to inherit them.
export const DEFAULT_MASK_CHAR = '*'
export const DEFAULT_KEEP_LAST = 4

// maskPreview renders what the lane would return for MASK_SAMPLE.
//
// It reproduces the masker's operators rather than approximating them, so an
// operator reading the field learns the real rule. The one worth seeing is
// `partial`: it masks only LETTERS AND DIGITS before the tail and leaves
// separators in place, because a separator is format rather than data. And a
// keep_last at or above the value's length masks the whole thing instead of
// passing it through — the safe end, and the opposite of what "keep this many"
// suggests.
export function maskPreview(strategy, { maskChar, keepLast } = {}) {
  const ch = maskChar || DEFAULT_MASK_CHAR
  const chars = [...MASK_SAMPLE]

  switch (strategy) {
    case 'redact':
      return `${MASK_SAMPLE} → [REDACTED:CREDIT_CARD]`
    case 'mask':
      // Every character, separators included, with the rune count preserved.
      return `${MASK_SAMPLE} → ${ch.repeat(chars.length)}`
    case 'partial': {
      // Zero is not zero. The daemon reads an unset keep_last as the default,
      // and `omitempty` means a 0 never reaches it as a 0 anyway — so an
      // operator who types 0 expecting the whole value masked gets the last
      // four in the clear. The preview shows that rather than describing it.
      const raw = Number(keepLast)
      const keep = Number.isFinite(raw) && raw > 0 ? raw : DEFAULT_KEEP_LAST
      const cut = keep >= chars.length ? chars.length : chars.length - keep
      const out = chars
        .map((c, i) => (i >= cut ? c : /[\p{L}\p{N}]/u.test(c) ? ch : c))
        .join('')
      return `${MASK_SAMPLE} → ${out}`
    }
    case 'hash':
      return `${MASK_SAMPLE} → sha256:${MASK_SAMPLE_DIGEST} (equal inputs still join)`
    default:
      return ''
  }
}

// An ssh lane rewrites a byte stream in place, so only a length-preserving
// strategy can run there. The gateway refuses the rest with the daemon's own
// message; this is what keeps the form from offering them in the first place.
export const SSH_ONLY_STRATEGY = 'mask'

// ---------------------------------------------------------------------------
// AI analyzer
// ---------------------------------------------------------------------------

// An unset level and an explicit `allow` do the same thing; an unset one
// stays out of the served document. The form shows an unset level as the
// select's placeholder, so the list carries one "Allow" only.
export const ANALYZER_ACTIONS = [
  { value: 'allow', label: 'Allow', description: 'Run with no check' },
  { value: 'warn', label: 'Warn', description: 'Run and show a warning' },
  { value: 'block', label: 'Block', description: 'Stop the statement' },
  { value: 'defer', label: 'Defer to Rego', description: 'Let a Rego policy decide' },
]

// The action that holds a statement for approval. `require_approval` is the
// newer spelling of the same action; the plane serves `require_review`.
export const REVIEW_ACTION = 'require_review'
const HOLD_ACTIONS = new Set([REVIEW_ACTION, 'require_approval'])
export const isHoldAction = (action) => HOLD_ACTIONS.has(action)

// The action that lets an AI agent select a level's action from the level's
// `handoffs.<level>.allowed_actions` (ENG-661).
export const HANDOFF_ACTION = 'ai-handoff'
export const isHandoffAction = (action) => action === HANDOFF_ACTION

// analyzerActionsFor lists the level actions, the hold and the hand-off included.
export function analyzerActionsFor() {
  return [
    ...ANALYZER_ACTIONS,
    { value: REVIEW_ACTION, label: 'Hold for approval', description: 'Wait for an AI agent or human to approve' },
    { value: HANDOFF_ACTION, label: 'Hand off to AI agent', description: 'Let an AI agent select an action' },
  ]
}

// The actions a hand-off agent may select, from least to most restrictive.
// The hold is spelled `require_approval`, as the sidecar reads it.
export const HANDOFF_HOLD = 'require_approval'
export const HANDOFF_CHOICES = [
  { value: 'allow', label: 'Allow', description: 'Run with no check' },
  { value: 'warn', label: 'Warn', description: 'Run and show a warning' },
  { value: 'block', label: 'Block', description: 'Stop the statement' },
  { value: HANDOFF_HOLD, label: 'Hold for approval', description: 'Wait for an AI agent or human to approve' },
]
const HANDOFF_VALUES = HANDOFF_CHOICES.map((c) => c.value)

// readLevelHandoff reads `handoffs.<level>` of a stored analyzer spec for an
// `ai-handoff` level: {allowed (in HANDOFF_CHOICES order, `require_review`
// read as the hold), prompt}. A missing entry, or a missing
// `allowed_actions`, allows all four, as the sidecar reads it. Unknown values
// are dropped; when none is left, the most restrictive action stays.
export function readLevelHandoff(spec, level) {
  const entry = spec?.handoffs?.[level]
  const known = entry != null && typeof entry === 'object'
  const prompt = known && typeof entry.prompt === 'string' ? entry.prompt : ''
  if (!known || entry.allowed_actions == null) return { allowed: [...HANDOFF_VALUES], prompt }
  const names = Array.isArray(entry.allowed_actions) ? entry.allowed_actions : []
  const set = new Set(names.map((n) => (isHoldAction(n) ? HANDOFF_HOLD : n)))
  const allowed = HANDOFF_VALUES.filter((v) => set.has(v))
  return { allowed: allowed.length > 0 ? allowed : ['block'], prompt }
}

// writeLevelHandoff renders a form's hand-off as `handoffs.<level>`. It
// always writes the explicit list, so a saved spec never relies on absence.
export function writeLevelHandoff(handoff) {
  const prompt = handoff.prompt.trim()
  return prompt !== '' ? { allowed_actions: [...handoff.allowed], prompt } : { allowed_actions: [...handoff.allowed] }
}

// Who decides a held statement of one risk level (ENG-680): the
// `approvers.<level>.type` of an analyzer spec.
export const APPROVER_AI = 'ai_agent'
export const APPROVER_HUMAN = 'human'
export const APPROVERS = [
  { value: APPROVER_AI, label: 'AI agent', description: 'A second AI agent checks the request and rejects it when in doubt. No person is necessary.' },
  { value: APPROVER_HUMAN, label: 'Human', description: 'A person approves or rejects the request. AI can select groups.' },
]

// readLevelApprover reads `approvers.<level>` of a stored analyzer spec. It is
// null when the level has no entry: the spec's approval_rule decides that hold.
// `routing` is the human level's AI routing (ENG-663) as stored, else null.
// `notify` is how a human level with groups tells its approvers, else null.
export function readLevelApprover(spec, level) {
  const entry = spec?.approvers?.[level]
  if (entry?.type === APPROVER_HUMAN) {
    return {
      approver: APPROVER_HUMAN,
      groups: entry.groups ?? [],
      owners: Boolean(entry.owners),
      allGroupsMustApprove: Boolean(entry.all_groups_must_approve),
      minApprovals: Number(entry.min_approvals) > 0 ? Number(entry.min_approvals) : '',
      distinctApprovers: Boolean(entry.distinct_approvers),
      forceGroups: Array.isArray(entry.force_groups) ? entry.force_groups : [],
      prompt: '',
      routing: entry.routing ?? null,
      notify: entry.notify ?? null,
      escalate: entry.escalate ?? null,
    }
  }
  if (entry?.type === APPROVER_AI) {
    return {
      approver: APPROVER_AI,
      groups: [],
      owners: false,
      allGroupsMustApprove: false,
      minApprovals: '',
      distinctApprovers: false,
      forceGroups: [],
      prompt: entry.prompt ?? '',
      routing: null,
      notify: null,
      escalate: null,
    }
  }
  return null
}

// The AI rule options of a risk level (ENG-662), in `ai_rules.<level>` of an
// analyzer spec: the guardrail and data masking rules the AI may apply to a
// statement, and whether it may create a one-time rule. `key` is the field of
// `ai_rules.<level>`; `license` the license feature the plane checks at the save.
export const AI_RULE_EXISTING = 'existing_only'
export const AI_RULE_EXISTING_AND_NEW = 'existing_and_new'
export const AI_RULE_FEATURES = [
  { key: 'guardrails', label: 'Guardrails', description: 'Block or limit risky statements', license: 'guardrails' },
  { key: 'mask', label: 'Data Masking', description: 'Hide sensitive data in results', license: 'data-masking' },
]

// The actions that apply AI rules. Block refuses the statement first, and the
// sidecar refuses `ai_rules` on block and defer. An unset level allows.
const AI_RULE_ACTIONS = new Set(['', 'allow', 'warn', HANDOFF_ACTION])
export const appliesAIRules = (action) => AI_RULE_ACTIONS.has(action ?? '') || isHoldAction(action)

// One feature's options: null when the level does not set it. `rules` null
// allows every library rule of that kind.
function readAIRuleOptions(value) {
  if (value == null || typeof value !== 'object' || Array.isArray(value)) return null
  return {
    mode: value.mode === AI_RULE_EXISTING_AND_NEW ? AI_RULE_EXISTING_AND_NEW : AI_RULE_EXISTING,
    rules: Array.isArray(value.rules) ? value.rules : null,
  }
}

// readLevelAIRules reads `ai_rules.<level>` of a stored analyzer spec:
// {guardrails, mask}, each null when unset.
export function readLevelAIRules(spec, level) {
  const entry = spec?.ai_rules?.[level]
  return { guardrails: readAIRuleOptions(entry?.guardrails), mask: readAIRuleOptions(entry?.mask) }
}

// How a held statement answers its client. Hold is the sidecar's default, so
// the form stores nothing for it.
export const REVIEW_MODE_HOLD = 'hold'
export const REVIEW_MODES = [
  { value: REVIEW_MODE_HOLD, label: 'Wait for the decision (hold)' },
  { value: 'return', label: 'Deny at once, run again after approval (return)' },
]

// ---------------------------------------------------------------------------
// Shared
// ---------------------------------------------------------------------------

// Entity types both the guardrail `pii` rule and a mask rule name. The
// detector supports more; these are the ones worth offering, and the field
// accepts anything the operator types. PERSON, LOCATION, ORGANIZATION and
// NRP come from the NER model, so a sidecar refuses them without `pii.ner`.
export const ENTITY_TYPES = [
  'EMAIL_ADDRESS', 'CREDIT_CARD', 'IBAN_CODE', 'PHONE_NUMBER', 'IP_ADDRESS',
  'US_SSN', 'BR_CPF', 'BR_CNPJ', 'AWS_ACCESS_KEY', 'PRIVATE_KEY',
  'PERSON', 'LOCATION', 'ORGANIZATION', 'NRP', 'DATE_TIME', 'URL',
]

// ruleTypesFor narrows the type list to what a set of bound listeners can all
// carry. Binding to one ssh lane and one postgres lane leaves the types both
// accept, which is the honest answer: a rule reaching a lane that refuses it
// takes that whole sidecar's configuration down at its next restart.
export function ruleTypesFor(protocols) {
  const lanes = protocols.filter(Boolean).map((p) => p.toLowerCase())
  if (lanes.length === 0) return GUARDRAIL_RULE_TYPES
  return GUARDRAIL_RULE_TYPES.filter((t) => {
    if (t.deniedOn?.some((p) => lanes.includes(p))) return false
    if (t.protocols && !lanes.every((p) => t.protocols.includes(p))) return false
    return true
  })
}
