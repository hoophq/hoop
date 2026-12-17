import { createContext } from 'react'

// Set by Table for everything inside it. Table.Cell reads its columns from
// it, and SimpleTable reads it to know it sits inside a Table.
export const TableContext = createContext(null)

// Set by Table.Row for its cells. Table.Panel reads it to refuse to sit
// inside a row: a panel is a row of its own, after its item's row.
export const RowContext = createContext(false)
