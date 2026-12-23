import Papa from 'papaparse'
import { isSupportedType, STAGE } from './resources'

export const IMPORT_COLUMNS = ['name', 'type', 'host', 'port']
export const ROLE_COLUMNS = ['resource_name', 'type', 'role', 'scopes', 'permissions', 'source_role']

export function parseCsv(text) {
  return Papa.parse(text, { header: true, skipEmptyLines: true }).data
}

export async function readCsv(file) {
  return parseCsv(await file.text())
}

const lower = (value) => (value ?? '').trim().toLowerCase()

// ── Resource import ─────────────────────────────────────────────────────────

function importError({ name, type }) {
  if (!name) return 'Missing required field: name'
  if (!type) return 'Missing required field: type'
  if (!isSupportedType(type)) return `Type not allowed: ${type}. Only PostgreSQL is supported.`
  return null
}

export function classifyImportRows(rows, resources) {
  const byName = new Map(resources.map((r) => [r.name, r]))
  return rows.map((raw, index) => {
    const row = {
      line: index + 1,
      name: raw.name ?? '',
      type: raw.type ?? '',
      host: raw.host ?? '',
      port: (raw.port ?? '').trim(),
    }
    const error = importError(row)
    if (error) return { ...row, status: 'error', error }
    const saved = byName.get(row.name)
    if (!saved) return { ...row, status: 'new' }
    const changed = ['host', 'port'].filter((key) => row[key] !== saved[key])
    if (changed.length === 0) return { ...row, status: 'unchanged' }
    // An empty cell never clears the saved value, so it is not shown as a change.
    const diff = changed.filter((key) => row[key]).map((key) => ({ field: key, from: saved[key], to: row[key] }))
    return { ...row, status: 'update', diff }
  })
}

export const isImportable = (row) => row.status === 'new' || row.status === 'update'

// ── Admin accounts and inventory: one row per selected resource ─────────────

// `fields`: [{ key, csv }]. An empty host or port keeps the saved value; an
// admin account is taken whole, so an incomplete row is seen as incomplete.
export function valuesFromCsv(rows, resources, fields) {
  const byName = new Map(resources.map((r) => [r.name, r]))
  const values = {}
  for (const row of rows) {
    const resource = byName.get(row.name)
    if (!resource) continue
    values[resource.id] = Object.fromEntries(fields.map(({ key, csv }) => [key, row[csv] ?? '']))
  }
  return { values, unmatched: rows.filter((row) => !byName.has(row.name)).length }
}

export function adminStatus(resource, values, initial) {
  if (!values.username || !values.password) return 'incomplete'
  if (values.username === initial.username && values.password === initial.password) return 'unchanged'
  return resource.stage === STAGE.NEEDS_ADMIN ? 'added' : 'updated'
}

export function inventoryStatus(_resource, values, initial) {
  const differs = (key) => Boolean(values[key]) && values[key] !== initial[key]
  return differs('host') || differs('port') ? 'updated' : 'unchanged'
}

export const isChange = (status) => status === 'added' || status === 'updated'

export function maskPassword(password) {
  if (password.length <= 4) return '*'.repeat(password.length)
  return password.slice(0, 2) + '*'.repeat(password.length - 4) + password.slice(-2)
}

// ── Roles ───────────────────────────────────────────────────────────────────

const PERMISSIONS = new Set([
  'SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER', 'CREATE', 'EXECUTE',
])

// The Agent enforces the same shape (agent/controller/system/pgmanager).
const TYPE_RULES = {
  managed: { required: ['scopes', 'permissions'], forbidden: ['sourceRole'] },
  external: { required: ['sourceRole'], forbidden: ['scopes', 'permissions'] },
}
const ROLES = new Set(['ro', 'rw'])

const ROLE_ERRORS = {
  missing: 'Fill the required columns: resource_name, type, role.',
  enums: 'Type must be managed or external, and role must be ro or rw.',
  permissions: `Permissions must be SQL grants: ${[...PERMISSIONS].join(', ')}.`,
  required: {
    managed: 'A managed role needs scopes and permissions.',
    external: 'An external role needs source_role.',
  },
  forbidden: {
    managed: 'A managed role must leave source_role empty.',
    external: 'An external role must leave scopes and permissions empty: they come from source_role.',
  },
}

