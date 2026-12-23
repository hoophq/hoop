import { readStorage, roleKind } from '@/features/RunWorkspace/helpers'
import { SQL_SUBTYPES } from '@/features/SessionDetails/viewers/exec/output'

// CLJS writes the draft under the keyword :code-tmp-db, so the key keeps its colon.
export const DRAFT_KEY = ':code-tmp-db'
export const SELECTED_CONNECTION_KEY = 'selected-connection'
export const PANE_SIZES_KEY = 'editor-horizontal-pane-sizes'

export const SAVE_STATUS = { SAVED: 'saved', EDITED: 'edited', NOT_SAVED: 'not-saved', SAVE_FAILED: 'save-failed' }

export function readDraft() {
  try {
    return JSON.parse(readStorage(DRAFT_KEY))?.code || ''
  } catch {
    return ''
  }
}

const quotaExceeded = (err) =>
  err instanceof DOMException && (err.name === 'QuotaExceededError' || err.name === 'NS_ERROR_DOM_QUOTA_REACHED')

// A rejected write leaves the previous draft in place.
export function writeDraft(code, now = Date.now()) {
  try {
    localStorage.setItem(DRAFT_KEY, JSON.stringify({ date: now, code }))
    return SAVE_STATUS.SAVED
  } catch (err) {
    return quotaExceeded(err) ? SAVE_STATUS.NOT_SAVED : SAVE_STATUS.SAVE_FAILED
  }
}

// The CLJS Terminal stores the role as EDN: {:name "pg-prod"}.
export function roleNameFromEdn(raw) {
  if (!raw || raw === 'null') return null
  const match = /:name\s+"((?:[^"\\]|\\.)*)"/.exec(raw)
  if (!match) return null
  try {
    return JSON.parse(`"${match[1]}"`)
  } catch {
    return match[1]
  }
}

export const roleNameToEdn = (name) => `{:name ${JSON.stringify(name)}}`

export function defaultLanguage(connection) {
  if (!connection) return 'command-line'
  const { type, subtype, icon_name: icon } = connection
  if (type === 'database') return subtype || 'postgres'
  if (type === 'application') return subtype || 'command-line'
  if (type === 'custom') return 'command-line'
  if (subtype?.trim()) return subtype
  if (icon?.trim()) return icon
  return 'command-line'
}

export const LANGUAGE_OPTIONS = [
  { label: 'Shell', value: 'command-line' },
  { label: 'MySQL', value: 'mysql' },
  { label: 'Postgres', value: 'postgres' },
  { label: 'SQL Server', value: 'mssql' },
  { label: 'Oracle', value: 'oracledb' },
  { label: 'MongoDB', value: 'mongodb' },
  { label: 'JavaScript', value: 'nodejs' },
  { label: 'Python', value: 'python' },
  { label: 'Ruby', value: 'ruby-on-rails' },
  { label: 'Clojure', value: 'clojure' },
  { label: 'Elixir', value: 'elixir' },
]

const MSSQL_PREFIX = 'SET NOCOUNT ON;\nUSE ['

export const withMssqlDatabase = (database, script) => `${MSSQL_PREFIX}${database}];\n${script}`

export function stripMssqlScript(script) {
  if (typeof script !== 'string' || !script.startsWith(MSSQL_PREFIX)) return script
  return script.split('\n').slice(2).join('\n')
}

// The database picked in the schema tree prefixes the script, per dialect.
export function scriptForDatabase(kind, database, script) {
  if (!database) return script
  switch (kind) {
    case 'postgres':
      return `\\set QUIET on\n\\c ${database}\n\\set QUIET off\n${script}`
    case 'mssql':
      return withMssqlDatabase(database, script)
    case 'mysql':
    case 'mongodb':
      return `use ${database};\n${script}`
    default:
      return script
  }
}

export { roleKind }

export const isSqlKind = (kind) => SQL_SUBTYPES.has(kind)

export function hasSchemaPanel(connection) {
  if (!connection) return false
  return connection.type === 'database' || connection.subtype === 'dynamodb' || connection.subtype === 'cloudwatch'
}

export const needsJiraTemplate = (connection) => Boolean(connection?.jira_issue_template_id?.trim())

export const needsRequirementsCallout = (connection, jiraEnabled) =>
  Boolean(connection && (connection.mandatory_metadata_fields?.length || (jiraEnabled && needsJiraTemplate(connection))))

export const OAUTH_NOT_CONNECTED = 'oauth_not_connected'

// The gateway sends the refusal as an HTTP error or as a failed run.
export function runBlockedByOAuth(exec) {
  const failedRun = exec.status === 'success' && exec.data?.output_status === 'failed'
  if (exec.status !== 'failure' && !failedRun) return false
  const data = failedRun ? exec.data.output : exec.data
  const text = typeof data === 'string' ? data : JSON.stringify(data ?? '')
  return text.includes(OAUTH_NOT_CONNECTED)
}

export function execSnackbar(result) {
  if (result?.has_review) {
    return { level: 'info', text: 'Script sent for approval', description: 'It needs approval before it runs.' }
  }
  if (result?.output_status === 'running') {
    return {
      level: 'info',
      text: 'Session is still running',
      description:
        'The gateway timed out after 50s. Your session keeps executing in the background, open session details to track progress.',
    }
  }
  if (result?.output_status === 'failed') return { level: 'error', text: 'Script failed' }
  if (result?.ai_analysis?.action === 'block_execution') return null
  return { level: 'success', text: 'Script executed' }
}

const isMac = () => typeof navigator !== 'undefined' && /Mac/.test(navigator.userAgent || '')

export const RUN_SHORTCUT_LABEL = () => (isMac() ? 'cmd + Enter' : 'ctrl + Enter')

export const modKey = () => (isMac() ? 'Cmd' : 'Ctrl')

// Shortcut text: ⌘, ⌥ and ⇧ read as Ctrl, Alt and Shift off macOS.
export function shortcutText(combo, mac = isMac()) {
  if (mac) return combo
  return combo.replaceAll('⌘', 'Ctrl').replaceAll('⌥', 'Alt').replaceAll('⇧', 'Shift')
}

// A pick of the same role clears the tree without a new name, so the tree compares what it loaded.
export const schemaNeedsLoad = ({ role, kind, loaded }) =>
  Boolean(role) && (loaded.roleName !== role || loaded.kind !== kind)
