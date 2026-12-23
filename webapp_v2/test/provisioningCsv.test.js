import { describe, expect, it } from 'vitest'
import {
  adminStatus,
  classifyImportRows,
  classifyRoleRows,
  inventoryStatus,
  isImportable,
  maskPassword,
  parseCsv,
  ROLE_COLUMNS,
  rolesToPlan,
  valuesFromCsv,
} from '@/pages/Provisioning/csv'
import {
  defaultAgentId,
  STAGE,
  toCreateRequest,
  toProvisioningResource,
  toUpdateRequest,
  visibleResources,
} from '@/pages/Provisioning/resources'
import { utf8ToBase64 } from '@/utils/base64'
import { toCSV } from '@/utils/csv'

const b64 = utf8ToBase64
const resource = (patch) => ({ id: patch.name, host: '', port: '', admin: '', stage: STAGE.NEEDS_ROLES, ...patch })

describe('resource import', () => {
  const saved = [resource({ name: 'pg-old', host: '10.0.0.1', port: '5432' })]
  const classify = (text) => classifyImportRows(parseCsv(text), saved)

  it('sorts rows into new, update, unchanged and error', () => {
    const rows = classify(
      [
        'name,type,host,port',
        'pg-new,PostgreSQL,10.0.0.9,5432',
        'pg-old,postgres,10.0.0.2,5432',
        'pg-old,postgres,10.0.0.1, 5432',
        ',postgres,h,1',
        'pg-x,,h,1',
        'my-1,MySQL,h,3306',
      ].join('\n'),
    )
    expect(rows.map((r) => r.status)).toEqual(['new', 'update', 'unchanged', 'error', 'error', 'error'])
    expect(rows[1].diff).toEqual([{ field: 'host', from: '10.0.0.1', to: '10.0.0.2' }])
    expect(rows.slice(3).map((r) => r.error)).toEqual([
      'Missing required field: name',
      'Missing required field: type',
      'Type not allowed: MySQL. Only PostgreSQL is supported.',
    ])
    expect(rows.filter(isImportable)).toHaveLength(2)
  })

  it('keeps cells as text, reads quoted commas and skips blank lines', () => {
    const rows = parseCsv('\uFEFFname,type,host,port\r\n"a,b",postgres,h,05432\r\n\r\n')
    expect(rows).toEqual([{ name: 'a,b', type: 'postgres', host: 'h', port: '05432' }])
  })

  it('creates a Resource with the catalog mark, and leaves empty values out', () => {
    expect(toCreateRequest({ name: 'pg', type: 'PostgreSQL', host: 'h', port: '' })).toEqual({
      name: 'pg',
      type: 'database',
      subtype: 'postgres',
      env_vars: { 'envvar:RESOURCE_CATALOG': b64('true'), 'envvar:HOST': b64('h') },
    })
  })

  it('updates on top of the saved document', () => {
    const doc = { name: 'pg', type: 'database', subtype: 'postgres', agent_id: 'a1', env_vars: { 'envvar:PASS': 'x' } }
    expect(toUpdateRequest(doc, { envs: { 'envvar:HOST': 'y' } })).toEqual({
      ...doc,
      env_vars: { 'envvar:PASS': 'x', 'envvar:HOST': 'y' },
    })
    expect(toUpdateRequest(doc, { envs: {}, agentId: 'a2' }).agent_id).toBe('a2')
  })
})

describe('catalog', () => {
  const api = (envs, roles) => ({
    id: '1',
    name: 'pg',
    type: 'database',
    subtype: 'postgres',
    roles,
    env_vars: Object.fromEntries(Object.entries(envs).map(([k, v]) => [`envvar:${k}`, v])),
  })

  it('derives the stage from the admin account and the roles', () => {
    expect(toProvisioningResource(api({})).stage).toBe(STAGE.NEEDS_ADMIN)
    expect(toProvisioningResource(api({ USER: b64('admin') })).stage).toBe(STAGE.NEEDS_ROLES)
    expect(toProvisioningResource(api({ USER: b64('admin') }, [{}])).stage).toBe(STAGE.READY)
  })

  it('decodes UTF-8, the Latin1 of the legacy app, and survives a bad value', () => {
    const latin1 = btoa('señha')
    expect(toProvisioningResource(api({ PASS: b64('señha') })).password).toBe('señha')
    expect(toProvisioningResource(api({ PASS: latin1 })).password).toBe('señha')
    expect(toProvisioningResource(api({ HOST: '%%%' })).host).toBe('')
  })

  it('lists the stages in order and searches by name', () => {
    const list = [
      resource({ name: 'PG-a', stage: STAGE.READY }),
      resource({ name: 'pg-b', stage: STAGE.NEEDS_ADMIN }),
      resource({ name: 'other', stage: STAGE.NEEDS_ROLES }),
    ]
    expect(visibleResources(list, { stage: null, search: '' }).map((r) => r.name)).toEqual(['pg-b', 'other', 'PG-a'])
    expect(visibleResources(list, { stage: null, search: 'pg' }).map((r) => r.name)).toEqual(['pg-b', 'PG-a'])
  })

  it('starts on the Agent the Resources share', () => {
    const agents = [{ id: 'a1' }, { id: 'a2' }]
    expect(defaultAgentId([{ agentId: 'a2' }, { agentId: 'a2' }], agents)).toBe('a2')
    expect(defaultAgentId([{ agentId: 'a2' }, { agentId: 'a1' }], agents)).toBe('a1')
    expect(defaultAgentId([{ agentId: '' }], agents)).toBe('a1')
    expect(defaultAgentId([{ agentId: '' }], [])).toBe('')
  })
})

