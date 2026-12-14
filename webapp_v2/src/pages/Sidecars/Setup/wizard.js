import { TEMPLATES } from '@/features/GuardrailCatalog/catalog'
import { formToSpec, rulePayload } from '@/pages/Features/AiSessionAnalyzer/Create/useSidecarAiAnalyzerEditor'
import { HANDOFF_ACTION, isHoldAction } from '@/pages/sidecarRuleVocabulary'
import { ALL_SUGGESTIONS, profileForm } from './presets'

/**
 * The Policies step of the Create flow. It opens when the new sidecar
 * checks in, so its listeners come from what the sidecar runs. Optional: Skip
 * goes to the overview with nothing changed. Pure helpers; the page store
 * runs the requests.
 */

// The listeners the sidecar runs: Hoop's document, or the config file it
// reported while the file owns its configuration. [{ name, protocol, upstream }].
export function runningListeners(sidecar) {
  const fileOwned = sidecar?.configuration?.load_from_disk === true
  const source = fileOwned ? sidecar?.reported_configuration : sidecar?.configuration
  return (source?.listeners ?? [])
    .filter((l) => l.name)
    .map(({ name, protocol, upstream }) => ({ name, protocol, upstream }))
}

// The analyzer section the sidecar already runs, or null. The Protection
// step keeps it rather than replacing a provider the person set up.
export function runningAnalyzer(sidecar) {
  const fileOwned = sidecar?.configuration?.load_from_disk === true
  const section = (fileOwned ? sidecar?.reported_configuration : sidecar?.configuration)?.analyzer
  if (!section) return null
  return section.provider || section.use_hoop_llm_provider === true ? section : null
}

// The listeners that cannot run an analyzer, as the CLI wizard decides
// (client/cmd/sidecartui/wizard_editors.go): an mcp lane refuses one on older
// builds, and grpc and spanner rate only payloads their descriptors decode.
const NO_ANALYZER = {
  mcp: 'MCP listeners run without the AI Analyzer in this setup.',
  grpc: 'gRPC needs descriptors before the AI Analyzer can read a call.',
  spanner: 'Cloud Spanner needs descriptors before the AI Analyzer can read a call.',
}

export const analyzerOffReason = (protocol) => NO_ANALYZER[protocol] ?? null

export const analyzerLanes = (listeners) => listeners.filter((l) => !analyzerOffReason(l.protocol)).map((l) => l.name)

// The providers a sidecar calls with a key file on its host, and the model
// each starts with: the CLI wizard's starterModels. Vertex is left out: it
// needs a project and a region this step does not ask.
export const OWN_PROVIDERS = [
  { value: 'anthropic', label: 'Anthropic', model: 'claude-haiku-4-5' },
  { value: 'openai', label: 'OpenAI', model: 'gpt-5-mini' },
  { value: 'gemini', label: 'Gemini', model: 'gemini-2.5-flash' },
]

export const KEY_DIR = '/etc/hoop-inspect'
export const keyFileFor = (provider) => `${KEY_DIR}/${provider}.key`

// The analyzer choice: `mode` is hoop (the model Hoop hosts), own, off, or
// null while an Enterprise admin has not picked one.
/**
 * How the AI Analyzer starts, by where Hoop runs, the plan, and the org's AI
 * provider in Hoop (`orgProvider`, null when none is set):
 *   - Multi-tenant Hoop with no provider: the model Hoop hosts. Nothing to
 *     set up; the page says that statement text goes to Hoop.
 *   - Free plan: the model Hoop hosts (DES-244).
 *   - Enterprise, self-hosted, or with a provider the sidecar can use: the
 *     person's own provider. A provider set in Hoop fills the provider and
 *     model; the key is still a file on the sidecar host (the sidecar
 *     cannot read the key Hoop holds).
 *   - Otherwise no pick: an Enterprise sidecar refuses the hosted model
 *     unless it is chosen (sidecar/daemon/analyzer.go).
 */
