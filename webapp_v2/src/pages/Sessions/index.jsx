import { useCallback, useEffect, useMemo } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Center, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import { useCloseSessionDetailsOnLeave } from '@/hooks/useCloseSessionDetailsOnLeave'
import { useSessionsChanged } from '@/hooks/useSessionsChanged'
import EmptyState from '@/layout/EmptyState'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { docsUrl } from '@/utils/docsUrl'
import { showSnackbar } from '@/utils/snackbar'
import { canPage } from './fetch'
import { FILTER_KEYS, MAX_SESSION_IDS, filtersFromSearch, isLiveFilter, parseSessionIds, sessionPath } from './helpers'
import { useSessionsListStore } from './store'
import SessionsFilters from './sections/SessionsFilters'
import SessionsTable from './sections/SessionsTable'

// DES-261 (F8). One Sessions list for sidecar and agent traffic. Each row says
// where the Session came from (source) and what Hoop did with it (verdict).
// /sessions/:sessionId is the same list with that Session's details open.
export default function Sessions() {
  const { sessionId } = useParams()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const query = searchParams.toString()
  const filters = useMemo(() => filtersFromSearch(new URLSearchParams(query)), [query])
  const filtered = Object.keys(filters).length > 0

  const sessions = useSessionsListStore((s) => s.sessions)
  const status = useSessionsListStore((s) => s.status)
  const error = useSessionsListStore((s) => s.error)
  const hasNextPage = useSessionsListStore((s) => s.hasNextPage)
  const loadingMore = useSessionsListStore((s) => s.loadingMore)
  const liveTotal = useSessionsListStore((s) => s.liveTotal)
  const users = useSessionsListStore((s) => s.users)
  const idSearch = useSessionsListStore((s) => s.idSearch)
  const fetchSessions = useSessionsListStore((s) => s.fetchSessions)
  const fetchMore = useSessionsListStore((s) => s.fetchMore)
  const fetchUsers = useSessionsListStore((s) => s.fetchUsers)

  useEffect(() => {
    fetchUsers()
  }, [fetchUsers])

  useEffect(() => {
    useSessionsListStore.getState().clearIdSearch()
    fetchSessions(filters)
  }, [filters, fetchSessions])

  // The ID search is not in the URL: it ends with the page (L12).
  useEffect(() => () => useSessionsListStore.getState().clearIdSearch(), [])
  useCloseSessionDetailsOnLeave()

  useSessionsChanged(
    useCallback(() => {
      const list = useSessionsListStore.getState()
      list.refresh()
      list.refreshIds()
    }, []),
  )

  useEffect(() => {
    const details = useSessionDetailsStore.getState()
    if (!sessionId) {
      if (details.opened) details.reset()
      return
    }
    if (details.opened && details.sessionId === sessionId) return
    const { sessions: rows, idSearch: byIds } = useSessionsListStore.getState()
    const row = [...(byIds?.sessions ?? []), ...rows].find((s) => s.id === sessionId)
    const search = () => window.location.search.slice(1)
    details.open(sessionId, {
      prefill: row ? { verb: row.verb } : null,
      onClose: () => navigate(search() ? `/sessions?${search()}` : '/sessions'),
      onNavigate: (id) => navigate(sessionPath(id, search())),
    })
  }, [sessionId, navigate])

  const setFilters = useCallback(
    (patch) =>
      setSearchParams((prev) => {
        const next = new URLSearchParams(prev)
        for (const [key, value] of Object.entries(patch)) {
          if (value) next.set(key, value)
          else next.delete(key)
        }
        return next
      }),
    [setSearchParams],
  )

  const clearFilters = () =>
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      FILTER_KEYS.forEach((key) => next.delete(key))
      return next
    })

  const openSession = (session) => navigate(sessionPath(session.id, query))

  const searchIds = useCallback(async (text) => {
    const { ids, truncated } = parseSessionIds(text)
    if (truncated) showSnackbar({ level: 'info', text: `Searching the first ${MAX_SESSION_IDS} Session IDs.` })
    const failed = await useSessionsListStore.getState().searchIds(ids)
    if (failed.length > 0) showSnackbar({ level: 'error', text: `Failed to load Sessions: ${failed.join(', ')}.` })
  }, [])

  const loadMore = async () => {
    if (!(await fetchMore())) showSnackbar({ level: 'error', text: 'Failed to load more Sessions.' })
  }

  const loading = status === 'idle' || status === 'loading'

  let body
  if (idSearch) {
    if (idSearch.status === 'loading') body = <PageLoader h={300} />
    else if (idSearch.sessions.length === 0)
      body = <EmptyState compact title="No Sessions match these IDs" description="Check the IDs and try again." />
    else body = <SessionsTable sessions={idSearch.sessions} onOpen={openSession} />
  } else if (status === 'error') {
    body = <PageLoader error h={300} message="Failed to load Sessions." description={error} />
  } else if (loading && sessions.length === 0) {
    body = <PageLoader h={300} />
  } else if (sessions.length === 0 && !filtered) {
    body = (
      <EmptyState
        title="No Sessions yet"
        description="Connect to a Resource or send traffic through a sidecar and your Sessions show here."
        docsUrl={docsUrl.features.sessionRecording}
        docsLabel="Sessions documentation"
      />
    )
  } else if (sessions.length === 0) {
    body = <EmptyState compact title="No Sessions match your filters" description="Try clearing the filters above." />
  } else {
    body = (
      <Stack gap="md">
        <SessionsTable sessions={sessions} onOpen={openSession} />
        {canPage(hasNextPage, sessions.length) ? (
          <Center>
            <Button variant="secondary" size="sm" loading={loadingMore} onClick={loadMore}>
              Load more Sessions
            </Button>
          </Center>
        ) : (
          hasNextPage && (
            <Text size="sm" c="dimmed" ta="center">
              {`Showing the first ${sessions.length.toLocaleString()} Sessions. Narrow the filters to see the rest.`}
            </Text>
          )
        )}
      </Stack>
    )
  }

  return (
    <Stack gap="xl">
      <Stack gap="sm">
        <Title order={1}>Sessions</Title>
        <Text size="md" c="dimmed">
          Every Session from your sidecars and agents, and what Hoop did with it.
        </Text>
      </Stack>

      <Stack gap="md">
        <SessionsFilters
          idSearchKey={query}
          filters={filters}
          setFilters={setFilters}
          users={users}
          onSearchIds={searchIds}
          clear={
            filtered && (
              <Button variant="subtle" onClick={clearFilters}>
                Clear filters
              </Button>
            )
          }
        />
        {!idSearch && isLiveFilter(filters) && liveTotal != null && !loading && (
          <Text size="sm" c="dimmed" role="status">
            {`${liveTotal} live ${liveTotal === 1 ? 'Session' : 'Sessions'}`}
          </Text>
        )}
        {body}
      </Stack>
    </Stack>
  )
}
