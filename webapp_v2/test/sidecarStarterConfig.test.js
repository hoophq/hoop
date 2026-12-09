import { describe, expect, it } from 'vitest'
import { STARTER_PROTOCOLS, starterConfig, starterListeners } from '@/pages/Sidecars/Setup/starterConfig'

const row = (protocol, upstream = '', listen = '') => ({ protocol, upstream, listen })

describe('starterListeners', () => {
  it('listens on the upstream port plus 10000, on every interface', () => {
    expect(starterListeners([row('postgres', 'db.internal:5432')])).toEqual([
      {
        name: 'postgres',
        protocol: 'postgres',
        listen: '0.0.0.0:15432',
        upstream: 'db.internal:5432',
        auto: '0.0.0.0:15432',
        portTaken: false,
      },
    ])
    expect(starterListeners([row('mysql', 'db:3307')])[0].listen).toBe('0.0.0.0:13307')
  })

  it('wraps a port that would pass 65535, as StarterListen does', () => {
    expect(starterListeners([row('grpc', 'api:60051')])[0].listen).toBe('0.0.0.0:15051')
  })

  it('shows a placeholder upstream on the default port until one is typed', () => {
    const [l] = starterListeners([row('mongodb')])
    expect(l.upstream).toBe('<your-mongodb-host>:27017')
    expect(l.listen).toBe('0.0.0.0:37017')
  })

  it('names and binds each listener once', () => {
    const ls = starterListeners([row('postgres', 'a:5432'), row('postgres', 'b:5432'), row('postgres', 'c:5432')])
    expect(ls.map((l) => l.name)).toEqual(['postgres', 'postgres-2', 'postgres-3'])
    expect(ls.map((l) => l.listen)).toEqual(['0.0.0.0:15432', '0.0.0.0:15433', '0.0.0.0:15434'])
  })
})

describe('a typed listen address', () => {
  it('is kept as it is, and a port alone binds every interface', () => {
    const [a, b] = starterListeners([row('postgres', 'db:5432', '127.0.0.1:6432'), row('mysql', 'db:3306', '7000')])
    expect(a.listen).toBe('127.0.0.1:6432')
    expect(a.auto).toBe('0.0.0.0:15432')
    expect(b.listen).toBe('0.0.0.0:7000')
  })

  it('keeps its port out of the auto addresses', () => {
    const [typed, auto] = starterListeners([row('postgres', 'a:5432', '15432'), row('postgres', 'b:5432')])
    expect(typed.listen).toBe('0.0.0.0:15432')
    expect(auto.listen).toBe('0.0.0.0:15433')
  })

  it('is marked when two listeners or the admin address share its port', () => {
    const ls = starterListeners([row('postgres', '', '6432'), row('mysql', '', '10.0.0.1:6432'), row('http', '', '19000')])
    expect(ls.map((l) => l.portTaken)).toEqual([true, true, true])
    expect(starterListeners([row('postgres', '', '6432')])[0].portTaken).toBe(false)
  })
})

describe('starterConfig', () => {
  it('writes the control plane, the admin address and each listener', () => {
    expect(starterConfig('https://hoop.example.com', [row('postgres', 'db:5432'), row('http', 'http://api:8080')]))
      .toBe(`control_plane_url: https://hoop.example.com
admin:
  listen: 127.0.0.1:19000    # health checks: /healthz, /readyz
listeners:
  - name: postgres
    protocol: postgres
    listen: 0.0.0.0:15432
    upstream: db:5432
  - name: http
    protocol: http
    listen: 0.0.0.0:18080
    upstream: http://api:8080`)
  })

  it('quotes an upstream YAML would misread', () => {
    expect(starterConfig('u', [row('postgres', 'db:5432 # prod')])).toContain('upstream: "db:5432 # prod"')
  })
})

it('offers only protocols a name, an address and an upstream describe', () => {
  const offered = STARTER_PROTOCOLS.map((p) => p.value)
  expect(offered).toContain('postgres')
  for (const p of ['ssh', 'ica', 'mcp', 'spanner']) expect(offered).not.toContain(p)
})
