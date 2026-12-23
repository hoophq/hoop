import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() }
const showSnackbar = vi.fn()
vi.mock('@/services/api', () => ({ default: api }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar }))

const { canSave, createIdentityFormStore } = await import('@/pages/Features/MachineIdentities/Form/store')
const { createIdentityRolesStore } = await import('@/pages/Features/MachineIdentities/Roles/store')
const { attributesByRole, credentialFields, filterCredentials, filterIdentities, sanitizeIdentityName } = await import(
  '@/pages/Features/MachineIdentities/helpers'
)

const refused = (message) => ({ response: { data: { message } } })
const noAttributes = { data: { data: [], pages: { total: 0 } } }

// Answers GETs by URL; a URL the page should not ask for fails the test.
function serve(routes) {
  api.get.mockImplementation(async (url) => {
    if (url === '/attributes') return routes[url] ?? noAttributes
    if (!(url in routes)) throw new Error(`unexpected GET ${url}`)
    return routes[url]
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  serve({})
})

describe('create form', () => {
  it('sends the CLJS payload and opens the roles of the new identity', async () => {
    api.post.mockResolvedValue({ data: { name: 'ci-runner' } })
    const form = createIdentityFormStore()
    form.getState().setName('ci runner!')
    form.getState().setDescription('Build jobs')
    form.getState().setConnectionNames(['pg-prod'])
    form.getState().setAttributes(['team:ci'])

    expect(await form.getState().save()).toBe('/features/machine-identities/ci-runner/roles')
    expect(api.post).toHaveBeenCalledExactlyOnceWith('/machineidentities', {
      name: 'ci-runner',
      description: 'Build jobs',
      connection_names: ['pg-prod'],
      attributes: ['team:ci'],
    })
  })

  it('needs a name and a Resource Role', async () => {
    const form = createIdentityFormStore()
    form.getState().setName('ci')
    expect(canSave(form.getState())).toBe(false)
    expect(await form.getState().save()).toBeNull()
    expect(api.post).not.toHaveBeenCalled()

    form.getState().setConnectionNames(['pg-prod'])
    expect(canSave(form.getState())).toBe(true)
  })

  it('stays on the form with the message of the gateway when it is refused', async () => {
    api.post.mockRejectedValue(refused('machine identity with this name already exists'))
    const form = createIdentityFormStore()
    form.getState().setName('ci')
    form.getState().setConnectionNames(['pg-prod'])

    expect(await form.getState().save()).toBeNull()
    expect(form.getState()).toMatchObject({ name: 'ci', connectionNames: ['pg-prod'], submitting: false })
    expect(showSnackbar).toHaveBeenCalledWith(
      expect.objectContaining({ level: 'error', description: 'machine identity with this name already exists' }),
    )
  })

  it('selects a typed attribute only after the gateway created it', async () => {
    const form = createIdentityFormStore()
    api.post.mockResolvedValueOnce({ data: {} })
    await form.getState().createAttribute('team:ci')
    expect(api.post).toHaveBeenCalledWith('/attributes', { name: 'team:ci' })
    expect(form.getState().attributes).toEqual(['team:ci'])

    api.post.mockRejectedValueOnce(refused('invalid name'))
    await form.getState().createAttribute('bad')
    expect(form.getState().attributes).toEqual(['team:ci'])
  })
})

describe('edit form', () => {
  it('loads the identity, updates it by its encoded name and returns to the list', async () => {
    serve({
      '/machineidentities/ci%20runner': { data: { name: 'ci runner', description: 'old', connection_names: null, attributes: ['a'] } },
    })
    api.put.mockResolvedValue({ data: { new_credentials: [{}, {}] } })
    const form = createIdentityFormStore('ci runner')
    expect(form.getState().status).toBe('loading')
    await form.getState().load()
    expect(form.getState()).toMatchObject({ status: 'ready', name: 'ci runner', connectionNames: [], attributes: ['a'] })

    form.getState().setConnectionNames(['pg-prod', 'ssh-prod'])
    expect(await form.getState().save()).toBe('/features/machine-identities')
    expect(api.put).toHaveBeenCalledExactlyOnceWith('/machineidentities/ci%20runner', {
      name: 'ci runner',
      description: 'old',
      connection_names: ['pg-prod', 'ssh-prod'],
      attributes: ['a'],
    })
    expect(showSnackbar).toHaveBeenCalledWith(expect.objectContaining({ description: '2 new credentials created.' }))
  })

  it('shows an error, not an empty form, when the identity does not load', async () => {
    api.get.mockRejectedValue(refused('not found'))
    const form = createIdentityFormStore('gone')
    await form.getState().load()
    expect(form.getState().status).toBe('error')
  })

  it('stays on the form when the delete fails', async () => {
    const form = createIdentityFormStore('ci')
    api.delete.mockRejectedValueOnce(refused('boom'))
    expect(await form.getState().remove()).toBeNull()

    api.delete.mockResolvedValueOnce({})
    expect(await form.getState().remove()).toBe('/features/machine-identities')
    expect(api.delete).toHaveBeenLastCalledWith('/machineidentities/ci')
  })
})

describe('rotate', () => {
  const pg = { connection_name: 'pg/prod', username: 'old-secret', password: 'hoop' }
  const ssh = { connection_name: 'ssh-prod', username: 'hoop', password: 'ssh-secret' }

  async function openRoles() {
    serve({
      '/machineidentities/ci': { data: { name: 'ci', description: 'Build jobs' } },
      '/machineidentities/ci/credentials': { data: [pg, ssh] },
    })
    const roles = createIdentityRolesStore('ci')
    await roles.getState().load()
    return roles
  }

  it('shows the credentials and says so when only the attributes fail', async () => {
    api.get.mockImplementation(async (url) => {
      if (url === '/attributes') throw refused('boom')
      return { data: url.endsWith('/credentials') ? [pg] : { name: 'ci' } }
    })
    const roles = createIdentityRolesStore('ci')
    await roles.getState().load()
    expect(roles.getState()).toMatchObject({ status: 'ready', credentials: [pg] })
    expect(showSnackbar).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ level: 'error', text: 'Failed to load Attributes.', description: 'boom' }),
    )
  })

  it('replaces only the credential it rotated', async () => {
    const roles = await openRoles()
    expect(roles.getState()).toMatchObject({ status: 'ready', description: 'Build jobs', credentials: [pg, ssh] })

    const rotated = { ...pg, username: 'new-secret' }
    api.post.mockResolvedValue({ data: rotated })
    const pending = roles.getState().rotate('pg/prod')
    expect(roles.getState().rotating).toBe(true)
    await pending

    expect(api.post).toHaveBeenCalledExactlyOnceWith('/machineidentities/ci/credentials/pg%2Fprod/rotate')
    expect(roles.getState()).toMatchObject({ rotating: false, credentials: [rotated, ssh] })
  })

  it('keeps the credentials and says why when it fails', async () => {
    const roles = await openRoles()
    api.post.mockRejectedValue(refused('listening address is not configured'))
    await roles.getState().rotate('pg/prod')
    expect(roles.getState()).toMatchObject({ rotating: false, credentials: [pg, ssh] })
    expect(showSnackbar).toHaveBeenCalledWith(
      expect.objectContaining({ level: 'error', description: 'listening address is not configured' }),
    )
  })

  it('drops a credential the gateway revoked before the rotation failed', async () => {
    const roles = await openRoles()
    api.post.mockRejectedValue(refused('failed provisioning new credential'))
    serve({ '/machineidentities/ci/credentials': { data: [ssh] } })
    await roles.getState().rotate('pg/prod')
    expect(roles.getState()).toMatchObject({ rotating: false, credentials: [ssh] })
  })

  it('keeps the credentials when they cannot be read again', async () => {
    const roles = await openRoles()
    api.post.mockRejectedValue(refused('boom'))
    api.get.mockRejectedValue(refused('boom'))
    await roles.getState().rotate('pg/prod')
    expect(roles.getState()).toMatchObject({ status: 'ready', rotating: false, credentials: [pg, ssh] })
  })

  it('never writes a secret to the console or a toast', async () => {
    const spies = ['log', 'info', 'warn', 'error', 'debug'].map((level) => vi.spyOn(console, level))
    const roles = await openRoles()
    api.post.mockResolvedValueOnce({ data: { ...pg, username: 'new-secret' } })
    await roles.getState().rotate('pg/prod')
    api.post.mockRejectedValueOnce(refused('boom'))
    await roles.getState().rotate('pg/prod')

    for (const spy of spies) expect(spy).not.toHaveBeenCalled()
    expect(JSON.stringify(showSnackbar.mock.calls)).not.toContain('secret')
  })
})

