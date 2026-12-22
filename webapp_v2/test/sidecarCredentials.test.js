import { describe, expect, it } from 'vitest'
import { formToListener, listenerToForm, setPath, validateListener } from '@/pages/Sidecars/listeners'
import { formToSources } from '@/pages/Sidecars/credentials'
import { Field } from '@/pages/Sidecars/components/ListenerForm'
import { CREDENTIAL_SOURCE_FIELDS, LISTENER_FIELDS } from '@/pages/Sidecars/schema'

const lane = (pool) =>
  listenerToForm({
    name: 'appdb',
    protocol: 'postgres',
    listen: '127.0.0.1:15432',
    upstream: 'db:5432',
    credentials: { pool },
  })

describe('a listener credentials pool', () => {
  // The daemon refuses an entry that holds a field of another source, or a
  // header field on a listener that is not http or grpc.
  it('saves only the fields of the entry source and protocol', () => {
    const entry = { name: 'kv', source: 'vault', path: 'secret/data/appdb', password_file: 'x', header: 'X-K' }
    const [saved] = formToListener(lane([entry])).credentials.pool

    expect(saved).toEqual({ name: 'kv', source: 'vault', path: 'secret/data/appdb' })
  })

  // A command entry with no program is refused, and an ADC entry that lost
  // its scopes would mint a token for the default scope.
  it('saves the program of a command entry and the scopes of an ADC entry', () => {
    const command = { name: 'tok', source: 'command', user: 'app', command: ['read-token', '--for', '{person}'], scopes: ['s'] }
    const adc = { name: 'gcp', source: 'gcp_adc', user: 'app', scopes: ['https://www.googleapis.com/auth/bigquery'], command: ['x'] }
    const saved = formToListener(lane([command, adc])).credentials.pool

    expect(saved).toEqual([
      { name: 'tok', source: 'command', user: 'app', command: ['read-token', '--for', '{person}'] },
      { name: 'gcp', source: 'gcp_adc', user: 'app', scopes: ['https://www.googleapis.com/auth/bigquery'] },
    ])
  })

  it('keeps the pool a list when a field of an entry is set', () => {
    const form = setPath(lane([{ source: 'vault' }]), 'credentials.pool.0.name', 'rw')

    expect(Array.isArray(form.credentials.pool)).toBe(true)
    expect(form.credentials.pool[0]).toEqual({ source: 'vault', name: 'rw' })
  })

  it('names the entry that has no name', () => {
    const errors = validateListener(lane([{ source: 'vault' }]))

    expect(errors['credentials.pool.0.name']).toBe('Required.')
  })
})

describe('the credential sources block', () => {
  // `credentials: {}` would be served to a sidecar that predates the key.
  it('saves null when no source is on', () => {
    expect(formToSources({})).toBeNull()
  })

  it('keeps a source that has no settings', () => {
    expect(formToSources({ x509: {} })).toEqual({ x509: {} })
  })

  it('trims a text value', () => {
    expect(formToSources({ vault: { addr: ' https://vault.example.com:8200 ' } })).toEqual({
      vault: { addr: 'https://vault.example.com:8200' },
    })
  })

  // A control that shows kubernetes as selected while the stored value is
  // empty hides the reason the daemon refuses the block.
  it('shows no Vault login method until one is picked', () => {
    const vault = CREDENTIAL_SOURCE_FIELDS.find((f) => f.key === 'vault')
    const auth = vault.fields.find((f) => f.key === 'auth')
    const field = auth.fields.find((f) => f.key === 'type')
    const input = Field({ field, path: 'vault.auth.type', form: { vault: {} }, setField: () => {}, errors: {} })

    expect(input.props.value).toBeNull()
  })

  // A command is an argument vector: `--out a --out a,b` must reach the
  // sidecar item by item.
  it('keeps a command argument as it is typed', () => {
    const credentials = LISTENER_FIELDS.find((f) => f.key === 'credentials')
    const pool = credentials.fields.find((f) => f.key === 'pool')
    const field = pool.fields.find((f) => f.key === 'command')
    const form = { credentials: { pool: [{ source: 'command' }] } }
    const list = Field({ field, path: 'credentials.pool.0.command', form, setField: () => {}, errors: {} })
    const input = list.type(list.props)

    expect(input.props.allowDuplicates).toBe(true)
    expect(input.props.splitChars).toEqual([])
  })
})
