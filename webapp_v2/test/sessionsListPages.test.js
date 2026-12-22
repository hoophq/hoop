import { beforeEach, describe, expect, it, vi } from 'vitest'

// ENG-939: the Sessions list, its ID search and /sessions/filtered.

const list = vi.fn()
const get = vi.fn()
vi.mock('@/services/sessions', () => ({
  sessionsService: { list: (...a) => list(...a), get: (...a) => get(...a) },
}))
vi.mock('@/services/users', () => ({ usersService: { list: vi.fn() } }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))

const {
  dayToIso,
  isoToDay,
  matchesSearch,
  parseSessionIds,
  sessionPath,
  shortCorrelationId,
  workflowPath,
} = await import('@/pages/Sessions/helpers')
const { canPage, fetchSessionsByIds, readWindow } = await import('@/pages/Sessions/fetch')
const { useSessionsListStore } = await import('@/pages/Sessions/store')
const { useFilteredSessionsStore } = await import('@/pages/Sessions/Filtered/store')

const rows = (n, from = 0) => Array.from({ length: n }, (_, i) => ({ id: `s${from + i}` }))
const page = (data, more = false, total) => ({ data: { data, has_next_page: more, total } })
const notFound = () => Promise.reject(Object.assign(new Error('nf'), { response: { status: 404 } }))

beforeEach(() => {
  list.mockReset()
  get.mockReset()
  useSessionsListStore.getState().reset()
  useFilteredSessionsStore.getState().reset()
})

describe('Period (F13)', () => {
  it('reads back the local day it wrote', () => {
    expect(isoToDay(dayToIso('2026-12-01', false))).toBe('2026-12-01')
    expect(isoToDay(dayToIso('2026-12-31', true))).toBe('2026-12-31')
    expect(isoToDay('not a date')).toBeNull()
  })

  it('reads an older UTC-day link as the day it filters on, in any time zone', () => {
    expect(isoToDay('2026-10-02T00:00:00.000Z')).toBe('2026-10-02')
    expect(isoToDay('2026-10-02T23:59:59.000Z')).toBe('2026-10-02')
    expect(isoToDay('2026-10-02T23:59:59.999Z')).toBe('2026-10-02')
  })
})

describe('links', () => {
  it('keeps the list filters on a Session link', () => {
    expect(sessionPath('a/b', 'status=open')).toBe('/sessions/a%2Fb?status=open')
    expect(sessionPath('s1')).toBe('/sessions/s1')
  })

  it('encodes the correlation id and shortens it on the chip (L05)', () => {
    expect(workflowPath('run 1/x')).toBe('/workflows/run%201%2Fx')
    expect(shortCorrelationId('a'.repeat(18))).toBe('a'.repeat(18))
    expect(shortCorrelationId('b'.repeat(19))).toBe(`${'b'.repeat(16)}…`)
  })
})

describe('ID search (F02, F03)', () => {
  it('keeps the typed order, drops blanks and repeats, takes 50', () => {
    expect(parseSessionIds(' b, a,, b ,c ')).toEqual({ ids: ['b', 'a', 'c'], truncated: false })
    const many = parseSessionIds(rows(55).map((r) => r.id).join(','))
    expect(many.ids).toHaveLength(50)
    expect(many.truncated).toBe(true)
  })

  it('reads each id once, in the typed order, and names the refused ones', async () => {
    get.mockImplementation((id) =>
      id === 'gone' ? notFound() : new Promise((resolve) => setTimeout(() => resolve({ data: { id } }), id === 'a' ? 5 : 0)),
    )
    const answer = await fetchSessionsByIds(['a', 'gone', 'b'])
    expect(get).toHaveBeenCalledTimes(3)
    expect(get.mock.calls.map((c) => c.length)).toEqual([1, 1, 1])
    expect(answer.sessions.map((s) => s.id)).toEqual(['a', 'b'])
    expect(answer.failed).toEqual(['gone'])
  })

  it('drops the answer of a search the user replaced', async () => {
    let first
    get.mockImplementationOnce(() => new Promise((resolve) => (first = resolve)))
    get.mockResolvedValueOnce({ data: { id: 'b' } })
    const store = useSessionsListStore.getState()
    const stale = store.searchIds(['a'])
    await store.searchIds(['b'])
    first({ data: { id: 'a' } })
    await stale
    expect(useSessionsListStore.getState().idSearch.sessions.map((s) => s.id)).toEqual(['b'])
  })

  it('ends with a blank search or when the page leaves (L12)', async () => {
    get.mockResolvedValue({ data: { id: 'a' } })
    await useSessionsListStore.getState().searchIds(['a'])
    expect(useSessionsListStore.getState().idSearch.status).toBe('success')
    await useSessionsListStore.getState().searchIds([])
    expect(useSessionsListStore.getState().idSearch).toBeNull()
    await useSessionsListStore.getState().searchIds(['a'])
    useSessionsListStore.getState().clearIdSearch()
    expect(useSessionsListStore.getState().idSearch).toBeNull()
  })
})

