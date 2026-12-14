import { Box } from '@mantine/core'
import classes from './List.module.css'

/**
 * A bordered block of rows with no columns: a short list of items with a
 * name, a description and one action. It owns the outer border, the corners
 * (`--hoop-list-radius`) and the line between rows, so a row draws none of
 * them and needs no first/last flag. Items with columns, selection or a
 * panel under the row are a `Table`.
 *
 * Each direct child is a row. `List.Row` gives a padded line whose first
 * `List.Cell` takes the space; any element works. Pass `component="ul"` for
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

function Row({ className, children, ...props }) {
  return (
    <Box className={className ? `${classes.row} ${className}` : classes.row} {...props}>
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
