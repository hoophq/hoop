import { createContext } from 'react'

// Set by Table for everything inside it. Table.Cell reads its columns from
// it, and SimpleTable reads it to know it sits inside a Table.
export const TableContext = createContext(null)
