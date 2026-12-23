// How the schema tree loads, per role kind.
export const SCHEMA_SHAPE = {
  postgres: 'databases',
  mysql: 'databases',
  mssql: 'databases',
  mongodb: 'databases',
  oracledb: 'schemas',
  dynamodb: 'tables',
  cloudwatch: 'logGroups',
}

export const schemaShape = (kind) => SCHEMA_SHAPE[kind] || null

const LIST_WORDS = {
  postgres: 'databases',
  mysql: 'databases',
  mongodb: 'databases',
  oracledb: 'schemas',
  mssql: 'databases',
  dynamodb: 'tables',
  cloudwatch: 'log groups',
}

const DATABASE_WORDS = {
  postgres: 'schemas',
  mysql: 'schemas',
  mongodb: 'collections',
  oracledb: 'schemas',
  mssql: 'schemas',
  dynamodb: 'columns',
  cloudwatch: 'log streams',
}

export function emptyState(kind, { forDatabase = false } = {}) {
  const word = (forDatabase ? DATABASE_WORDS : LIST_WORDS)[kind] || 'data'
  return {
    title: `No ${word} found`,
    text: `We couldn't find any ${word} for this ${forDatabase ? 'database' : 'resource role'}.`,
  }
}

export const loadingText = (kind) =>
  kind === 'dynamodb' ? 'Loading columns...' : kind === 'cloudwatch' ? 'Selecting log group...' : 'Loading tables...'

export const panelTitle = (connection) => (connection?.subtype === 'cloudwatch' ? 'Log Groups' : 'Database Schema')

const byName = (a, b) => (a < b ? -1 : a > b ? 1 : 0)

// {schemas: [{name, tables: [..]}]} → [{name, tables: [..sorted]}], sorted by name.
export function schemasOf(response) {
  return (response?.schemas || [])
    .map((s) => ({ name: s.name, tables: [...(s.tables || [])].sort(byName) }))
    .sort((a, b) => byName(a.name, b.name))
}

export const tablesAsList = (response) => response?.schemas?.[0]?.tables || []

export const columnsOf = (response) => (response?.columns || []).map((c) => ({ name: c.name, type: c.type }))

export const columnsKey = (database, schema, table) => `${database ?? ''}\u0000${schema ?? ''}\u0000${table}`

export function columnsParams({ database, schema, table }) {
  const params = {}
  if (database) params.database = database
  params.table = table
  if (schema) params.schema = schema
  return params
}
