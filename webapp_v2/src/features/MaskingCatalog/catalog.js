import catalog from '@masking-templates'
import { protocolLabel } from '@/pages/Sidecars/schema'
import { MASK_STRATEGIES } from '@/pages/sidecarRuleVocabulary'
import { NEW_RULE_THRESHOLD, PRESIDIO_OPTIONS, agentEntities } from '@/pages/Features/DataMasking/helpers'

// sidecar/masking/templates.json: the data masking templates Hoop recommends,
// by region, and the default every new listener gets. The control plane binds
// the default and the TUI writes it into a new config file, from the same file,
// so what this gallery calls "Default" is what a new sidecar gets.
//
// A template is one sidecar mask rule. Its agent half is derived when the admin
// binds Resource Roles: the same entity types, as the form writes them.

export const FRAMEWORKS = catalog.frameworks
export const REGIONS = catalog.regions
export const TEMPLATES = catalog.templates
// The gallery leaves out Hoop's default: the control plane binds it to new listeners.
export const GALLERY_TEMPLATES = TEMPLATES.filter((t) => !t.default)

export const frameworkLabel = (id) => FRAMEWORKS.find((f) => f.id === id)?.label ?? id
export const regionLabel = (id) => REGIONS.find((r) => r.id === id)?.label ?? id

export const findTemplate = (id) => (id ? (TEMPLATES.find((t) => t.id === id) ?? null) : null)

// search matches title, summary, why, region, compliance labels and entity types; regions and frameworks
// are OR within a list and AND across the two.
export function filterTemplates(templates, { search = '', regions = [], frameworks = [] }) {
  const q = search.trim().toLowerCase()
  return templates.filter((t) => {
    if (regions.length > 0 && !regions.includes(t.region)) return false
    if (frameworks.length > 0 && !(t.compliance ?? []).some((f) => frameworks.includes(f))) return false
    if (!q) return true
    const entities = t.sidecar.rules.flatMap((r) => r.entities ?? [])
    const compliance = (t.compliance ?? []).map(frameworkLabel)
    return [t.title, t.summary, t.why, regionLabel(t.region), ...compliance, ...entities]
      .join(' ')
      .toLowerCase()
      .includes(q)
  })
}

// Defaults first, then the catalog order.
export const sortTemplates = (templates) => [...templates].sort((a, b) => Number(!a.default) - Number(!b.default))

// The regions the filter lists, in catalog order, that a template uses.
export const catalogRegions = (templates) => REGIONS.map((r) => r.id).filter((id) => templates.some((t) => t.region === id))

export const strategyLabel = (value) => MASK_STRATEGIES.find((s) => s.value === value)?.label ?? value

export const templateProtocols = (t) => t.protocols.map(protocolLabel).join(', ')

// A template as the data masking editor's `rule` prop: the shape a stored rule
// has, with no gateway half, so the editor's loader reads it like any other.
export function templateToRule(t, extra = {}) {
  return {
    name: t.id,
    description: t.description ?? t.summary,
    connection_ids: [],
    attributes: [],
    supported_entity_types: [],
    custom_entity_types: [],
    sidecar_spec: t.sidecar,
    ...extra,
  }
}

const templateEntities = (t) => t.sidecar.rules.flatMap((r) => r.entities ?? [])

// The template's types the org's agents cannot detect. alcatraz is the engine
// the sidecar runs, so it detects them all.
export const agentUndetected = (t, provider) =>
  provider === 'mspresidio' ? templateEntities(t).filter((e) => !PRESIDIO_OPTIONS.includes(e)) : []

export const agentDetectsNone = (t, provider) => agentUndetected(t, provider).length === templateEntities(t).length

// The free plan's agent half takes one entity type per rule.
export const overFreeAgentLimit = (t) => t.sidecar.rules.some((r) => (r.entities ?? []).length > 1)

// The POST /datamasking-rules payload that adds a template as it is. Without
// Resource Roles it is the sidecar half only, so the free plan's gateway
// limits do not apply.
export function templatePayload(t, { targets = [], connectionIds = [] } = {}) {
  const payload = { ...templateToRule(t), sidecar_targets: targets }
  if (connectionIds.length === 0) return payload
  return {
    ...payload,
    connection_ids: connectionIds,
    supported_entity_types: agentEntities(t.sidecar.rules),
    score_threshold: NEW_RULE_THRESHOLD / 100,
  }
}

// A SidecarTargetPicker listenerBlocked for a template: a listener of a
// protocol the template does not run on is offered disabled, with the reason.
export const templateListenerBlocked = (t) => (_sc, l) =>
  t.protocols.includes(l.protocol) ? null : `This template runs on ${templateProtocols(t)}`

// The free plan's one Data Masking rule: a default the control plane bound to
// a new listener, unedited, does not count (the API marks it catalog_default).
export const countsTowardFreePlan = (rule) => !rule.catalog_default

// The listeners where Hoop's default is active: bound, and with no other
// mask rule bound there (that rule displaces it).
const targetKey = (t) => `${t.sidecar_id}\u0000${t.listener_name}`
export function activeDefaultTargets(list) {
  const isDefault = (r) => r.sidecar_default ?? r.catalog_default
  const others = new Set(list.filter((r) => !isDefault(r)).flatMap((r) => (r.sidecar_targets ?? []).map(targetKey)))
  return list
    .filter(isDefault)
    .flatMap((r) => r.sidecar_targets ?? [])
    .filter((t) => !others.has(targetKey(t)))
}

// On the free plan a new rule takes its sidecar's one slot from Hoop's
// default: the listeners, not picked, where the default stops.
export function defaultYieldsOn(defaultTargets, picked) {
  const sidecars = new Set(picked.map((t) => t.sidecar_id))
  const pickedKeys = new Set(picked.map(targetKey))
  return defaultTargets.filter((d) => sidecars.has(d.sidecar_id) && !pickedKeys.has(targetKey(d)))
}
