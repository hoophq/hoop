import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it, vi } from 'vitest'

vi.mock('@/services/sidecars', () => ({ sidecarsService: {} }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))

const {
  analyzerBlocked,
  analyzerLabel,
  configFeatures,
  fileAnalyzerListeners,
  hasConfiguration,
  listenerFeatures,
  usesConfigFile,
} = await import('@/pages/Sidecars/config')
const { guardrailMatchers, laneAnalyzer, maskConfigured, maskRules } = await import('@/pages/Sidecars/resolve')
const { fileRuleSummary } = await import('@/pages/Features/AiSessionAnalyzer/useFileAnalyzerRules')
const { targetProtocols } = await import('@/pages/Features/DataMasking/helpers')

// The same sidecars as GET /sidecars/:id answers them and as
// GET /sidecars?view=summary does. The gateway checks the projection against
// this file (gateway/models/sidecars_list_test.go); here the pages must
// read the same from both.
const fixture = JSON.parse(
  readFileSync(join(import.meta.dirname, '../../gateway/models/testdata/sidecar_list_summary.json'), 'utf8'),
)
const bound = [{ kind: 'analyzer', rule_name: 'bound-analyzer', listener_name: 'api' }]
const item = (sc, view) => ({
  id: sc.id,
  name: sc.name,
  bound_rules: bound,
  configuration: view === 'full' ? sc.configuration : sc.summary,
  reported_configuration: view === 'full' ? sc.reported_configuration : sc.reported_summary,
})

// Everything a list consumer reads from one item, through the helpers it calls.
function reads(sidecar) {
  const config = sidecar.configuration
  const lanes = config.listeners ?? []
  const docs = [config, sidecar.reported_configuration].filter(Boolean)
  return {
    usesConfigFile: usesConfigFile(sidecar),
    hasConfiguration: hasConfiguration(config),
    features: configFeatures(config, sidecar.bound_rules),
    lanes: lanes.map((l) => ({
      name: l.name,
      protocol: l.protocol,
      features: listenerFeatures(l, config, sidecar.bound_rules),
      analyzer: laneAnalyzer(l, config).on,
      guardrails: guardrailMatchers(l, config).map((e) => [e.rule?.name, e.rule?.type, e.source]),
      mask: maskRules(l, config).length,
      maskConfigured: maskConfigured(l, config),
    })),
    analyzerBlocked: analyzerBlocked(config),
    analyzerLabel: analyzerLabel(sidecar),
    prompt: config.analyzer?.prompt,
    // As sidecarLibraryNames: a value that is not a list names nothing.
    library: ['guardrails', 'mask'].map((key) => {
      const entries = config.rule_library?.[key]
      return Array.isArray(entries) ? entries.map((r) => r?.name) : []
    }),
    reportedLanes: docs.slice(1).flatMap((d) => (d.listeners ?? []).map((l) => [l.name, l.protocol])),
    fileRules: fileAnalyzerListeners(sidecar).map((e) => [e.listener.name, fileRuleSummary(e.analyzer)]),
    protocols: targetProtocols(
      lanes.map((l) => ({ sidecar_id: sidecar.id, listener_name: l.name })),
      [sidecar],
    ),
  }
}

describe('the sidecar list summary', () => {
  it.each(fixture.sidecars.map((sc) => [sc.name, sc]))('reads as the full record for %s', (_, sc) => {
    expect(reads(item(sc, 'summary'))).toEqual(reads(item(sc, 'full')))
  })

  it('covers listeners, rules, the analyzer and a config file', () => {
    const [plane, file] = fixture.sidecars.map((sc) => reads(item(sc, 'full')))
    expect(plane.lanes.map((l) => l.features)).toEqual([
      ['ai-analyzer', 'data-masking', 'guardrails'],
      [],
      ['ai-analyzer', 'guardrails'],
      ['data-masking', 'guardrails'],
    ])
    expect(plane.library).toEqual([['lib-no-grant'], ['lib-ssn']])
    expect(file.fileRules.map(([name]) => name)).toEqual(['orders'])
  })
})