export function newAnalyzerChoice({ isFree, multitenant = false, orgProvider = null }) {
  const fromOrg = OWN_PROVIDERS.find((p) => p.value === orgProvider?.provider) ?? null
  const base = {
    provider: (fromOrg ?? OWN_PROVIDERS[0]).value,
    model: (fromOrg && orgProvider.model) || (fromOrg ?? OWN_PROVIDERS[0]).model,
    fromOrg: !!fromOrg,
  }
  if (isFree || (multitenant && !orgProvider)) return { ...base, mode: 'hoop' }
  if (!multitenant || fromOrg) return { ...base, mode: 'own' }
  return { ...base, mode: null }
}

export function analyzerChoiceProblem(choice, lanes) {
  if (lanes.length === 0) return null
  if (!choice.mode) return 'Select how the AI Analyzer runs.'
  if (choice.mode === 'own' && !choice.model.trim()) return 'Type the model the AI Analyzer calls.'
  return null
}

// The sidecar's analyzer section. A served document names its provider
// (Config.CheckServedAnalyzer), so the model Hoop hosts is an explicit flag.
export function analyzerSection(choice, lanes) {
  if (lanes.length === 0) return null
  if (choice.mode === 'hoop') return { use_hoop_llm_provider: true }
  if (choice.mode === 'own') {
    return { provider: choice.provider, model: choice.model.trim(), credentials_file: keyFileFor(choice.provider) }
  }
  return null
}

// --- Guardrails -------------------------------------------------------------

export const defaultTemplate = (protocol) =>
  TEMPLATES.find((t) => t.default && t.sidecar && t.protocols.includes(protocol)) ?? null

export const findSidecarTemplate = (id) => TEMPLATES.find((t) => t.id === id && t.sidecar) ?? null

const fits = (id, protocol) => findSidecarTemplate(id)?.protocols.includes(protocol) ?? false

/**
 * The default Guardrail the control plane binds to each listener of a new
 * sidecar (BindDefaultGuardrailsTx): every listener whose protocol has one.
 * The free plan runs one Guardrail per sidecar, so only the first gets it.
 */
export function planeDefaults(listeners, isFree) {
  const out = {}
  for (const l of listeners) {
    const t = defaultTemplate(l.protocol)
    if (!t) continue
    out[l.name] = t.id
    if (isFree) break
  }
  return out
}

/**
 * The Guardrails each listener starts with in the wizard, by template id:
 * the default, and on Enterprise the preset's suggestions that run on the
 * listener's protocol.
 */
export function initialGuardrails(listeners, preset, isFree) {
  const defaults = planeDefaults(listeners, isFree)
  return Object.fromEntries(
    listeners.map((l) => {
      const chosen = defaults[l.name] ? [defaults[l.name]] : []
      if (!isFree) {
        for (const id of preset?.suggestions ?? []) if (fits(id, l.protocol) && !chosen.includes(id)) chosen.push(id)
      }
      return [l.name, chosen]
    }),
  )
}

// The free plan's one Guardrail: the listener the plane gives it, and the
// templates it can be swapped for there.
export function freeGuardrailSlot(listeners) {
  const [lane] = Object.keys(planeDefaults(listeners, true))
  if (!lane) return null
  const protocol = listeners.find((l) => l.name === lane).protocol
  const options = [defaultTemplate(protocol).id, ...ALL_SUGGESTIONS.filter((id) => fits(id, protocol))]
  return { lane, options: [...new Set(options)] }
}

// What a preset runs on these listeners: { guardrails, analyzer }.
export const presetProtection = (listeners, preset, isFree) => ({
  guardrails: initialGuardrails(listeners, preset, isFree),
  analyzer: newAnalyzerRule(preset.caller),
})

// A protection set as Custom: the listeners are fixed by then, so it needs
// nothing else.
export const asCustom = (protection) => ({ ...protection })

