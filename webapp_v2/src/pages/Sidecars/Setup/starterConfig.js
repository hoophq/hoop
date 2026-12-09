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
// focus and the typing of the others. An empty listen takes the auto address.
export const newListenerRow = (protocol = 'postgres') => ({ id: nextId++, protocol, upstream: '', listen: '' })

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

// The admin block below binds this port.
const ADMIN_PORT = 19000

// A port alone binds every interface: "6432" is 0.0.0.0:6432.
const typedListen = (listen) => {
  const s = String(listen ?? '').trim()
  return /^\d+$/.test(s) ? `0.0.0.0:${s}` : s
}

// A value the reader typed goes in double quotes, which YAML reads as a JSON
// string, unless it is plainly a host:port or a URL.
const yamlValue = (s) => (/^[A-Za-z0-9._\-:/[\]<>]+$/.test(s) ? s : JSON.stringify(s))

/**
 * The listeners for `rows` ([{ protocol, upstream, listen }]). Names follow
 * the protocol (postgres, postgres-2). A typed listen address is kept as it
 * is. An empty one binds 0.0.0.0, because on a server the clients are on
 * other hosts, on a port no other listener takes.
 *
 * Each listener also carries `auto`, the address an empty field gets, and
 * `portTaken` when its typed port is used twice (the daemon refuses that).
 */
export function starterListeners(rows) {
  const typedPorts = rows.map((r) => portOf(typedListen(r.listen)))
  const used = new Set([ADMIN_PORT, ...typedPorts.filter(Boolean)])
  const names = new Map()
  return rows.map(({ protocol, upstream, listen }, i) => {
    const n = (names.get(protocol) ?? 0) + 1
    names.set(protocol, n)
    const up = String(upstream ?? '').trim()
    let port = relayPort(portOf(up) ?? DEFAULT_PORTS[protocol] ?? 5432)
    while (used.has(port)) port += 1
    const auto = `0.0.0.0:${port}`
    const typed = typedListen(listen)
    if (!typed) used.add(port)
    const p = typedPorts[i]
    return {
      name: n === 1 ? protocol : `${protocol}-${n}`,
      protocol,
      listen: typed || auto,
      upstream: up || `<your-${protocol}-host>:${DEFAULT_PORTS[protocol] ?? 5432}`,
      auto,
      portTaken: !!p && (p === ADMIN_PORT || typedPorts.some((q, k) => k !== i && q === p)),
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
