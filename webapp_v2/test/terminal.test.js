import { beforeEach, describe, expect, it, vi } from 'vitest'

const storage = new Map()
vi.stubGlobal('localStorage', {
  getItem: (k) => (storage.has(k) ? storage.get(k) : null),
  setItem: (k, v) => storage.set(k, String(v)),
  removeItem: (k) => storage.delete(k),
})
vi.stubGlobal('window', new EventTarget())

const api = { get: vi.fn(), post: vi.fn() }
vi.mock('@/services/api', () => ({ default: api }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))
const showSnackbar = vi.fn()
vi.mock('@/utils/snackbar', () => ({ showSnackbar }))

const helpers = await import('@/pages/Terminal/helpers')
const schema = await import('@/pages/Terminal/schema')
const { useTerminalStore } = await import('@/pages/Terminal/store')
const { useTerminalSchemaStore } = await import('@/pages/Terminal/schemaStore')
const { PLAN, ANALYZE_BEFORE_FORMS_FLAG, planSingleRun, requestRoleSelected, terminalRunBlocked } = await import(
  '@/pages/Terminal/useRunFlow'
)
const { useParallelModeStore } = await import('@/features/ParallelMode/store')
const { useUserStore } = await import('@/stores/useUserStore')
const { stripMssqlContext, parseMatrix, isTabular } = await import(
  '@/features/SessionDetails/viewers/exec/output'
)
const { createRunGuard, hasRows, outputMatrix } = await import('@/features/RunWorkspace/helpers')
const { canRunInTerminal } = await import('@/utils/connectionPolicy')

const ok = (data, status = 200) => Promise.resolve({ data, status })
const fail = (status, data = {}) => Promise.reject(Object.assign(new Error(`status ${status}`), { response: { status, data } }))

describe('script for the selected database', () => {
  const script = 'SELECT 1'

  it('prefixes each dialect as CLJS does', () => {
    expect(helpers.scriptForDatabase('postgres', 'shop', script)).toBe(
      '\\set QUIET on\n\\c shop\n\\set QUIET off\nSELECT 1',
    )
    expect(helpers.scriptForDatabase('mssql', 'shop', script)).toBe('SET NOCOUNT ON;\nUSE [shop];\nSELECT 1')
    expect(helpers.scriptForDatabase('mysql', 'shop', script)).toBe('use shop;\nSELECT 1')
    expect(helpers.scriptForDatabase('mongodb', 'shop', script)).toBe('use shop;\nSELECT 1')
  })

  it('leaves the script as is with no database or another kind', () => {
    expect(helpers.scriptForDatabase('postgres', null, script)).toBe(script)
    expect(helpers.scriptForDatabase('oracledb', 'HR', script)).toBe(script)
    expect(helpers.scriptForDatabase('dynamodb', 'orders', script)).toBe(script)
    expect(helpers.scriptForDatabase('command-line', 'x', script)).toBe(script)
  })
})