/**
 * What to change so each listener runs `desired`. The
 * plane already bound what `bound` lists. A default the person removed is
 * unbound; every other template is added, grouped by template so one request
 * covers its listeners. Removes first: the free plan's cap counts them.
 */
export function guardrailChanges(desired, bound) {
  const boundSet = new Set(bound.filter((b) => b.kind === 'guardrail').map((b) => `${b.rule_name}/${b.listener_name}`))
  const add = new Map()
  const remove = new Map()
  const push = (map, id, lane) => map.set(id, [...(map.get(id) ?? []), lane])
  for (const [lane, ids] of Object.entries(desired)) {
    for (const id of ids) if (!boundSet.has(`${id}/${lane}`)) push(add, id, lane)
  }
  for (const b of bound) {
    if (b.kind !== 'guardrail') continue
    const isDefault = TEMPLATES.some((t) => t.default && t.id === b.rule_name)
    if (isDefault && !(desired[b.listener_name] ?? []).includes(b.rule_name)) push(remove, b.rule_name, b.listener_name)
  }
  return {
    remove: [...remove].map(([templateId, lanes]) => ({ templateId, lanes })),
    add: [...add].map(([templateId, lanes]) => ({ templateId, lanes })),
  }
}

// --- AI Analyzer ------------------------------------------------------------

export const analyzerRuleName = (sidecarName) => `${sidecarName}-analyzer`

// The AI Analyzer rule of the step:
//   caller: 'wait' or 'app', from the use case (see presets.js).
//   choice: a profile id, or `rule:<name>` for one of the org's own rules.
//   levels: the person's own actions on top of the profile, or null.
//   lanes:  the listeners it applies to, or null for every one that can.
export const newAnalyzerRule = (caller) => ({ caller, choice: 'balanced', levels: null, lanes: null })

const RULE_CHOICE = 'rule:'
export const ownRuleChoice = (name) => `${RULE_CHOICE}${name}`
export const ownRuleOf = (choice) => (choice?.startsWith(RULE_CHOICE) ? choice.slice(RULE_CHOICE.length) : null)

// The spec a profile choice stores, with the person's levels.
export function analyzerSpec(rule, name) {
  return formToSpec(profileForm(rule.choice, rule.caller, rule.levels), name)
}

// The listeners the rule applies to: the chosen ones that can run it.
export const ruleLanes = (rule, lanes) => (rule.lanes ? lanes.filter((l) => rule.lanes.includes(l)) : lanes)

// What a level does, in words: from a stored spec or a profile's.
function levelPhrase(spec, level) {
  const action = spec?.[level]
  if (!action) return 'has no action'
  if (isHoldAction(action)) {
    const approver = spec.approvers?.[level]?.type
    if (approver === 'human') return 'waits for a person'
    if (approver === 'ai_agent') return 'waits for an AI agent'
    return 'waits for approval'
  }
  if (action === HANDOFF_ACTION) return 'goes to an AI agent'
  return (
    { allow: 'runs', warn: 'runs with a warning', block: 'is blocked', defer: 'goes to the Rego policy' }[action] ??
    action
  )
}

export const specSummary = (spec) =>
  `Low risk ${levelPhrase(spec, 'low')}. Medium risk ${levelPhrase(spec, 'medium')}. High risk ${levelPhrase(spec, 'high')}.`

// The analyzer rule the step creates, on `lanes`. Null for one of the org's
// own rules: that one is bound, not created.
export function analyzerRule(sidecar, rule, lanes) {
  if (ownRuleOf(rule.choice)) return null
  const name = analyzerRuleName(sidecar.name)
  return rulePayload({
    name,
    description: `AI Analyzer of sidecar ${sidecar.name}.`,
    spec: analyzerSpec(rule, name),
    targets: lanes.map((listener_name) => ({ sidecar_id: sidecar.id, listener_name })),
  })
}
