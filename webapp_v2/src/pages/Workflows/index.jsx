import { useCallback, useEffect, useMemo } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft, TriangleAlert } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import Code from '@/components/Code'
import PageLoader from '@/components/PageLoader'
import { useCloseSessionDetailsOnLeave } from '@/hooks/useCloseSessionDetailsOnLeave'
import { useSessionsChanged } from '@/hooks/useSessionsChanged'
import EmptyState from '@/layout/EmptyState'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { workflowSummary } from './helpers'
import { useWorkflowStore } from './store'
import WorkflowSteps from './sections/WorkflowSteps'
import WorkflowSummary from './sections/WorkflowSummary'

export default function Workflow() {
  const { correlationId } = useParams()
  const navigate = useNavigate()

  const status = useWorkflowStore((s) => s.status)
  const error = useWorkflowStore((s) => s.error)
  const sessions = useWorkflowStore((s) => s.sessions)
  const total = useWorkflowStore((s) => s.total)
  const firstStartedAt = useWorkflowStore((s) => s.firstStartedAt)
  const details = useWorkflowStore((s) => s.details)
  const expanded = useWorkflowStore((s) => s.expanded)
  const load = useWorkflowStore((s) => s.load)
  const setExpanded = useWorkflowStore((s) => s.setExpanded)
  const reset = useWorkflowStore((s) => s.reset)

  useEffect(() => {
    if (correlationId) load(correlationId)
  }, [correlationId, load])
  useEffect(() => reset, [reset])

  useSessionsChanged(useCallback(() => load(correlationId, { keep: true }), [correlationId, load]))
  useCloseSessionDetailsOnLeave()

  const summary = useMemo(
    () => workflowSummary(sessions, { total, firstStartedAt }),
    [sessions, total, firstStartedAt],
  )

  const openSession = (session) => useSessionDetailsStore.getState().open(session.id, { prefill: session })

  let body
  if (status === 'error') {
    body = (
      <Alert color="red" title="Failed to load the workflow.">
        <Stack gap="sm" align="flex-start">
          {error && <Text size="sm">{error}</Text>}
          <Button variant="secondary" size="sm" onClick={() => load(correlationId)}>
            Try again
          </Button>
        </Stack>
      </Alert>
    )
  } else if (status !== 'ready') {
    body = <PageLoader h={300} />
  } else if (sessions.length === 0) {
    body = (
      <Stack gap="xl">
        <WorkflowSummary correlationId={correlationId} summary={summary} />
        <EmptyState
          compact
          title="No Sessions for this workflow"
          description={
            <>
              {'Pass the same correlation ID on every step: the '}
              <Code>--correlation-id</Code>
              {' CLI flag, the '}
              <Code>X-Hoop-Correlation-Id</Code>
              {' HTTP header or the '}
              <Code>correlation_id</Code>
              {' field of the REST API.'}
            </>
          }
        />
      </Stack>
    )
  } else {
    body = (
      <Stack gap="xl">
        <WorkflowSummary correlationId={correlationId} summary={summary} />
        <Stack gap="md">
          <Group gap="sm" align="baseline">
            <Title order={2}>Sessions</Title>
            <Text size="sm" c="dimmed">
              {`${sessions.length} ${sessions.length === 1 ? 'Session' : 'Sessions'}, ordered by start time`}
            </Text>
          </Group>
          {total > sessions.length && (
            <Callout icon={TriangleAlert} tone="warning">
              <Text size="sm">
                {`Showing the latest ${sessions.length} of ${total} Sessions. Long workflows are capped to keep the timeline responsive.`}
              </Text>
            </Callout>
          )}
          <WorkflowSteps
            sessions={sessions}
            details={details}
            expanded={expanded}
            onExpandedChange={setExpanded}
            onOpenSession={openSession}
          />
        </Stack>
      </Stack>
    )
  }

  return (
    <Stack gap="xl">
      <Stack gap="sm" align="flex-start">
        <Button variant="subtle" size="sm" leftSection={<ArrowLeft size={16} />} onClick={() => navigate('/sessions')}>
          Sessions
        </Button>
        <Title order={1}>Workflow Timeline</Title>
        <Text size="md" c="dimmed">
          Inspect each Session that ran with this correlation ID.
        </Text>
      </Stack>
      {body}
    </Stack>
  )
}