describe('credentialFields', () => {
  const labels = (credential) => credentialFields(credential).map(({ label }) => label)

  it('shows the database fields', () => {
    expect(
      labels({ database_name: 'app', hostname: 'h', port: '1', username: 'u', password: 'p', secret_key: 'u' }),
    ).toEqual(['Database Name', 'Host', 'Username', 'Password', 'Port'])
  })

  it('shows the AWS keys of an SSM role, which the gateway types as custom', () => {
    expect(
      labels({ connection_type: 'custom', aws_access_key_id: 'a', aws_secret_access_key: 's', endpoint_url: 'e', secret_key: 'k' }),
    ).toEqual(['Access Key ID', 'Secret Access Key', 'Endpoint URL'])
  })

  it('shows the token of an HTTP proxy, which also has a host', () => {
    expect(labels({ hostname: 'h', port: '1', proxy_token: 't', secret_key: 't' })).toEqual(['Host', 'Proxy Token', 'Port'])
  })

  it('shows the ready-to-run commands of an HTTP proxy', () => {
    const command = '{ "curl": "curl -H t http://h:1/", "browser": "http://h:1/t" }'
    const fields = credentialFields({ hostname: 'h', port: '1', proxy_token: 't', command })
    expect(fields.slice(3)).toEqual([
      { label: 'Command cURL', value: 'curl -H t http://h:1/' },
      { label: 'Command Browser', value: 'http://h:1/t' },
    ])
  })

  it('shows the MCP URL of an MCP proxy', () => {
    const command = '{ "mcp": "http://h:1/mcp", "curl": "curl -H t http://h:1/mcp" }'
    expect(labels({ hostname: 'h', port: '1', proxy_token: 't', command })).toEqual([
      'Host', 'Proxy Token', 'Port', 'MCP URL', 'Command cURL',
    ])
  })

  it('falls back to the secret key', () => {
    expect(labels({ hostname: 'h', secret_key: 'k' })).toEqual(['Host', 'Secret Key'])
  })
})

