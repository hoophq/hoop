import { PROTOCOLS } from '../schema'

/**
 * The config file the setup page writes for a sidecar on a server: one
 * listener per resource the reader picks, and nothing else.
 *
 * Only protocols that a name, a listen address and an upstream fully describe
 * are offered. ssh and ica need key files or CIDRs (their blocks are required
 * in daemon/schema.json), spanner needs TLS and Google credentials, and mcp
 * is linked into some builds only. The listener form covers those later.
 *
 * The upstream ports are each protocol's usual server port. ClickHouse is
 * 9000: its codec reads the native protocol, not HTTP on 8123.
 */
const DEFAULT_PORTS = {
  postgres: 5432,
  mysql: 3306,
  mssql: 1433,
  oracle: 1521,
  mongodb: 27017,
  clickhouse: 9000,
  redis: 6379,
  http: 8080,
  grpc: 50051,
}

export const STARTER_PROTOCOLS = PROTOCOLS.filter((p) => p.value in DEFAULT_PORTS).map((p) => ({
  value: p.value,
  label: p.label,
}))

let nextId = 1
// A row of the listener form. The id keys the row, so removing one keeps the
// focus and the typing of the others. An empty listen takes the auto address.
export const newListenerRow = (protocol = 'postgres') => ({
  id: nextId++,
  protocol,
  upstream: '',
  listen: '',
})

export const upstreamPlaceholder = (protocol) => `db.internal:${DEFAULT_PORTS[protocol] ?? 5432}`

function portOf(address) {
  const m = /:(\d+)\/?$/.exec(address)
  const n = m ? Number(m[1]) : NaN
  return n > 0 && n <= 65535 ? n : null
}

// sidecar/config/yaml/render.go StarterListen: the upstream port plus 10000,
// so 5432 listens on 15432.
function relayPort(port) {
  const relay = port + 10000
  return relay > 65535 ? 15000 + (port % 1000) : relay
}

// The next port to try for an auto address: past 65535 it starts again at
// 1024, the first port a service needs no privilege for.
const nextPort = (port) => (port >= 65535 ? 1024 : port + 1)

// The admin block below binds this address.
const ADMIN = { host: '127.0.0.1', port: 19000 }

const WILDCARD_HOSTS = new Set(['0.0.0.0', '[::]'])

// A typed listen value as { host, port }: "6432" (every interface),
// "host:6432" or "[::1]:6432". null when it is none of those.
function parseListen(value) {
  const s = String(value ?? '').trim()
  const m = /^\d+$/.test(s) ? ['', '0.0.0.0', s] : /^(\[[^\]]+\]|[^\s:[\]]+):(\d+)$/.exec(s)
  const port = m ? Number(m[2]) : NaN
  if (!(port > 0 && port <= 65535)) return null
  const host = m[1] === 'localhost' ? '127.0.0.1' : m[1]
  return { host, port, address: `${m[1]}:${port}` }
}

// Two binds clash on one port when they name the same host or one of them
// takes every interface.
const overlaps = (a, b) =>
  a.port === b.port && (a.host === b.host || WILDCARD_HOSTS.has(a.host) || WILDCARD_HOSTS.has(b.host))

// A value the reader typed goes in double quotes, which YAML reads as a JSON
// string, unless it is plainly a host:port or a URL. A leading "[" (an IPv6
// address) starts a YAML list, so brackets are always quoted.
const yamlValue = (s) => (/^[A-Za-z0-9._\-:/<>]+$/.test(s) ? s : JSON.stringify(s))

/**
 * The listeners for `rows` ([{ protocol, upstream, listen }]). Names follow
 * the protocol (postgres, postgres-2). A typed listen address is kept as it
 * is. An empty one binds 0.0.0.0, because on a server the clients are on
 * other hosts, on a port no other listener takes.
 *
 * Each listener also carries `auto`, the address an empty field gets,
 * `error`, the text for a typed address the daemon would refuse, and
 * `incomplete` while its upstream is empty.
 */
export function starterListeners(rows) {
  const typed = rows.map((r) => (String(r.listen ?? '').trim() ? parseListen(r.listen) : undefined))
  const used = new Set([ADMIN.port, ...typed.filter(Boolean).map((t) => t.port)])
  const names = new Map()
  return rows.map(({ protocol, upstream, listen }, i) => {
    const n = (names.get(protocol) ?? 0) + 1
    names.set(protocol, n)
    const up = String(upstream ?? '').trim()
    let port = relayPort(portOf(up) ?? DEFAULT_PORTS[protocol] ?? 5432)
    for (let tries = 0; used.has(port) && tries < 65535; tries += 1) port = nextPort(port)
    const auto = `0.0.0.0:${port}`
    const t = typed[i]
    if (t === undefined) used.add(port)
    const clash = t ? typed.findIndex((o, k) => k !== i && o && overlaps(o, t)) : -1
    let error = null
    if (t === null) error = 'type host:port, or a port from 1 to 65535'
    else if (t && overlaps(t, ADMIN)) error = `port ${ADMIN.port} on 127.0.0.1 is for health checks`
    else if (clash >= 0) error = `listener ${clash + 1} also uses port ${t.port}`
    return {
      name: n === 1 ? protocol : `${protocol}-${n}`,
      protocol,
      listen: t ? t.address : String(listen ?? '').trim() || auto,
      upstream: up || `<your-${protocol}-host>:${DEFAULT_PORTS[protocol] ?? 5432}`,
      auto,
      error,
      incomplete: !up,
    }
  })
}

export function starterConfig(controlPlaneUrl, rows) {
  const listeners = starterListeners(rows)
    .map(
      (l) => `  - name: ${l.name}
    protocol: ${l.protocol}
    listen: ${yamlValue(l.listen)}
    upstream: ${yamlValue(l.upstream)}`,
    )
    .join('\n')
  return `control_plane_url: ${yamlValue(controlPlaneUrl)}
admin:
  listen: ${ADMIN.host}:${ADMIN.port}    # health checks: /healthz, /readyz
listeners:
${listeners}`
}