// Ports webapp.webclient.mssql-database-test.
describe('mssql database', () => {
  const userScript = 'SELECT * FROM dbo.t'
  const lines = [
    "Changed database context to 'sales-db'.",
    "Changed database context to 'sales-db'.\r",
    'Der Datenbankkontext wurde in "sales-db" geändert.',
    "Le contexte de la base de données a été modifié en 'sales-db'.",
    "データベース コンテキストが 'sales-db' に変更されました。",
    "Databasekonteksten blev ændret til 'sales-db'.",
    "Se cambió el contexto de la base de datos a 'sales-db'.",
    "Il contesto di database è stato sostituito con 'sales-db'.",
    'De databasecontext is gewijzigd in sales-db.',
    "O contexto da base de dados foi alterado para 'sales-db'.",
    'Tietokannan kontekstiksi muutettiin sales-db.',
    'Ändrade databasens kontext till sales-db.',
    'Kontext databáze byl změněn na sales-db.',
    'Adatbázis-környezet módosítva a következő értékre: „sales-db”.',
    'Zmieniono kontekst bazy danych na „sales-db”.',
    "Το περιβάλλον της βάσης δεδομένων άλλαξε σε 'sales-db'.",
    'Контекст базы данных изменен на "sales-db".',
    "Veritabanı bağlamı 'sales-db' olarak değiştirildi.",
    "Contexto do banco de dados alterado para 'sales-db'.",
    "已將資料庫內容變更為 'sales-db'。",
    "데이터베이스 컨텍스트가 'sales-db'(으)로 변경되었습니다.",
    '已将数据库上下文更改为 "sales-db"。',
    'Endret databasekontekst til sales-db.',
  ]

  it.each(lines)('drops the database context line: %s', (line) => {
    expect(stripMssqlContext(`${line}\nid\n--\n3\n`)).toBe('id\n--\n3\n')
  })

  it('keeps an error, the header, an error before the context line and a near match', () => {
    for (const output of [
      "Incorrect syntax near '-'.\n\nfailed executing command, reason=exit status 1",
      'id\n--\n3\n\n(1 row affected)\n',
      "Invalid object name 'dbo.nope'.\n\nChanged database context to 'sales-db'.\n",
      "Changed database context to 'sales-db'. Extra\nid\n",
    ]) {
      expect(stripMssqlContext(output)).toBe(output)
    }
  })

  it('keeps a missing output missing', () => {
    expect(stripMssqlContext(null)).toBeNull()
  })

  it('hides its prefix from the script', () => {
    expect(helpers.stripMssqlScript(helpers.withMssqlDatabase('sales-db', userScript))).toBe(userScript)
    expect(helpers.stripMssqlScript(userScript)).toBe(userScript)
  })
})

// Ports the parse cases of webapp.components.results-matrix-test. The CLJS
// cache tests have no React twin: useMemo keeps the parse.
describe('results matrix', () => {
  const response = 'id\tname\n1\talice\n2\tbob\n'

  it('parses heads and body', () => {
    const parsed = parseMatrix(response, 'postgres')
    expect(parsed.heads).toEqual(['id', 'name'])
    expect(parsed.body).toEqual([
      ['1', 'alice'],
      ['2', 'bob'],
    ])
  })

  it('parses a missing response to null', () => {
    expect(parseMatrix(null, 'postgres')).toBeNull()
  })

  it('needs a header and a row for the table', () => {
    expect(isTabular(parseMatrix('header only', 'postgres'))).toBe(false)
    expect(isTabular(parseMatrix('id\tname\n1\talice', 'postgres'))).toBe(true)
    expect(isTabular(parseMatrix('', 'postgres'))).toBe(false)
  })

  it('tells rows below the header without parsing, as rows?', () => {
    const cases = [
      [null, false],
      ['', false],
      ['header only', false],
      ['\n', true],
      ['id\tname\n', true],
      ['id\tname\n1\talice', true],
      ['\nid\tname', true],
      ['   \n  ', true],
    ]
    for (const [response, expected] of cases) expect(hasRows(response)).toBe(expected)
  })

})

describe('saved state', () => {
  beforeEach(() => storage.clear())

  it('reads and writes the CLJS draft key', () => {
    expect(helpers.writeDraft('select 1', 42)).toBe(helpers.SAVE_STATUS.SAVED)
    expect(JSON.parse(storage.get(':code-tmp-db'))).toEqual({ date: 42, code: 'select 1' })
    expect(helpers.readDraft()).toBe('select 1')
    storage.set(':code-tmp-db', 'not json')
    expect(helpers.readDraft()).toBe('')
  })

  it('reports a full storage apart from a missing one', () => {
    const quota = new DOMException('full', 'QuotaExceededError')
    const setItem = localStorage.setItem
    localStorage.setItem = () => {
      throw quota
    }
    expect(helpers.writeDraft('x')).toBe(helpers.SAVE_STATUS.NOT_SAVED)
    localStorage.setItem = () => {
      throw new Error('off')
    }
    expect(helpers.writeDraft('x')).toBe(helpers.SAVE_STATUS.SAVE_FAILED)
    localStorage.setItem = setItem
  })

  it('reads and writes the role as CLJS EDN', () => {
    expect(helpers.roleNameToEdn('pg "prod"')).toBe('{:name "pg \\"prod\\""}')
    expect(helpers.roleNameFromEdn('{:name "pg \\"prod\\""}')).toBe('pg "prod"')
    expect(helpers.roleNameFromEdn('{:name "pg-prod", :type "database"}')).toBe('pg-prod')
    expect(helpers.roleNameFromEdn('null')).toBeNull()
    expect(helpers.roleNameFromEdn(null)).toBeNull()
  })
})

