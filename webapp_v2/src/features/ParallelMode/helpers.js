import { canRunRunbooks } from '@/utils/connectionPolicy'

export const MIN_ROLES = 2

export const SOURCES = { RUNBOOK: 'runbook', TERMINAL: 'terminal' }

export const SOURCE_BADGE = { runbook: 'From runbook', terminal: 'From terminal' }

const EXCLUDED_SUBTYPES = new Set(['tcp', 'httpproxy', 'grafana', 'kibana', 'ssh', 'ssh-local', 'git', 'github'])

// The gateway refuses a runbook on a role without runbooks access, a script without exec.
export function validForParallel(connection, source) {
  if (!connection || EXCLUDED_SUBTYPES.has(connection.subtype)) return false
  if (connection.status !== 'online') return false
  if (source === SOURCES.RUNBOOK) return canRunRunbooks(connection)
  return connection.access_mode_exec === 'enabled'
}

export const STATUS = {
  QUEUED: 'queued',
  RUNNING: 'running',
  COMPLETED: 'completed',
  WAITING_REVIEW: 'waiting-review',
  ERROR: 'error',
  ERROR_JIRA: 'error-jira-template',
  ERROR_METADATA: 'error-metadata-required',
  CANCELLED: 'cancelled',
}

const FINISHED = new Set([
  STATUS.COMPLETED,
  STATUS.WAITING_REVIEW,
  STATUS.ERROR,
  STATUS.ERROR_JIRA,
  STATUS.ERROR_METADATA,
  STATUS.CANCELLED,
])
const SUCCEEDED = new Set([STATUS.COMPLETED, STATUS.WAITING_REVIEW])

export const isFinished = (item) => FINISHED.has(item.status)
export const isSuccess = (item) => SUCCEEDED.has(item.status)
export const isFailure = (item) => isFinished(item) && !SUCCEEDED.has(item.status)

// A batch has no form to ask for Jira fields or required metadata.
export function preValidationError(connection, jiraEnabled) {
  if (jiraEnabled && connection.jira_issue_template_id?.trim()) return STATUS.ERROR_JIRA
  if (connection.mandatory_metadata_fields?.length) return STATUS.ERROR_METADATA
  return null
}

export function resultOf(data) {
  const sessionId = data?.session_id ?? null
  if (data?.ai_analysis?.action === 'block_execution') {
    return { sessionId, status: STATUS.ERROR, errorMessage: data.ai_analysis.title || 'Blocked by the AI Analyzer' }
  }
  if (data?.has_review) return { sessionId, status: STATUS.WAITING_REVIEW }
  if (data?.output_status === 'failed') {
    const code = data.exit_code ?? null
    return { sessionId, status: STATUS.ERROR, errorMessage: code == null ? 'Failed' : `Failed with exit code ${code}` }
  }
  return { sessionId, status: STATUS.COMPLETED, stillRunning: data?.output_status === 'running' }
}

export function splitByValidation(connections, jiraEnabled) {
  const toExecute = []
  const preFailed = []
  for (const connection of connections) {
    const error = preValidationError(connection, jiraEnabled)
    if (error) preFailed.push({ connection, status: error })
    else toExecute.push(connection)
  }
  return { toExecute, preFailed }
}

export function progress(items) {
  const total = items.length
  const completed = items.filter(isFinished).length
  const running = items.filter((i) => i.status === STATUS.RUNNING).length
  return { total, completed, running, percentage: total ? (completed / total) * 100 : 0 }
}

export function filterItems(items, term) {
  const q = term?.trim().toLowerCase()
  if (!q) return items
  return items.filter((i) =>
    [i.name, i.type, i.subtype].some((v) => (v || '').toLowerCase().includes(q)),
  )
}

export const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`
