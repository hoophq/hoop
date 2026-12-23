import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { Box, Group, Loader, ScrollArea, Stack, Text, UnstyledButton } from '@mantine/core'
import { ChevronDown, ChevronUp, ChevronsLeft, ChevronsRight, File, Folder, FolderGit2, FolderOpen, LibraryBig } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import Tooltip from '@/components/Tooltip'
import { useUserStore } from '@/stores/useUserStore'
import { docsUrl } from '@/utils/docsUrl'
import { ancestorPaths, buildTree, repoName, visibleRepositories } from '../helpers'
import { useRunbooksRunnerStore } from '../store'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import classes from '../Runbooks.module.css'

function Toggle({ icon: Icon, label, open, onClick, bold }) {
  return (
    <UnstyledButton className={classes.treeRow} aria-expanded={open} onClick={onClick}>
      <Group gap="xs" wrap="nowrap">
        <Icon size={16} className={classes.treeIcon} aria-hidden />
        <Text size="sm" fw={bold ? 700 : 500} truncate>
          {label}
        </Text>
        {open ? <ChevronUp size={16} aria-hidden /> : <ChevronDown size={16} aria-hidden />}
      </Group>
    </UnstyledButton>
  )
}

function Nodes({ nodes, repository, isOpen, toggle, selected, onSelect }) {
  return (
    <Box pl="md">
      {nodes.map((node) => {
        if (node.type === 'file') {
          const active = selected?.repository === repository && selected?.name === node.path
          return (
            <UnstyledButton
              key={node.path}
              className={classes.treeRow}
              data-active={active || undefined}
              aria-current={active ? 'true' : undefined}
              onClick={() => onSelect(node.path, repository)}
            >
              <Group gap="xs" wrap="nowrap">
                <File size={16} className={classes.treeIcon} aria-hidden />
                <Tooltip label={node.name} openDelay={500}>
                  <Text size="sm" fw={500} truncate>
                    {node.name}
                  </Text>
                </Tooltip>
              </Group>
            </UnstyledButton>
          )
        }
        const key = `${repository}::${node.path}`
        const open = isOpen(key)
        return (
          <Box key={node.path}>
            <Toggle icon={open ? FolderOpen : Folder} label={node.name} open={open} onClick={() => toggle(key)} />
            {open && (
              <Nodes
                nodes={node.children}
                repository={repository}
                isOpen={isOpen}
                toggle={toggle}
                selected={selected}
                onSelect={onSelect}
              />
            )}
          </Box>
        )
      })}
    </Box>
  )
}

function Message({ children }) {
  return (
    <Stack gap={4} align="center" ta="center" py="xl" px="sm">
      {children}
    </Stack>
  )
}

export default function Library({ collapsed, onToggleCollapse, onSelect }) {
  const list = useRunbooksRunnerStore((s) => s.list)
  const search = useRunbooksRunnerStore((s) => s.search)
  const selected = useRunbooksRunnerStore((s) => s.runbook)
  const isAdmin = useUserStore((s) => s.isAdmin)
  const [manual, setManual] = useState({})
  const repositories = useMemo(() => visibleRepositories(list.repositories, search), [list.repositories, search])
  const trees = useMemo(
    () => repositories.map((r) => ({ repository: r.repository, nodes: buildTree(r.items) })),
    [repositories],
  )
  const autoOpen = useMemo(() => {
    const keys = new Set()
    if (selected?.repository) {
      keys.add(`${selected.repository}::`)
      for (const path of ancestorPaths(selected.name)) keys.add(`${selected.repository}::${path}`)
    }
    return keys
  }, [selected])
  const searching = Boolean(search.trim())
  const isOpen = (key) => manual[key] ?? (searching || autoOpen.has(key))
  const toggle = (key) => setManual((m) => ({ ...m, [key]: !isOpen(key) }))

  let body
  if (list.status === 'loading' || list.status === 'idle') {
    body = (
      <Message>
        <Text size="xs" c="dimmed">
          Loading runbooks
        </Text>
        <Loader size="xs" />
      </Message>
    )
  } else if (list.status === 'error' && !list.notConfigured) {
    body = (
      <Stack gap="sm" py="xl" px="sm" align="center" ta="center" role="alert">
        <Text size="xs" c="dimmed">
          Failed to load runbooks.
        </Text>
        <Button variant="secondary" size="sm" onClick={() => useRunbooksRunnerStore.getState().loadList()}>
          Try again
        </Button>
      </Stack>
    )
  } else if (list.status === 'error') {
    body = (
      <Stack gap="lg" py="xl" px="sm" align="center" ta="center">
        <Text size="xs" c="dimmed">
          No Runbooks configured on your Organization yet
        </Text>
        {isAdmin && (
          <Button variant="secondary" size="sm" component={Link} to="/features/runbooks/setup?tab=configurations">
            Go to Runbooks Configuration
          </Button>
        )}
        <Text size="xs" c="dimmed">
          If you already set your Runbooks and do not see them, make sure the file names end in .runbook.
        </Text>
        <DocsBtnCallOut href={docsUrl.features.runbooks} text="Open the Runbooks docs" />
      </Stack>
    )
  } else if (!list.repositories.some((r) => r.items?.length)) {
    body = (
      <Message>
        <Text size="xs" c="dimmed">
          No Runbooks available
        </Text>
        <Text size="xs" c="dimmed">
          Contact your Admin for more information
        </Text>
      </Message>
    )
  } else if (!repositories.length) {
    body = (
      <Message>
        <Text size="xs" c="dimmed">{`No runbooks matching "${search.trim()}".`}</Text>
      </Message>
    )
  } else {
    body = trees.map(({ repository, nodes }) => {
      const key = `${repository}::`
      const open = isOpen(key)
      return (
        <Box key={repository}>
          <Toggle icon={FolderGit2} label={repoName(repository)} open={open} onClick={() => toggle(key)} bold />
          {open && (
            <Nodes
              nodes={nodes}
              repository={repository}
              isOpen={isOpen}
              toggle={toggle}
              selected={selected}
              onSelect={onSelect}
            />
          )}
        </Box>
      )
    })
  }

  return (
    <Stack component="aside" gap={0} h="100%" className={classes.library} aria-label="Runbooks library">
      <Group justify="space-between" wrap="nowrap" gap="xsAlt" className={workspace.bar} px={collapsed ? 'xsAlt' : 'smAlt'}>
        <Group gap="xs" wrap="nowrap">
          <LibraryBig size={14} aria-hidden />
          {!collapsed && (
            <Text size="sm" fw={700}>
              Library
            </Text>
          )}
        </Group>
        <Tooltip label={collapsed ? 'Expand library' : 'Collapse library'}>
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label={collapsed ? 'Expand library' : 'Collapse library'}
            onClick={onToggleCollapse}
          >
            {collapsed ? <ChevronsRight size={16} /> : <ChevronsLeft size={16} />}
          </ActionIcon>
        </Tooltip>
      </Group>
      {!collapsed && (
        <ScrollArea flex={1} type="auto">
          <Box p="smAlt" pb="md">
            {body}
          </Box>
        </ScrollArea>
      )}
    </Stack>
  )
}
