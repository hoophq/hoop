import { describe, expect, it, vi } from 'vitest'
import {
  FRAMEWORKS,
  PURPOSES,
  TEMPLATES,
  agentTemplatesForSubtype,
  availableTemplates,
  countsTowardFreePlan,
  describeRule,
  describeTemplate,
  filterTemplates,
  findTemplate,
  sortTemplates,
  templateListenerBlocked,
  templatePayload,
} from '@/features/GuardrailCatalog/catalog'
import { lanesFor } from '@/pages/Sidecars/rules'

// rules.js reaches the API client through the rule services.
vi.mock('@/services/api', () => ({ default: {} }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))

describe('guardrail catalog', () => {
  it('has one default per protocol, each with a reason', () => {
    const defaults = TEMPLATES.filter((t) => t.default)
    const protocols = defaults.flatMap((t) => t.protocols)
    expect(new Set(protocols).size).toBe(protocols.length)
    for (const t of defaults) {
      expect(t.why, t.id).toBeTruthy()
      expect(t.sidecar?.rules?.length, t.id).toBeGreaterThan(0)
    }
    expect(findTemplate('sql-block-destructive-ddl')?.default).toBe(true)
  })

  it('blocks a listener of a protocol the template does not run on', () => {
    const blocked = templateListenerBlocked(findTemplate('sql-block-destructive-ddl'))
    expect(blocked(null, { protocol: 'mysql' })).toBeNull()
    expect(blocked(null, { protocol: 'http' })).toMatch(/^This template runs on PostgreSQL, MySQL/)
  })

  it('finds a template by an old name', () => {
    expect(findTemplate('mysql-block-unsafe-write')?.id).toBe('sql-block-unsafe-write')
    expect(findTemplate('pg-block-destructive-ddl')?.protocols).toContain('mysql')
  })

  it('hides agent-only templates without agents', () => {
    expect(availableTemplates({ agents: false }).every((t) => t.sidecar)).toBe(true)
    expect(availableTemplates({ agents: true }).length).toBe(TEMPLATES.length)
  })

  it('tags every template with what it protects against', () => {
    const purposes = PURPOSES.map((p) => p.id)
    for (const t of TEMPLATES) expect(purposes, t.id).toContain(t.purpose)
    expect(FRAMEWORKS.map((f) => f.id)).toEqual(['soc2', 'hipaa', 'pci_dss', 'gdpr'])

    const exec = filterTemplates(TEMPLATES, { purposes: ['code_execution'] })
    expect(exec.map((t) => t.id)).toContain('mssql-block-xp-cmdshell')
    expect(exec.every((t) => t.purpose === 'code_execution')).toBe(true)
    expect(filterTemplates(TEMPLATES, { search: 'privileged access' }).map((t) => t.id)).toContain(
      'sql-block-grant-changes',
    )
  })

  it('filters by protocol and compliance, defaults first', () => {
    const pg = filterTemplates(TEMPLATES, { protocols: ['postgres'] })
    expect(pg.length).toBeGreaterThan(2)
    expect(pg.every((t) => t.protocols.includes('postgres'))).toBe(true)
    expect(sortTemplates(pg)[0].default).toBe(true)

    const pci = filterTemplates(TEMPLATES, { frameworks: ['pci_dss'] })
    expect(pci.length).toBeGreaterThan(0)
    expect(pci.every((t) => t.compliance.includes('pci_dss'))).toBe(true)

    expect(filterTemplates(TEMPLATES, { search: 'zzz-no-match' })).toEqual([])
  })

  it('sorts the templates a sidecar runs first', () => {
    const sorted = sortTemplates(TEMPLATES, ['http'])
    const firstOther = sorted.findIndex((t) => !t.protocols.includes('http'))
    expect(sorted[0].id).toBe('http-block-destructive-verbs')
    expect(sorted.slice(firstOther).every((t) => !t.protocols.includes('http'))).toBe(true)
  })

  it('describes rules in words', () => {
    expect(describeRule({ type: 'operation', operations: ['drop', 'truncate'] })).toBe('Blocks DROP and TRUNCATE')
    expect(describeRule({ type: 'http_resource', methods: ['delete'], resources: ['/**'] })).toBe(
      'Blocks DELETE requests to /**',
    )
    expect(describeRule({ type: 'operation', operations: [] })).toBeNull()
    expect(describeTemplate(findTemplate('sql-block-destructive-ddl'))).toEqual(['Blocks DROP and TRUNCATE'])
  })

  it('builds the create payload from a template', () => {
    const t = findTemplate('sql-block-destructive-ddl')
    const targets = [{ sidecar_id: 's1', listener_name: 'appdb' }]
    const body = templatePayload(t, { targets })
    expect(body.name).toBe(t.id)
    expect(body.sidecar_spec).toEqual(t.sidecar)
    expect(body.sidecar_targets).toEqual(targets)
    expect(body.connection_ids).toEqual([])
  })

  it('binds a template to Resource Roles with its agent half', () => {
    const t = findTemplate('ddb-block-table-delete')
    const body = templatePayload(t, { connectionIds: ['c1'] })
    expect(body.connection_ids).toEqual(['c1'])
    expect(body.input).toEqual(t.agent.input)
    expect(body.sidecar_spec).toBeNull()
  })

  it('keeps the activation cards for agent subtypes', () => {
    expect(agentTemplatesForSubtype('postgres').length).toBeGreaterThan(0)
    expect(agentTemplatesForSubtype('oracledb').length).toBeGreaterThan(0)
  })

  it('binds a template only to the lanes of its protocol', () => {
    const sidecar = {
      configuration: {
        listeners: [
          { name: 'appdb', protocol: 'postgres' },
          { name: 'api', protocol: 'http' },
        ],
      },
    }
    expect(lanesFor(findTemplate('sql-block-destructive-ddl'), sidecar, ['appdb', 'api'])).toEqual(['appdb'])
  })

  it('says a deferred match flags instead of blocking', () => {
    expect(describeRule({ type: 'operation', operations: ['drop'], action: 'defer' })).toBe(
      'Flags DROP, and the Rego policy decides',
    )
    expect(describeRule({ type: 'operation', operations: ['drop'] })).toBe('Blocks DROP')
  })

  it('does not count an unedited default toward the free plan', () => {
    expect(countsTowardFreePlan({ name: 'sql-block-destructive-ddl', catalog_default: true })).toBe(false)
    expect(countsTowardFreePlan({ name: 'mine' })).toBe(true)
  })
})
