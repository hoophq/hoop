import { create } from 'zustand'
import { connectionsService } from '@/services/connections'
import { jiraTemplatesService } from '@/services/jiraTemplates'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { MIN_ROLES, STATUS, isFinished, resultOf, splitByValidation, validForParallel } from './helpers'

export const PROMOTION_SEEN_KEY = 'parallel-mode-promotion-seen'

// CLJS waits 100 ms before it sends each request of a batch.
const SEND_DELAY_MS = 100

const messageOf = (err) => err?.response?.data?.message || err?.message

const readPromotionSeen = () => {
  try {
    return Boolean(localStorage.getItem(PROMOTION_SEEN_KEY))
  } catch {
    return true
  }
}

let controllers = new Map()

const sameRole = (a, b) => a.name === b.name

// crypto.randomUUID exists only in a secure context; a gateway on plain HTTP is not one.
export function newBatchId() {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const b = crypto.getRandomValues(new Uint8Array(16))
  b[6] = (b[6] & 0x0f) | 0x40
  b[8] = (b[8] & 0x3f) | 0x80
  const h = [...b].map((x) => x.toString(16).padStart(2, '0')).join('')
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`
}

const initialExecution = {
  items: [],
  status: 'idle', // idle | running | completed
  batchId: null,
  search: '',
  tab: 'success',
}

const initial = {
  modal: { opened: false, source: null, hostName: null },
  selected: [],
  draft: null,
  execution: initialExecution,
  promotionSeen: readPromotionSeen(),
}

const toItem = (connection, status, batchId) => ({
  name: connection.name,
  type: connection.type,
  subtype: connection.subtype,
  status,
  sessionId: null,
  errorMessage: null,
  batchId,
})

export const useParallelModeStore = create((set, get) => {
  const patchItem = (name, patch) =>
    set((s) => {
      const items = s.execution.items.map((i) => (i.name === name ? { ...i, ...patch } : i))
      const done = items.every(isFinished)
      return { execution: { ...s.execution, items, status: done ? 'completed' : 'running' } }
    })

  // A response for a role that was cancelled, or of an older batch, changes nothing.
  const settle = (batchId, name, patch) => {
    const { execution } = get()
    if (execution.batchId !== batchId) return
    const item = execution.items.find((i) => i.name === name)
    if (!item || item.status !== STATUS.RUNNING) return
    controllers.delete(name)
    patchItem(name, patch)
  }

  return {
    ...initial,

    openModal: (source, hostRole) => {
      const { selected } = get()
      const seed =
        hostRole && validForParallel(hostRole, source) && !selected.some((r) => sameRole(r, hostRole))
          ? [...selected, hostRole]
          : selected
      set({
        modal: { opened: true, source, hostName: hostRole?.name ?? null },
        draft: selected,
        selected: seed,
      })
    },

    toggle: (connection) =>
      set((s) => ({
        selected: s.selected.some((r) => sameRole(r, connection))
          ? s.selected.filter((r) => !sameRole(r, connection))
          : [...s.selected, connection],
      })),

    clearAll: () => set({ selected: [] }),

    confirm: () => {
      if (get().selected.length < MIN_ROLES) return
      set((s) => ({ draft: null, modal: { ...s.modal, opened: false } }))
    },

    cancel: () => set((s) => ({ selected: s.draft ?? s.selected, draft: null, modal: { ...s.modal, opened: false } })),

    markPromotionSeen: () => {
      try {
        localStorage.setItem(PROMOTION_SEEN_KEY, 'true')
      } catch {
        // storage off: the promotion shows again next time
      }
      set({ promotionSeen: true })
    },

    // Reads each role again: a Jira template or required metadata may be new since the pick.
    prepare: async () => {
      const names = get().selected.map((r) => r.name)
      let roles
      let jiraEnabled = false
      try {
        roles = await Promise.all(names.map((name) => connectionsService.getConnection(name)))
        const needsJira = roles.some((r) => r?.jira_issue_template_id?.trim())
        if (needsJira) {
          const { data } = await jiraTemplatesService.getIntegration()
          jiraEnabled = data?.status === 'enabled'
        }
      } catch (err) {
        showSnackbar({ level: 'error', text: 'Failed to verify the resource roles. Try again.', description: messageOf(err) })
        return null
      }
      roles = roles.filter(Boolean)
      if (!roles.length) {
        showSnackbar({ level: 'error', text: 'No resource roles found' })
        return null
      }
      return splitByValidation(roles, jiraEnabled)
    },

    start: ({ toExecute, preFailed, send }) => {
      const batchId = newBatchId()
      controllers = new Map(toExecute.map((r) => [r.name, new AbortController()]))
      const items = [
        ...toExecute.map((r) => toItem(r, STATUS.RUNNING, batchId)),
        ...preFailed.map(({ connection, status }) => toItem(connection, status, batchId)),
      ]
      set({ execution: { ...initialExecution, items, status: 'running', batchId } })
      for (const role of toExecute) {
        const signal = controllers.get(role.name).signal
        setTimeout(() => {
          if (signal.aborted) return
          send(role, { batchId, signal })
            .then((data) => settle(batchId, role.name, resultOf(data)))
            .catch((err) => {
              if (signal.aborted) return
              settle(batchId, role.name, { status: STATUS.ERROR, errorMessage: messageOf(err) || 'Request failed' })
            })
        }, SEND_DELAY_MS)
      }
    },

    cancelPending: () => {
      for (const controller of controllers.values()) controller.abort()
      controllers = new Map()
      set((s) => {
        const items = s.execution.items.map((i) =>
          i.status === STATUS.RUNNING || i.status === STATUS.QUEUED ? { ...i, status: STATUS.CANCELLED } : i,
        )
        return { execution: { ...s.execution, items, status: 'completed', tab: 'error' } }
      })
    },

    closeSummary: () => set({ execution: initialExecution }),
    setSearch: (search) => set((s) => ({ execution: { ...s.execution, search } })),
    setTab: (tab) => set((s) => ({ execution: { ...s.execution, tab } })),

    reset: () => {
      for (const controller of controllers.values()) controller.abort()
      controllers = new Map()
      set({ ...initial, promotionSeen: readPromotionSeen() })
    },
  }
})

export const isParallelActive = (s) => s.selected.length >= MIN_ROLES

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useParallelModeStore.getState().reset()
})