describe('role helpers', () => {
  it('picks the default language as the CLJS editor', () => {
    expect(helpers.defaultLanguage(null)).toBe('command-line')
    expect(helpers.defaultLanguage({ type: 'database', subtype: 'mysql' })).toBe('mysql')
    expect(helpers.defaultLanguage({ type: 'database' })).toBe('postgres')
    expect(helpers.defaultLanguage({ type: 'custom', subtype: 'python' })).toBe('command-line')
    expect(helpers.defaultLanguage({ type: 'application', subtype: 'ruby-on-rails' })).toBe('ruby-on-rails')
  })

  it('lists the roles the CLJS dialog lists', () => {
    expect(canRunInTerminal({ type: 'database', subtype: 'postgres', access_mode_exec: 'enabled' })).toBe(true)
    expect(canRunInTerminal({ type: 'database', subtype: 'postgres', access_mode_exec: 'disabled' })).toBe(false)
    expect(canRunInTerminal(null)).toBe(false)
  })

  it('shows the schema panel for databases, DynamoDB and CloudWatch', () => {
    expect(helpers.hasSchemaPanel({ type: 'database', subtype: 'postgres' })).toBe(true)
    expect(helpers.hasSchemaPanel({ type: 'custom', subtype: 'dynamodb' })).toBe(true)
    expect(helpers.hasSchemaPanel({ type: 'custom', subtype: 'cloudwatch' })).toBe(true)
    expect(helpers.hasSchemaPanel({ type: 'custom', subtype: 'bash' })).toBe(false)
  })

  it('finds the run the gateway refused for a missing Google account', () => {
    expect(helpers.runBlockedByOAuth({ status: 'failure', data: { message: 'code=oauth_not_connected' } })).toBe(true)
    expect(helpers.runBlockedByOAuth({ status: 'success', data: { output: 'oauth_not_connected' } })).toBe(false)
    expect(
      helpers.runBlockedByOAuth({ status: 'success', data: { output_status: 'failed', output: 'code=oauth_not_connected' } }),
    ).toBe(true)
  })

  it('names the run outcome', () => {
    expect(helpers.execSnackbar({ output_status: 'running' }).text).toBe('Session is still running')
    expect(helpers.execSnackbar({ ai_analysis: { action: 'block_execution' } })).toBeNull()
    expect(helpers.execSnackbar({ output_status: 'success' })).toEqual({ level: 'success', text: 'Script executed' })
    expect(helpers.execSnackbar({ output_status: 'failed' })).toEqual({ level: 'error', text: 'Script failed' })
    expect(helpers.execSnackbar({ has_review: true }).text).toBe('Script sent for approval')
  })

  it('shows shortcuts with Ctrl, Alt and Shift off macOS', () => {
    expect(helpers.shortcutText('⌘ + ⇧ + ⌥', false)).toBe('Ctrl + Shift + Alt')
    expect(helpers.shortcutText('⌘ + Enter', true)).toBe('⌘ + Enter')
  })
})

