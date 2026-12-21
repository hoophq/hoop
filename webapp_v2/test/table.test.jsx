import { renderToStaticMarkup } from 'react-dom/server'
import { MantineProvider } from '@mantine/core'
import { describe, expect, it } from 'vitest'
import List from '@/components/List'
import SimpleTable from '@/components/SimpleTable'
import Table from '@/components/Table'
import { rowOwnsClick } from '@/components/Table/rowClick'
import { theme } from '@/theme'

// Table (components/Table) is the app's table: columns, selection and panels
// are its variations. SimpleTable shows plain values inside it, never on its
// own. These hold the rules a page relies on: a cell goes to its column by
// key, a wrong key fails loudly, a click on a control or in a portal is not
// the row's, and a SimpleTable outside a Table throws.

const render = (node) => renderToStaticMarkup(<MantineProvider theme={theme}>{node}</MantineProvider>)

const COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'status', label: 'Status', width: 'max-content' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
]

const FACTS = (
  <SimpleTable>
    <SimpleTable.Tbody>
      <SimpleTable.Tr>
        <SimpleTable.Th>Host</SimpleTable.Th>
        <SimpleTable.Td>pg-prod.internal:5432</SimpleTable.Td>
      </SimpleTable.Tr>
    </SimpleTable.Tbody>
  </SimpleTable>
)

