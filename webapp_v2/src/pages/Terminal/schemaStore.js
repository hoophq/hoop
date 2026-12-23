import { create } from 'zustand'
import { SELECTED_DATABASE_KEY, messageOf, readStorage, writeStorage } from '@/features/RunWorkspace/helpers'
import { connectionsService } from '@/services/connections'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { columnsKey, columnsOf, columnsParams, schemaShape, schemasOf, tablesAsList } from './schema'

const initial = {
  roleName: null,
  kind: null,
  status: 'idle', // idle | loading | success | error
  error: null,
  // Databases (postgres, mysql, mssql, mongodb), tables (dynamodb) or log groups (cloudwatch).
  databases: [],
  // oracledb: the schemas of the role.
  schemas: [],
  openDatabase: null,
  // database → { status, schemas, error }
  byDatabase: {},
  // columnsKey → { status, columns, error }
  columns: {},
}

// A saved database the role no longer lists would still steer the next run, unseen in the tree.
function keepSavedDatabase(names) {
  const saved = readStorage(SELECTED_DATABASE_KEY)
  if (!saved) return false
  if (names.includes(saved)) return true
  writeStorage(SELECTED_DATABASE_KEY, null)
  return false
}

export const useTerminalSchemaStore = create((set, get) => {
  let requestId = 0
  const current = (id, roleName) => id === requestId && get().roleName === roleName

  const loadDatabase = async (database) => {
    const { roleName, kind } = get()
    const id = requestId
    set((s) => ({ byDatabase: { ...s.byDatabase, [database]: { status: 'loading', schemas: [], error: null } } }))
    try {
      const { data } =
        kind === 'dynamodb'
          ? await connectionsService.columns(roleName, { table: database })
          : await connectionsService.tables(roleName, { database })
      if (!current(id, roleName)) return
      const entry =
        kind === 'dynamodb'
          ? { status: 'success', columns: columnsOf(data), schemas: [], error: null }
          : { status: 'success', schemas: schemasOf(data), error: null }
      set((s) => ({ byDatabase: { ...s.byDatabase, [database]: entry } }))
    } catch (err) {
      if (!current(id, roleName)) return
      const error = messageOf(err) || 'Failed to load database'
      set((s) => ({ byDatabase: { ...s.byDatabase, [database]: { status: 'error', schemas: [], error } } }))
      showSnackbar({ level: 'error', text: `Failed to load database: ${database}`, description: error })
    }
  }

  return {
    ...initial,

    load: async (connection, kind) => {
      const roleName = connection?.name ?? null
      const shape = schemaShape(kind)
      const id = ++requestId
      set({ ...initial, roleName, kind, status: shape ? 'loading' : 'idle' })
      if (!roleName || !shape) return
      try {
        if (shape === 'databases') {
          const { data } = await connectionsService.databases(roleName)
          if (!current(id, roleName)) return
          const databases = data?.databases || []
          set({ status: 'success', databases })
          // The tree reopens the database the script runs on.
          if (keepSavedDatabase(databases)) get().toggleDatabase(readStorage(SELECTED_DATABASE_KEY))
          return
        }
        const { data } = await connectionsService.tables(roleName)
        if (!current(id, roleName)) return
        if (shape === 'schemas') {
          set({ status: 'success', schemas: schemasOf(data) })
          return
        }
        const tables = tablesAsList(data)
        keepSavedDatabase(tables)
        set({ status: 'success', databases: tables })
      } catch (err) {
        if (!current(id, roleName)) return
        const fallback = shape === 'databases' ? 'Failed to load databases' : 'Failed to load database schema'
        const error = messageOf(err) || fallback
        set({ status: 'error', error })
        showSnackbar({ level: 'error', text: fallback, description: error })
      }
    },

    toggleDatabase: (database) => {
      const { kind, openDatabase, byDatabase } = get()
      if (kind === 'cloudwatch') {
        writeStorage(SELECTED_DATABASE_KEY, database)
        set({ openDatabase: database })
        return
      }
      if (openDatabase === database) {
        set({ openDatabase: null })
        return
      }
      writeStorage(SELECTED_DATABASE_KEY, database)
      set({ openDatabase: database })
      const entry = byDatabase[database]
      if (!entry || entry.status === 'error') loadDatabase(database)
    },

    loadColumns: async ({ database, schema, table }) => {
      const { roleName, columns } = get()
      const key = columnsKey(database, schema, table)
      const cached = columns[key]
      if (cached && cached.status !== 'error') return
      const id = requestId
      set((s) => ({ columns: { ...s.columns, [key]: { status: 'loading', columns: [], error: null } } }))
      try {
        const { data } = await connectionsService.columns(roleName, columnsParams({ database, schema, table }))
        if (!current(id, roleName)) return
        set((s) => ({ columns: { ...s.columns, [key]: { status: 'success', columns: columnsOf(data), error: null } } }))
      } catch (err) {
        if (!current(id, roleName)) return
        const error = messageOf(err) || 'Failed to load columns'
        set((s) => ({ columns: { ...s.columns, [key]: { status: 'error', columns: [], error } } }))
        showSnackbar({ level: 'error', text: `Failed to load columns for ${table}`, description: error })
      }
    },

    // A new role forgets the database the previous one ran on.
    clear: () => {
      writeStorage(SELECTED_DATABASE_KEY, null)
      requestId += 1
      set(initial)
    },

    reset: () => {
      requestId += 1
      set(initial)
    },
  }
})

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useTerminalSchemaStore.getState().reset()
})