describe('schema tree', () => {
  it('loads each kind its own way', () => {
    expect(schema.schemaShape('postgres')).toBe('databases')
    expect(schema.schemaShape('oracledb')).toBe('schemas')
    expect(schema.schemaShape('dynamodb')).toBe('tables')
    expect(schema.schemaShape('cloudwatch')).toBe('logGroups')
    expect(schema.schemaShape('bash')).toBeNull()
  })

  it('sorts schemas and tables by name', () => {
    expect(schema.schemasOf({ schemas: [{ name: 'b', tables: ['z', 'a'] }, { name: 'a', tables: null }] })).toEqual([
      { name: 'a', tables: [] },
      { name: 'b', tables: ['a', 'z'] },
    ])
  })

  it('words the empty states per kind', () => {
    expect(schema.emptyState('mongodb', { forDatabase: true })).toEqual({
      title: 'No collections found',
      text: "We couldn't find any collections for this database.",
    })
    expect(schema.emptyState('cloudwatch').title).toBe('No log groups found')
  })

  describe('store', () => {
    const pg = { name: 'pg', type: 'database', subtype: 'postgres' }

    beforeEach(() => {
      storage.clear()
      api.get.mockReset()
      showSnackbar.mockReset()
      useTerminalSchemaStore.getState().reset()
      api.get.mockImplementation((url, config) => {
        if (url === '/connections/pg/databases') return ok({ databases: ['analytics', 'shop'] })
        if (url === '/connections/pg/tables') {
          return ok({ schemas: [{ name: 'public', tables: ['orders', 'customers'] }], database: config.params.database })
        }
        if (url === '/connections/pg/columns') return ok({ columns: [{ name: 'id', type: 'int', nullable: false }] })
        throw new Error(`unexpected GET ${url}`)
      })
    })

    it('reopens the saved database and remembers a picked one', async () => {
      storage.set('selected-database', 'shop')
      await useTerminalSchemaStore.getState().load(pg, 'postgres')
      await vi.waitFor(() => expect(useTerminalSchemaStore.getState().byDatabase.shop?.status).toBe('success'))
      expect(useTerminalSchemaStore.getState().openDatabase).toBe('shop')
      expect(api.get).toHaveBeenCalledWith('/connections/pg/tables', { params: { database: 'shop' } })

      useTerminalSchemaStore.getState().toggleDatabase('analytics')
      expect(storage.get('selected-database')).toBe('analytics')
    })

    it('loads the columns of a table once', async () => {
      await useTerminalSchemaStore.getState().load(pg, 'postgres')
      const table = { database: 'shop', schema: 'public', table: 'orders' }
      await useTerminalSchemaStore.getState().loadColumns(table)
      await useTerminalSchemaStore.getState().loadColumns(table)
      const calls = api.get.mock.calls.filter(([url]) => url === '/connections/pg/columns')
      expect(calls).toEqual([['/connections/pg/columns', { params: { database: 'shop', table: 'orders', schema: 'public' } }]])
    })

    it('forgets a saved database the role no longer lists', async () => {
      storage.set('selected-database', 'gone')
      await useTerminalSchemaStore.getState().load(pg, 'postgres')
      expect(storage.has('selected-database')).toBe(false)
      expect(useTerminalSchemaStore.getState().openDatabase).toBe(null)

      storage.set('selected-database', 'gone')
      api.get.mockImplementation(() => ok({ schemas: [{ name: '', tables: ['orders'] }] }))
      await useTerminalSchemaStore.getState().load({ name: 'dy', type: 'custom', subtype: 'dynamodb' }, 'dynamodb')
      expect(storage.has('selected-database')).toBe(false)

      storage.set('selected-database', 'orders')
      await useTerminalSchemaStore.getState().load({ name: 'dy', type: 'custom', subtype: 'dynamodb' }, 'dynamodb')
      expect(storage.get('selected-database')).toBe('orders')
    })

    it('forgets the database when the role changes', () => {
      storage.set('selected-database', 'shop')
      useTerminalSchemaStore.getState().clear()
      expect(storage.has('selected-database')).toBe(false)
    })
  })
})

// Ports webapp.events.editor-plugin-test (analyze before the forms).
describe('run guard', () => {
  it('takes no new run while a Parallel Mode batch runs or a form is open', () => {
    const execution = useParallelModeStore.getState().execution
    useParallelModeStore.setState({ execution: { ...execution, status: 'running' } })
    expect(terminalRunBlocked({ preparing: false, formOpen: false })).toBe(true)
    useParallelModeStore.setState({ execution: { ...execution, status: 'completed' } })
    expect(terminalRunBlocked({ preparing: false, formOpen: false })).toBe(false)
    expect(terminalRunBlocked({ preparing: false, formOpen: true })).toBe(true)
    useParallelModeStore.setState({ execution })
  })

  it('sends a planned run only to the role still selected', () => {
    useTerminalStore.setState({ role: { name: 'pg' } })
    expect(requestRoleSelected({ connection: 'pg' })).toBe(true)
    useTerminalStore.setState({ role: { name: 'mysql' } })
    expect(requestRoleSelected({ connection: 'pg' })).toBe(false)
    useTerminalStore.getState().reset()
  })
})

