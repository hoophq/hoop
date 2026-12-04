import { ShieldCheck, Sparkles, VenetianMask } from 'lucide-react'
import { guardrailMatchers, laneAnalyzer, maskRules } from './resolve'
import { protocolLabel } from './schema'

// Reading a sidecar's stored configuration (daemon.Config,
// sidecar/daemon/config.go), the document the control plane holds and serves to
// the sidecar on its handshake (SidecarResponse.configuration).
// A feature is "on" when the config asks for it: a non-empty rule list turns
// guardrails or masking on, an `analyzer` block turns the AI analyzer on. A
// lane's own guardrails/mask block overrides the top-level default, so the
// per-listener view resolves that inheritance the way the daemon does.

export const FEATURES = {
  'ai-analyzer': { key: 'ai-analyzer', label: 'AI Analyzer', icon: Sparkles, color: 'pink' },
  'data-masking': { key: 'data-masking', label: 'Data Masking', icon: VenetianMask, color: 'violet' },
  guardrails: { key: 'guardrails', label: 'Guardrails', icon: ShieldCheck, color: 'indigo' },
}

export const FEATURE_ORDER = ['ai-analyzer', 'data-masking', 'guardrails']

// The connections-metadata subtype that gives a protocol its icon, for the
// protocols that are also a hoop connection type. The rest render without one
// rather than with the fallback, which belongs to something unrelated.
const ICON_SUBTYPES = {
  postgres: 'postgres',
  mysql: 'mysql',
  mssql: 'mssql',
  mongodb: 'mongodb',
  oracle: 'oracledb',
  http: 'httpproxy',
  ssh: 'ssh',
  mcp: 'mcp',
}

export function protocolInfo(protocol) {
  return { label: protocolLabel(protocol), subtype: ICON_SUBTYPES[protocol] ?? null }
}

// The features a lane of a protocol cannot carry, and why. Keep in step with
// validateLane in sidecar/daemon/config.go.
const LANE_FEATURE_BLOCKS = {}

export const laneFeatureBlocked = (protocol, featureKey) => LANE_FEATURE_BLOCKS[protocol]?.[featureKey] ?? null

// Whether a lane runs a feature is a question about its RESOLVED rules, so both
// answers come from resolve.js rather than re-reading the document here. The
// two sections inherit by different rules and each has its own opt-out
// spelling; keeping that logic in one place is what stops the chips from
// disagreeing with the lane detail that renders beside them.

// The feature a bound rule turns on. The API's kinds, not ours.
const BOUND_KIND_FEATURE = {
  guardrail: 'guardrails',
  datamasking: 'data-masking',
  analyzer: 'ai-analyzer',
}

// The rules the control plane distributes to one lane.
//
// They are not in the stored configuration and never will be: composition
// folds them into the SERVED document on each handshake and stores nothing,
// which is what makes editing a rule bound to three hundred sidecars one row
// update. So the chips read the stored document AND this list, or a listener
// enforcing a distributed rule would render as enforcing nothing.
export function boundFeatures(boundRules, listenerName) {
  const on = new Set()
  for (const b of boundRules ?? []) {
    if (listenerName != null && b.listener_name !== listenerName) continue
    const feature = BOUND_KIND_FEATURE[b.kind]
    if (feature) on.add(feature)
  }
  return [...on]
}

// The rule NAMES a lane gets from the control plane, for the listener detail.
export function boundRulesFor(boundRules, listenerName) {
  return (boundRules ?? []).filter((b) => b.listener_name === listenerName)
}

// The names of the rules of one kind (guardrail, datamasking or analyzer) the
// control plane distributes to a SidecarListenerFilter selection: every
// listener of the sidecar, or only the one named. The rule list answers carry
// no targets, so the rule pages filter on the fleet's bindings instead.
export function boundRuleNames(sidecars, selection, kind) {
  const sidecar = (sidecars ?? []).find((sc) => sc.id === selection?.sidecarId)
  const listener = selection?.listenerName
  return new Set(
    (sidecar?.bound_rules ?? [])
      .filter((b) => b.kind === kind && (!listener || b.listener_name === listener))
      .map((b) => b.rule_name),
  )
}

export function listenerFeatures(listener, config, boundRules) {
  const on = new Set(boundFeatures(boundRules, listener?.name))
  if (laneAnalyzer(listener, config).on) on.add('ai-analyzer')
  if (maskRules(listener, config).length > 0) on.add('data-masking')
  if (guardrailMatchers(listener, config).length > 0) on.add('guardrails')
  return FEATURE_ORDER.filter((f) => on.has(f))
}

