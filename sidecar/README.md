# Hoop sidecar

Run `hoop start sidecar` next to a database or API. Each listener (also called a lane) accepts one protocol. The sidecar checks requests, masks responses in process with [alcatraz](https://github.com/hoophq/alcatraz) and records decisions. It needs no gateway, agent or external masking service.

[Operator guide](https://hoop.dev/docs/core-concepts/sidecar) · [Configuration](#configuration) · [Protocols](#protocols) · [Limits](#limits) · [Development](#development)

## Run

[Install the CLI](../README.md#install) and save the [Postgres example](../README.md#configure) as `config.yaml`. Set `upstream` to your database, then run:

```sh
hoop start sidecar --config config.yaml --validate
hoop start sidecar --config config.yaml
```

On the free plan, an admin approves the first login in the browser. Validation does not log in. For unattended starts, use a [token](https://hoop.dev/docs/control-plane/connect-sidecar) or [service account](https://hoop.dev/docs/setup/configuration/hoop-sidecar/service-accounts). For standalone use, see [licensing](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file#licensing).

Point the client at `127.0.0.1:15432` instead of the database. The example uses plaintext on loopback. For a complete local demo with Docker, `curl`, `openssl` and Python 3, run from the repository root:

```sh
cd deploy/docker-compose/envoy-stack
./run.sh
./demo.sh
```

The [demo](../deploy/docker-compose/envoy-stack) uses port 5433 on the host for Postgres and 8443 for HTTPS. The Postgres client uses `PGSSLMODE=disable` on this demo lane only. The sidecar encrypts the upstream connection.

## Configuration

- [Listener settings, validation and reload](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file)
- [Edit the config file from the terminal dashboard](https://hoop.dev/docs/install/cli#edit-the-config-while-it-runs)
- [Guardrails and OPA](https://hoop.dev/docs/setup/configuration/hoop-sidecar/policy-rules), [data masking](https://hoop.dev/docs/features/data-masking) and [risk analysis and approvals](https://hoop.dev/docs/setup/configuration/hoop-sidecar/risk-analysis)
- [Fleet management](https://hoop.dev/docs/control-plane/connect-sidecar) and [approval status for agents](https://hoop.dev/docs/setup/configuration/hoop-sidecar/agent-approvals)

## Protocols

- **Databases:** [Postgres](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/postgres), [MySQL](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/mysql), [MSSQL](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/mssql), [Oracle](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/oracle), [MongoDB](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/mongodb), [ClickHouse](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/clickhouse).
- **APIs:** [HTTP](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/http), [Kubernetes](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/kubernetes), [Databricks](https://hoop.dev/docs/integrations/databricks), [gRPC](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/grpc), [Spanner](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/spanner), [BigQuery](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/bigquery).
- **Sessions:** [SSH](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/ssh), [MCP](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/mcp), [Citrix ICA](#ica).
- **Custom protocols:** [WASM plug-ins](https://hoop.dev/docs/setup/configuration/hoop-sidecar/plugins/overview).

## Upstream TLS

Backend TLS and client TLS are separate settings. Configure [TLS to the backend](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file#upstream-tls) on its own. Terminate client TLS on a supported listener or at a proxy in front of it. End-to-end TLS through the sidecar prevents inspection.

<a id="ica-the-lane-that-embeds-an-engine"></a>

## ICA

Follow the [Citrix ICA guide](https://hoop.dev/docs/setup/configuration/hoop-sidecar/protocols/ica) to install the Linux assets, configure a VDA and verify screen masking. See the [example configurations](../deploy/ica-sidecar/examples).

## Health and admin listeners

Check for HTTP 200 on `/readyz` before sending traffic. Keep `admin.api_listen` private: [the admin API](https://hoop.dev/docs/core-concepts/sidecar#the-admin-api) is **unauthenticated**.

## Config edit page

`hoop start sidecar --config config.yaml --edit` serves a page on `127.0.0.1:9094` (`--edit-listen` moves it) that edits the config file, checks it on this host and reloads it on save. Open the link the log prints: its token changes at each start. The page speaks plain HTTP. Keep it on loopback and reach it through `kubectl port-forward` or an SSH tunnel. A run that connects to a control plane refuses `--edit`. See [Edit the config file in a page](https://hoop.dev/docs/install/cli#edit-the-config-file-in-a-page).

## OpenTelemetry

Configure [OTLP metrics, traces, events and alerts](https://hoop.dev/docs/setup/configuration/hoop-sidecar/telemetry). Keep the audit file: queue counters do not prove delivery.

### Caller trace context

```yaml
telemetry:
  traces:
    sample_ratio: 0.1               # 0 (default) is off, or caller-sampled only with caller_context; decided once per connection or RPC
    caller_context: false           # true: join the caller's W3C traceparent (http and grpc lanes)
```

**The caller's trace.** `traces.caller_context: true` joins the trace the
caller sends in a W3C `traceparent` header (and `tracestate`), on http and
grpc lanes (a spanner lane is a grpc lane):

- grpc and spanner: the `hoop.rpc` span is the caller span's child, and its
  statements and stages are under it.
- http: one connection can carry requests from many traces, so each
  request's `hoop.statement` span is the child of that request's caller
  span, with a span link to the connection's `hoop.session` span. The
  session span and the response statements stay in the trace the ratio
  sampled; with no session span, there is no link. SQL read from the
  request body (`http.sql`) joins the same trace as its request.

The caller's sampled flag then decides, not `sample_ratio`: a caller that
sends `sampled=1` is traced at any ratio, and one that sends `sampled=0`
gets no span. This is why the key is off by default. A missing or malformed
`traceparent`, or more than one `traceparent` header, is ignored, and the
ratio decides as before. A `tracestate` longer than 512 bytes is dropped.
With `sample_ratio: 0` the sidecar traces only calls the caller sampled: a
call with no `traceparent`, or an unsampled one, gets no span and is still
counted in the metrics. An audit log record under an unsampled caller
carries no trace id.

Turn the key on only when every http and grpc listener sits behind a proxy
or a mesh that removes or replaces a `traceparent` from outside. The sidecar
trusts the header:

- A caller that sends `sampled=1` makes the sidecar export its spans,
  whatever `sample_ratio` says.
- Spans of every listener share one export queue, so one listener's
  callers can crowd out the spans of the others.

The sidecar does not change the request: the upstream gets the caller's
`traceparent` as the caller sent it, so the upstream's span is a child of
the caller span, beside the sidecar's spans, in the same trace. The trace
context is not in the OPA input, the analyzer content or the audit record.
The sidecar's own calls (OPA, the analyzer's provider, the control plane)
carry its own span as `traceparent`, and never the caller's `tracestate`.
Database lanes have no header to read and mcp lanes ignore it.

## Usage analytics

Release builds can report [usage analytics](https://hoop.dev/docs/setup/configuration/hoop-sidecar/telemetry#usage-analytics) apart from OTLP. Set `HOOP_SIDECAR_ANALYTICS=off` to disable them.

## Limits

Restrict access to listeners and block direct access to the backend. A [credential pool](https://hoop.dev/docs/setup/configuration/hoop-sidecar/credential-injection) supplies upstream credentials but does not authenticate clients. See [inspection limits](https://hoop.dev/docs/setup/configuration/hoop-sidecar/components#known-limits) and [when to use the gateway](../README.md#use-the-gateway-when-the-sidecar-does-not-cover-it).

With session events on, a `grpc` or `spanner` call sends the control plane its first 8 messages each way and its first 8 masked events. The other messages go as one statement per direction, with the count in `session_events.omitted_messages`, and the other masked events as one event per entity set. Denied messages, spanner SQL and statements with an analyzer outcome (`risk_level`, `ai_status`, `review_id`) always go on their own. A full queue drops `session_start`, `session_end` and `violation` events last. `GET /stats` counts folded events under `session_events.summarized`. The audit file keeps every message.

## Development

Set up [Go and private modules](../DEV.md#sidecar). From `sidecar/`, run `go build -C cmd -o hoop-inspect .` to build the standalone binary. For a custom protocol, see the [WASM ABI](codec/wasm/abi/ABI.md) and [examples](codec/wasm/examples/README.md).

### Testing

Run `make test-sidecar` at the repository root for workspace modules. `go test ./...` in `sidecar/` covers only the root module. Use `make test-sidecar-plugins` for guest SDKs and `make test-sidecar-e2e` for Docker integration tests. For SQL changes, run [lexer conformance tests](lexer/conformance/README.md).