describe('list paging (L07, L15)', () => {
  it('pages by offset past 100 rows', async () => {
    list.mockResolvedValueOnce(page(rows(20), true))
    await useSessionsListStore.getState().fetchSessions({})
    for (let i = 1; i < 7; i++) {
      list.mockResolvedValueOnce(page(rows(20, i * 20), true))
      await useSessionsListStore.getState().fetchMore()
    }
    expect(useSessionsListStore.getState().sessions).toHaveLength(140)
    expect(list.mock.calls.at(-1)[0]).toMatchObject({ limit: 20, offset: 120 })
  })

  it('reads the loaded rows again, 100 per request, after the details change a session', async () => {
    list.mockResolvedValueOnce(page(rows(20), true))
    await useSessionsListStore.getState().fetchSessions({ connection: 'pg' })
    for (let i = 1; i < 7; i++) {
      list.mockResolvedValueOnce(page(rows(20, i * 20), true))
      await useSessionsListStore.getState().fetchMore()
    }
    list.mockReset()
    list.mockResolvedValueOnce(page(rows(100), true)).mockResolvedValueOnce(page(rows(40, 100), true))
    await useSessionsListStore.getState().refresh()
    expect(list.mock.calls.map((c) => c[0])).toEqual([
      { connection: 'pg', limit: 100, offset: 0, count: 'none' },
      { connection: 'pg', limit: 40, offset: 100, count: 'none' },
    ])
    expect(useSessionsListStore.getState().sessions).toHaveLength(140)
  })

  it('keeps the live count fresh on a refresh', async () => {
    const live = { status: 'open', verb: 'connect' }
    list.mockResolvedValueOnce(page(rows(2), false, 2))
    await useSessionsListStore.getState().fetchSessions(live)
    list.mockResolvedValueOnce(page(rows(1), false, 1))
    await useSessionsListStore.getState().refresh()
    expect(list.mock.calls.at(-1)[0]).toMatchObject({ limit: 20, offset: 0, count: 'exact' })
    expect(useSessionsListStore.getState().liveTotal).toBe(1)
  })

  it('stops paging past the 10,000 offset limit', async () => {
    expect([canPage(true, 10_000), canPage(true, 10_020), canPage(false, 20)]).toEqual([true, false, false])
    list.mockResolvedValueOnce(page(rows(20), true))
    await useSessionsListStore.getState().fetchSessions({})
    useSessionsListStore.setState({ sessions: rows(10_020) })
    await useSessionsListStore.getState().fetchMore()
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('reads 100 at a time in a window', async () => {
    list.mockResolvedValue(page([]))
    await readWindow({ batch_id: 'b' }, 250, { count: 'exact' })
    expect(list.mock.calls.map((c) => [c[0].limit, c[0].offset, c[0].count])).toEqual([
      [100, 0, 'exact'],
      [100, 100, 'none'],
      [50, 200, 'none'],
    ])
  })
})

describe('/sessions/filtered (B01, B02, B03)', () => {
  it('reads a batch by pages of 20 and pages at offset=count', async () => {
    list.mockResolvedValueOnce(page(rows(20), true))
    await useFilteredSessionsStore.getState().load({ batchId: 'b1', ids: ['x'] })
    expect(get).not.toHaveBeenCalled()
    expect(list.mock.calls[0][0]).toEqual({ batch_id: 'b1', limit: 20, offset: 0, count: 'none' })
    list.mockResolvedValueOnce(page(rows(5, 20)))
    await useFilteredSessionsStore.getState().loadMore()
    expect(list.mock.calls[1][0]).toEqual({ batch_id: 'b1', limit: 20, offset: 20, count: 'none' })
    expect(useFilteredSessionsStore.getState().sessions).toHaveLength(25)
    expect(useFilteredSessionsStore.getState().hasNextPage).toBe(false)
  })

  it('stops paging a batch past the 10,000 offset limit', async () => {
    list.mockResolvedValueOnce(page(rows(20), true))
    await useFilteredSessionsStore.getState().load({ batchId: 'b1', ids: [] })
    useFilteredSessionsStore.setState({ sessions: rows(10_020) })
    await useFilteredSessionsStore.getState().loadMore()
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('reads each id once, in order, and returns the refused ones', async () => {
    get.mockImplementation((id) => (id === 'gone' ? notFound() : Promise.resolve({ data: { id } })))
    const failed = await useFilteredSessionsStore.getState().load({ batchId: null, ids: ['b', 'gone', 'a'] })
    expect(get).toHaveBeenCalledTimes(3)
    expect(failed).toEqual(['gone'])
    expect(useFilteredSessionsStore.getState().sessions.map((s) => s.id)).toEqual(['b', 'a'])
  })

  it('says a failed batch read is an error, not an empty page (B04)', async () => {
    list.mockRejectedValueOnce({ response: { data: { message: 'boom' } } })
    await useFilteredSessionsStore.getState().load({ batchId: 'b1', ids: [] })
    expect(useFilteredSessionsStore.getState()).toMatchObject({ status: 'error', error: 'boom' })
  })

  it('searches Resource Role, type, id and user (B06)', () => {
    const s = { connection: 'pg-prod', type: 'database', id: 'abc-1', user_name: 'Jane Doe' }
    expect(['PG-PROD', 'datab', 'abc', 'jane', ''].map((t) => matchesSearch(s, t))).toEqual([true, true, true, true, true])
    expect(matchesSearch(s, 'mysql')).toBe(false)
  })
})
