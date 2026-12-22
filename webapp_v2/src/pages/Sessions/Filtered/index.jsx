import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Center, Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft, Link2, Search } from 'lucide-react'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import TextInput from '@/components/TextInput'
import { useCloseSessionDetailsOnLeave } from '@/hooks/useCloseSessionDetailsOnLeave'
import { useSessionsChanged } from '@/hooks/useSessionsChanged'
import EmptyState from '@/layout/EmptyState'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import { canPage } from '../fetch'
import { matchesSearch, parseSessionIds } from '../helpers'
import SessionsTable from '../sections/SessionsTable'
import { useFilteredSessionsStore } from './store'

export default function SessionsFiltered() {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const batchId = searchParams.get('batch_id')?.trim() || null
  const idsParam = searchParams.get('id') ?? ''
  const ids = useMemo(() => parseSessionIds(idsParam).ids, [idsParam])
  const disableClipboard = useUserStore((s) => s.disableClipboard)
  const [term, setTerm] = useState('')

  const sessions = useFilteredSessionsStore((s) => s.sessions)
  const status = useFilteredSessionsStore((s) => s.status)
  const error = useFilteredSessionsStore((s) => s.error)
  const hasNextPage = useFilteredSessionsStore((s) => s.hasNextPage)
  const loadingMore = useFilteredSessionsStore((s) => s.loadingMore)

  useEffect(() => {
    let active = true
    useFilteredSessionsStore
      .getState()
      .load({ batchId, ids })
      .then((failed) => {
        if (active && failed.length > 0)
          showSnackbar({ level: 'error', text: `Failed to load Sessions: ${failed.join(', ')}.` })
      })
    return () => {
      active = false
    }
  }, [batchId, ids])

  useSessionsChanged(useCallback(() => useFilteredSessionsStore.getState().refresh(), []))
  useCloseSessionDetailsOnLeave()

  const shown = useMemo(() => sessions.filter((s) => matchesSearch(s, term)), [sessions, term])

  const share = async () => {
    const url = `${window.location.origin}/sessions/filtered?batch_id=${encodeURIComponent(batchId)}`
    try {
      await navigator.clipboard.writeText(url)
      showSnackbar({ level: 'success', text: 'Link copied to clipboard.' })
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to copy the link.' })
    }
  }

  const openSession = (session) =>
    useSessionDetailsStore.getState().open(session.id, { prefill: { verb: session.verb } })

  const loadMore = async () => {
    if (!(await useFilteredSessionsStore.getState().loadMore()))
      showSnackbar({ level: 'error', text: 'Failed to load more Sessions.' })
  }

  let body
  if (status === 'error') {
    body = <PageLoader error h={300} message="Failed to load Sessions." description={error} />
  } else if (status !== 'success') {
    body = <PageLoader h={300} />
  } else if (sessions.length === 0) {
    body = <EmptyState title="No Sessions to show" description="This link names no Session you can see." />
  } else if (shown.length === 0) {
    body = <EmptyState compact title="No Sessions match your search" description="Try another search." />
  } else {
    body = (
      <Stack gap="md">
        <SessionsTable sessions={shown} onOpen={openSession} />
        {canPage(hasNextPage, sessions.length) ? (
          <Center>
            <Button variant="secondary" size="sm" loading={loadingMore} onClick={loadMore}>
              Load more Sessions
            </Button>
          </Center>
        ) : (
          hasNextPage && (
            <Text size="sm" c="dimmed" ta="center">
              {`Showing the first ${sessions.length.toLocaleString()} Sessions.`}
            </Text>
          )
        )}
      </Stack>
    )
  }

  return (
    <Stack gap="xl">
      <Stack gap="sm" align="flex-start">
        <Button variant="subtle" size="sm" leftSection={<ArrowLeft size={16} />} onClick={() => navigate('/sessions')}>
          Sessions
        </Button>
        <Group justify="space-between" align="flex-start" w="100%">
          <Stack gap="sm">
            <Title order={1}>Execution Summary</Title>
            <Text size="md" c="dimmed">
              The Sessions of one parallel run, or of the Session IDs in the link.
            </Text>
          </Stack>
          {!disableClipboard && (
            <Button variant="secondary" leftSection={<Link2 size={16} />} disabled={!batchId} onClick={share}>
              Share
            </Button>
          )}
        </Group>
      </Stack>

      <Stack gap="md">
        <TextInput
          placeholder="Search by Resource Role or type"
          aria-label="Search these Sessions"
          leftSection={<Search size={16} />}
          w={280}
          value={term}
          onChange={(e) => setTerm(e.currentTarget.value)}
        />
        {body}
      </Stack>
    </Stack>
  )
}
