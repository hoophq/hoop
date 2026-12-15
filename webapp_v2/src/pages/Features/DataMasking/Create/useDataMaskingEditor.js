import { useMemo, useState } from 'react'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import { maskingAgentBlockers } from '@/utils/ruleSupport'
import { DEFAULT_KEEP_LAST, MASK_STRATEGIES, SSH_ONLY_STRATEGY } from '@/pages/sidecarRuleVocabulary'
import { useDataMaskingStore } from '../store'
import { normalizeEntityName, rulesToSave, scoreToPercent, targetProtocols } from '../helpers'
import { hasMaskingAgentHalf } from '@/utils/ruleTraffic'

const newKey = () => Math.random().toString(36).slice(2)

export const emptyRule = () => ({
  key: newKey(),
  name: '',
  match: 'entities',
  entities: [],
  columns: [],
  strategy: 'redact',
  keep_last: DEFAULT_KEEP_LAST,
  mask_char: '',
})

export const emptyCustomEntity = () => ({ key: newKey(), name: '', regex: '' })

// The spec is the UI's truth; without one, each agent entity group becomes a
// rule masked in place, the closest sidecar strategy to what a DLP provider does.
function loadRules(stored) {
  const spec = stored?.sidecar_spec?.rules
  const rules = spec
    ? spec.map((r) => ({
        ...emptyRule(),
        ...r,
        match: (r.columns ?? []).length > 0 ? 'columns' : 'entities',
        strategy: r.strategy || 'redact',
        keep_last: r.keep_last ?? DEFAULT_KEEP_LAST,
        mask_char: r.mask_char ? String.fromCodePoint(r.mask_char) : '',
        key: newKey(),
      }))
    : (stored?.supported_entity_types ?? []).map((entry) => ({
        ...emptyRule(),
        name: entry.name,
        entities: entry.entity_types ?? entry.values ?? [],
        strategy: 'mask',
      }))
  return rules.length > 0 ? rules : [emptyRule()]
}

// The agent's entity groups: one per named entity rule. Column rules are the sidecar's.
const agentEntities = (rules) =>
  rules
    .filter((r) => r.name.trim() !== '' && maskingAgentBlockers(r).length === 0)
    .map((r) => ({ name: r.name.trim().toUpperCase(), entity_types: r.entities }))

// Whether the stored agent entity groups are what the loaded list writes.
// They differ when the API or Terraform set the two halves apart; saving
// then rewrites the agent half, which the form says before it does.
// A rule with no agent half at all (the sidecar default, a gallery template)
// runs on sidecars only: nothing was set apart, so there is nothing to say.
function agentHalfDiffersFrom(stored, rules) {
  if (!stored?.sidecar_spec?.rules) return false
  if (!hasMaskingAgentHalf(stored)) return false
  const have = (stored.supported_entity_types ?? []).map((e) =>
    JSON.stringify({ name: e.name, entity_types: e.entity_types ?? e.values ?? [] }),
  )
  const want = agentEntities(rules).map((e) => JSON.stringify(e))
  return have.length !== want.length || have.some((s, i) => s !== want[i])
}

function rulesToSpec(rules, sshBound) {
  const out = rules
    .filter((r) => r.name.trim() !== '')
    .map((r) => {
      // Derived at save time: which lanes are bound changes with the picker.
      const strategy = sshBound ? SSH_ONLY_STRATEGY : r.strategy
      const rule = { name: r.name.trim(), strategy }
      if (r.match === 'columns') rule.columns = r.columns
      else rule.entities = r.entities
      // Only for the strategy that reads it.
      if (strategy === 'partial') rule.keep_last = Number(r.keep_last)
      if ((strategy === 'mask' || strategy === 'partial') && r.mask_char !== '') {
        // The daemon takes a Go rune, which is the code point as a number.
        rule.mask_char = r.mask_char.codePointAt(0)
      }
      return rule
    })
  return { rules: out }
}

// The free plan's one-entity limit is the agent half's. A rule that started
// sidecar-only writes one only because agents were bound to it.
export const entityLimitHint = (sidecarOnly) =>
  sidecarOnly
    ? 'With agent connections or attributes bound, the free plan takes one entity type per rule. Keep one type, or remove those bindings to keep it sidecar-only.'
    : 'The free plan takes one entity type per rule. Keep one type.'