describe('run plan', () => {
  const gmud = { name: 'pg-gmud', type: 'database', subtype: 'postgres', access_mode_exec: 'enabled', jira_issue_template_id: 'tmpl-1' }
  const previous = { status: 'success', data: { output: 'id\n1' } }

  const setFlag = (on) => useUserStore.setState({ featureFlags: { [ANALYZE_BEFORE_FORMS_FLAG]: on } })
  const routes = (analyze) => {
    api.get.mockImplementation((url) => {
      if (url === '/connections/pg-gmud') return ok(gmud)
      if (url === '/integrations/jira') return ok({ status: 'enabled' })
      throw new Error(`unexpected GET ${url}`)
    })
    api.post.mockImplementation((url) => {
      if (url === '/sessions/analyze') return analyze()
      throw new Error(`unexpected POST ${url}`)
    })
  }

  beforeEach(() => {
    storage.clear()
    api.get.mockReset()
    api.post.mockReset()
    showSnackbar.mockReset()
    useTerminalStore.getState().reset()
    useTerminalStore.setState({ role: gmud, exec: previous })
  })

  it('analyzes before any form when the flag is on', async () => {
    setFlag(true)
    routes(() => ok(null, 204))
    const plan = await planSingleRun('DROP TABLE customers')
    const [url, body] = api.post.mock.calls[0]
    expect(url).toBe('/sessions/analyze')
    expect(body).toMatchObject({ script: 'DROP TABLE customers', connection: 'pg-gmud' })
    expect(plan.step).toBe(PLAN.JIRA)
  })

  it('opens no form for a blocked script and shows its verdict', async () => {
    setFlag(true)
    const blocked = { session_id: 's1', output_status: 'blocked', ai_analysis: { action: 'block_execution', title: 'Drops a table' } }
    routes(() => ok(blocked))
    const plan = await planSingleRun('DROP TABLE customers')
    expect(plan.step).toBe(PLAN.STOP)
    expect(useTerminalStore.getState().exec.data.ai_analysis.action).toBe('block_execution')
  })

  it('opens the forms over the previous output when the script may run', async () => {
    setFlag(true)
    routes(() => ok(null, 204))
    const plan = await planSingleRun('SELECT 1')
    expect(plan.step).toBe(PLAN.JIRA)
    expect(useTerminalStore.getState().exec).toEqual(previous)
  })

  it('opens no form for a role picked while the analysis ran', async () => {
    setFlag(true)
    routes(() => {
      useTerminalStore.setState({ role: { ...gmud, name: 'pg-other' } })
      return ok(null, 204)
    })
    const plan = await planSingleRun('SELECT 1')
    expect(plan.step).toBe(PLAN.STOP)
    expect(useTerminalStore.getState().exec).toEqual(previous)
  })

  it('says the role is gone when it was deleted after the page loaded', async () => {
    api.get.mockImplementation(() => fail(404, { message: 'not found' }))
    expect((await planSingleRun('SELECT 1')).step).toBe(PLAN.STOP)
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'error', text: 'Resource role not found' })
  })

  it('ignores a second submit while the analysis loads', async () => {
    setFlag(true)
    let answer
    routes(() => new Promise((resolve) => (answer = resolve)))
    const guard = createRunGuard(() => {})
    const first = guard.run(() => planSingleRun('SELECT 1'))
    await vi.waitFor(() => expect(api.post).toHaveBeenCalledTimes(1))
    expect(await guard.run(() => planSingleRun('SELECT 1'))).toBe(false)
    answer({ data: null, status: 204 })
    await first
    expect(api.post).toHaveBeenCalledTimes(1)
  })

  it('falls back to the forms on 412', async () => {
    setFlag(true)
    routes(() => fail(412, { message: 'turn on the flag' }))
    expect((await planSingleRun('SELECT 1')).step).toBe(PLAN.JIRA)
  })

  it('opens no form when the analyzer fails', async () => {
    setFlag(true)
    routes(() => fail(500, { message: 'model down' }))
    const plan = await planSingleRun('SELECT 1')
    expect(plan.step).toBe(PLAN.STOP)
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'error', text: 'Failed to analyze script', description: 'model down' })
    expect(useTerminalStore.getState().exec.status).toBe('failure')
  })

  it('opens the forms first when the flag is off', async () => {
    setFlag(false)
    routes(() => ok(null, 204))
    expect((await planSingleRun('SELECT 1')).step).toBe(PLAN.JIRA)
    expect(api.post).not.toHaveBeenCalled()
  })

  it('asks for the required metadata before the Jira template', async () => {
    setFlag(false)
    const withFields = { ...gmud, mandatory_metadata_fields: ['ticket'] }
    api.get.mockImplementation((url) => (url === '/integrations/jira' ? ok({ status: 'enabled' }) : ok(withFields)))
    const plan = await planSingleRun('SELECT 1')
    expect(plan).toMatchObject({ step: PLAN.METADATA, fields: ['ticket'], needsJira: true })
  })

  it('rewrites the script for the selected database and runs a role with no forms', async () => {
    setFlag(true)
    storage.set('selected-database', 'shop')
    api.get.mockImplementation(() => ok({ ...gmud, jira_issue_template_id: '' }))
    const plan = await planSingleRun('SELECT 1')
    expect(plan).toEqual({
      step: PLAN.RUN,
      request: {
        script: '\\set QUIET on\n\\c shop\n\\set QUIET off\nSELECT 1',
        connection: 'pg-gmud',
        envVars: null,
      },
    })
    expect(api.post).not.toHaveBeenCalled()
  })

  it('needs a role', async () => {
    useTerminalStore.setState({ role: null })
    expect((await planSingleRun('SELECT 1')).step).toBe(PLAN.STOP)
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'error', text: 'Choose a resource role' })
  })
})

