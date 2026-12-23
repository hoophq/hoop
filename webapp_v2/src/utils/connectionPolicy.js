// Connection-shape policies that the React frontend needs but
// connections-metadata.json doesn't carry. CLJS keeps the equivalent
// rules hardcoded too (see references inline).
//
// Consolidated here so the next person who wants to push these into the
// JSON metadata sees the whole set in one place. Adding a new policy
// flag? Add it here, not scattered across page components.

// Connection method indicator. Derived from the raw secret values since
// the gateway doesn't store an explicit "method" field. See
// secretsCodec.js for the value-prefix-based detection.
export const CONNECTION_METHODS = {
  MANUAL: 'manual',
  SECRETS_MANAGER: 'secrets_manager',
  AWS_IAM: 'aws_iam',
  IAM_FEDERATION: 'iam_federation',
}

// Subtypes that route to the free-form custom editor regardless of
// whether the JSON catalog has a credentials entry for them. Mirrors
// the CLJS exclusion set at
// webapp/src/webapp/resources/configure_role/credentials_tab.cljs:17.
// "tcp" / "ssh" sit in the metadata catalog with HOST/PORT credentials,
// but the CLJS chose free-form for the custom + tcp/ssh combination
// because those are generic shell-style wrappers; honour that decision.
const FREE_FORM_CUSTOM_SUBTYPES = new Set([
  'tcp',
  'httpproxy',
  'ssh',
  'linux-vm',
  'claude-code',
])
export function isFreeFormCustomSubtype(subtype) {
  return Boolean(subtype) && FREE_FORM_CUSTOM_SUBTYPES.has(subtype)
}

// Which subtypes can authenticate via AWS IAM Role. CLJS limits this to
// MySQL and Postgres because those are the only RDS auth backends the
// gateway/agent currently support
// (webapp/.../setup/connection_method.cljs:92).
const AWS_IAM_ROLE_SUBTYPES = new Set(['postgres', 'mysql'])
export function supportsAwsIam(subtype) {
  return AWS_IAM_ROLE_SUBTYPES.has(subtype)
}

// The gateway's federation providers (gcp_iam, gcp_oauth) only mint BigQuery
// credentials (webapp/.../setup/connection_method.cljs:91).
export function supportsIamFederation(subtype) {
  return subtype === 'bigquery'
}

// Whether the connection is eligible for the Test Connection action: the
// shapes the gateway has a probe for (getScriptsForTestConnection in
// gateway/api/connections/connections.go); any other answers 400. Same set as
// the CLJS can-test-connection? predicate.
const TESTABLE_SHAPES = new Set([
  'database/postgres',
  'database/mysql',
  'database/mssql',
  'database/mongodb',
  'database/oracledb',
  'custom/dynamodb',
  'custom/cloudwatch',
])
export function canTestConnection({ type, subtype } = {}) {
  return TESTABLE_SHAPES.has(type + '/' + subtype)
}

// Every subtype the gateway proxies over HTTP. Mirrors the CLJS
// http-proxy-subtypes set at
// webapp/src/webapp/resources/constants.cljs:24.
const HTTP_PROXY_SUBTYPES = new Set([
  'httpproxy',
  'kibana',
  'grafana',
  'claude-code',
  'mcp',
  'mcpproxy',
])

// Which connections can launch the native-client flow. Mirrors
// can-access-native-client? in webapp/src/webapp/resources/helpers.cljs, which
// in turn reproduces the gateway's validConnectionTypes allowlist
// (gateway/api/connections/connection_credentials.go).
const NATIVE_CLIENT_DIRECT_SUBTYPES = new Set([
  'postgres',
  'ssh',
  'ssh-local',
  'github',
  'git',
])
// Matches HTTP_PROXY_SUBTYPES above, and must: the gateway's
// validConnectionTypes allowlist now carries "mcp" AND "mcpproxy"
// (connection_credentials.go), so both can be served natively and both belong
// in the drawer. mcpproxy is the protocol-aware MCP type main introduced.
const NATIVE_CLIENT_HTTP_PROXY_SUBTYPES = new Set([
  'httpproxy',
  'kibana',
  'grafana',
  'claude-code',
  'mcp',
  'mcpproxy',
])
const NATIVE_CLIENT_CUSTOM_SUBTYPES = new Set(['rdp', 'aws-ssm'])
const NATIVE_CLIENT_KUBERNETES_SUBTYPES = new Set([
  'kubernetes-token',
  'kubernetes',
  'kubernetes-eks',
])

