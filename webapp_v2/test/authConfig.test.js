import { readFileSync } from 'node:fs'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = { get: vi.fn(), put: vi.fn(), post: vi.fn() }
vi.mock('@/services/api', () => ({ default: api }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar: vi.fn() }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))

const { useAuthConfigStore } = await import('@/pages/Integrations/Authentication/store')
const { DEFAULT_CLIENT_ASSERTION_FILE, buildAuthPayload, fromApi } = await import(
  '@/pages/Integrations/Authentication/authConfig'
)
const { showSnackbar } = await import('@/utils/snackbar')

const fixture = (name) =>
  JSON.parse(readFileSync(new URL(`./fixtures/authConfig/${name}.json`, import.meta.url), 'utf8'))

// GET /serverconfig/auth on a fresh gateway with AUTH_METHOD=local.
const FRESH = {
  auth_method: 'local',
  oidc_config: null,
  saml_config: null,
  provider_name: '',
  api_key: null,
  rollout_api_key: null,
  webapp_users_management_status: 'active',
  admin_role_name: 'admin',
  auditor_role_name: 'auditor',
}

const store = () => useAuthConfigStore.getState()
const putBody = (call = -1) => api.put.mock.calls.at(call)[1]

async function open(data = FRESH) {
  api.get.mockResolvedValue({ data })
  await store().load()
}

async function save() {
  api.put.mockResolvedValueOnce({ data: {} })
  await store().save()
  return putBody()
}

beforeEach(() => {
  vi.clearAllMocks()
  store().reset()
})

// The fixtures are PUT /serverconfig/auth bodies the CLJS page sent on
// origin/main, one per scenario, captured with the same clicks.
describe('PUT /serverconfig/auth matches the CLJS page', () => {
  it('local, unchanged', async () => {
    await open()
    expect(await save()).toEqual(fixture('local-default'))
  })

  it('OIDC with a client secret on Okta', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('okta')
    store().setOidcField('clientId', 'hoop-client')
    store().setOidcField('clientSecret', 'client-s3cret')
    store().setOidcField('issuerUrl', 'https://idp.example.com/')
    store().setOidcField('audience', 'hoop-api')
    expect(await save()).toEqual(fixture('oidc-secret-okta'))
  })

  it('OIDC with a federated token on Azure', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('azure')
    store().setClientAuth('federated-token')
    store().setOidcField('clientId', 'hoop-client')
    store().setOidcField('issuerUrl', 'https://login.example.com/tenant/v2.0')
    store().setOidcField('groupsClaim', 'company-groups')
    expect(await save()).toEqual(fixture('oidc-federated-azure'))
  })

  it('OIDC on PingFederate with local authentication off', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('pingfederate')
    store().setOidcField('clientId', 'hoop-client')
    store().setOidcField('clientSecret', 'client-s3cret')
    store().setOidcField('issuerUrl', 'https://ping.example.com')
    store().setField('localAuthEnabled', false)
    expect(await save()).toEqual(fixture('oidc-pingfederate-local-off'))
  })

  it('SAML on Google', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProtocol('saml')
    store().setProvider('google')
    store().setSamlField('idpMetadataUrl', 'https://idp.example.com/saml/metadata')
    expect(await save()).toEqual(fixture('saml-google'))
  })

  it('custom admin and auditor roles', async () => {
    await open()
    store().setField('adminRole', 'hoop-admins')
    store().setField('auditorRole', 'hoop-auditors')
    expect(await save()).toEqual(fixture('advanced-roles'))
  })

  const fillOidc = () => {
    store().setOidcField('clientId', 'c1')
    store().setOidcField('clientSecret', 's1')
    store().setOidcField('issuerUrl', 'https://idp.example.com')
  }

  it('custom scopes', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('other')
    fillOidc()
    store().setOidcField('scopes', ['groups', 'offline_access'])
    expect(await save()).toEqual(fixture('scopes-custom'))
  })

  it('PingFederate, then Okta', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('pingfederate')
    store().setProvider('okta')
    fillOidc()
    expect(await save()).toEqual(fixture('ping-then-okta'))
  })

  it('OIDC, then SAML, then OIDC', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('okta')
    fillOidc()
    store().setProtocol('saml')
    store().setSamlField('idpMetadataUrl', 'https://idp.example.com/saml/metadata')
    store().setProtocol('oidc')
    expect(await save()).toEqual(fixture('oidc-saml-oidc'))
  })

  it('an identity provider, then local, keeps the provider name', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('okta')
    store().setOidcField('clientId', 'c1')
    store().setAuthMethod('local')
    expect(await save()).toEqual(fixture('idp-then-local'))
  })

  it('a federated token, then a client secret', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProvider('azure')
    store().setClientAuth('federated-token')
    store().setClientAuth('secret')
    fillOidc()
    expect(await save()).toEqual(fixture('federated-then-secret'))
  })

  it('a cleared SAML groups claim stays empty', async () => {
    await open()
    store().setAuthMethod('identity-provider')
    store().setProtocol('saml')
    store().setProvider('okta')
    store().setSamlField('idpMetadataUrl', 'https://idp.example.com/saml/metadata')
    store().setSamlField('groupsClaim', 'x')
    store().setSamlField('groupsClaim', '')
    expect(await save()).toEqual(fixture('groups-cleared'))
  })

  it('cleared admin and auditor roles stay empty', async () => {
    await open()
    store().setField('adminRole', '')
    store().setField('auditorRole', '')
    expect(await save()).toEqual(fixture('roles-cleared'))
  })

  it('a generated API key rides on the next save', async () => {
    await open()
    api.post.mockResolvedValueOnce({ data: { rollout_api_key: '<minted key>' } })
    await store().generateApiKey()
    expect(api.post).toHaveBeenCalledWith('/serverconfig/auth/apikey')
    expect(await save()).toEqual(fixture('rollout-key'))
  })
})