describe('terminal store', () => {
  beforeEach(() => {
    storage.clear()
    api.get.mockReset()
    api.post.mockReset()
    showSnackbar.mockReset()
    useTerminalStore.getState().reset()
  })

  it('opens the role saved as EDN without rewriting it, and the URL role saved', async () => {
    api.get.mockImplementation((url) => {
      if (url.endsWith('/ai-session-analyzer-rule')) return fail(404)
      return ok({ name: url.split('/').pop(), type: 'database', subtype: 'postgres', access_mode_exec: 'enabled' })
    })
    storage.set('selected-connection', '{:name "pg"}')
    await useTerminalStore.getState().init(null)
    expect(useTerminalStore.getState().role.name).toBe('pg')
    expect(storage.get('selected-connection')).toBe('{:name "pg"}')

    await useTerminalStore.getState().init('other')
    expect(useTerminalStore.getState().role.name).toBe('other')
    expect(storage.get('selected-connection')).toBe('{:name "other"}')
  })

  it('says so when the role list does not load', async () => {
    api.get.mockImplementation(() => fail(500, { message: 'gateway down' }))
    await useTerminalStore.getState().loadRoles()
    expect(useTerminalStore.getState().roles.status).toBe('error')
    expect(showSnackbar).toHaveBeenCalledWith({
      level: 'error',
      text: 'Failed to load resource roles',
      description: 'gateway down',
    })
  })

  it('says so when the role in the URL does not load, and keeps the saved one', async () => {
    api.get.mockImplementation(() => fail(404, { message: 'not found' }))
    storage.set('selected-connection', '{:name "pg"}')
    await useTerminalStore.getState().init('missing')
    expect(useTerminalStore.getState().role).toBeNull()
    expect(storage.get('selected-connection')).toBe('{:name "pg"}')
    expect(showSnackbar).toHaveBeenCalledWith({
      level: 'error',
      text: 'Failed to load the resource role',
      description: 'not found',
    })
  })

  it('forgets a saved role that cannot run scripts', async () => {
    api.get.mockImplementation(() => ok({ name: 'pg', access_mode_exec: 'disabled' }))
    storage.set('selected-connection', '{:name "pg"}')
    await useTerminalStore.getState().init(null)
    expect(useTerminalStore.getState().role).toBeNull()
    expect(storage.has('selected-connection')).toBe(false)
  })

  it('sends env vars and gate fields, clears the metadata and announces the session', async () => {
    const executed = vi.fn()
    window.addEventListener('hoop:session-executed', executed)
    api.post.mockReturnValue(ok({ session_id: 's-1', output: 'ok', output_status: 'success' }))
    const store = useTerminalStore.getState()
    store.setMetadataDraft('key', 'ticket')
    store.setMetadataDraft('value', 'T-1')
    await store.run({
      script: 'SELECT 1',
      connection: 'pg',
      metadata: store.metadata(),
      envVars: { 'envvar:TABLE_NAME': 'b3JkZXJz' },
      extra: { jira_fields: { summary: 'x' } },
    })
    const [url, body, config] = api.post.mock.calls[0]
    expect(url).toBe('/sessions')
    expect(config.headers).toEqual({ 'User-Client': 'webapp.core' })
    expect(body).toEqual({
      script: 'SELECT 1',
      connection: 'pg',
      metadata: { ticket: 'T-1' },
      env_vars: { 'envvar:TABLE_NAME': 'b3JkZXJz' },
      jira_fields: { summary: 'x' },
    })
    expect(useTerminalStore.getState().exec.status).toBe('success')
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'success', text: 'Script executed' })
    expect(executed).toHaveBeenCalledTimes(1)
  })

  it('shows the gateway message when the run fails', async () => {
    api.post.mockReturnValue(fail(400, { message: 'denied' }))
    await useTerminalStore.getState().run({ script: 'x', connection: 'pg', metadata: {}, envVars: {} })
    expect(useTerminalStore.getState().exec.status).toBe('failure')
    expect(showSnackbar).toHaveBeenCalledWith({ level: 'error', text: 'Failed to execute script', description: 'denied' })
  })
})

