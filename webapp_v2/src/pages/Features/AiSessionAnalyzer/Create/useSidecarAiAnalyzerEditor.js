import { useEffect, useMemo, useRef, useState } from 'react'
import { usersService } from '@/services/users'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { showSnackbar } from '@/utils/snackbar'
import {
  AI_RULE_EXISTING,
  AI_RULE_EXISTING_AND_NEW,
  AI_RULE_FEATURES,
  APPROVER_AI,
  APPROVER_HUMAN,
  HANDOFF_ACTION,
  HANDOFF_CHOICES,
  HANDOFF_HOLD,
  REVIEW_ACTION,
  analyzerActionsFor,
  appliesAIRules,
  isHandoffAction,
  isHoldAction,
  readLevelAIRules,
  readLevelApprover,
  readLevelHandoff,
  writeLevelHandoff,
} from '@/pages/sidecarRuleVocabulary'
import { useAiSessionAnalyzerStore } from '../store'
import {
  ROUTING_AI,
  ROUTING_STATIC,
  emptyRouting,
  isRoutingMode,
  notifyToSpec,
  readRouting,
  routingToSpec,
} from './approvalRouting'

const LEVEL_KEYS = ['high', 'medium', 'low']

// A level that can hold (a hold, or a hand-off that allows one) with no
// approvers entry, loaded from a spec whose approval_rule names another rule
// (an imported file's): that rule decides, and this form cannot edit it.
export const APPROVER_RULE = 'approval_rule'

// Who approves one level's hold. A new hold uses the AI agent. A hand-off
// level keeps here the approver of its "Hold for approval" choice. `routing`
// is a human level's "How approval is done" (ENG-663): a new hold lets the
// AI decide. Its `notify` is also the one of a By groups level
// (`approvers.<level>.notify`). `groupsChosen` marks `groups` as a By groups
// selection, stored or made, so an empty one means the administrators and is
// not seeded again.
const emptyEscalate = () => ({ on: false, afterMinutes: 15, groups: [] })

const readEscalate = (raw) => {
  if (!raw || typeof raw !== 'object') return emptyEscalate()
  const sec = Number(raw.after_sec)
  return {
    on: true,
    afterMinutes: sec > 0 ? Math.max(1, Math.round(sec / 60)) : 15,
    groups: Array.isArray(raw.groups) ? raw.groups.filter((g) => typeof g === 'string' && g !== '') : [],
  }
}

const escalateToSpec = (esc) => {
  if (!esc?.on) return null
  const afterSec = Math.round(Number(esc.afterMinutes) * 60)
  const groups = (esc.groups ?? []).map((g) => g.trim()).filter(Boolean)
  if (afterSec < 60 || groups.length === 0) return null
  return { after_sec: afterSec, groups }
}

const emptyApproval = () => ({
  approver: APPROVER_AI,
  groups: [],
  owners: false,
  allGroupsMustApprove: false,
  minApprovals: '',
  distinctApprovers: false,
  forceGroups: [],
  groupsChosen: false,
  prompt: '',
  routing: emptyRouting(),
  escalate: emptyEscalate(),
})
const emptyApprovals = () => Object.fromEntries(LEVEL_KEYS.map((level) => [level, emptyApproval()]))

// A person on By groups with no selection made yet: the one level the form
// fills with every group once they are known.
const unseededStatic = (approval) =>
  approval.approver === APPROVER_HUMAN &&
  approval.routing.mode === ROUTING_STATIC &&
  !approval.owners &&
  approval.groups.length === 0 &&
  !approval.groupsChosen

// An approver is configured once it is chosen and, for a person, once "How
// approval is done" is too. An imported rule's hold is decided by that rule.
export const approverConfigured = (approval) =>
  approval.approver === APPROVER_RULE ||
  approval.approver === APPROVER_AI ||
  (approval.approver === APPROVER_HUMAN && isRoutingMode(approval.routing.mode))

// A hand-off level's prompt and allowed actions (ENG-661). A new one allows all.
const emptyHandoff = () => ({ prompt: '', allowed: HANDOFF_CHOICES.map((c) => c.value) })
const emptyHandoffs = () => Object.fromEntries(LEVEL_KEYS.map((level) => [level, emptyHandoff()]))