describe('Table', () => {
  it('draws a header and places a cell by its column key, not its order', () => {
    const html = render(
      <Table columns={COLUMNS} aria-label="Resources">
        <Table.Row>
          <Table.Cell column="status">Online</Table.Cell>
          <Table.Cell column="name">pg-prod</Table.Cell>
        </Table.Row>
      </Table>
    )
    expect(html).toContain('role="table"')
    expect(html.match(/role="columnheader"/g)).toHaveLength(3)
    expect(html).toContain('--table-columns:minmax(0, 2fr) max-content max-content')
    expect(html).toMatch(/--table-cell-column:2[^>]*>.*Online/)
    expect(html).toMatch(/--table-cell-column:1[^>]*>pg-prod/)
  })

  it('drops the header with header={false}', () => {
    const html = render(<Table columns={COLUMNS} header={false} />)
    expect(html).not.toContain('role="columnheader"')
  })

  it('labels a stacked cell, except the first labelled column and a hidden label', () => {
    const html = render(
      <Table columns={COLUMNS}>
        <Table.Row>
          <Table.Cell column="name">pg-prod</Table.Cell>
          <Table.Cell column="status">Online</Table.Cell>
          <Table.Cell column="actions">Configure</Table.Cell>
        </Table.Row>
      </Table>
    )
    // Read by assistive technology: below `sm` it is the only column name.
    expect(html).not.toContain('aria-hidden')
    expect(html.match(/stackedLabel[^"]*">Status</g)).toHaveLength(1)
    expect(html).not.toMatch(/stackedLabel[^"]*">Name</)
    expect(html).not.toMatch(/stackedLabel[^"]*">Actions</)
  })

  it('skips the label of the name column when a control column comes first', () => {
    const columns = [{ key: 'select', label: 'Select', labelHidden: true }, ...COLUMNS]
    const html = render(
      <Table columns={columns}>
        <Table.Row>
          <Table.Cell column="select">x</Table.Cell>
          <Table.Cell column="name">pg-prod</Table.Cell>
          <Table.Cell column="status">Online</Table.Cell>
        </Table.Row>
      </Table>
    )
    expect(html).not.toMatch(/stackedLabel[^"]*">Name</)
    expect(html).not.toMatch(/stackedLabel[^"]*">Select</)
    expect(html.match(/stackedLabel[^"]*">Status</g)).toHaveLength(1)
  })

  it('marks a row with onClick as a focusable target and a selected row as selected, for the eye only', () => {
    const html = render(
      <Table columns={COLUMNS}>
        <Table.Row onClick={() => {}} selected>
          <Table.Cell column="name">pg-prod</Table.Cell>
        </Table.Row>
      </Table>
    )
    expect(html).toMatch(/role="row"[^>]*data-interactive="true"[^>]*data-selected="true"[^>]*tabindex="0"/)
    // A plain table has no row selection for assistive technology: the row's checkbox carries it.
    expect(html).not.toContain('aria-selected')
  })

  it('puts a panel in a row of its own after its item, one cell across every column', () => {
    const html = render(
      <Table columns={COLUMNS}>
        <Table.Row>
          <Table.Cell column="name">pg-prod</Table.Cell>
        </Table.Row>
        <Table.Panel id="pg-prod-details">{FACTS}</Table.Panel>
      </Table>
    )
    const panel = html.slice(html.lastIndexOf('<div', html.indexOf('id="pg-prod-details"')))
    expect(panel).toMatch(/^<div[^>]*role="row"/)
    expect(panel).toMatch(/^<div[^>]*><div[^>]*role="cell"[^>]*aria-colspan="3"/)
    // After the item's row, not inside it.
    expect(html.indexOf('pg-prod</div></div>')).toBeLessThan(html.indexOf('id="pg-prod-details"'))
    expect(html).toContain('pg-prod.internal:5432')
  })

  it('throws on a panel inside its row: a click in it would be the row\'s', () => {
    expect(() =>
      render(
        <Table columns={COLUMNS}>
          <Table.Row>
            <Table.Cell column="name">pg-prod</Table.Cell>
            <Table.Panel>{FACTS}</Table.Panel>
          </Table.Row>
        </Table>
      )
    ).toThrow(/Table.Panel goes right after its Table.Row, not inside it/)
  })

  it('throws without columns: rows with no columns are a List', () => {
    expect(() => render(<Table />)).toThrow(/Rows with no columns are a List/)
  })

  it('throws on columns without unique keys', () => {
    expect(() => render(<Table columns={[{ label: 'Name' }]} />)).toThrow(/unique `key`/)
    expect(() => render(<Table columns={[{ key: 'a' }, { key: 'a' }]} />)).toThrow(/unique `key`/)
  })

  it('marks a control column on its header and its cells', () => {
    const columns = [{ key: 'select', label: 'Select', labelHidden: true, control: 'checkbox' }, ...COLUMNS]
    const html = render(
      <Table columns={columns}>
        <Table.Row>
          <Table.Cell column="select">x</Table.Cell>
        </Table.Row>
      </Table>
    )
    expect(html.match(/data-control="checkbox"/g)).toHaveLength(2)
  })

  it('throws on a control it does not know', () => {
    expect(() => render(<Table columns={[{ key: 'pick', label: 'Pick', control: 'radio' }]} />)).toThrow(
      /column "pick" has control "radio"; use checkbox or toggle/
    )
  })

  it('throws on a cell whose column is not in columns', () => {
    expect(() =>
      render(
        <Table columns={COLUMNS}>
          <Table.Row>
            <Table.Cell column="owner">jane@example.com</Table.Cell>
          </Table.Row>
        </Table>
      )
    ).toThrow(/column "owner" is not in the table's columns/)
  })

  it('throws on a row, a cell or a panel outside a Table', () => {
    expect(() => render(<Table.Row />)).toThrow(/Table.Row works only inside a Table/)
    expect(() => render(<Table.Cell column="name" />)).toThrow(/Table.Cell works only inside a Table/)
    expect(() => render(<Table.Panel />)).toThrow(/Table.Panel works only inside a Table/)
  })
})

describe('SimpleTable', () => {
  it('renders inside a Table', () => {
    const html = render(
      <Table columns={COLUMNS}>
        <Table.Row>
          <Table.Cell column="name">{FACTS}</Table.Cell>
        </Table.Row>
      </Table>
    )
    expect(html).toContain('<table')
  })

  it('throws as a table of its own', () => {
    expect(() => render(FACTS)).toThrow(/SimpleTable works only inside a Table/)
  })

  it('renders on its own only with legacyStandalone', () => {
    expect(render(<SimpleTable legacyStandalone />)).toContain('<table')
  })

  it("throws on a spacing prop: its spacing is Table's", () => {
    expect(() => render(<SimpleTable legacyStandalone verticalSpacing="md" />)).toThrow(/remove verticalSpacing/)
    expect(() => render(<SimpleTable legacyStandalone horizontalSpacing="xs" />)).toThrow(/remove horizontalSpacing/)
  })
})

describe('List', () => {
  it('renders its rows as they are, with no table roles', () => {
    const html = render(
      <List>
        <div>pg-prod</div>
        <div>mysql-billing</div>
      </List>
    )
    expect(html).toContain('<div>pg-prod</div><div>mysql-billing</div>')
    expect(html).not.toContain('role="table"')
  })

  it('draws a row icon in a round tile only when given one', () => {
    const withIcon = render(
      <List>
        <List.Row icon={<svg data-testid="icon" />}>
          <List.Cell>pg-prod</List.Cell>
        </List.Row>
      </List>
    )
    expect(withIcon).toContain('mantine-Avatar-root')
    expect(withIcon).toContain('data-testid="icon"')
    const without = render(
      <List>
        <List.Row>
          <List.Cell>pg-prod</List.Cell>
        </List.Row>
      </List>
    )
    expect(without).not.toContain('mantine-Avatar-root')
  })
})

describe('rowOwnsClick', () => {
  // A small tree: row > cell > button, and a menu item in a portal.
  const node = (parent, matches = false) => {
    const n = {
      parent,
      matches,
      contains(other) {
        for (let x = other; x; x = x.parent) if (x === n) return true
        return false
      },
      closest() {
        for (let x = n; x; x = x.parent) if (x.matches) return x
        return null
      },
    }
    return n
  }
  const row = node(null)
  const cell = node(row)
  const text = node(cell)
  const button = node(cell, true)
  const icon = node(button)
  const portalItem = node(null, true)

  it('opens the row for a click on its content', () => {
    expect(rowOwnsClick(row, text)).toBe(true)
    expect(rowOwnsClick(row, row)).toBe(true)
  })

  it('leaves a click on a control in the row to the control', () => {
    expect(rowOwnsClick(row, button)).toBe(false)
    expect(rowOwnsClick(row, icon)).toBe(false)
  })

  it('ignores a click that bubbled out of a portal', () => {
    expect(rowOwnsClick(row, portalItem)).toBe(false)
  })
})
