import { useContext } from 'react'
import { Table as MantineTable, Box } from '@mantine/core'
import { TableContext } from '@/components/Table/context'
import classes from './SimpleTable.module.css'

/**
 * Plain values in rows and columns, for a simple view inside a `Table`: an
 * item's facts in its `Table.Panel` (key/value), a few numbers in a cell.
 * Never a table of its own on a page: the app's table is `Table`. Outside a
 * Table it throws.
 *
 * `legacyStandalone` lets a page that used the old data table as its own
 * table keep it until it moves to `Table`. Only the files listed in
 * test/simpleTable.test.js may pass it, and that list only shrinks.
 *
 * Its header looks like Table's (SimpleTable.module.css). Re-exports the
 * Mantine parts, so call sites never import from Mantine:
 *
 *   <SimpleTable>
 *     <SimpleTable.Tbody>
 *       <SimpleTable.Tr>
 *         <SimpleTable.Th w="30%">Host</SimpleTable.Th>
 *         <SimpleTable.Td>pg-prod.internal:5432</SimpleTable.Td>
 *       </SimpleTable.Tr>
 *     </SimpleTable.Tbody>
 *   </SimpleTable>
 *
 * `scrollable` lets a wide table scroll sideways instead of clipping, so
 * its right-hand columns stay reachable on a phone.
 *
 * Its spacing and text size are Table's and a call site cannot change them:
 * `verticalSpacing` or `horizontalSpacing` throws.
 */
function SimpleTable({ children, scrollable, legacyStandalone, ...props }) {
  const insideTable = useContext(TableContext) !== null
  if (!insideTable && !legacyStandalone) {
    throw new Error('SimpleTable works only inside a Table (a Table.Panel or a Table.Cell). A table of its own is a Table.')
  }
  for (const prop of ['verticalSpacing', 'horizontalSpacing']) {
    if (prop in props) {
      throw new Error(`SimpleTable: remove ${prop}. Its spacing is Table's (SimpleTable.module.css).`)
    }
  }

  return (
    <Box className={[classes.surface, !insideTable && classes.standalone, scrollable && classes.scrollable].filter(Boolean).join(' ')}>
      <MantineTable
        withRowBorders
        classNames={{ table: classes.table, thead: classes.thead, th: classes.th, td: classes.td }}
        {...props}
      >
        {children}
      </MantineTable>
    </Box>
  )
}

SimpleTable.Thead = MantineTable.Thead
SimpleTable.Tbody = MantineTable.Tbody
SimpleTable.Tfoot = MantineTable.Tfoot
SimpleTable.Tr = MantineTable.Tr
SimpleTable.Th = MantineTable.Th
SimpleTable.Td = MantineTable.Td
SimpleTable.Caption = MantineTable.Caption

export default SimpleTable
