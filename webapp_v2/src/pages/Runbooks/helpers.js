import { CLIENT_DOWNLOAD_LIMIT } from '@/features/SessionDetails/viewers/exec/output'

export function roleKind(role) {
  if (!role) return undefined
  return role.subtype?.trim() || role.icon_name?.trim() || role.type
}

export function repoName(repository) {
  if (typeof repository !== 'string') return ''
  return repository.split('/').filter(Boolean).pop() || ''
}

const byName = (a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0)

function sortNodes(nodes) {
  const folders = nodes.filter((n) => n.type === 'folder').sort(byName)
  const files = nodes.filter((n) => n.type === 'file').sort(byName)
  for (const folder of folders) folder.children = sortNodes(folder.children)
  return [...folders, ...files]
}

export function buildTree(items) {
  const root = []
  for (const { name } of items) {
    const parts = name.split('/')
    let level = root
    let path = ''
    parts.forEach((part, index) => {
      path = path ? `${path}/${part}` : part
      if (index === parts.length - 1) {
        level.push({ type: 'file', name: part, path: name })
        return
      }
      let folder = level.find((n) => n.type === 'folder' && n.name === part)
      if (!folder) {
        folder = { type: 'folder', name: part, path, children: [] }
        level.push(folder)
      }
      level = folder.children
    })
  }
  return sortNodes(root)
}

export const matchesSearch = (item, term) => item.name.toLowerCase().includes(term.trim().toLowerCase())

export function visibleRepositories(repositories, term) {
  const list = repositories || []
  if (!term?.trim()) return list.filter((r) => r.items?.length)
  return list
    .map((r) => ({ ...r, items: (r.items || []).filter((item) => matchesSearch(item, term)) }))
    .filter((r) => r.items.length)
}

export function ancestorPaths(name) {
  const parts = name.split('/')
  return parts.slice(0, -1).map((_, i) => parts.slice(0, i + 1).join('/'))
}

export function findRunbook(repositories, name, repository) {
  const repo = (repositories || []).find((r) => r.repository === repository)
  const item = repo?.items?.find((i) => i.name === name)
  return item ? { item, repo } : null
}

// CLJS treats a missing `required` as true.
export function isRequired(meta) {
  const required = meta?.required
  return required !== false && required !== 'false'
}

const MAX_ORDER = Number.MAX_SAFE_INTEGER

export function sortedParams(metadata) {
  const params = Object.keys(metadata || {})
  return params.sort((a, b) => (metadata[a]?.order ?? MAX_ORDER) - (metadata[b]?.order ?? MAX_ORDER))
}

export function initialValues(metadata) {
  const values = {}
  for (const [param, meta] of Object.entries(metadata || {})) values[param] = meta?.default ?? ''
  return values
}

export function paramError(param, meta, value) {
  const text = value == null ? '' : String(value)
  if (isRequired(meta) && text.trim() === '') return `${param} is required.`
  const min = Number.parseInt(meta?.minlength, 10)
  if (text !== '' && Number.isFinite(min) && text.length < min) return `Minimum length is ${min} characters.`
  const max = Number.parseInt(meta?.maxlength, 10)
  if (Number.isFinite(max) && text.length > max) return `Maximum length is ${max} characters.`
  return null
}

export function paramErrors(metadata, values) {
  const errors = {}
  for (const param of sortedParams(metadata)) {
    const error = paramError(param, metadata[param], values[param])
    if (error) errors[param] = error
  }
  return errors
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

// The gateway labels the session "webapp.runbook.exec" from this header, as for the CLJS runner.
export const EXEC_HEADERS = { 'User-Client': 'webapp.core' }

export function execPayload({ runbook, connection, params, metadata, selectedDatabase, extra, batchId }) {
  const payload = {
    file_name: runbook.name,
    connection_name: connection.name,
    repository: runbook.repository,
    parameters: params,
    env_vars: envVarsFor(connection, selectedDatabase),
    metadata,
  }
  if (runbook.commit) payload.ref_hash = runbook.commit
  if (batchId) payload.session_batch_id = batchId
  return { ...payload, ...(extra || {}) }
}

export function execSnackbar(result, runbookName) {
  if (result?.has_review) {
    return {
      level: 'info',
      text: 'Runbook sent for approval',
      description: result.ai_analysis
        ? 'The AI Analyzer flagged this Runbook. It needs approval before it runs.'
        : 'It needs approval before it runs.',
    }
  }
  if (result?.output_status === 'running') {
    return {
      level: 'info',
      text: 'Runbook is still running',
      description:
        'The gateway timed out after 50s. Your Runbook keeps running in the background. Open the session details to follow it.',
    }
  }
  if (result?.output_status === 'failed') return { level: 'error', text: 'Runbook failed' }
  // The AI Analyzer card says it when it blocked the run.
  if (result?.ai_analysis?.action === 'block_execution') return null
  return { level: 'success', text: `Runbook "${runbookName}" executed.` }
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