describe('filters', () => {
  it('cleans a name as CLJS does', () => {
    expect(sanitizeIdentityName('My  service_1.a/b#')).toBe('My-service_1.ab')
  })

  it.each([
    ['', ''],
    ['#/%', ''],
    ['a \t b', 'a-b'],
    ['ci-runner_1.0', 'ci-runner_1.0'],
  ])('cleans %j to %j', (value, expected) => {
    expect(sanitizeIdentityName(value)).toBe(expected)
  })

  it('sorts identities and matches a role and an attribute', () => {
    const list = [
      { name: 'b', connection_names: ['pg'], attributes: ['x'] },
      { name: 'a', connection_names: null, attributes: [] },
      { name: 'c', connection_names: ['pg'], attributes: [] },
    ]
    const names = (filter) => filterIdentities(list, filter).map((i) => i.name)
    expect(names({})).toEqual(['a', 'b', 'c'])
    expect(names({ role: 'pg' })).toEqual(['b', 'c'])
    expect(names({ role: 'pg', attribute: 'x' })).toEqual(['b'])
  })

  it('filters credentials by search, role and the attributes of the role', () => {
    const credentials = [{ connection_name: 'pg-prod' }, { connection_name: 'ssh-prod' }]
    const roleAttributes = attributesByRole([{ name: 'x', connection_names: ['pg-prod'] }, { name: 'y' }])
    const names = (filter) => filterCredentials(credentials, { roleAttributes, ...filter }).map((c) => c.connection_name)
    expect(names({ search: ' PROD ' })).toEqual(['pg-prod', 'ssh-prod'])
    expect(names({ role: 'ssh-prod' })).toEqual(['ssh-prod'])
    expect(names({ attribute: 'x' })).toEqual(['pg-prod'])
  })
})