// A hand-off is configured once the agent has an action to pick.
export const handoffConfigured = (handoff) => handoff.allowed.length > 0

// One level's AI rule options (ENG-662), per feature: off by default. `rules`
// null allows every library rule; `create` lets the AI create one-time rules.
const emptyAIFeature = () => ({ on: false, rules: null, create: false })
const emptyAIRules = () => Object.fromEntries(AI_RULE_FEATURES.map(({ key }) => [key, emptyAIFeature()]))
const emptyAIRuleLevels = () => Object.fromEntries(LEVEL_KEYS.map((level) => [level, emptyAIRules()]))

// ai_rules.<level> of a stored spec (ENG-662), as the form's per-feature options.
function readAIRules(spec, level) {
  const read = readLevelAIRules(spec, level)
  return Object.fromEntries(
    AI_RULE_FEATURES.map(({ key }) => {
      const opt = read[key]
      if (!opt) return [key, emptyAIFeature()]
      return [key, { on: true, rules: opt.rules, create: opt.mode === AI_RULE_EXISTING_AND_NEW }]
    }),
  )
}

// The AI policy settings card is configured once one feature is on; a level
// uses AI rules when its action applies them and the card is configured.
export const aiPolicyConfigured = (ai) => AI_RULE_FEATURES.some(({ key }) => ai[key].on)
const usesAIRules = (action, ai) => appliesAIRules(action) && aiPolicyConfigured(ai)

// ai_rules.<level>: the features that are on. `rules` is written only for a
// selection that is not every rule: absent allows all.
function aiRulesToSpec(ai) {
  const out = {}
  for (const { key } of AI_RULE_FEATURES) {
    const f = ai[key]
    if (!f.on) continue
    out[key] = { mode: f.create ? AI_RULE_EXISTING_AND_NEW : AI_RULE_EXISTING }
    if (f.rules !== null) out[key].rules = [...f.rules]
  }
  return out
}

// A new rule sets no level: an unset level allows, and a save needs one set.
// `trigger` and `max_calls` have no field since ENG-1157; a stored value is
// kept as it is, so a save does not erase it.
const EMPTY = {
  trigger: null,
  high: '',
  medium: '',
  low: '',
  prompt: '',
  message: '',
  max_calls: null,
  approval_rule: '',
  review_mode: '',
  // No field edits it; kept so a save does not erase what the API set.
  match_ignore: [],
}

// `reviewers` are the groups of the rule's own approval rule. A level that
// can hold with no approvers entry gets them, so it keeps its meaning as a
// human hold.
export function specToForm(spec, ruleName, reviewers) {
  if (!spec) return { ...EMPTY, approval: emptyApprovals(), handoff: emptyHandoffs(), ai: emptyAIRuleLevels() }
  const imported = Boolean(spec.approval_rule) && spec.approval_rule !== ruleName
  const form = {
    trigger: spec.trigger ?? null,
    prompt: spec.prompt ?? '',
    message: spec.message ?? '',
    max_calls: spec.max_calls ?? null,
    approval_rule: spec.approval_rule ?? '',
    review_mode: spec.review_mode ?? '',
    match_ignore: spec.match_ignore ?? [],
    approval: emptyApprovals(),
    handoff: emptyHandoffs(),
    ai: emptyAIRuleLevels(),
  }
  for (const level of LEVEL_KEYS) {
    form.ai[level] = readAIRules(spec, level)
    const action = spec[level] ?? ''
    // An unset level allows; one that sets AI rules shows as Allow, so its
    // options stay in view and are saved.
    form[level] = isHoldAction(action) ? REVIEW_ACTION : action || (usesAIRules('', form.ai[level]) ? 'allow' : '')
    if (isHandoffAction(action)) form.handoff[level] = readLevelHandoff(spec, level)
    if (!canHold(form, level)) continue
    const read = readLevelApprover(spec, level)
    if (read) {
      // Only a person's entry has a way to approve; an AI agent's one turns
      // into a person with no mode yet, like a new hold.
      const human = read.approver === APPROVER_HUMAN
      const { notify, escalate, ...approver } = read
      const routing = human ? readRouting(read.routing, notify) : emptyRouting()
      form.approval[level] = {
        ...emptyApproval(),
        ...approver,
        routing,
        escalate: human ? readEscalate(escalate) : emptyEscalate(),
        groupsChosen: human && routing.mode === ROUTING_STATIC,
      }
    } else if (imported) {
      form.approval[level] = { ...emptyApproval(), approver: APPROVER_RULE }
    } else {
      form.approval[level] = {
        ...emptyApproval(),
        approver: APPROVER_HUMAN,
        groups: reviewers,
        groupsChosen: true,
        routing: emptyRouting(ROUTING_STATIC),
      }
    }
  }
  return form
}