// Every feature at least one lane runs with.
export function configFeatures(config, boundRules) {
  if (!config) return []
  const listeners = config.listeners ?? []
  const all = new Set(listeners.flatMap((l) => listenerFeatures(l, config, boundRules)))
  if (listeners.length === 0) listenerFeatures(null, config).forEach((f) => all.add(f))
  // A rule bound to a listener the document no longer has still reaches the
  // sidecar's answer as a refusal, so the chip is not dropped quietly here.
  boundFeatures(boundRules).forEach((f) => all.add(f))
  return FEATURE_ORDER.filter((f) => all.has(f))
}

// The daemon records to stdout when `audit.file` is empty or "-", and a
// deployment that wants no trail points the file at /dev/null
// (buildAudit, sidecar/daemon/daemon.go). So audit is on unless the file is
// a null device.
const NULL_DEVICES = ['/dev/null', 'nul', 'NUL']

export function auditEnabled(config) {
  if (!config) return false
  return !NULL_DEVICES.includes(config.audit?.file ?? '')
}

// A sidecar the control plane has no configuration for cannot start: it has no
// listeners, and the daemon refuses a config without them.
export function hasConfiguration(config) {
  return !!config && (config.listeners ?? []).length > 0
}

// The admin addresses, one settings row each. admin.listen serves the probes;
// admin.api_listen serves the unauthenticated read routes, so it has its own
// row: "Off" on one row must not hide the other listener.
export const ADMIN_ADDRESSES = [
  { key: 'listen', label: 'Admin', placeholder: '127.0.0.1:19000', done: 'Admin endpoint updated.' },
  { key: 'api_listen', label: 'Read API', placeholder: '127.0.0.1:19002', done: 'Read API endpoint updated.' },
]

// The admin block to PATCH when one of its addresses changes. The PATCH merges
// top-level keys only, so the other admin keys (listen, api_listen,
// ica_readiness_json) are sent back as stored, or they would be dropped. An
// empty address removes its key: the daemon opens no listener for it.
export function adminWith(admin, key, address) {
  const next = { ...admin }
  const value = address.trim()
  if (value) next[key] = value
  else delete next[key]
  return next
}

// The control plane released this sidecar's configuration: it answers the
// handshake with the license alone and the sidecar runs its own config file
// (resolveConfigSource, sidecar/daemon/controlplane.go). The API key keeps its
// wire name, load_from_disk.
export const usesConfigFile = (sidecar) => sidecar?.configuration?.load_from_disk === true

// The config file the sidecar runs, as its last check-in reported it. Hoop
// adopts it only when an admin moves the configuration. Null for a sidecar
// too old to report it.
export const reportedConfiguration = (sidecar) => sidecar?.reported_configuration ?? null

export const NO_ANALYZER_SECTION = 'No analyzer section'
const NO_ANALYZER_PROVIDER = 'No analyzer provider'

// Why an analyzer rule cannot bind to this sidecar, or null. The gateway refuses
// both on save: validateSpecForLane (gateway/services/sidecarrules.go) and
// Config.CheckServedAnalyzer (sidecar/daemon/analyzer.go).
export function analyzerBlocked(config) {
  const section = config?.analyzer
  if (!section) return NO_ANALYZER_SECTION
  if (!section.provider && section.use_hoop_llm_provider !== true) return NO_ANALYZER_PROVIDER
  return null
}

// AnalyzerConfig in sidecar/daemon/analyzer.go.
export function analyzerModel(config) {
  const section = config?.analyzer
  if (!section) return null
  if (section.use_hoop_llm_provider === true) return 'Hoop-hosted model'
  if (!section.provider) return NO_ANALYZER_PROVIDER
  return section.model ? `${section.provider} · ${section.model}` : section.provider
}

// A listener analyzes when it has an analyzer block or resolves an ai_analysis
// guardrail rule: Config.laneAnalyzes (sidecar/daemon/analyzer.go). Listener
// rules come before the top-level ones; an explicit empty list drops them
// (Config.resolve, sidecar/daemon/config.go).
function listenerAnalyzes(config, listener) {
  if (listener?.analyzer) return true
  const own = listener?.guardrails?.rules
  const shared = config?.guardrails?.rules ?? []
  let rules = shared
  if (own && own.length === 0) rules = []
  else if (own) rules = [...own, ...shared]
  return rules.some((rule) => rule?.type === 'ai_analysis')
}

// A config-file sidecar whose reported file has a listener that analyzes.
export function analyzesFromFile(sidecar) {
  if (!usesConfigFile(sidecar)) return false
  const config = reportedConfiguration(sidecar)
  return (config?.listeners ?? []).some((listener) => listenerAnalyzes(config, listener))
}

// A config-file sidecar runs the file it reported, not the stored document.
export function analyzerLabel(sidecar) {
  const fromFile = usesConfigFile(sidecar)
  const config = fromFile ? reportedConfiguration(sidecar) : sidecar?.configuration
  if (fromFile && !config) return { text: 'Not reported', set: false }
  const model = analyzerModel(config)
  return model ? { text: model, set: true } : { text: NO_ANALYZER_SECTION, set: false }
}
