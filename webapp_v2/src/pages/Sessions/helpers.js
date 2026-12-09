import { TRAFFIC_AGENT, TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

// DES-261 (F8). What Hoop did with a session, read from the list row.
export const VERDICT_ALLOWED = 'allowed'
export const VERDICT_MASKED = 'masked'
export const VERDICT_HELD = 'held'
export const VERDICT_DENIED = 'denied'
// Approved and not run yet: the badge reads Held, the tooltip says why.
export const VERDICT_READY = 'ready'

const hasKeys = (value) => Boolean(value) && typeof value === 'object' && Object.keys(value).length > 0

// Held waits for an approval. Denied: a guardrail, the AI Analyzer, a rejected
// approval or the sidecar stopped a statement. Masked ran with data redacted.
// metrics.data_analyzer counts detected data, masked or not: it is not a verdict.
export function sessionVerdict(session) {
  if (session.review?.status === 'PENDING') return VERDICT_HELD
  if (
    session.guardrails_info?.length > 0 ||
    session.ai_analysis?.action === 'block_execution' ||
    session.review?.status === 'REJECTED' ||
    Number(session.metrics?.ai_analyzer?.blocked_count) > 0 ||
    Number(session.metadata?.sidecar?.denied_count) > 0
  )
    return VERDICT_DENIED
  if (session.status === 'ready') return VERDICT_READY
  const masking = session.metrics?.data_masking
  if (Number(masking?.total_redact_count) > 0 || hasKeys(masking?.info_types)) return VERDICT_MASKED
  return VERDICT_ALLOWED
}

export const sessionSource = (session) => (session.identity_type === 'sidecar' ? TRAFFIC_SIDECAR : TRAFFIC_AGENT)

// Same rule as the Live badge of the legacy list.
export const isLive = (session) => session.verb === 'connect' && session.status === 'open'

// A sidecar session files an email principal in `user` only.
export const sessionUserName = (session) => session.user_name || session.user || ''

// The URL query is the filter state, with the names the gateway reads, so a
// link to /sessions?status=open&verb=connect works in both lists. Every
// gateway filter is sent, also those with no control on the page (batch_id).
export const FILTER_KEYS = [
  'user',
  'connection',
  'type',
  'review.status',
  'review.approver',
  'status',
  'verb',
  'input',
  'jira_issue_key',
  'start_date',
  'end_date',
  'batch_id',
  'correlation_id',
  'tag_selector',
]

// The gateway takes at most 256 UTF-8 bytes of query text.
export const MAX_INPUT_BYTES = 256
export const inputTooLong = (text) => new TextEncoder().encode(text).length > MAX_INPUT_BYTES

export function filtersFromSearch(searchParams) {
  const filters = {}
  for (const key of FILTER_KEYS) {
    const value = searchParams.get(key)
    if (value) filters[key] = value
  }
  return filters
}

export const isLiveFilter = (filters) => filters.status === 'open' && filters.verb === 'connect'

// A picked day, from the start of its first day to the end of its last, in UTC
// like the legacy list.
export function dayToIso(day, endOfDay) {
  if (!day) return null
  const date = typeof day === 'string' ? day.slice(0, 10) : day.toISOString().slice(0, 10)
  return new Date(`${date}T${endOfDay ? '23:59:59.000' : '00:00:00.000'}Z`).toISOString()
}

export const isoToDay = (iso) => (iso ? iso.slice(0, 10) : null)