// The recommended setup of a new rule (DES-269). Low risk runs. Medium risk
// goes to an AI agent that allows, warns, blocks or holds; a second AI agent
// decides a hold. High risk waits for a person: the AI selects the approvers
// from every group and notifies them in Slack, in a channel and by direct
// message. Slack notifies only once it is set up, so it is safe to save before.
// Why each default: journeys/sidecar-with-ai-analyzer.md.
const RECOMMENDED_ACTIONS = { low: 'allow', medium: HANDOFF_ACTION, high: REVIEW_ACTION }
const RECOMMENDED_HANDOFF_ALLOWED = ['allow', 'warn', 'block', HANDOFF_HOLD]
const RECOMMENDED_SLACK_DELIVERY = 'both'

const recommendedApproval = () => {
  const routing = emptyRouting(ROUTING_AI)
  routing.notify.slack = { ...routing.notify.slack, on: true, delivery: RECOMMENDED_SLACK_DELIVERY }
  return { ...emptyApproval(), approver: APPROVER_HUMAN, routing }
}

// The recommended part of a form: the level actions, the hand-off and the
// approvers.
const recommendedLevels = () => ({
  ...RECOMMENDED_ACTIONS,
  handoff: { ...emptyHandoffs(), medium: { prompt: '', allowed: [...RECOMMENDED_HANDOFF_ALLOWED] } },
  approval: { ...emptyApprovals(), medium: { ...emptyApproval(), approver: APPROVER_AI }, high: recommendedApproval() },
})

// The denial a new rule starts with. Without a period: on a hold the sidecar
// appends ": <reason>" to it.
const RECOMMENDED_MESSAGE = 'Refused by risk analysis'

export const recommendedForm = () => ({ ...specToForm(null), ...recommendedLevels(), message: RECOMMENDED_MESSAGE })

// A level can hold: its action is a hold, or a hand-off that allows one.
function canHold(f, level) {
  if (isHoldAction(f[level])) return true
  return isHandoffAction(f[level]) && f.handoff[level].allowed.includes(HANDOFF_HOLD)
}

// The approvers of the levels that can hold.
function holdApprovers(f) {
  return new Set(LEVEL_KEYS.filter((level) => canHold(f, level)).map((level) => f.approval[level].approver))
}

// The held levels whose person has no "How approval is done" yet: a save
// has nothing to write for them, so it is refused.
export const humanLevelsWithoutMode = (f) =>
  LEVEL_KEYS.filter(
    (level) =>
      canHold(f, level) && f.approval[level].approver === APPROVER_HUMAN && !isRoutingMode(f.approval[level].routing.mode),
  )

