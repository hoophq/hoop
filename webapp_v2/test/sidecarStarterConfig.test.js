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
        error: null,
        incomplete: false,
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
    expect(l.incomplete).toBe(true)
  })

  it('suggests the ClickHouse native port, and keeps its relay off the health port', () => {
    const [l] = starterListeners([row('clickhouse')])
    expect(l.upstream).toBe('<your-clickhouse-host>:9000')
    expect(l.listen).toBe('0.0.0.0:19001')
  })

  it('keeps an auto port within 65535 when two listeners want the last one', () => {
    const ls = starterListeners([row('postgres', 'a:55535'), row('postgres', 'b:55535')])
    expect(ls.map((l) => l.listen)).toEqual(['0.0.0.0:65535', '0.0.0.0:1024'])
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

  it('names the listener it clashes with, or the health checks', () => {
    const ls = starterListeners([row('postgres', '', '6432'), row('mysql', '', '10.0.0.1:6432'), row('http', '', '19000')])
    expect(ls.map((l) => l.error)).toEqual([
      'listener 2 also uses port 6432',
      'listener 1 also uses port 6432',
      'port 19000 on 127.0.0.1 is for health checks',
    ])
    expect(starterListeners([row('postgres', '', '6432')])[0].error).toBe(null)
  })

  it('lets two hosts share a port, and 19000 serve off loopback', () => {
    const ls = starterListeners([
      row('postgres', '', '10.0.0.1:6432'),
      row('mysql', '', '10.0.0.2:6432'),
      row('http', '', '10.0.0.1:19000'),
    ])
    expect(ls.map((l) => l.error)).toEqual([null, null, null])
    expect(starterListeners([row('http', '', 'localhost:19000')])[0].error).toBe(
      'port 19000 on 127.0.0.1 is for health checks',
    )
  })

  it('refuses an address the sidecar cannot bind', () => {
    for (const listen of ['65536', '0', 'db.internal', 'a b:6432']) {
      expect(starterListeners([row('postgres', 'db:5432', listen)])[0].error).toBe(
        'type host:port, or a port from 1 to 65535',
      )
    }
    expect(starterListeners([row('postgres', 'db:5432', '[::1]:6432')])[0].error).toBe(null)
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

  it('quotes an IPv6 address, which YAML would read as a list', () => {
    const yaml = starterConfig('u', [row('postgres', '[::1]:5432', '[::]:6432')])
    expect(yaml).toContain('upstream: "[::1]:5432"')
    expect(yaml).toContain('listen: "[::]:6432"')
  })
})

it('offers only protocols a name, an address and an upstream describe', () => {
  const offered = STARTER_PROTOCOLS.map((p) => p.value)
  expect(offered).toContain('postgres')
  for (const p of ['ssh', 'ica', 'mcp', 'spanner']) expect(offered).not.toContain(p)
})
