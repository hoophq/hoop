import { Box, rem } from '@mantine/core'
import Avatar from '@/components/Avatar'
import classes from './List.module.css'

/**
 * A bordered block of rows with no columns: a short list of items with a
 * name, a description and one action. It owns the outer border, the corners
 * (`--hoop-list-radius`) and the line between rows, so a row draws none of
 * them and needs no first/last flag. Items with columns, selection or a
 * panel under the row are a `Table`.
 *
 * Each direct child is a row. `List.Row` gives a padded line whose first
 * `List.Cell` takes the space; any element works. `List.Row icon` puts the
 * item's icon (a lucide icon at 16) in a round indigo tile before the cells.
 * Text in a `List.Row` is 14px; a `Text` with its own `size` keeps it.
 * Below the `sm` breakpoint the other cells (the action) go under the
 * first, so the name keeps the row's width. Pass `component="ul"` for
 * a semantic list whose rows are `li`.
 */
function List({ component = 'div', className, children, ...props }) {
  return (
    <Box
      component={component}
      className={className ? `${classes.root} ${className}` : classes.root}
      {...props}
    >
      {children}
    </Box>
  )
}

// The icon tile's size; the narrow layout indents the actions by it.
const ICON_SIZE = 32

function Row({ icon, className, children, ...props }) {
  return (
    <Box
      className={className ? `${classes.row} ${className}` : classes.row}
      __vars={{ '--list-icon-size': rem(ICON_SIZE) }}
      {...props}
    >
      {icon && (
        <Avatar size={ICON_SIZE} color="indigo" variant="light" className={classes.icon} aria-hidden="true">
          {icon}
        </Avatar>
      )}
      {children}
    </Box>
  )
}

function Cell({ className, children, ...props }) {
  return (
    <Box className={className ? `${classes.cell} ${className}` : classes.cell} {...props}>
      {children}
    </Box>
  )
}

List.Row = Row
List.Cell = Cell

export default List
