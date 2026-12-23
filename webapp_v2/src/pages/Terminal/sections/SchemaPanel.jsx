import { Box, Group, ScrollArea, Stack, Text } from '@mantine/core'
import { ChevronsLeft, ChevronsRight, Database } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Tooltip from '@/components/Tooltip'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import { panelTitle } from '../schema'
import classes from '../Terminal.module.css'
import SchemaTree from './SchemaTree'
import SkipTo from './SkipTo'

export default function SchemaPanel({ role, collapsed, onToggleCollapse }) {
  const label = collapsed ? 'Expand database schema panel' : 'Collapse database schema panel'
  return (
    <Stack component="aside" gap={0} h="100%" className={classes.schema} aria-label="Database schema">
      <Group justify="space-between" wrap="nowrap" gap="xsAlt" className={workspace.bar} px="smAlt">
        <Group gap="xs" wrap="nowrap">
          <Database size={14} aria-hidden />
          {!collapsed && (
            <Text size="sm" fw={700}>
              {panelTitle(role)}
            </Text>
          )}
        </Group>
        <Tooltip label={label}>
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label={label}
            aria-expanded={!collapsed}
            onClick={onToggleCollapse}
          >
            {collapsed ? <ChevronsRight size={16} /> : <ChevronsLeft size={16} />}
          </ActionIcon>
        </Tooltip>
      </Group>
      {!collapsed && (
        <ScrollArea flex={1} type="auto">
          <Box p="md">
            <SkipTo selector="[data-terminal-editor]">Skip to editor</SkipTo>
            {role.access_schema === 'disabled' ? (
              <Stack gap="xsAlt" align="center" ta="center" py="xlAlt">
                <Text size="sm" c="dimmed">
                  Database Schema Disabled
                </Text>
                <Text size="xs" c="dimmed">
                  Schema access is disabled for this resource role. Ask an admin to enable it.
                </Text>
              </Stack>
            ) : (
              <SchemaTree key={role.name} roleName={role.name} />
            )}
          </Box>
        </ScrollArea>
      )}
    </Stack>
  )
}
