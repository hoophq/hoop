import { CLIENT_DOWNLOAD_LIMIT, parseMatrix } from '@/features/SessionDetails/viewers/exec/output'

export function roleKind(role) {
  if (!role) return undefined
  return role.subtype?.trim() || role.icon_name?.trim() || role.type
}

export function metadataObject(rows) {
  const out = {}
  for (const { key, value } of rows || []) {
    if (key?.trim() && value?.trim()) out[key] = value
  }
  return out
}

// DynamoDB and CloudWatch read the table or log group the Web Terminal picked
// (localStorage `selected-database`).
export function envVarsFor(connection, selectedDatabase) {
  if (!selectedDatabase) return null
  if (connection?.subtype === 'dynamodb') return { 'envvar:TABLE_NAME': btoa(selectedDatabase) }
  if (connection?.subtype === 'cloudwatch') return { 'envvar:LOG_GROUP_NAME': btoa(selectedDatabase) }
  return null
}

export function clockTime(date = new Date()) {
  const pad = (n) => String(n).padStart(2, '0')
  return `[${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}]`
}

export function timeElapsed(ms) {
  const seconds = (ms || 0) / 1000
  if (seconds < 1) return 'less than a second'
  const unit = (n, name) => `${n} ${name}${n > 1 ? 's' : ''}`
  if (seconds < 60) return unit(Math.floor(seconds), 'second')
  if (seconds < 3600) return unit(Math.floor(seconds / 60), 'minute')
  const totalMinutes = Math.floor(seconds / 60)
  const hours = Math.floor(totalMinutes / 60)
  const minutes = totalMinutes % 60
  return unit(hours, 'hour') + (minutes >= 1 ? ` and ${unit(minutes, 'minute')}` : '')
}

// One run is prepared at a time. release() frees Run when the person cancels
// before the run's requests end; that run's own end then leaves the newer one alone.
export function createRunGuard(onBusy) {
  let busy = 0
  let seq = 0
  const release = () => {
    busy = 0
    onBusy(false)
  }
  return {
    isBusy: () => busy !== 0,
    release,
    run: async (work) => {
      if (busy) return false
      const token = ++seq
      busy = token
      onBusy(true)
      try {
        await work()
      } finally {
        if (busy === token) release()
      }
      return true
    },
  }
}

// Ctrl+Enter reaches Run behind every modal: a run in flight or a form open takes no new run.
export const runBlocked = ({ preparing, formOpen, execStatus, batchStatus }) =>
  preparing || formOpen || execStatus === 'loading' || batchStatus === 'running'

// Above the client download limit the gateway serves downloads, so only the Tabular tab needs the matrix.
export const needsMatrix = ({ sql, output, tabularTab }) =>
  Boolean(sql && output) && (tabularTab || output.length <= CLIENT_DOWNLOAD_LIMIT)

// A run returns its output from the header on; only the stored Oracle session output has a line before it.
export const outputMatrix = ({ sql, output, tabularTab }) =>
  needsMatrix({ sql, output, tabularTab }) ? parseMatrix(output) : null

// The gateway attributes the session to the webapp from this header, as for the CLJS app.
export const EXEC_HEADERS = { 'User-Client': 'webapp.core' }

export const readStorage = (key) => {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

export const writeStorage = (key, value) => {
  try {
    if (value == null) localStorage.removeItem(key)
    else localStorage.setItem(key, value)
  } catch {
    // storage off: the value lasts for this page only
  }
}

// Written by the Web Terminal schema tree, read by both runners.
export const SELECTED_DATABASE_KEY = 'selected-database'
// Shared by the Runbooks runner and the Web Terminal, in both apps.
export const DARK_KEY = 'dark-mode'

export const readDark = () => readStorage(DARK_KEY) === 'true'

export const messageOf = (err) => err?.response?.data?.message || err?.message


export const hasRows = (output) => Boolean(output) && output.includes('\n')
