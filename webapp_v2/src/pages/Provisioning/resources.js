import { base64ToUtf8, utf8ToBase64 } from '@/utils/base64'

export const STAGE = { NEEDS_ADMIN: 'needs-admin', NEEDS_ROLES: 'needs-roles', READY: 'ready' }

const STAGE_ORDER = [STAGE.NEEDS_ADMIN, STAGE.NEEDS_ROLES, STAGE.READY]

export const TABS = [
  { value: 'inventory', label: 'Inventory', stage: null },
  { value: 'manage', label: 'Manage', stage: STAGE.NEEDS_ADMIN },
  { value: 'provision', label: 'Provision', stage: STAGE.NEEDS_ROLES },
]

export const PAGE_SIZE = 50

const ENV_PREFIX = 'envvar:'
const DISPLAY_TYPE = { postgres: 'PostgreSQL' }
const SUBTYPE = { PostgreSQL: 'postgres', postgres: 'postgres' }

export const isSupportedType = (type) => Object.hasOwn(SUBTYPE, type)

export function plural(count, word) {
  return `${count} ${word}${count === 1 ? '' : 's'}`
}

function decodeEnv(envs, key) {
  const value = envs?.[ENV_PREFIX + key]
  if (!value) return ''
  try {
    const text = base64ToUtf8(value)
    // The legacy app stored Latin1 bytes, which are not valid UTF-8.
    return text.includes('\uFFFD') ? atob(value) : text
  } catch {
    return ''
  }
}

// Empty values are left out, so a merge keeps what the resource already has.
export function encodeEnvs(values) {
  return Object.fromEntries(
    Object.entries(values)
      .filter(([, value]) => value != null && value !== '')
      .map(([key, value]) => [ENV_PREFIX + key, utf8ToBase64(String(value))]),
  )
}

// Only the CSV import marks a resource, and the hub lists only marked ones.
export const isCatalogResource = (resource) => resource.env_vars?.[`${ENV_PREFIX}RESOURCE_CATALOG`] != null

export function toProvisioningResource(resource) {
  const envs = resource.env_vars
  const host = decodeEnv(envs, 'HOST')
  const port = decodeEnv(envs, 'PORT')
  const admin = decodeEnv(envs, 'USER')
  const subtype = resource.subtype || resource.type
  let stage = STAGE.NEEDS_ROLES
  if (!admin) stage = STAGE.NEEDS_ADMIN
  else if (resource.roles?.length) stage = STAGE.READY
  return {
    id: resource.id,
    name: resource.name,
    dbType: DISPLAY_TYPE[subtype] ?? subtype,
    host,
    port,
    address: port ? `${host}:${port}` : host,
    agentId: resource.agent_id || '',
    admin,
    password: decodeEnv(envs, 'PASS'),
    stage,
  }
}

export const inStage = (resources, stage) => (stage ? resources.filter((r) => r.stage === stage) : resources)

export function visibleResources(resources, { stage, search }) {
  const query = search.toLowerCase()
  return inStage(resources, stage)
    .filter((r) => r.name.toLowerCase().includes(query))
    .sort((a, b) => STAGE_ORDER.indexOf(a.stage) - STAGE_ORDER.indexOf(b.stage))
}

export function setupSteps(stage) {
  const done = { state: 'complete', color: 'green' }
  const active = { state: 'action required', color: 'amber' }
  const locked = { state: 'complete previous steps first', color: 'gray' }
  const states = {
    [STAGE.NEEDS_ADMIN]: [done, active, locked],
    [STAGE.NEEDS_ROLES]: [done, done, active],
    [STAGE.READY]: [done, done, done],
  }[stage]
  return ['Discovered', 'Admin account', 'Roles configured'].map((label, i) => ({ label, ...states[i] }))
}

// The body of POST /resources for a new row of the import.
export function toCreateRequest(row) {
  return {
    name: row.name,
    type: 'database',
    subtype: SUBTYPE[row.type] ?? row.type,
    env_vars: importEnvs(row),
  }
}

export function importEnvs(row) {
  return encodeEnvs({ RESOURCE_CATALOG: 'true', HOST: row.host, PORT: row.port })
}

// PUT /resources/:name replaces the document, so it starts from the saved one.
export function toUpdateRequest(saved, { envs, agentId, subtype }) {
  return {
    name: saved.name,
    type: saved.type || 'database',
    subtype: saved.subtype || subtype,
    agent_id: agentId || saved.agent_id || '',
    env_vars: { ...saved.env_vars, ...envs },
  }
}

// The Agent every selected resource already uses, else the first one: a
// password edit must not move a resource to another Agent.
export function defaultAgentId(resources, agents) {
  const used = [...new Set(resources.map((r) => r.agentId))]
  if (used.length === 1 && agents.some((a) => a.id === used[0])) return used[0]
  return agents[0]?.id ?? ''
}