// Shared by the rule page and the sidecar dialog. `targets` seeds a new rule's listeners.
export function useDataMaskingEditor({ rule: stored, id, isEdit, targets: seed = [], onSaved, onDeleted }) {
  const submitting = useDataMaskingStore((s) => s.submitting)
  const createRule = useDataMaskingStore((s) => s.createRule)
  const updateRule = useDataMaskingStore((s) => s.updateRule)
  const deleteRule = useDataMaskingStore((s) => s.deleteRule)
  const sidecars = useSidecarStore((s) => s.sidecars)

  const [name, setName] = useState(stored?.name ?? '')
  const [description, setDescription] = useState(stored?.description ?? '')
  const [connectionIds, setConnectionIds] = useState(stored?.connection_ids ?? [])
  const [attributes, setAttributes] = useState(stored?.attributes ?? [])
  const [targets, setTargets] = useState(stored?.sidecar_targets ?? seed)
  const [rules, setRules] = useState(() => loadRules(stored))
  const [storedDiffers] = useState(() => agentHalfDiffersFrom(stored, rules))
  // A rule with a sidecar half and no agent half (the default, a gallery
  // template) is sidecar-only: saving it writes no agent half until the admin
  // binds a connection or an attribute, so the free plan's one-entity limit,
  // which is the agent half's, does not apply to it.
  const [sidecarOnly] = useState(() => stored?.sidecar_spec != null && !hasMaskingAgentHalf(stored))
  const [customEntities, setCustomEntities] = useState(
    () => stored?.custom_entity_types?.map((c) => ({ key: newKey(), name: c.name, regex: c.regex })) ?? [],
  )
  // Percent, '' = unset. A new rule starts at 85, also without agents: an agent bound
  // later reads an unset value as 0.5. A stored or template rule keeps its own value.
  const [scoreThreshold, setThresholdValue] = useState(() => (stored ? scoreToPercent(stored.score_threshold) : 85))
  // A field the admin cleared stays clear: blank means no confidence filter.
  const [thresholdTouched, setThresholdTouched] = useState(false)
  const setScoreThreshold = (v) => {
    setThresholdTouched(true)
    setThresholdValue(v)
  }

  const protocols = useMemo(() => targetProtocols(targets, sidecars), [targets, sidecars])
  // An ssh lane masks bytes in place, so only the length-preserving strategy is offered.
  const sshBound = protocols.includes('ssh')
  const mcpBound = protocols.includes('mcp')

  const strategies = sshBound ? MASK_STRATEGIES.filter((s) => s.value === SSH_ONLY_STRATEGY) : MASK_STRATEGIES

  // Rules the agent cannot run. One of them empties the agent's entity list.
  const agentBlocked = useMemo(() => rules.filter((r) => maskingAgentBlockers(r).length > 0), [rules])
  const agentBound = connectionIds.length > 0 || attributes.length > 0
  const writesAgentHalf = !sidecarOnly || agentBound
  // A sidecar-only rule that gains an agent half shows, and saves, the
  // new-rule 85 until the admin edits the field.
  const effectiveThreshold =
    scoreThreshold === '' && !thresholdTouched && sidecarOnly && writesAgentHalf ? 85 : scoreThreshold
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  // The free plan's agent half takes one entity type per rule.
  const maxEntities = isFreeLicense && writesAgentHalf ? 1 : undefined
  // Saving a sidecar-only rule bound to agents adds the agent half: say so.
  const agentHalfDiffers = storedDiffers || (sidecarOnly && agentBound)

  const canSubmit = name.trim() !== '' && !submitting

  const save = async () => {
    if (!canSubmit) return false
    const checked = rulesToSave(rules, customEntities)
    const over = maxEntities ? rules.findIndex((r) => r.match !== 'columns' && r.entities.length > maxEntities) : -1
    if (over !== -1) {
      showSnackbar({ level: 'error', text: `Rule ${over + 1}: ${entityLimitHint(sidecarOnly)}` })
      return false
    }
    if (checked.error) {
      showSnackbar({ level: 'error', text: checked.error })
      return false
    }
    const named = checked.rules
    const spec = rulesToSpec(named, sshBound)
    const custom = customEntities.filter((c) => c.name.trim() !== '' && c.regex.trim() !== '')
    const payload = {
      name: name.trim(),
      description,
      connection_ids: connectionIds,
      attributes,
      supported_entity_types: writesAgentHalf ? agentEntities(named) : [],
      custom_entity_types: custom.map((c) => ({
        name: normalizeEntityName(c.name),
        regex: c.regex.trim(),
        score: 0.8,
      })),
      sidecar_spec: spec,
      sidecar_targets: targets,
    }
    if (effectiveThreshold !== '') payload.score_threshold = Number(effectiveThreshold) / 100
    // Cleared by the admin: no cutoff. An absent value reads as 0.5 on the agent.
    else if (thresholdTouched && writesAgentHalf) payload.score_threshold = 0
    const { ok, error } = isEdit ? await updateRule(id, payload) : await createRule(payload)
    if (ok) {
      showSnackbar({ level: 'success', text: isEdit ? 'Rule updated.' : 'Rule created.' })
      onSaved?.()
      return true
    }
    showSnackbar({ level: 'error', text: error?.response?.data?.message || 'Failed to save the rule.' })
    return false
  }

  const remove = async () => {
    const { ok, error } = await deleteRule(id)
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
    connectionIds,
    setConnectionIds,
    attributes,
    setAttributes,
    targets,
    setTargets,
    rules,
    setRules,
    customEntities,
    setCustomEntities,
    scoreThreshold: effectiveThreshold,
    setScoreThreshold,
    strategies,
    sshBound,
    mcpBound,
    agentBlocked,
    agentBound,
    agentHalfDiffers,
    writesAgentHalf,
    sidecarOnly,
    maxEntities,
    canSubmit,
    submitting,
    save,
    remove,
  }
}
