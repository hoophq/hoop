# gRPC overlay: through Envoy, and without it

Adds a third protocol to the stack, twice over:

```
grpcurl ──TLS──> envoy:8444 ──ext_authz(OPA)──> hoop-inspect:18443 ──h2c──> ledger:9000
grpcurl ──h2c(host :18443)────────────────────> hoop-inspect:18443 ──h2c──> ledger:9000
```

One sidecar lane, two ways in. The first is the stack's usual topology:
Envoy owns TLS and identity, OPA answers reachability, hoop-inspect
inspects. The second is the same lane published on the host, which is the
**without-Envoy** deployment: an app dials the sidecar directly over
cleartext HTTP/2, the pattern for a sidecar container sharing a pod with
exactly one workload (ADR-0013's h2c mode). Same policy, same masking, same
audit trail; the lane cannot tell the two apart, and the demo makes that
the point.

## Run it

```bash
./run.sh                 # base stack: certs, sidecar image, compose up
docker compose -f docker-compose.yml -f grpc/docker-compose.grpc.yml up -d --wait
./grpc/demo-grpc.sh      # walks both paths and prints the audit trail
```

Nothing gRPC is needed on the host: the overlay carries a `grpcurl`
service, run on demand:

```bash
alias dcg='docker compose -f docker-compose.yml -f grpc/docker-compose.grpc.yml'

# through Envoy: TLS, OPA consulted, then inspected
dcg run --rm grpcurl -insecure -H 'x-hoop-user: alice' \
    -protoset /descriptors/ledger.pb \
    -d '{"id":"INV-1001"}' envoy:8444 demo.v1.Ledger/GetInvoice

# without Envoy: plaintext h2c, straight to the lane
dcg run --rm grpcurl -plaintext -H 'x-hoop-user: alice' \
    -protoset /descriptors/ledger.pb \
    -d '{"id":"INV-1001"}' hoop-inspect:18443 demo.v1.Ledger/GetInvoice
```

A host-installed `grpcurl` reaches the same two doors at
`localhost:8444` (`-insecure`) and `localhost:18443` (`-plaintext`).

## The dummy application

[`app/`](app) is `demo.v1.Ledger`: two unary RPCs over string fields
([`ledger.proto`](app/ledger.proto)), served by a **hand-rolled gRPC server
with no gRPC library** — stdlib `net/http` with h2c, the 5-byte message
framing and the `grpc-status` trailer written by hand
([`main.go`](app/main.go)). That keeps the image dependency-free and the
build offline, and it keeps the stack's claim honest: every gram of
protocol intelligence demonstrably lives in the sidecar, because the
upstream has none.

No reflection either, which is why every `grpcurl` call passes
`-protoset`. The image build compiles THREE descriptor sets — one `protoc`
run per `.proto`, the way separate teams ship separate artifacts — and the
`grpc-descriptors` init service publishes them all to a volume both
consumers mount:

- `ledger.pb` and `reports.pb` are what the lanes list under
  `grpc.descriptors`: two artifacts merged into one schema at startup.
- `internal.pb` ships to the **client only** — the lane deliberately never
  lists it, which is what makes the strict/lenient beats demonstrable.
- **hoop-inspect** reads the listed sets. A gRPC lane enforces
  method-level rules without one, but cannot capture, mask or PII-scan a
  payload (ADR-0013) — and both of this stack's live rules read payloads.
- **grpcurl** reads all three to encode requests against a server that
  cannot describe itself.

Edit a proto, `dcg build ledger`, `dcg up -d`, and both consumers see the
new schema.

## Multiple sets, strict and lenient

The two stacks run the same lane with one difference, and the demos drive
the same undescribed call (`/demo.internal.Maintenance/Purge`) into both:

| | overlay lane (default, lenient) | standalone lane (`strict: true`) |
|---|---|---|
| method in a listed set | inspected, masked, forwarded | same |
| method only in `internal.pb` | forwarded; each request message judged by field number under `@raw` (`grpc.rendering: raw`); the lane logs `grpc request messages judged by field number` once | refused **before the upstream is dialed**: `FAILED_PRECONDITION`, message naming the path |
| undecodable message | request judged under `@raw` and forwarded, logged once | ends the RPC with `INTERNAL` |
| request field outside the schema | shown to policy under `@unknown`, forwarded | ends the RPC with `INVALID_ARGUMENT`, naming the path |
| masking lane, either case | refused regardless — a redactor must not forward what it cannot decode | same |

Multi-set merge rules (`config-grpc.yaml` documents them inline): sets
merge at startup, byte-identical shared imports dedupe, and two DIVERGED
copies of one file — or two sets defining the same service — refuse to
load with an error naming both artifacts. `strict` requires descriptors;
strictness about payloads nothing can decode would refuse every RPC, and
`-validate` says so.

The volume stands in for a bucket. In production a `descriptors` entry
may be `gs://BUCKET/OBJECT[?generation=N]`: the sidecar fetches it at
startup and on reload with Application Default Credentials
(`roles/storage.objectViewer`), URLs and file paths merge together, and
`-validate` performs the fetch so a wrong object name fails there. A
bucket also carries a set a ConfigMap cannot (1 MiB cap). Details in
`sidecar/README.md`, Protocols.

## What the demo shows

| Beat | Path | What decides |
|---|---|---|
| alice reaches ledger, bob gets 403 | Envoy | OPA, on `:path` — method identity, tier 1 |
| `customer_email` returns `[REDACTED:EMAIL_ADDRESS]` | both | the process's one mask rule, inherited; the sidecar re-encodes the frame |
| a CPF inside a request field → `PermissionDenied` | both | the process's one guardrail, `no-cpf-in-query`, scanning the decoded message |
| `ExportAll` answers | both | nothing: `no-bulk-export` sits commented out, over the one-rule limit |
| direct `:18443` call works, as anyone | direct | nobody: identity is an unverified header off the proxy path |
| `reports.v1.Reports/Latest` masked | both | the merged second artifact: same rule, other team's schema |
| `Maintenance/Purge` answers via overlay, refused by standalone | both | lenient forwards + logs; `strict: true` refuses pre-dial |

The lane adds **no rules**. The free tier's one guardrail and one mask rule
are spent in the defaults, and the gRPC lane inherits both — the same
budget now covering a third protocol and second masking mechanism
(re-encoding, like postgres and HTTP re-framing).
`config-grpc.yaml` carries the lane's own would-be rules commented out:
`no-bulk-export` (`http_resource` matching the RPC path) and a
`grpc_status` outcome rule.

## Identity, and what the direct path costs

The lane sets `identity_header: x-hoop-user`, which is a **proxy-trust**
contract: safe when nothing but the authenticating proxy can reach the
listener. Publishing `:18443` on the host breaks that on purpose so the
without-Envoy path is demonstrable — the demo calls it as `mallory` to make
the cost concrete. A real standalone deployment either keeps the h2c hop
inside the pod, or gives the lane `downstream_tls` and client certificates
and drops the header.

`grpc-go` refuses cleartext without an explicit
`insecure.NewCredentials()`, and `grpcurl` needs `-plaintext`; a client
left on TLS defaults fails the direct dial. That is the protocol working
as designed — opt into plaintext, or terminate TLS at the lane.

## Standalone: the lane owns TLS (the second way without Envoy)

The overlay's direct `:18443` path is cleartext h2c, trusted because the
hop stays inside the pod. `docker-compose.standalone.yml` is the other
without-Envoy shape, and it is not an overlay — a complete stack of its
own where the lane terminates the client's TLS itself:

```
grpcurl ──TLS──> hoop-inspect:18443 ──h2c──> ledger:9000
```

```bash
# from this directory, with the envoy stack down (same host ports)
docker compose -f docker-compose.standalone.yml up -d --wait --build
./demo-standalone.sh
```

`config-standalone.yaml` gives the lane `downstream_tls` (a self-signed
pair minted once by the `lane-certs` init service) and drops
`identity_header` — there is no proxy to trust, so sessions record
`principal=anonymous`; client certificates are the standalone way to name
a caller. Policy and masking are the stack's same two rules, and the demo
ASSERTS the mask: it exits non-zero unless `customer_email` comes back as
`[REDACTED:EMAIL_ADDRESS]` and the clear value never reaches the client.
It also shows the flip side of TLS ownership: the `-plaintext` dial that
is the overlay's direct path fails here at the handshake, before gRPC
exists.

## Discovery: the lane fetches the schema from the upstream

Every other stack here mounts a descriptor set into the sidecar.
`docker-compose.discover.yml` mounts none: its lanes set `grpc.discover`
and read the schema from the upstream over gRPC server reflection when
they start. The ledger image serves reflection only when
`LEDGER_REFLECTION` names descriptor sets (`app/reflection.go`), so one
image plays both a service with reflection (`ledger-reflect`) and one
without (`ledger`).

```
grpcurl ──h2c──> hoop-inspect:18443..18446 ──h2c──> ledger-reflect:9000
                                               └──> ledger:9000 (no reflection)
```

```bash
# from this directory, with the envoy and standalone stacks down (same host ports)
docker compose -f docker-compose.discover.yml up -d --wait --build
./demo-discover.sh
```

| Lane | Port | Config | What the demo asserts |
|---|---|---|---|
| `billing` | 18443 | `discover` against `ledger-reflect` | `customer_email` masked; a CPF in a request field refused |
| `legacy` | 18444 | `discover` against `ledger`, default `fail_open: false` | `UNAVAILABLE` naming the missing reflection; ledger never called |
| `legacy-open` | 18445 | same, `fail_open: true`, `mask: {rules: []}` | forwarded, email in the clear, audit marked `grpc.schema: unavailable` |
| `pinned` | 18446 | `discover` with a wrong `sha256` | `UNAVAILABLE` naming both digests |

The demo also runs `-grpc-discover billing` inside the container, which
prints the digest to pin. grpcurl still mounts the descriptor sets: a
client needs the schema to encode a call; the sidecar does not.

## Files

| File | Role |
|---|---|
| `docker-compose.grpc.yml` | the overlay: ledger, descriptors volume, envoy + sidecar swaps, grpcurl |
| `config-grpc.yaml` | base lanes verbatim plus the `ledger` grpc lane (h2c) |
| `envoy-grpc.yaml` | base Envoy config plus the `:8444` gRPC listener and h2 cluster |
| `docker-compose.standalone.yml` | self-contained no-Envoy stack: the lane terminates TLS |
| `config-standalone.yaml` | one TLS lane, no identity header, same two rules |
| `docker-compose.discover.yml` | self-contained no-Envoy stack: lanes discover the schema over reflection |
| `config-discover.yaml` | four `discover` lanes: works, refuses, fails open, wrong pin |
| `app/` | three protos, hand-rolled server with opt-in reflection, image build (binary + one descriptor set per proto) |
| `demo-grpc.sh` | the overlay walk (through Envoy, and direct h2c) |
| `demo-standalone.sh` | the standalone walk; asserts the masking |
| `demo-discover.sh` | the discovery walk; asserts masking, refusals and the pin |

The OPA policy is shared with the base stack; `opa/authz.rego` keys the
service on the listener port (`:8443` → httpbin, `:8444` → ledger), so one
Rego file answers both.