describe('rollout API key', () => {
  it('survives a failed save, so the minted key is never lost', async () => {
    await open()
    api.post.mockResolvedValueOnce({ data: { rollout_api_key: 'minted' } })
    await store().generateApiKey()

    api.put.mockRejectedValueOnce(Object.assign(new Error('boom'), { response: { data: { message: 'bad issuer' } } }))
    await store().save()
    expect(showSnackbar).toHaveBeenLastCalledWith(
      expect.objectContaining({ level: 'error', description: 'bad issuer' }),
    )
    expect(store().form.apiKey).toEqual({ secret: 'minted', newlyGenerated: true })

    expect((await save()).rollout_api_key).toBe('minted')
  })

  it('is left out when no key was generated', async () => {
    await open({ ...FRESH, api_key: 'current-key' })
    expect(await save()).not.toHaveProperty('rollout_api_key')
  })

  it('a key generated in an earlier visit rides on the next save', async () => {
    await open()
    api.post.mockResolvedValueOnce({ data: { rollout_api_key: 'minted' } })
    await store().generateApiKey()
    await open({ ...FRESH, rollout_api_key: 'minted' })
    expect(await save()).toMatchObject({ rollout_api_key: 'minted' })
    expect(await save()).not.toHaveProperty('rollout_api_key')
  })

  it('drops a key from an earlier visit once the gateway holds another one', async () => {
    await open()
    api.post.mockResolvedValueOnce({ data: { rollout_api_key: 'minted' } })
    await store().generateApiKey()
    await open({ ...FRESH, api_key: 'current-key', rollout_api_key: 'newer' })
    expect(store().form.apiKey).toEqual({ secret: 'current-key', newlyGenerated: false })
    expect(await save()).not.toHaveProperty('rollout_api_key')
  })

  it('stays saving until the config is read again, so a second confirm sends nothing', async () => {
    await open()
    let answer
    api.get.mockImplementationOnce(() => new Promise((resolve) => (answer = resolve)))
    api.put.mockResolvedValueOnce({ data: {} })
    const saving = store().save()
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledTimes(2))
    expect(store().saving).toBe(true)
    answer({ data: FRESH })
    await saving
    expect(store().saving).toBe(false)
    expect(api.put).toHaveBeenCalledTimes(1)
  })

  it('a pending key the gateway holds is not applied on a new visit', async () => {
    await open({ ...FRESH, api_key: 'current-key', rollout_api_key: 'pending-key' })
    expect(store().form.apiKey).toEqual({ secret: 'current-key', newlyGenerated: false })
    expect(await save()).not.toHaveProperty('rollout_api_key')
  })

  it('a failed generate keeps the current key', async () => {
    await open({ ...FRESH, api_key: 'current-key' })
    api.post.mockRejectedValueOnce(new Error('boom'))
    await store().generateApiKey()
    expect(store().form.apiKey).toEqual({ secret: 'current-key', newlyGenerated: false })
    expect(store().generating).toBe(false)
  })

  it('a save waits for a key being generated', async () => {
    await open()
    let minted
    api.post.mockImplementationOnce(() => new Promise((resolve) => (minted = resolve)))
    const generating = store().generateApiKey()
    await store().save()
    expect(api.put).not.toHaveBeenCalled()
    minted({ data: { rollout_api_key: 'minted' } })
    await generating
    expect((await save()).rollout_api_key).toBe('minted')
  })

  it('a key is not generated while a save runs', async () => {
    await open()
    let saved
    api.put.mockImplementationOnce(() => new Promise((resolve) => (saved = resolve)))
    const saving = store().save()
    await store().generateApiKey()
    expect(api.post).not.toHaveBeenCalled()
    saved({ data: {} })
    await saving
  })

  it('a read that started before a key was generated keeps that key', async () => {
    await open()
    let answer
    api.get.mockImplementationOnce(() => new Promise((resolve) => (answer = resolve)))
    const loading = store().load()
    api.post.mockResolvedValueOnce({ data: { rollout_api_key: 'minted' } })
    await store().generateApiKey()
    answer({ data: FRESH })
    await loading
    expect(store().form.apiKey).toEqual({ secret: 'minted', newlyGenerated: true })
    expect((await save()).rollout_api_key).toBe('minted')
  })
})

