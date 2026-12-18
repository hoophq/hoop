import { describe, expect, it } from 'vitest'
import {
  REGIONS,
  agentDetectsNone,
  agentUndetected,
  overFreeAgentLimit,
  GALLERY_TEMPLATES,
  TEMPLATES,
  catalogRegions,
  countsTowardFreePlan,
  filterTemplates,
  findTemplate,
  sortTemplates,
  templateListenerBlocked,
  templatePayload,
  templateToRule,
} from '@/features/MaskingCatalog/catalog'
import { ENTITY_TYPES } from '@/pages/sidecarRuleVocabulary'
import { decodeTargets, encodeTargets, templateFormParams } from '@/utils/ruleTargets'

describe('data masking catalog', () => {
  it('has the approved default, and no template for ssh', () => {
    const defaults = TEMPLATES.filter((t) => t.default)
    expect(defaults.map((t) => t.id)).toEqual(['hoop-default'])
    const protocols = defaults.flatMap((t) => t.protocols)
    expect(new Set(protocols).size).toBe(protocols.length)
    expect(TEMPLATES.filter((t) => t.protocols.includes('ssh'))).toEqual([])
    for (const t of defaults) {
      expect(t.why, t.id).toBeTruthy()
      // The entity field offers every type the default names.
      for (const e of t.sidecar.rules[0].entities) expect(ENTITY_TYPES, e).toContain(e)
    }
  })

  it('tags every template with a known region and one rule', () => {
    const regions = REGIONS.map((r) => r.id)
    for (const t of TEMPLATES) {
      expect(regions, t.id).toContain(t.region)
      expect(t.sidecar.rules, t.id).toHaveLength(1)
    }
    expect(catalogRegions(TEMPLATES)).toEqual(regions)
  })

  it('filters by region, framework and search, defaults first', () => {
    expect(filterTemplates(TEMPLATES, { regions: ['br'] }).map((t) => t.id)).toEqual(['br-personal-ids'])
    expect(filterTemplates(TEMPLATES, { search: 'br_cpf' }).map((t) => t.id)).toEqual(['br-personal-ids'])
    expect(filterTemplates(TEMPLATES, { frameworks: ['pci_dss'] }).map((t) => t.id)).toEqual([
      'hoop-default',
    ])
    const sorted = sortTemplates([...TEMPLATES].reverse())
    expect(sorted[0].id).toBe('hoop-default')
  })

  it('leaves the default out of the gallery', () => {
    expect(GALLERY_TEMPLATES.map((t) => t.id)).not.toContain('hoop-default')
    expect(GALLERY_TEMPLATES).toHaveLength(TEMPLATES.length - 1)
    // Each example in the gallery's search placeholder finds a template there.
    for (const search of ['CPF', 'SSN', 'GDPR']) expect(filterTemplates(GALLERY_TEMPLATES, { search }), search).not.toEqual([])
  })

  it('adds a template with its sidecar half only', () => {
    const t = findTemplate('br-personal-ids')
    const targets = [{ sidecar_id: 's1', listener_name: 'appdb' }]
    const payload = templatePayload(t, { targets })
    expect(payload).toMatchObject({ name: 'br-personal-ids', sidecar_spec: t.sidecar, sidecar_targets: targets })
    expect(payload.supported_entity_types).toEqual([])
    expect(templateToRule(t).sidecar_spec.rules[0].entities).toContain('BR_CPF')
  })

  it('adds the agent half when Resource Roles are picked', () => {
    const t = findTemplate('uk-personal-ids')
    expect(templatePayload(t, { connectionIds: ['c1'] })).toMatchObject({
      connection_ids: ['c1'],
      supported_entity_types: [{ name: 'UK-PERSONAL-IDS', entity_types: ['UK_NINO', 'UK_NHS'] }],
      score_threshold: 0.85,
      sidecar_spec: t.sidecar,
    })
    expect(templatePayload(t)).not.toHaveProperty('score_threshold')
    expect(overFreeAgentLimit(t)).toBe(true)
  })

  it('names the types Presidio cannot detect; alcatraz detects them all', () => {
    const br = findTemplate('br-personal-ids')
    expect(agentUndetected(br, 'mspresidio')).toContain('BR_RG')
    expect(agentUndetected(br, 'mspresidio')).not.toContain('BR_CPF')
    expect(agentDetectsNone(br, 'mspresidio')).toBe(false)
    expect(agentUndetected(br, 'alcatraz')).toEqual([])
    expect(agentDetectsNone(findTemplate('apac-personal-ids'), 'mspresidio')).toBe(true)
  })

  it('carries the picked Resource Roles and listeners to the form', () => {
    const targets = [{ sidecar_id: 's1', listener_name: 'a,b' }]
    const params = templateFormParams({ id: 'uk-personal-ids' }, { targets, connectionIds: ['c1', 'c2'] })
    expect(params.get('template')).toBe('uk-personal-ids')
    expect(params.get('connections')).toBe('c1,c2')
    expect(decodeTargets(params.get('targets'))).toEqual(targets)
  })

  it('offers a listener of another protocol disabled, with the reason', () => {
    const blocked = templateListenerBlocked(findTemplate('br-personal-ids'))
    expect(blocked(null, { protocol: 'postgres' })).toBeNull()
    expect(blocked(null, { protocol: 'ssh' })).toMatch(/runs on/)
  })

  it('does not count an unedited default toward the free plan', () => {
    expect(countsTowardFreePlan({ name: 'hoop-default', catalog_default: true })).toBe(false)
    expect(countsTowardFreePlan({ name: 'hoop-default' })).toBe(true)
  })

  it('finds a template by the compliance label it shows', () => {
    const ids = filterTemplates(TEMPLATES, { search: 'GDPR' }).map((t) => t.id)
    for (const t of TEMPLATES.filter((x) => (x.compliance ?? []).includes('gdpr'))) expect(ids).toContain(t.id)
  })

  it('carries the picked listeners to the form', () => {
    const targets = [
      { sidecar_id: 's1', listener_name: 'appdb' },
      { sidecar_id: 's2', listener_name: 'api' },
    ]
    expect(decodeTargets(encodeTargets(targets))).toEqual(targets)
    const odd = [
      { sidecar_id: 's1', listener_name: 'pg~replica' },
      { sidecar_id: 's1', listener_name: 'pg' },
      { sidecar_id: 's1', listener_name: 'a,b' },
      { sidecar_id: 's1', listener_name: 'bancodados-são-paulo' },
    ]
    const url = new URLSearchParams({ targets: encodeTargets(odd) }).toString()
    expect(decodeTargets(new URLSearchParams(url).get('targets'))).toEqual(odd)
    expect(decodeTargets(null)).toEqual([])
    expect(decodeTargets('s1~a,broken')).toEqual([])
    expect(decodeTargets('[{"sidecar_id":"s1"},{"sidecar_id":"s1","listener_name":"x"}]')).toEqual([
      { sidecar_id: 's1', listener_name: 'x' },
    ])
  })

  it('names the default only where it is active', async () => {
    const { activeDefaultTargets } = await import('@/features/MaskingCatalog/catalog')
    const a = { sidecar_id: 's1', listener_name: 'a' }
    const b = { sidecar_id: 's1', listener_name: 'b' }
    const list = [
      { name: 'hoop-default', catalog_default: true, sidecar_targets: [a, b] },
      { name: 'own', sidecar_targets: [b] },
    ]
    expect(activeDefaultTargets(list)).toEqual([a])
  })

  it('names the listeners where the free slot leaves the default', async () => {
    const { defaultYieldsOn } = await import('@/features/MaskingCatalog/catalog')
    const a = { sidecar_id: 's1', listener_name: 'a' }
    const b = { sidecar_id: 's1', listener_name: 'b' }
    const c = { sidecar_id: 's2', listener_name: 'c' }
    expect(defaultYieldsOn([a, c], [b])).toEqual([a])
    expect(defaultYieldsOn([a], [a])).toEqual([])
  })

  it('reads the sidecar half to find an active default', async () => {
    const { activeDefaultTargets } = await import('@/features/MaskingCatalog/catalog')
    const a = { sidecar_id: 's1', listener_name: 'a' }
    const list = [{ name: 'hoop-default', catalog_default: false, sidecar_default: true, sidecar_targets: [a] }]
    expect(activeDefaultTargets(list)).toEqual([a])
  })
})