const tokens = (value, separator) => (value ?? '').split(separator).map((t) => t.trim()).filter(Boolean)

// Scope names can hold a comma, so only `;` separates them.
export const splitScopes = (value) => tokens(value, ';')
export const splitPermissions = (value) => tokens(value, /[,;\s]+/).map((p) => p.toUpperCase())

const filled = (value) => Boolean(value?.trim())

function roleError(row) {
  if (!filled(row.type) || !filled(row.role)) return ROLE_ERRORS.missing
  const type = lower(row.type)
  if (!Object.hasOwn(TYPE_RULES, type) || !ROLES.has(lower(row.role))) return ROLE_ERRORS.enums
  const { required, forbidden } = TYPE_RULES[type]
  if (!required.every((key) => filled(row[key]))) return ROLE_ERRORS.required[type]
  if (forbidden.some((key) => filled(row[key]))) return ROLE_ERRORS.forbidden[type]
  if (type === 'managed') {
    const permissions = splitPermissions(row.permissions)
    if (!permissions.length || !permissions.every((p) => PERMISSIONS.has(p))) return ROLE_ERRORS.permissions
  }
  return null
}

const conflictKey = (row) => JSON.stringify([row.resourceName, lower(row.type), lower(row.role)])
const identityKey = (row) =>
  JSON.stringify([
    conflictKey(row),
    splitScopes(row.scopes.toLowerCase()).sort(),
    splitPermissions(row.permissions).sort(),
    lower(row.sourceRole),
  ])

function groupBy(rows, keyOf) {
  const groups = new Map()
  for (const row of rows) {
    const key = keyOf(row)
    if (groups.has(key)) groups.get(key).push(row)
    else groups.set(key, [row])
  }
  return [...groups.values()]
}

// Rows for the same resource, type and role that differ elsewhere conflict:
// the user picks one of them.
export function classifyRoleRows(rawRows, resources) {
  const names = new Set(resources.map((r) => r.name))
  const rows = rawRows.map((raw, index) => ({
    line: index + 2,
    resourceName: raw.resource_name ?? '',
    type: raw.type ?? '',
    role: raw.role ?? '',
    scopes: raw.scopes ?? '',
    permissions: raw.permissions ?? '',
    sourceRole: raw.source_role ?? '',
  }))
  const checked = rows
    .filter((row) => names.has(row.resourceName))
    .map((row) => ({ row, error: roleError(row) }))
  const identical = groupBy(
    checked.filter((c) => !c.error).map((c) => c.row),
    identityKey,
  )
  const groups = groupBy(identical.map(([first]) => first), conflictKey)
  const inCsv = new Set(rows.map((r) => r.resourceName))
  return {
    total: rows.length,
    valid: groups.filter((g) => g.length === 1).flat(),
    conflicts: groups.filter((g) => g.length > 1).map((group) => ({ id: `line-${group[0].line}`, rows: group })),
    duplicates: identical.flatMap(([, ...rest]) => rest),
    invalid: checked.filter((c) => c.error).map((c) => ({ ...c.row, error: c.error })),
    notSelected: rows.filter((row) => !names.has(row.resourceName)),
    withoutRows: resources.filter((r) => !inCsv.has(r.name)),
  }
}

function toRole(row) {
  const type = lower(row.type)
  return {
    type,
    role: lower(row.role),
    scopes: type === 'managed' ? splitScopes(row.scopes) : [],
    privileges: type === 'managed' ? splitPermissions(row.permissions) : [],
    sourceRole: type === 'external' ? row.sourceRole.trim() : '',
  }
}

// `picks`: { [conflict id]: line }. Returns [{ resource, role }] to plan.
export function rolesToPlan(classified, picks, resources) {
  const byName = new Map(resources.map((r) => [r.name, r]))
  const picked = classified.conflicts.flatMap(({ id, rows }) => rows.filter((row) => row.line === picks[id]))
  return groupBy([...classified.valid, ...picked], (row) => row.resourceName)
    .flat()
    .map((row) => ({ resource: byName.get(row.resourceName), role: toRole(row) }))
}
