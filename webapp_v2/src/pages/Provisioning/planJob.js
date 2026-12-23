import { plural } from './resources'

// The Agent answers a plan with in-sync, out-of-sync or failed, and an apply
// with success, skipped or failed. The other states live only here.
export const STATUS = {
  PENDING: 'pending',
  PLANNING: 'planning',
  READY: 'out-of-sync',
  IN_SYNC: 'in-sync',
  APPLYING: 'applying',
  APPLIED: 'success',
  SKIPPED: 'skipped',
  FAILED: 'failed',
  CANCELLED: 'cancelled',
}

export const CHUNK_SIZE = 50

export function createJob(id, roles) {
  return {
    id,
    planning: true,
    applying: false,
    cancelled: false,
    items: roles.map(({ resource, role }, index) => ({
      key: String(index),
      resourceName: resource.name,
      type: role.type,
      role: role.role,
      scopes: role.scopes,
      privileges: role.privileges,
      sourceRole: role.sourceRole,
      status: STATUS.PENDING,
      sid: null,
      roleName: null,
      message: '',
    })),
  }
}

export function planPayload(item) {
  return {
    resource_name: item.resourceName,
    type: item.type,
    role: item.role,
    scopes: item.scopes,
    privileges: item.privileges,
    ...(item.type === 'external' ? { source_role: item.sourceRole } : {}),
  }
}

export const applyPayload = (item) => ({ sid: item.sid, resource_name: item.resourceName })

export const nextChunk = (job, status) => job.items.filter((item) => item.status === status).slice(0, CHUNK_SIZE)

export function updateItems(job, keys, patch) {
  const targets = new Set(keys)
  return { ...job, items: job.items.map((item) => (targets.has(item.key) ? { ...item, ...patch(item) } : item)) }
}

const failure = (message) => ({ status: STATUS.FAILED, message })

export const failItems = (job, chunk, message) =>
  updateItems(job, chunk.map((i) => i.key), () => failure(message))

// Results come in the order of the request. They cannot match by session: an
// apply answers with a new one, which then replaces the plan's.
export function settleItems(job, chunk, results) {
  const byKey = new Map(chunk.map((item, index) => [item.key, results[index]]))
  return updateItems(job, byKey.keys(), (item) => {
    const result = byKey.get(item.key)
    if (!result) return failure('The gateway sent no result for this role.')
    return {
      status: result.status,
      sid: result.sid || item.sid,
      roleName: result.role || item.roleName,
      message: result.message || '',
    }
  })
}

const cancelWhere = (job, status) =>
  updateItems(job, job.items.filter((i) => i.status === status).map((i) => i.key), () => ({ status: STATUS.CANCELLED }))

export const cancelPlanning = (job) => ({ ...cancelWhere(job, STATUS.PENDING), cancelled: true, planning: false })

export const cancelApplying = (job) => ({ ...cancelWhere(job, STATUS.READY), applying: false })

export function cancelItem(job, key) {
  return updateItems(job, [key], (item) =>
    item.status === STATUS.PENDING || item.status === STATUS.READY ? { status: STATUS.CANCELLED } : {},
  )
}

export function jobView(job) {
  const items = job?.items ?? []
  const count = (...statuses) => items.filter((item) => statuses.includes(item.status)).length
  const total = items.length
  const counts = {
    ready: count(STATUS.READY),
    inSync: count(STATUS.IN_SYNC),
    applied: count(STATUS.APPLIED),
    skipped: count(STATUS.SKIPPED),
    failed: count(STATUS.FAILED),
    cancelled: count(STATUS.CANCELLED),
  }
  const waiting = count(STATUS.PENDING, STATUS.PLANNING)
  const planning = Boolean(job?.planning) || waiting > 0
  const applying = Boolean(job?.applying) || count(STATUS.APPLYING) > 0
  const busy = planning || applying
  const settled = applying ? total - waiting - counts.ready - count(STATUS.APPLYING) : total - waiting
  return {
    items,
    total,
    ...counts,
    planning,
    applying,
    busy,
    done: total > 0 && !busy && counts.ready === 0,
    settled,
    progress: total ? Math.round((settled / total) * 100) : 0,
    stopped: Boolean(job?.cancelled),
  }
}

export function jobBadge(view) {
  if (view.planning) return { variant: 'inactive', label: 'Planning' }
  if (view.applying) return { variant: 'inactive', label: 'Applying' }
  if (view.stopped) return { variant: 'inactive', label: 'Cancelled' }
  if (view.ready > 0) return { variant: 'warning', label: 'Ready to apply' }
  if (view.failed > 0) return { variant: 'danger', label: 'Completed with errors' }
  return { variant: 'active', label: 'Complete' }
}

export function jobSummary(view) {
  if (view.busy) {
    const done = `${view.settled - view.cancelled} of ${plural(view.total, 'role')}`
    const cancelled = view.cancelled ? ` · ${view.cancelled} cancelled` : ''
    return `${view.planning ? 'Planned' : 'Finished'} ${done}${cancelled}`
  }
  const parts = [
    [view.ready, 'ready to apply'],
    [view.applied, 'applied'],
    [view.inSync, 'in sync'],
    [view.skipped, 'skipped, already up to date'],
    [view.failed, 'failed'],
    [view.cancelled, 'cancelled'],
  ].filter(([n]) => n > 0)
  return [plural(view.total, 'role'), ...parts.map(([n, label]) => `${n} ${label}`)].join(' · ')
}
