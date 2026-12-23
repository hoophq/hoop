import { parseCommands } from '@/features/NativeConnections/helpers'

export const LIST_PATH = '/features/machine-identities'
export const NEW_PATH = `${LIST_PATH}/new`
export const editPath = (name) => `${LIST_PATH}/edit/${encodeURIComponent(name)}`
export const rolesPath = (name) => `${LIST_PATH}/${encodeURIComponent(name)}/roles`

export function uniqueSorted(values) {
  return [...new Set(values)].sort((a, b) => a.localeCompare(b))
}

export function sanitizeIdentityName(value) {
  return value.replace(/\s+/g, '-').replace(/[^A-Za-z0-9_.-]/g, '')
}

export function filterIdentities(identities, { role, attribute }) {
  return identities
    .filter((identity) => !role || (identity.connection_names ?? []).includes(role))
    .filter((identity) => !attribute || (identity.attributes ?? []).includes(attribute))
    .sort((a, b) => a.name.localeCompare(b.name))
}

// A credential carries no attributes, so they come from the attribute list:
// Map { connection name => [attribute name] }.
export function attributesByRole(attributes) {
  const byRole = new Map()
  for (const attribute of attributes) {
    for (const role of attribute.connection_names ?? []) {
      byRole.set(role, [...(byRole.get(role) ?? []), attribute.name])
    }
  }
  return byRole
}

export function filterCredentials(credentials, { search = '', role, attribute, roleAttributes = new Map() }) {
  const query = search.trim().toLowerCase()
  return credentials
    .filter((credential) => credential.connection_name.toLowerCase().includes(query))
    .filter((credential) => !role || credential.connection_name === role)
    .filter((credential) => !attribute || (roleAttributes.get(credential.connection_name) ?? []).includes(attribute))
}

// The values a client needs to connect. The shape decides, not connection_type:
// the gateway reports AWS SSM as "custom", and an HTTP proxy has a host as a
// database does but signs in with its token.
export function credentialFields(credential) {
  const commands = credential.proxy_token ? parseCommands(credential.command) : {}
  const fields = credential.aws_access_key_id
    ? [
        ['Access Key ID', credential.aws_access_key_id],
        ['Secret Access Key', credential.aws_secret_access_key],
        ['Endpoint URL', credential.endpoint_url],
      ]
    : [
        ['Database Name', credential.database_name],
        ['Host', credential.hostname],
        ['Username', credential.username],
        ['Password', credential.password],
        ['Proxy Token', credential.proxy_token],
        ['Port', credential.port],
        ['Endpoint URL', credential.endpoint_url],
        ['MCP URL', commands.mcp],
        ['Command cURL', commands.curl],
        ['Command Browser', commands.browser],
      ]
  const hasSecret = ['aws_access_key_id', 'password', 'proxy_token'].some((key) => credential[key])
  if (!hasSecret) fields.push(['Secret Key', credential.secret_key])
  return fields.filter(([, value]) => value).map(([label, value]) => ({ label, value }))
}
