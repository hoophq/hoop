// Two gateway pages of 100.
export const WORKFLOW_CAP = 200
export const DETAIL_CONCURRENCY = 6
export const DETAIL_FLUSH_MS = 150

export const STEP_RUNNING = 'running'
export const STEP_FAILED = 'failed'
export const STEP_SUCCESS = 'success'

const toMs = (iso) => {
  if (!iso) return null
  const ms = new Date(iso).getTime()
  return Number.isNaN(ms) ? null : ms
}

export function stepStatus(session) {
  if (!session.end_date) return STEP_RUNNING
  const exitCode = session.exit_code
  if (session.review?.status === 'REJECTED' || (exitCode != null && Number(exitCode) !== 0)) return STEP_FAILED
  return STEP_SUCCESS
}

export function stepDurationMs(session) {
  const start = toMs(session.start_date)
  const end = toMs(session.end_date)
  return start != null && end != null ? Math.max(0, end - start) : null
}

export function formatDuration(ms) {
  if (ms == null || ms < 0) return '—'
  if (ms < 1000) return `${Math.trunc(ms)} ms`
  if (ms < 60000) return `${Math.round(ms / 100) / 10} s`
  if (ms < 3600000) {
    const seconds = Math.floor(ms / 1000)
    return `${Math.floor(seconds / 60)}m ${seconds % 60}s`
  }
  const minutes = Math.floor(ms / 60000)
  return `${Math.floor(minutes / 60)}h ${String(minutes % 60).padStart(2, '0')}m`
}

export function sortByStart(sessions) {
  return [...sessions].sort((a, b) => (toMs(a.start_date) ?? Infinity) - (toMs(b.start_date) ?? Infinity))
}

// `total` and `firstStartedAt` cover a capped workflow: the loaded rows are its latest steps.
export function workflowSummary(sessions, { total = 0, firstStartedAt = null } = {}) {
  const counts = { [STEP_RUNNING]: 0, [STEP_FAILED]: 0, [STEP_SUCCESS]: 0 }
  const starts = []
  for (const session of sessions) {
    counts[stepStatus(session)] += 1
    const start = toMs(session.start_date)
    if (start != null) starts.push(start)
  }
  const first = toMs(firstStartedAt)
  if (first != null) starts.push(first)
  // Past the cap, only the first step's own start is the workflow's start.
  const startKnown = total <= sessions.length || first != null
  return {
    count: Math.max(total, sessions.length),
    succeeded: counts[STEP_SUCCESS],
    failed: counts[STEP_FAILED],
    running: counts[STEP_RUNNING],
    startedAt: startKnown && starts.length ? new Date(Math.min(...starts)).toISOString() : null,
    lastStartedAt: starts.length ? new Date(Math.max(...starts)).toISOString() : null,
  }
}