// approvers.<level> (ENG-680). A level an imported approval rule decides has
// no entry: it files under that rule. An AI-routed human level writes its
// routing and no groups: the sidecar refuses both. A By groups level writes
// its own notify, never beside routing, and none when no integration is on.
// A human level with no mode is refused by `save` before this runs
// (humanLevelsWithoutMode).
function approverToSpec(approval) {
  if (approval.approver === APPROVER_HUMAN) {
    const escalate = escalateToSpec(approval.escalate)
    const applyCount = (entry) => {
      const multi = approval.allGroupsMustApprove || Number(approval.minApprovals) > 1
      if (approval.allGroupsMustApprove) {
        entry.all_groups_must_approve = true
      } else if (Number(approval.minApprovals) > 1) {
        entry.min_approvals = Math.round(Number(approval.minApprovals))
      }
      if (multi && approval.distinctApprovers) {
        entry.distinct_approvers = true
      }
      const forceGroups = (approval.forceGroups ?? []).map((g) => g.trim()).filter(Boolean)
      if (forceGroups.length > 0) {
        entry.force_groups = forceGroups
      }
      if (escalate) entry.escalate = escalate
      return entry
    }
    if (approval.routing.mode === ROUTING_AI) {
      const entry = { type: APPROVER_HUMAN, routing: routingToSpec(approval.routing) }
      if (escalate) entry.escalate = escalate
      return entry
    }
    if (approval.routing.mode !== ROUTING_STATIC) return null
    const entry = { type: APPROVER_HUMAN }
    if (approval.owners) entry.owners = true
    if (approval.groups.length > 0) entry.groups = approval.groups
    const notify = notifyToSpec(approval.routing, true)
    if (notify) entry.notify = notify
    return applyCount(entry)
  }
  if (approval.approver === APPROVER_AI) {
    const prompt = approval.prompt.trim()
    return prompt !== '' ? { type: APPROVER_AI, prompt } : { type: APPROVER_AI }
  }
  return null
}

export function formToSpec(f, ruleName) {
  const spec = {}
  if (f.trigger) spec.trigger = f.trigger
  const handoffs = {}
  const approvers = {}
  const aiRules = {}
  for (const level of LEVEL_KEYS) {
    if (f[level] === '') continue
    spec[level] = f[level]
    if (isHandoffAction(f[level])) handoffs[level] = writeLevelHandoff(f.handoff[level])
    const approver = canHold(f, level) ? approverToSpec(f.approval[level]) : null
    if (approver) approvers[level] = approver
    const rules = appliesAIRules(f[level]) ? aiRulesToSpec(f.ai[level]) : {}
    if (Object.keys(rules).length > 0) aiRules[level] = rules
  }
  if (Object.keys(handoffs).length > 0) spec.handoffs = handoffs
  if (Object.keys(approvers).length > 0) spec.approvers = approvers
  if (Object.keys(aiRules).length > 0) spec.ai_rules = aiRules
  if (f.prompt.trim() !== '') spec.prompt = f.prompt.trim()
  if (f.message.trim() !== '') spec.message = f.message.trim()
  if (f.max_calls !== null) spec.max_calls = f.max_calls
  const held = holdApprovers(f)
  // A hold needs an approval rule; the plane keeps one named after this rule.
  // A stored one naming another rule (an imported file's) is kept.
  if (held.size > 0) spec.approval_rule = held.has(APPROVER_RULE) ? f.approval_rule : ruleName
  // Only a level that waits for a person: the AI agent reads no mode.
  if (held.has(APPROVER_RULE) || held.has(APPROVER_HUMAN)) {
    if (f.review_mode !== '') spec.review_mode = f.review_mode
    if (f.match_ignore.length > 0) spec.match_ignore = f.match_ignore
  }
  return spec
}

// The POST or PUT body of a sidecar analyzer rule. The rule form and the
// sidecar Create wizard send the same shape.
export function rulePayload({ name, description, spec, targets, pendingTtlSec, approvalTtlSec }) {
  return {
    name,
    description: description || null,
    // Gateway-only fields.
    connection_names: [],
    risk_evaluation: {
      low_risk_action: 'allow_execution',
      medium_risk_action: 'allow_execution',
      high_risk_action: 'allow_execution',
    },
    agentic: false,
    sidecar_spec: spec,
    sidecar_targets: targets,
    // No reviewers_groups: the gateway derives the rule's own approval rule
    // groups from approvers, and an imported rule keeps its groups.
    pending_ttl_sec: pendingTtlSec,
    approval_ttl_sec: approvalTtlSec,
  }
}

// The API stores seconds; the form shows minutes. An emptied field sends 0,
// which clears the stored limit.
const secToMinutes = (s) => (s ? s / 60 : '')
const minutesToSec = (m) => (m === '' || m == null ? 0 : Math.round(Number(m) * 60))

// The names of one feature's rule_library entries in a sidecar's stored
// document. A mask list that is not a list holds no name, as the gateway reads it.
function sidecarLibraryNames(sidecar, key) {
  const entries = sidecar.configuration?.rule_library?.[key]
  if (!Array.isArray(entries)) return []
  return entries.map((r) => r?.name).filter((n) => typeof n === 'string' && n !== '')
}

