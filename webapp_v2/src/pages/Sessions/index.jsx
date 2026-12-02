import { useCallback, useEffect, useMemo } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Center, Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import EmptyState from '@/layout/EmptyState'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { docsUrl } from '@/utils/docsUrl'
import { showSnackbar } from '@/utils/snackbar'
import { FILTER_KEYS, filtersFromSearch, isLiveFilter } from './helpers'
import { useSessionsListStore } from './store'
import SessionsFilters from './sections/SessionsFilters'
import SessionsTable from './sections/SessionsTable'

// DES-261 (F8). One Sessions list for sidecar and agent traffic. Each row says
// where the Session came from (source) and what Hoop did with it (verdict).
export default function Sessions() {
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
  const fetchSessions = useSessionsListStore((s) => s.fetchSessions)
  const fetchMore = useSessionsListStore((s) => s.fetchMore)
  const fetchUsers = useSessionsListStore((s) => s.fetchUsers)

  useEffect(() => {
    fetchUsers()
  }, [fetchUsers])

  useEffect(() => {
    fetchSessions(filters)
  }, [filters, fetchSessions])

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

  const openSession = (session) =>
    useSessionDetailsStore.getState().open(session.id, { prefill: { verb: session.verb } })

  const loadMore = async () => {
    if (!(await fetchMore())) showSnackbar({ level: 'error', text: 'Failed to load more Sessions.' })
  }

  const loading = status === 'idle' || status === 'loading'

  let body
  if (status === 'error') {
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
        {hasNextPage && (
          <Center>
            <Button variant="default" size="sm" loading={loadingMore} onClick={loadMore}>
              Load more Sessions
            </Button>
          </Center>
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
        <Group justify="space-between" align="flex-start" wrap="nowrap" gap="sm">
          <SessionsFilters filters={filters} setFilters={setFilters} users={users} />
          {filtered && (
            <Button variant="subtle" color="gray" onClick={clearFilters}>
              Clear filters
            </Button>
          )}
        </Group>
        {isLiveFilter(filters) && liveTotal != null && !loading && (
          <Text size="sm" c="dimmed" role="status">
            {`${liveTotal} live ${liveTotal === 1 ? 'Session' : 'Sessions'}`}
          </Text>
        )}
        {body}
      </Stack>
    </Stack>
  )
}
