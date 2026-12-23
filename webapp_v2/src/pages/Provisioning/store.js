import { create } from 'zustand'
import { resourcesService } from '@/services/resources'
import { sessionsService } from '@/services/sessions'
import { useAuthStore } from '@/stores/useAuthStore'
import { encodeEnvs, importEnvs, isCatalogResource, toCreateRequest, toProvisioningResource, toUpdateRequest } from './resources'
import {
  applyPayload,
  cancelApplying,
  cancelItem,
  cancelPlanning,
  createJob,
  failItems,
  nextChunk,
  planPayload,
  settleItems,
  STATUS,
  updateItems,
} from './planJob'

const FETCH_SIZE = 100

const initial = { resources: [], loading: false, loaded: false, error: null, job: null, outputs: {} }

// Module-level so a response that outlives reset() is still recognised as stale.
let listRequest = 0
let session = 0
let jobId = 0

const messageOf = (err, fallback) => err?.response?.data?.message || err?.message || fallback

function durationMs({ start_date: start, end_date: end }) {
  const ms = new Date(end) - new Date(start)
  return start && end && ms > 0 ? ms : 0
}

function outputText(stream) {
  const text = Array.isArray(stream) ? stream[0] : stream
  return typeof text === 'string' ? text : ''
}

async function updateResource(name, change) {
  const { data } = await resourcesService.get(name)
  await resourcesService.update(name, toUpdateRequest(data, change))
}

export const useProvisioningStore = create((set, get) => {
  const isCurrent = (id) => get().job?.id === id
  const updateJob = (fn) => set((s) => (s.job ? { job: fn(s.job) } : {}))
  const setStatus = (chunk, status) =>
    updateJob((job) => updateItems(job, chunk.map((i) => i.key), () => ({ status, message: '' })))

  // Sends one request for `chunk` and writes its results, unless another job
  // replaced this one while it ran.
  const runChunk = async (id, chunk, status, request, fallback) => {
    setStatus(chunk, status)
    try {
      const results = await request()
      if (isCurrent(id)) updateJob((job) => settleItems(job, chunk, results))
    } catch (err) {
      if (isCurrent(id)) updateJob((job) => failItems(job, chunk, messageOf(err, fallback)))
    }
  }

  const planPending = async (id) => {
    while (isCurrent(id) && get().job.planning) {
      const chunk = nextChunk(get().job, STATUS.PENDING)
      if (!chunk.length) {
        updateJob((job) => ({ ...job, planning: false }))
        return
      }
      const request = async () => (await resourcesService.planBatch(chunk.map(planPayload))).data?.results ?? []
      await runChunk(id, chunk, STATUS.PLANNING, request, 'Failed to plan the roles.')
    }
  }

  // One at a time, in order, as the gateway audits each change. Stops when the user logs out.
  const runQueue = async (queue, step, onProgress) => {
    const current = session
    const results = []
    for (const item of queue) {
      try {
        await step(item)
        results.push({ item, ok: true })
      } catch (err) {
        results.push({ item, ok: false, error: messageOf(err, 'The request failed.') })
      }
      if (current !== session) return results
      onProgress(results.length)
    }
    await get().fetchResources()
    return results
  }

  return {
    ...initial,

    fetchResources: async () => {
      const id = ++listRequest
      set({ loading: true, error: null })
      try {
        const all = []
        for (let page = 1; ; page++) {
          const { data } = await resourcesService.list({ page, page_size: FETCH_SIZE })
          if (id !== listRequest) return
          const rows = data?.data ?? []
          all.push(...rows)
          if (!rows.length || all.length >= (data?.pages?.total ?? 0)) break
        }
        set({
          resources: all.filter(isCatalogResource).map(toProvisioningResource),
          loading: false,
          loaded: true,
        })
      } catch (err) {
        if (id === listRequest) set({ loading: false, error: messageOf(err, 'The request failed.') })
      }
    },

    // Each resolves to [{ item, ok, error }] once the whole queue ran.
    importRows: (rows, onProgress) =>
      runQueue(
        rows,
        (row) =>
          row.status === 'update'
            ? updateResource(row.name, { envs: importEnvs(row), subtype: 'postgres' })
            : resourcesService.create(toCreateRequest(row)),
        onProgress,
      ),

    saveAdmins: (queue, agentId, onProgress) =>
      runQueue(
        queue,
        ({ name, values }) =>
          updateResource(name, { envs: encodeEnvs({ USER: values.username, PASS: values.password }), agentId }),
        onProgress,
      ),

    saveInventory: (queue, onProgress) =>
      runQueue(
        queue,
        ({ name, values }) => updateResource(name, { envs: encodeEnvs({ HOST: values.host, PORT: values.port }) }),
        onProgress,
      ),

    startPlan: (roles) => {
      const id = ++jobId
      set({ job: createJob(id, roles), outputs: {} })
      return planPending(id)
    },

    retryPlan: async (key) => {
      const { job } = get()
      const item = job?.items.find((i) => i.key === key)
      if (!item) return
      const request = async () => [(await resourcesService.plan(item.resourceName, planPayload(item))).data]
      await runChunk(job.id, [item], STATUS.PLANNING, request, 'Failed to plan the role.')
    },

    applyRole: async (key) => {
      const { job } = get()
      const item = job?.items.find((i) => i.key === key)
      if (item?.status !== STATUS.READY) return
      const request = async () => [(await resourcesService.apply(item.resourceName, applyPayload(item))).data]
      await runChunk(job.id, [item], STATUS.APPLYING, request, 'Failed to apply the role.')
      if (isCurrent(job.id)) await get().fetchResources()
    },

    applyAll: async () => {
      const id = get().job?.id
      if (!id || get().job.applying) return
      updateJob((job) => ({ ...job, applying: true }))
      while (isCurrent(id) && get().job.applying) {
        const chunk = nextChunk(get().job, STATUS.READY)
        if (!chunk.length) {
          updateJob((job) => ({ ...job, applying: false }))
          break
        }
        const request = async () => (await resourcesService.applyBatch(chunk.map(applyPayload))).data?.results ?? []
        await runChunk(id, chunk, STATUS.APPLYING, request, 'Failed to apply the roles.')
      }
      if (isCurrent(id)) await get().fetchResources()
    },

    cancelPlanning: () => updateJob(cancelPlanning),
    cancelApplying: () => updateJob(cancelApplying),
    cancelRole: (key) => updateJob((job) => cancelItem(job, key)),
    clearJob: () => set({ job: null, outputs: {} }),

    // The output of one session: the plan's role diff, or the apply's result.
    fetchOutput: async (sid) => {
      if (['loading', 'ready'].includes(get().outputs[sid]?.status)) return
      const id = get().job?.id
      const put = (value) => {
        if (isCurrent(id)) set((s) => ({ outputs: { ...s.outputs, [sid]: value } }))
      }
      put({ status: 'loading' })
      try {
        const { data } = await sessionsService.get(sid, { expand: 'event_stream', event_stream: 'utf8' })
        put({ status: 'ready', text: outputText(data?.event_stream), durationMs: durationMs(data ?? {}) })
      } catch (err) {
        put({ status: 'error', error: messageOf(err, 'The request failed.') })
      }
    },

    reset: () => {
      listRequest++
      session++
      set(initial)
    },
  }
})

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useProvisioningStore.getState().reset()
})