describe('admin and inventory changes', () => {
  const needsAdmin = resource({ name: 'pg-1', stage: STAGE.NEEDS_ADMIN })

  it('matches the rows of the file by name', () => {
    const fields = [
      { key: 'username', csv: 'admin_user' },
      { key: 'password', csv: 'password' },
    ]
    const rows = parseCsv('name,admin_user,password\npg-1,root,secret\npg-9,root,x')
    expect(valuesFromCsv(rows, [needsAdmin], fields)).toEqual({
      values: { 'pg-1': { username: 'root', password: 'secret' } },
      unmatched: 1,
    })
  })

  it('counts an account as a change only when both fields are set and differ', () => {
    const initial = { username: 'root', password: 'old' }
    expect(adminStatus(needsAdmin, { username: 'root', password: '' }, initial)).toBe('incomplete')
    expect(adminStatus(needsAdmin, initial, initial)).toBe('unchanged')
    expect(adminStatus(needsAdmin, { username: 'root', password: 'new' }, initial)).toBe('added')
    expect(adminStatus(resource({ name: 'x' }), { username: 'root', password: 'new' }, initial)).toBe('updated')
  })

  it('does not count a cleared host as a change', () => {
    const initial = { host: 'h', port: '1' }
    expect(inventoryStatus(null, { host: '', port: '1' }, initial)).toBe('unchanged')
    expect(inventoryStatus(null, { host: 'h', port: '2' }, initial)).toBe('updated')
  })

  it('masks a password', () => {
    expect(maskPassword('abcd')).toBe('****')
    expect(maskPassword('abcdefg')).toBe('ab***fg')
  })
})

describe('roles file', () => {
  const resources = [resource({ name: 'pg-1' }), resource({ name: 'pg-2' })]
  const classify = (...lines) => classifyRoleRows(parseCsv([ROLE_COLUMNS.join(','), ...lines].join('\n')), resources)

  it('plans managed and external roles', () => {
    const parsed = classify('pg-1, Managed ,RO,public;sales,"select, insert",', 'pg-2,external,rw,,, app_owner ')
    expect(rolesToPlan(parsed, {}, resources)).toEqual([
      {
        resource: resources[0],
        role: { type: 'managed', role: 'ro', scopes: ['public', 'sales'], privileges: ['SELECT', 'INSERT'], sourceRole: '' },
      },
      {
        resource: resources[1],
        role: { type: 'external', role: 'rw', scopes: [], privileges: [], sourceRole: 'app_owner' },
      },
    ])
  })

  it('explains each invalid row', () => {
    const { invalid, valid } = classify(
      'pg-1,,ro,public,SELECT,',
      'pg-1,manage,ro,public,SELECT,',
      'pg-1,managed,ro,,SELECT,',
      'pg-1,managed,ro,public,SELECT,owner',
      'pg-1,external,ro,,,',
      'pg-1,external,ro,public,,owner',
      'pg-1,managed,ro,public,SELEC,',
    )
    expect(valid).toEqual([])
    expect(invalid.map((r) => [r.line, r.error.split(/[:.]/)[0]])).toEqual([
      [2, 'Fill the required columns'],
      [3, 'Type must be managed or external, and role must be ro or rw'],
      [4, 'A managed role needs scopes and permissions'],
      [5, 'A managed role must leave source_role empty'],
      [6, 'An external role needs source_role'],
      [7, 'An external role must leave scopes and permissions empty'],
      [8, 'Permissions must be SQL grants'],
    ])
  })

  it('drops duplicates and waits for a pick on a conflict', () => {
    const parsed = classify(
      'pg-1,managed,ro,a;b,"SELECT,INSERT",',
      'pg-1,managed,ro,b;a,insert select,',
      'pg-1,managed,ro,c,SELECT,',
      'pg-9,managed,ro,c,SELECT,',
    )
    expect(parsed.duplicates.map((r) => r.line)).toEqual([3])
    expect(parsed.notSelected.map((r) => r.line)).toEqual([5])
    expect(parsed.withoutRows.map((r) => r.name)).toEqual(['pg-2'])
    expect(parsed.conflicts.map((c) => c.rows.map((r) => r.line))).toEqual([[2, 4]])
    expect(rolesToPlan(parsed, {}, resources)).toEqual([])
    const [{ role }] = rolesToPlan(parsed, { [parsed.conflicts[0].id]: 4 }, resources)
    expect(role.scopes).toEqual(['c'])
  })

  it('reads back the template it offers', () => {
    const [row] = parseCsv(toCSV(ROLE_COLUMNS, [['pg-1', '', '', '', '', '']]))
    expect(Object.keys(row)).toEqual(ROLE_COLUMNS)
    expect(row.resource_name).toBe('pg-1')
  })
})