// The rule_library entries of one feature that every sidecar of targets holds.
// The gateway accepts these names as it accepts a library rule's
// (ValidateAnalyzerAIRules): an entry only some targets hold is refused. A
// rule bound nowhere, or to a sidecar not in the list, has none.
function targetLibraryEntries(targets, sidecars, key) {
  const ids = [...new Set(targets.map((t) => t.sidecar_id))]
  if (ids.length === 0) return []
  const docs = ids.map((id) => sidecars.find((sc) => sc.id === id || sc.name === id))
  if (docs.some((sc) => !sc)) return []
  const [first, ...rest] = docs.map((sc) => new Set(sidecarLibraryNames(sc, key)))
  const description =
    docs.length === 1 ? `From the file of sidecar ${docs[0].name}` : 'From the file of every target sidecar'
  return [...first]
    .filter((name) => rest.every((names) => names.has(name)))
    .sort((a, b) => a.localeCompare(b))
    .map((name) => ({ name, description }))
}

// Shared by the rule page and the sidecar dialog. `targets` seeds a new rule's listeners.
export function useSidecarAiAnalyzerEditor({ rule: stored, ruleName, isEdit, targets: seed = [], onSaved, onDeleted }) {
  const submitting = useAiSessionAnalyzerStore((s) => s.submitting)
  const createRule = useAiSessionAnalyzerStore((s) => s.createRule)
  const updateRule = useAiSessionAnalyzerStore((s) => s.updateRule)
  const deleteRule = useAiSessionAnalyzerStore((s) => s.deleteRule)
  const sidecars = useSidecarStore((s) => s.sidecars)
  const ruleLibrary = useAiSessionAnalyzerStore((s) => s.ruleLibrary)
  const ruleLibraryStatus = useAiSessionAnalyzerStore((s) => s.ruleLibraryStatus)
  const fetchRuleLibrary = useAiSessionAnalyzerStore((s) => s.fetchRuleLibrary)
  const fetchRoutingIntegrations = useAiSessionAnalyzerStore((s) => s.fetchRoutingIntegrations)

  const [name, setName] = useState(stored?.name ?? '')
  const [description, setDescription] = useState(stored?.description ?? '')
  const [targets, setTargets] = useState(stored?.sidecar_targets ?? seed)
  // Groups of the rule's own approval rule: an older spec's bare hold reads them.
  // A new rule starts from the recommended setup.
  const [form, setForm] = useState(() =>
    stored ? specToForm(stored.sidecar_spec, stored.name, stored.reviewers_groups ?? []) : recommendedForm(),
  )
  const set = (patch) => setForm((f) => ({ ...f, ...patch }))
  // A level that starts to hold or hand off gets the default approver, not a
  // stale imported one. Between a hold and a hand-off the approver stays: both
  // read approvers.<level>, and with no entry both file under approval_rule.
  const setLevelAction = (level, action) =>
    setForm((f) => {
      const holds = (a) => isHoldAction(a) || isHandoffAction(a)
      const fresh = holds(action) && !holds(f[level])
      const keep = f.approval[level].approver !== APPROVER_RULE
      const approval = fresh && !keep ? { ...f.approval, [level]: emptyApproval() } : f.approval
      return { ...f, [level]: action, approval }
    })
  // A level set to "By groups" before the groups loaded gets every group once
  // the list arrives (routingModePatch seeds from an empty option list),
  // unless the editor picks groups first. A level that is no longer a person
  // on By groups when the list arrives is not seeded; routingModePatch and
  // setApprover seed it when it returns.
  const groupsLoaded = useRef(false)
  const awaitingGroups = useRef(new Set())
  const setApproval = (level, patch) => {
    if ('groups' in patch) awaitingGroups.current.delete(level)
    if (patch.routing?.mode === ROUTING_STATIC && patch.groups?.length === 0 && !groupsLoaded.current) {
      awaitingGroups.current.add(level)
    }
    setForm((f) => ({ ...f, approval: { ...f.approval, [level]: { ...f.approval[level], ...patch } } }))
  }
  const setHandoffPrompt = (level, prompt) =>
    setForm((f) => ({ ...f, handoff: { ...f.handoff, [level]: { ...f.handoff[level], prompt } } }))
  // The last allowed action cannot be removed: the sidecar refuses an empty list.
  const setAllowed = (level, value, checked) =>
    setForm((f) => {
      const current = f.handoff[level].allowed
      if (!checked && current.length === 1 && current[0] === value) return f
      const next = new Set(current)
      if (checked) next.add(value)
      else next.delete(value)
      const allowed = HANDOFF_CHOICES.map((c) => c.value).filter((v) => next.has(v))
      return { ...f, handoff: { ...f.handoff, [level]: { ...f.handoff[level], allowed } } }
    })
  // Picking the approver a level already has changes nothing. A person's
  // groups are seeded when "How approval is done" is set (routingModePatch),
  // or here when a person on By groups returns with no selection made.
  const setApprover = (level, approver) => {
    if (form.approval[level].approver === approver) return
    setForm((f) => {
      const current = { ...f.approval[level], approver }
      if (unseededStatic(current) && groupsLoaded.current && groupOptions.length > 0) {
        current.groups = [...groupOptions].sort()
        current.groupsChosen = true
      }
      return { ...f, approval: { ...f.approval, [level]: current } }
    })
  }
  // The rules a level's feature may name: the library's and the target
  // sidecars' own (targetLibraryEntries).
  const sidecarLibrary = useMemo(
    () => Object.fromEntries(AI_RULE_FEATURES.map(({ key }) => [key, targetLibraryEntries(targets, sidecars, key)])),
    [targets, sidecars],
  )
  const knownRulesFor = (key) => {
    const library = ruleLibrary[key]
    const names = new Set(library.map((r) => r.name))
    return [...library, ...sidecarLibrary[key].filter((r) => !names.has(r.name))]
  }
  // Plus the level's stored names neither holds, so they can be unselected.
  const aiRuleOptionsFor = (level, key) => {
    const known = knownRulesFor(key)
    const names = new Set(known.map((r) => r.name))
    const stale = (form.ai[level][key].rules ?? [])
      .filter((n) => !names.has(n))
      .map((name) => ({
        name,
        description:
          'No rule of your list with sidecar rules has this name, nor does the file of every target sidecar. Unselect it to save: the gateway refuses this name.',
      }))
    return [...known, ...stale]
  }
  const setAIFeature = (level, key, patch) =>
    setForm((f) => ({
      ...f,
      ai: { ...f.ai, [level]: { ...f.ai[level], [key]: { ...f.ai[level][key], ...patch } } },
    }))
  // A selection that is exactly the known rules, loaded and non-empty, is
  // "all" (null), which also covers the rules added later: the sidecar
  // applies every rule it serves. Anything else, an empty selection or one
  // with stale names included, stays a list. "Select all" is the explicit way
  // to choose all.
  const toggleAIRule = (level, key, name) => {
    const options = aiRuleOptionsFor(level, key).map((r) => r.name)
    const current = form.ai[level][key].rules
    const next = new Set(current ?? options)
    if (next.has(name)) next.delete(name)
    else next.add(name)
    const known = knownRulesFor(key)
    const all =
      ruleLibraryStatus === 'success' &&
      known.length > 0 &&
      next.size === known.length &&
      known.every((r) => next.has(r.name))
    setAIFeature(level, key, { rules: all ? null : options.filter((n) => next.has(n)) })
  }
  // A limit is sent only after an edit, so a save that does not touch it keeps
  // the stored value.
  const [pendingMinutes, setPendingMinutes] = useState(secToMinutes(stored?.pending_ttl_sec))
  const [approvalMinutes, setApprovalMinutes] = useState(secToMinutes(stored?.approval_ttl_sec))
  const [pendingTouched, setPendingTouched] = useState(false)
  const [approvalTouched, setApprovalTouched] = useState(false)
  const editPendingMinutes = (v) => {
    setPendingMinutes(v)
    setPendingTouched(true)
  }
  const editApprovalMinutes = (v) => {
    setApprovalMinutes(v)
    setApprovalTouched(true)
  }
  const [groupOptions, setGroupOptions] = useState([])
  // Like ruleLibraryStatus: the candidate card collapses a full selection to
  // "all" only once the org's groups are known.
  const [groupsStatus, setGroupsStatus] = useState('loading')

  useEffect(() => {
    let cancelled = false
    // A level still waiting gets every group; one the editor changed since does not.
    const settle = (options) => {
      groupsLoaded.current = true
      const waiting = [...awaitingGroups.current]
      awaitingGroups.current = new Set()
      if (waiting.length === 0 || options.length === 0) return
      setForm((f) => {
        const approval = { ...f.approval }
        for (const level of waiting) {
          const current = approval[level]
          if (unseededStatic(current)) {
            approval[level] = { ...current, groups: [...options].sort(), groupsChosen: true }
          }
        }
        return { ...f, approval }
      })
    }
    usersService
      .listGroups()
      .then(({ data }) => {
        if (cancelled) return
        const options = Array.isArray(data) ? data : []
        setGroupOptions(options)
        setGroupsStatus('success')
        settle(options)
      })
      .catch(() => {
        if (cancelled) return
        setGroupsStatus('error')
        settle([])
      })
    return () => {
      cancelled = true
    }
  }, [])

  useEffect(() => {
    fetchRuleLibrary()
  }, [fetchRuleLibrary])

  // The integrations an AI-routed level can notify through: once per form.
  useEffect(() => {
    fetchRoutingIntegrations()
  }, [fetchRoutingIntegrations])

  const actions = useMemo(() => analyzerActionsFor(), [])

  const canSubmit = name.trim() !== '' && !submitting
  // Plus the level's stored ones, so a removed group can still be unselected.
  const groupOptionsFor = (level) => {
    const { groups, routing } = form.approval[level]
    return [...new Set([...groupOptions, ...groups, ...(routing.candidates ?? [])])].sort()
  }
  const approvers = holdApprovers(form)
  // A person decides: the hold waits, so its mode applies.
  const waits = approvers.has(APPROVER_HUMAN) || approvers.has(APPROVER_RULE)
  // Time limits belong to this rule's own reviews, not an imported rule's.
  const humanHold = approvers.has(APPROVER_HUMAN)

  const save = async () => {
    if (!canSubmit) return false
    const spec = formToSpec(form, name.trim())
    if (!spec.high && !spec.medium && !spec.low) {
      showSnackbar({ level: 'error', text: 'Set an action for at least one risk level.' })
      return false
    }
    const [missing] = humanLevelsWithoutMode(form)
    if (missing) {
      showSnackbar({ level: 'error', text: `Select how approval is done for ${missing} risk.` })
      return false
    }
    const payload = rulePayload({
      name: name.trim(),
      description,
      spec,
      targets,
      pendingTtlSec: humanHold && pendingTouched ? minutesToSec(pendingMinutes) : undefined,
      approvalTtlSec: humanHold && approvalTouched ? minutesToSec(approvalMinutes) : undefined,
    })
    const { ok, error } = isEdit ? await updateRule(ruleName, payload) : await createRule(payload)
    if (ok) {
      showSnackbar({ level: 'success', text: isEdit ? 'Rule updated.' : 'Rule created.' })
      onSaved?.()
      return true
    }
    showSnackbar({ level: 'error', text: error?.response?.data?.message || 'Failed to save the rule.' })
    return false
  }

  const remove = async () => {
    const { ok, error } = await deleteRule(ruleName)
    if (ok) {
      showSnackbar({ level: 'success', text: 'Rule deleted.' })
      onDeleted?.()
      return true
    }
    showSnackbar({ level: 'error', text: error?.response?.data?.message || 'Failed to delete the rule.' })
    return false
  }

  return {
    isEdit,
    name,
    setName,
    description,
    setDescription,
    targets,
    setTargets,
    form,
    set,
    setLevelAction,
    setApproval,
    setHandoffPrompt,
    setAllowed,
    setApprover,
    groupOptionsFor,
    groupsStatus,
    ruleLibraryStatus,
    aiRuleOptionsFor,
    setAIFeature,
    toggleAIRule,
    pendingMinutes,
    editPendingMinutes,
    approvalMinutes,
    editApprovalMinutes,
    waits,
    humanHold,
    actions,
    canSubmit,
    submitting,
    save,
    remove,
  }
}