describe('form state', () => {
  it('reads a saved OIDC config back into the form', () => {
    const body = fixture('oidc-federated-azure')
    const form = fromApi(body)
    expect(form.authMethod).toBe('identity-provider')
    expect(form.oidc.clientAuth).toBe('federated-token')
    expect(buildAuthPayload(form)).toEqual(body)
  })

  it('reads a saved SAML config back into the form', () => {
    const body = fixture('saml-google')
    expect(buildAuthPayload(fromApi(body))).toEqual(body)
  })

  it('keeps an empty audience, groups claim and scopes of a saved config', () => {
    const body = fixture('roundtrip-env-idp')
    expect(buildAuthPayload(fromApi(body))).toEqual(body)
  })

  it('a blank provider reads as Other', () => {
    expect(fromApi(FRESH).selectedProvider).toBe('other')
  })

  it('PingFederate seeds the groups scope and leaving it takes the seed back', async () => {
    await open()
    store().setProvider('pingfederate')
    expect(store().form.oidc.scopes).toEqual(['groups'])
    store().setProvider('okta')
    expect(store().form.oidc.scopes).toEqual([])
  })

  it('PingFederate keeps scopes the admin set', async () => {
    await open()
    store().setOidcField('scopes', ['email'])
    store().setProvider('pingfederate')
    expect(store().form.oidc.scopes).toEqual(['email'])
    store().setProvider('pingfederate')
    store().setOidcField('scopes', ['groups'])
    store().setProvider('okta')
    expect(store().form.oidc.scopes).toEqual(['groups'])
  })

  it('a federated token starts at the default token path', async () => {
    await open()
    store().setClientAuth('federated-token')
    expect(store().form.oidc.clientAssertionFile).toBe(DEFAULT_CLIENT_ASSERTION_FILE)
    store().setOidcField('clientAssertionFile', '/custom/token')
    store().setClientAuth('secret')
    store().setClientAuth('federated-token')
    expect(store().form.oidc.clientAssertionFile).toBe('/custom/token')
  })

  it('a failed load is an error, not an empty form', async () => {
    api.get.mockRejectedValueOnce(Object.assign(new Error('boom'), { response: { data: { message: 'down' } } }))
    await store().load()
    expect(store().status).toBe('error')
    expect(store().error).toBe('down')
    expect(store().form).toBeNull()
  })

  it('a save reads the config again without hiding the form', async () => {
    await open()
    const statuses = []
    const unsubscribe = useAuthConfigStore.subscribe((s) => statuses.push(s.status))
    await save()
    unsubscribe()
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(statuses).not.toContain('loading')
  })
})