describe('run left behind', () => {
  it('drops the result of a run that was in flight when the page cleared its output', async () => {
    let answer
    api.post.mockImplementationOnce(() => new Promise((resolve) => (answer = resolve)))
    const late = useTerminalStore.getState().run({ script: 'sleep 6', connection: 'sh', metadata: {}, envVars: {} })
    useTerminalStore.getState().clearExec()
    answer({ data: { output: 'late', output_status: 'success' }, status: 200 })
    await late
    expect(useTerminalStore.getState().exec.status).toBe('idle')
  })
})

describe('schema tree load', () => {
  it('loads again after a pick of the same role cleared the tree', () => {
    const loaded = { roleName: 'pg', kind: 'postgres' }
    expect(helpers.schemaNeedsLoad({ role: 'pg', kind: 'postgres', loaded })).toBe(false)
    expect(helpers.schemaNeedsLoad({ role: 'pg', kind: 'postgres', loaded: { roleName: null, kind: null } })).toBe(true)
    expect(helpers.schemaNeedsLoad({ role: 'my', kind: 'mysql', loaded })).toBe(true)
    expect(helpers.schemaNeedsLoad({ role: null, kind: 'postgres', loaded: { roleName: null, kind: null } })).toBe(false)
  })
})

describe('results table columns', () => {
  it('caps wide columns and does not measure a column with a huge value', async () => {
    const { autoSizeColumns, MAX_AUTO_COLUMN_WIDTH } = await import('@/features/SessionDetails/viewers/exec/output')
    const column = (id, width) => ({ getColId: () => id, getActualWidth: () => width })
    const id = column('c0', 80)
    const wide = column('c1', 1400)
    const huge = column('c2', 200)
    const api = {
      getAllDisplayedColumns: () => [id, wide, huge],
      autoSizeColumns: vi.fn(),
      setColumnWidths: vi.fn(),
    }
    autoSizeColumns(api, [{ c0: '1', c1: 'x'.repeat(200), c2: 'x'.repeat(10 * 1024 * 1024) }])
    expect(api.autoSizeColumns).toHaveBeenCalledWith([id, wide])
    expect(api.setColumnWidths).toHaveBeenCalledWith([
      { key: huge, newWidth: MAX_AUTO_COLUMN_WIDTH },
      { key: wide, newWidth: MAX_AUTO_COLUMN_WIDTH },
    ])
  })
})

describe('run output table', () => {
  it('keeps the Oracle header: a run has no line before it', () => {
    const output = 'ID\tNAME\n1\tAna Silva\n'
    const parsed = outputMatrix({ sql: true, output, tabularTab: true })
    expect(parsed.heads).toEqual(['ID', 'NAME'])
    expect(parsed.body).toEqual([['1', 'Ana Silva']])
  })
})
