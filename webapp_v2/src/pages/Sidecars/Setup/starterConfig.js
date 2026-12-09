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
 * The upstream ports are the CLI wizard's defaults
 * (client/cmd/sidecartui/wizard_editors.go defaultUpstream).
 */
const DEFAULT_PORTS = {
  postgres: 5432,
  mysql: 3306,
  mssql: 1433,
  oracle: 1521,
  mongodb: 27017,
  clickhouse: 8123,
  http: 8080,
  grpc: 50051,
}

export const STARTER_PROTOCOLS = PROTOCOLS.filter((p) => p.value in DEFAULT_PORTS).map((p) => ({
  value: p.value,
  label: p.label,
}))

let nextId = 1
// A row of the listener form. The id keys the row, so removing one keeps the
// focus and the typing of the others.
export const newListenerRow = (protocol = 'postgres') => ({ id: nextId++, protocol, upstream: '' })

export const upstreamPlaceholder = (protocol) => `db.internal:${DEFAULT_PORTS[protocol] ?? 5432}`

function portOf(upstream) {
  const m = /:(\d+)\/?$/.exec(upstream)
  const n = m ? Number(m[1]) : NaN
  return n > 0 && n <= 65535 ? n : null
}

// sidecar/config/yaml/render.go StarterListen: the upstream port plus 10000,
// so 5432 listens on 15432.
function relayPort(port) {
  const relay = port + 10000
  return relay > 65535 ? 15000 + (port % 1000) : relay
}

// A value the reader typed goes in double quotes, which YAML reads as a JSON
// string, unless it is plainly a host:port or a URL.
const yamlValue = (s) => (/^[A-Za-z0-9._\-:/[\]<>]+$/.test(s) ? s : JSON.stringify(s))

/**
 * The listeners for `rows` ([{ protocol, upstream }]). Names follow the
 * protocol (postgres, postgres-2). Listen addresses bind 0.0.0.0, because on a
 * server the clients are on other hosts, and never repeat a port.
 */
export function starterListeners(rows) {
  const names = new Map()
  const ports = new Set()
  return rows.map(({ protocol, upstream }) => {
    const n = (names.get(protocol) ?? 0) + 1
    names.set(protocol, n)
    const typed = String(upstream ?? '').trim()
    let port = relayPort(portOf(typed) ?? DEFAULT_PORTS[protocol] ?? 5432)
    while (ports.has(port)) port += 1
    ports.add(port)
    return {
      name: n === 1 ? protocol : `${protocol}-${n}`,
      protocol,
      listen: `0.0.0.0:${port}`,
      upstream: typed || `<your-${protocol}-host>:${DEFAULT_PORTS[protocol] ?? 5432}`,
    }
  })
}

export function starterConfig(controlPlaneUrl, rows) {
  const listeners = starterListeners(rows)
    .map(
      (l) => `  - name: ${l.name}
    protocol: ${l.protocol}
    listen: ${l.listen}
    upstream: ${yamlValue(l.upstream)}`,
    )
    .join('\n')
  return `control_plane_url: ${controlPlaneUrl}
admin:
  listen: 127.0.0.1:19000    # health checks: /healthz, /readyz
listeners:
${listeners}`
}
