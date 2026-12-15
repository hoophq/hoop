import { useState } from 'react'
import { Box, Group, Image, Loader, Progress, Stack, Text, Title } from '@mantine/core'
import { Clock, ExternalLink, Info, Link, Search, TriangleAlert, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import List from '@/components/List'
import Modal from '@/components/Modal'
import Tabs from '@/components/Tabs'
import TextInput from '@/components/TextInput'
import Tooltip from '@/components/Tooltip'
import { useUserStore } from '@/stores/useUserStore'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { showSnackbar } from '@/utils/snackbar'
import { STATUS, filterItems, isFailure, isSuccess, progress } from './helpers'
import { useParallelModeStore } from './store'
import classes from './ParallelMode.module.css'

const ERROR_BADGES = {
  [STATUS.ERROR_JIRA]: { variant: 'warning', icon: TriangleAlert, label: 'Jira Template not allowed in Parallel Mode' },
  [STATUS.ERROR_METADATA]: {
    variant: 'warning',
    icon: TriangleAlert,
    label: 'Required metadata not allowed in Parallel Mode',
  },
  [STATUS.CANCELLED]: { variant: 'inactive', icon: X, label: 'Cancelled' },
  [STATUS.ERROR]: { variant: 'danger', icon: TriangleAlert, label: 'Error' },
}

function Row({ item, iconFor, children }) {
  return (
    <List.Row>
      <List.Cell>
        <Group gap="sm" wrap="nowrap" miw={0}>
          <Image src={iconFor(item)} w={20} h={20} fit="contain" alt="" />
          <Stack gap={0} miw={0}>
            <Text fw={600} truncate>
              {item.name}
            </Text>
            <Text size="xs" c="dimmed">
              {item.subtype}
            </Text>
            {item.errorMessage && (
              <Text size="xs" c="dimmed" lineClamp={2}>
                {item.errorMessage}
              </Text>
            )}
          </Stack>
        </Group>
      </List.Cell>
      <List.Cell>
        <Group gap="sm" wrap="nowrap">
          {children}
        </Group>
      </List.Cell>
    </List.Row>
  )
}

function StatusBadge({ variant, icon: Icon, label }) {
  return (
    <Badge variant={variant} tt="none" leftSection={<Icon size={12} aria-hidden />}>
      {label}
    </Badge>
  )
}

function OpenSession({ sessionId }) {
  return (
    <Button
      component="a"
      href={`/sessions/${encodeURIComponent(sessionId || '')}`}
      target="_blank"
      rel="noopener noreferrer"
      variant="secondary"
      size="sm"
      rightSection={<ExternalLink size={14} />}
      disabled={!sessionId}
    >
      Open
    </Button>
  )
}

function Empty({ text }) {
  return (
    <Text size="sm" c="dimmed" ta="center" py="xl">
      {text}
    </Text>
  )
}

export default function ExecutionSummary() {
  const execution = useParallelModeStore((s) => s.execution)
  const setSearch = useParallelModeStore((s) => s.setSearch)
  const setTab = useParallelModeStore((s) => s.setTab)
  const cancelPending = useParallelModeStore((s) => s.cancelPending)
  const closeSummary = useParallelModeStore((s) => s.closeSummary)
  const disableClipboard = useUserStore((s) => s.disableClipboard)
  const iconFor = useConnectionIconGetter()
  const [confirming, setConfirming] = useState(false)

  const { items, status, batchId, search, tab } = execution
  const running = status === 'running'
  const shown = filterItems(items, search)
  const runningItems = shown.filter((i) => i.status === STATUS.RUNNING)
  const successItems = shown.filter(isSuccess)
  const errorItems = shown.filter(isFailure)
  const { total, running: runningCount, percentage } = progress(items)

  const share = async () => {
    const url = `${window.location.origin}/sessions/filtered?batch_id=${batchId}`
    try {
      await navigator.clipboard.writeText(url)
      showSnackbar({ level: 'success', text: 'Link copied.' })
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to copy link' })
    }
  }

  return (
    <Modal
      opened={items.length > 0}
      onClose={() => {}}
      withCloseButton={false}
      closeOnEscape={false}
      closeOnClickOutside={false}
      size="90%"
      padding={0}
      aria-label="Parallel execution summary"
    >
      <Stack gap={0} mih="80vh">
        <Group justify="space-between" p="lgAlt" gap="md">
          <Group gap="lg">
            <Title order={2}>Execution Summary</Title>
            {!disableClipboard && (
              <Button variant="secondary" size="sm" leftSection={<Link size={16} />} disabled={!batchId} onClick={share}>
                Share
              </Button>
            )}
          </Group>
          <Group gap="sm">
            <TextInput
              aria-label="Search by resource role or type"
              placeholder="Search by resource role or type"
              leftSection={<Search size={16} />}
              value={search}
              onChange={(e) => setSearch(e.currentTarget.value)}
              w={256}
            />
            <Tooltip label={running ? 'Stop and close' : 'Close'}>
              <ActionIcon
                variant="subtle"
                color="gray"
                aria-label={running ? 'Stop and close' : 'Close'}
                onClick={() => (running ? setConfirming(true) : closeSummary())}
              >
                <X size={18} />
              </ActionIcon>
            </Tooltip>
          </Group>
        </Group>

        {running && (
          <Stack gap="sm" px="lgAlt" py="md" className={classes.progress}>
            <Group justify="space-between">
              <Text size="sm" fw={500}>{`Running ${runningCount} of ${total}`}</Text>
              <Group gap="xs">
                <Info size={14} aria-hidden />
                <Text size="xs" c="dimmed">
                  Keep this screen open while running
                </Text>
              </Group>
            </Group>
            <Progress value={percentage} size="lg" aria-label="Batch progress" />
          </Stack>
        )}

        {running && runningItems.length > 0 && (
          <Box px="lgAlt" pb="lgAlt">
            <List aria-label="Running">
              {runningItems.map((item) => (
                <Row key={item.name} item={item} iconFor={iconFor}>
                  <Badge variant="inactive" tt="none" leftSection={<Loader size={10} />}>
                    Running
                  </Badge>
                </Row>
              ))}
            </List>
          </Box>
        )}

        {!running && (
          <Box px="lgAlt" pb="lgAlt">
            <Tabs value={tab} onChange={(value) => setTab(value || 'success')}>
              <Tabs.List aria-label="Execution results">
                <Tabs.Tab value="success">{`Success (${successItems.length})`}</Tabs.Tab>
                <Tabs.Tab value="error">{`Error (${errorItems.length})`}</Tabs.Tab>
              </Tabs.List>
              <Tabs.Panel value="success">
                {successItems.length === 0 ? (
                  <Empty text="No successful executions yet" />
                ) : (
                  <List mt="md">
                    {successItems.map((item) => (
                      <Row key={item.name} item={item} iconFor={iconFor}>
                        {item.status === STATUS.WAITING_REVIEW && (
                          <StatusBadge variant="warning" icon={Info} label="Approval Required" />
                        )}
                        {item.stillRunning && <StatusBadge variant="inactive" icon={Clock} label="Still running" />}
                        <OpenSession sessionId={item.sessionId} />
                      </Row>
                    ))}
                  </List>
                )}
              </Tabs.Panel>
              <Tabs.Panel value="error">
                {errorItems.length === 0 ? (
                  <Empty text="No errors" />
                ) : (
                  <List mt="md">
                    {errorItems.map((item) => (
                      <Row key={item.name} item={item} iconFor={iconFor}>
                        <StatusBadge {...(ERROR_BADGES[item.status] || ERROR_BADGES[STATUS.ERROR])} />
                        {item.sessionId && <OpenSession sessionId={item.sessionId} />}
                      </Row>
                    ))}
                  </List>
                )}
              </Tabs.Panel>
            </Tabs>
          </Box>
        )}
      </Stack>

      <ConfirmDialog
        opened={confirming}
        title="Stop execution and leave?"
        confirmLabel="Leave"
        danger
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false)
          cancelPending()
        }}
      >
        <Text size="sm">If you leave now, resource roles on the queue might not run.</Text>
      </ConfirmDialog>
    </Modal>
  )
}