/**
 * Whether the connection's protocol can be served natively at all, ignoring
 * whether the org currently allows it.
 *
 * Split out from canAccessNativeClient so the Native Connections drawer can
 * keep listing a role whose access_mode_connect was switched off while the user
 * still holds a live credential — otherwise the only way to disconnect it
 * would disappear.
 *
 * `postgresProxyEnabled` comes from /serverinfo. Without a Postgres proxy
 * listen address the gateway cannot serve a native postgres session. Defaults
 * to false so a failed /serverinfo hides those roles rather than offering an
 * action the gateway would reject.
 */
export function isNativeCapableSubtype(connection, { postgresProxyEnabled = false } = {}) {
  if (!connection) return false
  const { subtype, type } = connection
  const isNativeSubtype =
    NATIVE_CLIENT_DIRECT_SUBTYPES.has(subtype) ||
    NATIVE_CLIENT_HTTP_PROXY_SUBTYPES.has(subtype) ||
    NATIVE_CLIENT_KUBERNETES_SUBTYPES.has(subtype) ||
    (type === 'custom' && NATIVE_CLIENT_CUSTOM_SUBTYPES.has(subtype))
  if (!isNativeSubtype) return false
  return subtype !== 'postgres' || postgresProxyEnabled
}

export function canAccessNativeClient(connection, options = {}) {
  if (!connection || connection.access_mode_connect !== 'enabled') return false
  return isNativeCapableSubtype(connection, options)
}

// Subtypes that speak a wire protocol the browser terminal can't drive; they
// are reachable through a native client or the CLI instead. Mirrors the
// exclusion list in the CLJS can-open-web-terminal? predicate
// (webapp/src/webapp/resources/helpers.cljs).
const NON_TERMINAL_SUBTYPES = new Set([
  'tcp',
  'ssh',
  'ssh-local',
  'rdp',
  'github',
  'git',
])

// Whether the connection can be driven from the browser terminal, which is
// what an access request of type "command" runs against.
export function canOpenWebTerminal(connection) {
  if (!connection) return false
  const { subtype } = connection
  if (NON_TERMINAL_SUBTYPES.has(subtype) || HTTP_PROXY_SUBTYPES.has(subtype)) {
    return false
  }
  return (
    connection.access_mode_runbooks === 'enabled' ||
    connection.access_mode_exec === 'enabled'
  )
}

// The roles the Runbooks runner lists. Mirrors the CLJS runner's role picker.
const NON_RUNBOOK_SUBTYPES = new Set(['tcp', 'ssh', 'ssh-local'])

export function canRunRunbooks(connection) {
  if (!connection) return false
  const { subtype } = connection
  if (NON_RUNBOOK_SUBTYPES.has(subtype) || HTTP_PROXY_SUBTYPES.has(subtype)) return false
  return connection.access_mode_runbooks === 'enabled'
}

// The roles the Web Terminal picker lists. Mirrors the CLJS connection dialog.
export function canRunInTerminal(connection) {
  if (!connection) return false
  const { subtype } = connection
  if (NON_RUNBOOK_SUBTYPES.has(subtype) || HTTP_PROXY_SUBTYPES.has(subtype)) return false
  return connection.access_mode_exec === 'enabled'
}

// Whether a role offers any way in. Mirrors can-connect? in
// webapp/src/webapp/resources/helpers.cljs.
export function canConnect(connection) {
  if (!connection) return false
  return !(
    connection.access_mode_runbooks === 'disabled' &&
    connection.access_mode_exec === 'disabled' &&
    connection.access_mode_connect === 'disabled'
  )
}

// Whether the connection can be reached with `hoop connect`. Everything the
// CLI can open qualifies except custom RDP, which needs the native client.
export function canHoopCli(connection) {
  if (!connection || connection.access_mode_connect !== 'enabled') return false
  return !(connection.type === 'custom' && connection.subtype === 'rdp')
}

// A connection that mirrors a sidecar listener. The sidecar's configuration
// owns it: the API refuses to update or delete it.
export function isSidecarMirror(connection) {
  return connection?.managed_by === 'sidecar'
}
