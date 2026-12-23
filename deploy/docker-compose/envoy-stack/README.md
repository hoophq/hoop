# Envoy + OPA + hoop-inspect

A local replica of the common enterprise topology: **Envoy owns TLS and the
network path, OPA owns policy, hoop stitches in behind them.** hoop-inspect is
an ordinary upstream that the client never sees, so there is no UDS, no PROXY
protocol and no MITM trust argument.

```
client ──TLS──> envoy ──ext_authz(gRPC)──> opa      tier 1: fat gate
                  │                                 "can alice reach httpbin?"
                  ▼
                hoop-inspect  :18080 http           tier 2: deep inspection
                              :15432 postgres       "is this DELETE allowed?"
                  │
                  ▼
                httpbin | appdb
```

There is no hoop gateway and no hoop agent in this stack. The sidecar is the
whole tier-2 story: the [`sidecar`](../../../sidecar) library running
as a process, parsing the wire protocol, enforcing policy per statement,
writing an audit trail and masking responses.

Two lanes, decreasing Envoy visibility:

| Lane | Envoy port | Envoy sees | OPA consulted |
|---|---|---|---|
| HTTPS → httpbin | 8443 | method, path, headers | yes, `ext_authz` |
| postgres → appdb | 5433 | a byte count | no (no pgwire parser) |

## Run it

```bash
./run.sh              # brings the whole stack up
./demo.sh             # walks every lane and prints the audit trail
./run.sh --rebuild    # rebuild hoop-inspect and its image, then up
./run.sh down         # tear down, including volumes
```

Needs `docker`, `curl`, `openssl`, `python3` and Go. `run.sh` builds
`hoop-inspect` on the host, because its codecs live in the private
`github.com/hoophq/libhoop` and `libhoop-ica` modules: your Go needs access
to both. When `go env GOPRIVATE` is empty, `run.sh` sets it to the two
modules. The image,
`sidecar/Dockerfile.prebuilt`, only copies the binary, so the Docker build
fetches no module and holds no credential. Go must be 1.26.12 or newer, the
version every module in `sidecar/` declares; `GOTOOLCHAIN=auto`, the default,
fetches it.

Ports: `8443` HTTPS, `5433` postgres, `19000` sidecar admin (`/healthz`,
`/readyz`), `19002` sidecar read API (`/stats`, `/config`, `/api/*`), `9901`
Envoy admin, `3000` Grafana, `9090` Prometheus, `9093` Alertmanager. Inside
the compose network the postgres listener is `envoy:5432`; 5433 is only the
host-side publication, because a laptop usually has something on 5432
already.

Envoy reaches the sidecar over TCP here, which keeps the topology to one
claim: hoop-inspect is an ordinary upstream. To close the last port and have
Envoy reach it over a unix socket instead, add the overlay in
[`uds/`](uds/README.md): same lanes, same policy, no data port open at all.

[`grpc/`](grpc/README.md) adds a third protocol four ways: a gRPC lane
behind a new Envoy `:8444` listener (TLS, ALPN h2, the same OPA fat gate),
the same lane published directly on `:18443` as the without-Envoy h2c
path, a self-contained standalone compose where the lane terminates
the client's TLS itself and the demo asserts the masking, and a discover
compose whose lanes fetch the schema over gRPC server reflection
(`grpc.discover`) with no descriptor set mounted. It ships a dummy
`demo.v1.Ledger` upstream hand-rolled over stdlib h2c — no gRPC library,
so the protocol intelligence demonstrably stays in the sidecar — and a
`grpcurl` client service, so the host needs nothing installed. The lane
adds no rules: it inherits the process's one guardrail and one mask rule,
refusing a taxpayer id inside a protobuf field and redacting an email out
of a response by re-encoding the frame.

[`spanner/`](spanner/README.md) adds a fourth: the Cloud Spanner emulator
behind a `protocol: spanner` lane, on a new Envoy `:8445` listener (TLS,
ALPN h2, the same OPA fat gate) and directly on `:29010` as the
without-Envoy h2c path. The lane extracts the GoogleSQL out of ExecuteSql
payloads, so the process's one guardrail refuses a taxpayer id inside SQL
a Google SDK sends in a protobuf field. The emulator serves no reflection;
a `buf` init service builds the descriptor set from the googleapis tree.
The full Envoy-free spanner stack lives in
[`../gcloud-stack`](../gcloud-stack/README.md).

Two more overlays add an MSSQL lane, and what separates them is who terminates
the client's TLS. [`mssql/`](mssql/README.md) runs SQL Server 2022 over TDS
8.0, an ordinary TLS-on-connect handshake Envoy terminates with no TDS
awareness, and adds a Kerberos client and an AD domain controller.
[`mssql2019/`](mssql2019/README.md) runs TDS 7.4, where the client wraps its
handshake inside `0x12` PRELOGIN packets that Envoy cannot speak, so the relay
takes the connection directly and reads through an encrypted login.

[`mysql/`](mysql/README.md) adds a `mysql:8` lane behind a `protocol: mysql`
listener on Envoy `:3306` (host `:3307`), with no rules of its own: the
process's one guardrail and one mask rule reach a third protocol. No TLS on
either hop, because MySQL negotiates it in-band after the server's greeting,
which neither `tcp_proxy` nor the relay terminates; the codec refuses a
client that asks to upgrade, and the demo shows the refusal.
[`../mysql-stack`](../mysql-stack/README.md) is the same lane as a
standalone stack, without OPA and the other two protocols.

[`oracle/`](oracle/README.md) adds an Oracle Database Free lane behind a
`protocol: oracle` listener on Envoy `:1521` (host `:1522`), again with no
rules of its own. SQL*Plus (an OCI client) and python-oracledb in thin mode
both reach it; the demo checks masking, a native `ORA-01031` denial, and a
new session after it, and exits non-zero if any check fails. Plaintext TNS on
both legs: the codec does not inspect TCPS or native encryption.

[`redis/`](redis/README.md) adds `redis:7.4` and `valkey/valkey:8`, each
behind a `protocol: redis` listener, on Envoy `:6379` (host `:6390`) and
`:6380` (host `:6391`), again with no rules of their own: one codec reads
both servers. Envoy uses `tcp_proxy`, not `redis_proxy`, so each client keeps
its own upstream connection. The client leg is plaintext; the relay verifies
TLS to `redis` and reaches `valkey` in plaintext. The demo checks masking in
RESP2 and RESP3, a `-NOPERM` denial, a transaction and a refused `MONITOR`,
and exits non-zero if any check fails.

[`clickhouse/`](clickhouse/README.md) puts one `clickhouse-server` behind
four lanes, one per protocol it exposes: native on Envoy `:9000`
(`protocol: clickhouse`), its MySQL emulation on `:9004` (`protocol:
mysql`), its PostgreSQL emulation on `:9005` (`protocol: postgres`), and its
HTTP interface on `:8446` (TLS, the same OPA fat gate, `protocol: http`).
All four inherit the process's guardrail and mask rule. The three database
lanes enforce both; the HTTP lane masks the result set, re-chunking what
ClickHouse streams, and enforces nothing on the SQL, because guardrails
read the request line and ClickHouse puts the SQL in the body. The overlay
also documents a `mysql` codec gap the MySQL 8 CLI exposes against any
server without `CLIENT_QUERY_ATTRIBUTES`.

[`kubernetes/`](kubernetes/README.md) puts a one-node k3s cluster behind a
`protocol: http` lane on Envoy `:8447` (TLS, the same OPA fat gate) and
shows what the relay does with requests that have no body: an
`http_header` guardrail reads kubectl's `Accept` header to let a Secret be
listed and refuse it being read, a `columns: [data]` mask rule redacts every
`data` value in the apiserver's chunked JSON responses by key path, and the
WebSocket `kubectl exec` opens is admitted by Envoy's `upgrade_configs` and
recorded as the GET, the 101 and one row per frame after it. kubectl cannot
add a header, so on that port OPA reads the identity off the bearer token
instead of `X-Hoop-User`.

[`gke/`](gke/README.md) is the same cluster reached the GKE way: kubectl keeps
a real Connect Gateway URL, Envoy intercepts it as a transparent MITM with a
"customer CA" and sends h2c to the sidecar, and `fake-google` stands in for
tokeninfo and Connect Gateway, so nothing touches Google. It shows
`google_identity`, `trust.ca_file`, plain `/api/v1/...` rules through the
gateway prefix, `kubectl exec` over the HTTP/1.1 route, and the `Via` loop
refusal when the MITM also catches the sidecar's own egress.

[`mcp/`](mcp/README.md) runs one MCP session through a `protocol: mcp` lane
in front of a test MCP server: `initialize`, `tools/list` without the tools
an `mcp_tool` rule hides, an allowed call, a call to a hidden tool and a call
over the `mcp_gateway` budget, then the audit rows. It runs without Envoy: the lane binds loopback only.

[`reload/`](reload/README.md) edits the sidecar's config while it runs: the
demo appends a fourth lane, which starts in place; adds a lane that cannot
bind, which the sidecar refuses as a whole document; and removes the fourth
lane, which stops, while a `psql` session on `appdb` stays open through all
of it. The sidecar re-reads the file on a ten-second stat or on `SIGHUP`,
with no restart.

[`credentials/`](credentials/README.md) swaps the login on the `appdb`
lane: the client sends any login user and no password, OPA picks a
credential from the lane's pool by the lane's `context`, and the sidecar
logs in upstream as a database role it reads from files. The audit trail
names the credential and the upstream user.

[`control-plane/`](control-plane/README.md) adds a control plane, its
Postgres and one sidecar it manages, seeded by `./control-plane/run.sh`.
Both push OTLP to the same collector. Stop the control plane and its
sidecar fleet raises an alert in Alertmanager within two minutes; revoke the
sidecar's token and the control plane raises one. See "Alerts" below.

**The running transport.** `/stats` reports the address each lane bound, so
you can read it off the process instead of the config:

```bash
curl -s localhost:19002/stats | python3 -m json.tool
```

| `addr` reads | Transport |
|---|---|
| `[::]:15432` | TCP, the default stack |
| `/run/hoop-inspect/pg.sock` | unix socket, the `uds/` overlay |

The startup log carries the same fact as an explicit field:
`docker compose logs hoop-inspect | grep listening` prints `"network":"tcp"`
or `"network":"unix"` per lane.

`run.sh` builds `sidecar/bin/hoop-inspect` from `../../../sidecar` and the
`hoop-inspect:local` image on first run, and reuses the image afterwards.
After a library change:

```bash
./run.sh --rebuild
```

The binary links
[alcatraz](https://github.com/hoophq/alcatraz) PII detection, so the
demo can deny a query that embeds a Brazilian CPF and redact email addresses
out of a response. The `pii` section of `sidecar/config.yaml` names which of
the 55 entity types are active, five here. Omitting the section activates all
55, and this file narrows on purpose: a mask rule naming `US_SSN` rewrites
ordinary numeric columns, because that recognizer fires on roughly a third of
random nine-digit business ids.

Sidecar knobs live in `sidecar/config.yaml`; validate a change without
starting anything:

```bash
cd ../../../sidecar/cmd && go run . -validate \
  -config ../../deploy/docker-compose/envoy-stack/sidecar/config.yaml
```

That one runs on the host too, with the same Go.

## The tiers

### Tier 1: Envoy + OPA (this is config)

`envoy/envoy.yaml` runs an `ext_authz` filter against OPA over gRPC.
`opa/authz.rego` answers reachability: which users may reach which service.
Nothing else: no statement, no response, no content.

```bash
curl -k https://localhost:8443/json -H 'X-Hoop-User: alice'   # 200
curl -k https://localhost:8443/json -H 'X-Hoop-User: bob' -i  # 403 from OPA
curl -k https://localhost:8443/json -i                           # 401, no identity
```

With `failure_mode_allow: false`, a dead OPA closes the gate.

OPA injects no upstream credential here. hoop-inspect authenticates nobody:
Envoy already did, and the sidecar's contract is that it runs behind something
owning identity. The one header the Rego does pass on is
`x-hoop-correlation-id`, so an audit row joins to an Envoy access log line.

### Tier 2a: postgres (hoop-inspect, not config)

Both statements below cross the *same* Envoy TCP listener on the same port:

```sql
SELECT name, email FROM customers;                    -- fine
DELETE FROM customers WHERE cpf = '111.444.777-35';   -- refused
```

Envoy cannot tell them apart. There is no pgwire parser in its filter chain, so
OPA is never invoked and never sees a statement. hoop-inspect parses the
protocol, records the statement text, and refuses the DELETE with a real
pgwire `ErrorResponse` carrying the operator's message; the developer reads
it in psql rather than watching a socket drop.

```bash
docker compose exec -T client env PGPASSWORD=apppass PGSSLMODE=disable \
  psql -h envoy -p 5432 -U appuser -d appdb \
       -c "DELETE FROM customers WHERE cpf = '111.444.777-35';"
```

The rule that refuses it is `no-cpf-in-query`, and it is the **only** guardrail
this stack runs: the sidecar build enforces one guardrail rule and one data
masking rule for the whole process, so that DELETE is denied for the taxpayer
id it carries rather than for being a DELETE. `no-destructive-sql`
(`operations: [drop, delete, truncate]`) is the rule that refuses any
destructive statement on its own, and `sidecar/config.yaml` carries it
commented out beside the appdb lane. Spend the budget there instead, by
restoring it and commenting out `no-cpf-in-query`, and a plain
`DELETE FROM customers WHERE id = 1` is refused too. As shipped, that plain
DELETE reaches the database.

The same lane rewrites the result set on the way back:

```
     name     |          email           |     ssn     |            iban
--------------+--------------------------+-------------+-----------------------------
 Ada Lovelace | [REDACTED:EMAIL_ADDRESS] | 123-45-6789 | GB82WEST12345698765432
 Grace Hopper | [REDACTED:EMAIL_ADDRESS] | 987-65-4321 | DE89370400440532013000
 Alan Turing  | [REDACTED:EMAIL_ADDRESS] | 555-12-3456 | FR1420041010050500013M02606
```

One column rewritten, because one rule. The limit that leaves this stack a
single guardrail leaves it a single mask rule, and `emails` holds it, so `ssn`
and `iban` come back in the clear. `sidecar/config.yaml` carries a rule for
each of them commented out under the `mask:` block, beside `cards` and `cpf`.

The codec rebuilds the frames around the new values rather than substituting
bytes. A pgwire `DataRow` length-prefixes every row and every column, so
rewriting bytes in place desynchronizes psql on the next message. That
reframing lives in the codec itself, in the private
`github.com/hoophq/libhoop/v2/codec/postgres`; `sidecar/codec/postgres`
registers it with the inspector.

A **column rule** is the other way to mask, and where the protocol names its
values it beats detection outright. `columns: [ssn]` masks by position, so it
does not care what the value looks like: it catches the seeded `123-45-6789`
and `987-65-4321`, which alcatraz refuses because it rejects sequential and
descending digit runs as test fixtures. No detector-based rule reaches those
two, at any budget. The appdb lane carries such a rule commented out in
`sidecar/config.yaml`, where it doubles as the worked example of a lane
override REPLACING the default `mask.rules` rather than extending them.

**Bytes the codec cannot decode go to OPA.** The `appdb-opa` lane
(`hoop-inspect:15433`, compose network only) fronts the same database with
OPA live. Client bytes the postgres codec cannot decode reach Rego as an
`unknown` statement with no text and the codec's error in
`input.metadata.parse_error`; rule `inspect` in `opa/authz.rego` refuses them
and the connection ends. `./demo.sh` sends a Query message whose length field
says 2, below pgwire's minimum of 4:

```
client reads: the relay could not decode this request; refusing it
DENY  postgres unknown   appuser      parse_error: libhoop/codec/postgres: malformed
```

A lane with no OPA and no guardrail naming `unknown` still forwards such
bytes, and the database's own parser answers.

### Tier 2b: the HTTP response

On the HTTP lane Envoy is capable on the request side, and pretending
otherwise loses a technical review. `ext_authz` sees method, path, headers and
a bounded body slice. It structurally cannot see a **response**: it decides
before the upstream is called.

`sidecar/config.yaml` carries two rules that make the difference concrete, and
**this build runs neither**: one guardrail rule for the whole process, and
`no-cpf-in-query` in the defaults holds it. Both sit commented out beside the
httpbin lane, and `./demo.sh` sends a request for each, printing the status it
actually got next to the rule that would have refused it:

- `no-internal-ids` denies `/anything/users/*/orders/*` with one rule for
  every id, because the codec normalizes the path to a stable resource rather
  than matching raw strings.
- `no-upstream-5xx` suppresses a 5xx on the way back. There is no ext_authz
  shape that does this, which makes it the one to restore first here.

What the lane does enforce is the default it inherits. `no-cpf-in-query` scans
the request line, so a taxpayer id in a path or a query string is refused with
a 403 before httpbin is called:

```bash
curl -k 'https://localhost:8443/anything/customers?cpf=111.444.777-35' \
  -H 'X-Hoop-User: alice'
# do not put a taxpayer id in a query; it lands in the database's own logs
```

That is the same rule, and the same message, that refuses the pgwire DELETE in
tier 2a: a top-level default hands both lanes its wording along with its
verdict. Per-lane wording costs a second rule.

Masking runs here too, by the simpler mechanism, and it spends no guardrail
budget: `./demo.sh` posts a body with an email, an SSN, a card, a CPF and an
IBAN, and reads back one value rewritten. The email returns as
`[REDACTED:EMAIL_ADDRESS]` with `Content-Length` corrected to match. The other
four return exactly as posted, each printed beside the commented rule that
would have rewritten it.

### Check the recorded evidence

The audit trail is JSONL on stdout plus a queryable store on the read API
listener (`admin.api_listen`, port 19002):

```bash
curl -s localhost:19002/api/sessions | python3 -m json.tool
curl -s localhost:19002/stats        | python3 -m json.tool
docker compose logs hoop-inspect | ./sidecar/read-audit.py
```

`read-audit.py` also asserts the trail contains no value that masking removed;
recording a masked value in the clear has un-masked it.

### Watch the metrics

The sidecar pushes OTLP to the `otel-collector` service (`telemetry:` block
in `sidecar/config.yaml`); the collector pushes the metrics on to
Prometheus's OTLP receiver, and Grafana renders them. Nothing scrapes:
`telemetry/prometheus.yml` has no `scrape_configs`, and Prometheus's
**Status > Target health** page is empty. Prometheus turns every resource
attribute into a label (`otlp:` in the same file), so `service_instance_id`
and `deployment_environment` are on every series. Open
<http://localhost:3000> (no login) and the
**hoop sidecar** dashboard: statements per lane and verdict, denials by
source, p99 per stage (`policy`, `analyzer`, `review`, `upstream`), the
share of each statement's time the sidecar itself costs, masked values,
audit write failures. Run `./demo.sh` and watch it move; the `lane`
selector splits `appdb` from `httpbin`.

Raw series are at <http://localhost:9090> under `hoop_sidecar_*`, for
example:

```
sum by (hoop_lane, hoop_verdict) (rate(hoop_sidecar_statements_total[1m]))
histogram_quantile(0.99, sum by (le, hoop_stage, service_version) (rate(hoop_sidecar_statement_duration_seconds_bucket[1m])))
```

Traces (one per connection, a span per statement and per stage) and the
audit events as log records reach the collector too, but this stack keeps
no trace or log store, so they only show in its log:

```bash
docker compose logs otel-collector | grep -E 'Traces|Logs|Metrics'
```

Point `telemetry/otelcol.yaml`'s traces and logs pipelines at a Tempo or
Loki exporter to keep them. See the [telemetry reference](https://hoop.dev/docs/setup/configuration/hoop-sidecar/telemetry) for series, attributes and latency stages.

### Alerts

Prometheus evaluates `telemetry/alerts.yml` on what was pushed and sends
what fires to Alertmanager, <http://localhost:9093>. Every rule reads a
metric; no rule reads a log. The stack sends no notification: add a
receiver to `telemetry/alertmanager.yml` for Slack or a webhook.

| Alert | Fires when | Series |
|---|---|---|
| `HoopSidecarsCannotReachControlPlane` | a sidecar counted a failed heartbeat in the last 2 minutes | `hoop_sidecar_control_plane_handshakes_total{hoop_outcome!="ok"}` |
| `HoopControlPlaneHandshakesFailing` | the control plane answered a handshake with a 5xx or refused a token, in the last 5 minutes | `hoop_gateway_sidecar_handshakes_total{hoop_outcome=~"error\|rejected"}` |
| `HoopSessionEventsShed` | the control plane refused session event batches with 503, in the last 5 minutes | `hoop_gateway_session_events_batches_total{hoop_outcome="shed"}` |

The first two need a control plane: the
[`control-plane/`](control-plane/README.md) overlay.

Each rule reads `(increase(X[W]) > 0) or ((X > 0) unless X offset W)` per
series. `increase()` counts across a reset: a sidecar keeps its
`service_instance_id` when it restarts, so its counter starts again at 1 on
the same labels. The second half catches a new series: the first sample of
an OpenTelemetry counter is already 1, and `increase()` sees no growth in
one sample. The rules cannot see this: a restart whose first failure has the
value the old process last exported (1 after 1) reads as an unchanged
counter, so the alert waits for the next failure; a collection gap longer
than the window can also hide a reset. After a Prometheus restart or a gap
in collection longer than the window, a counter above zero fires once more,
with no new failure. Test the rules without a stack:

```bash
docker run --rm -v "$PWD/telemetry:/t:ro" --entrypoint promtool \
  prom/prometheus:v3.6.0 test rules /t/alerts.test.yml
```

## Tier 2c: producers report, OPA decides (off in this stack)

Tiers 2a and 2b deny locally. This one splits a decision in half: a
**producer** works out WHAT is in a statement, and Rego decides what that
means. hoop-inspect calls what a producer reports a **finding**, and
`action: defer` on a rule is how you say "report it, do not deny it".

Two producers sit commented out in `sidecar/config.yaml`:

- **`pii`**: a `type: pii` rule carrying `action: defer`. No credential, no
  per-statement cost: the detector in the `pii:` section is already running
  for masking. Uncomment the rule and the `opa:` block together. `defer` on a
  lane with no `opa.url` denies on a match instead of reporting it, so the
  rule on its own turns this lane into a hard block on those four entity
  classes.
- **the analyzer**: a per-listener `analyzer:` block, beside `guardrails`,
  that sends a statement to a language model and reports the risk it comes
  back with. Needs a credential and spends money per statement, so it also
  needs the top-level `analyzer:` section that holds the provider. (The old
  spelling, a `type: ai_analysis` rule under `guardrails.rules`, still loads
  but prints a deprecation and fails under `-strict`.)

Either way nothing else in the stack changes: the Rego is already loaded and
the OPA container is already running.

The appdb lane demonstrates where the **determination** lives. `high: block`
would put it in this YAML, a second place decisions live that nobody reviews.
`defer` puts it in `opa/authz.rego`, beside the ext_authz rules the same team
already owns:

```yaml
analyzer:                              # the provider, plus defaults every lane inherits
  provider: vertex                     # vertex | anthropic | openai
  model: claude-sonnet-4-5@20250929
  extra: {project: my-gcp-project, region: global}
  # credentials_file omitted -> Application Default Credentials
  send: redacted                       # the pii detector above withholds values
  cache: {size: 4096, ttl_sec: 900}

listeners:
  - name: appdb
    opa:                               # its own section, beside guardrails
      url: http://opa:8181/v1/data/envoy/authz/inspect
      fail_open: false
      gate: true                       # ask Rego what is worth a model call
    guardrails:
      rules:
        - name: sensitive-columns
          type: pii
          action: defer                # report the classes, do not deny
          entities: [US_SSN, CREDIT_CARD, IBAN_CODE, EMAIL_ADDRESS]
    analyzer:                          # this lane's analyzer, beside guardrails
      high: defer                      # the analyzer classifies; Rego decides
      medium: defer
      low: defer
```

BR_CPF is missing from that entity list because `no-cpf-in-query` in the
defaults already denies it outright, for free, before OPA is consulted.
Taking the `pii` rule on its own means dropping `gate: true`, because a gate
with no analyzer is a round trip that buys nothing and is refused at startup.

The lane then consults OPA twice, at the same URL, with `input.phase` saying
which call it is. The **gate** phase runs before the producers and answers
`request: {"ai_analysis": true}` or `false`, so the cost control is a Rego
rule rather than a `trigger:` list. That is why the analyzer block above has
no trigger at all. The **decide** phase runs after, carrying what each producer
established in `input.findings`, keyed by source:

```json
{"findings": {
  "pii": {"rule": "sensitive-columns", "status": "ok",
          "values": {"entities": ["US_SSN"], "rules": ["sensitive-columns"]}},
  "ai_analysis": {"rule": "appdb", "status": "ok",
                  "values": {"risk_level": "high"}}
}}
```

Read `opa/authz.rego` from the `inspect` rules down. It blocks a high risk
level, blocks a protected entity class the free rules let through, and fails
CLOSED when the ai finding's `status` is not `ok` or `cached`. That last rule
is the one worth copying: an absent `risk_level` means nothing triggered, the
budget was spent, `send: refuse` stopped the transmission, or the provider
failed, and a policy keying only on the level allows all four. A producer that
ran and could NOT answer still appears in `findings` carrying its status,
which is what makes that case expressible.

No finding carries statement content. `pii` reports entity classes and never
the values behind them, a matched pattern's text is never reported, and model
prose never travels, because OPA's decision log copies everything sent to it.

Three things keep the model affordable. The **gate** excludes everything
outside `inspect_sensitive`, so an ORM's traffic against other tables costs
nothing. The **cache** keys on the statement shape, so `WHERE id = 1` and
`WHERE id = 2` are one verdict. The analyzer runs after the free local
rules, so anything they already refused never reaches a model.

On the httpbin lane, `capture_body: true` in the `http:` block is what puts
a POST's payload in front of the model. A request with no body is still
classified from its request line and the headers the lane allowlists; a
`GET` is judged by its path, which on a REST API is the operation.

What the model receives is the request as sent, then the resource policy
matched on, then the body. For `POST /anything/12345?export=all` the text is:

```
POST /anything/12345?export=all
Resource: /anything/*
Content-Type: application/json

{"note": "close the account"}
```

The raw path and query are there because the model is judging intent, and
the literal id and `?export=all` are part of it; the resource form exists to
fold them away for policy. The **cache** keys on the resource, the query
string and the body, so `/anything/12345?export=all` and
`/anything/67890?export=all` with the same body are one verdict, while
`?export=none` is another call: a query value changes what the request does. No header other than
`Content-Type` ever reaches the model, whatever `http.headers` allowlists.

Verdicts land in the audit trail as `metadata.risk_level` and roll up per
session. `metadata.ai_status` rides beside it and says what the analyzer did,
which is the key to read when a level is missing. That is the analyzer's own
audit vocabulary and it keeps the specific word (`budget_exhausted`,
`rate_limited`, `refused`); the finding it publishes to Rego reports the generic `unavailable`
with the word in `reason`. A model refusal is `model_refused`: it counts as
high, and `authz.rego` denies it under the rule `ai-model-refused`:

```bash
curl -s localhost:19002/api/stats | python3 -m json.tool   # by_risk
curl -s localhost:19002/config    | python3 -m json.tool   # each lane's resolved analyzer
```

This evaluator **fails open** by default on provider outages. OPA and local
rules still fail closed. See [risk analysis](https://hoop.dev/docs/setup/configuration/hoop-sidecar/risk-analysis).

## Identity

The httpbin lane sets `identity_header: X-Hoop-User`
(`sidecar/config.yaml`). Envoy forwards the header OPA admitted, and the
lane reads it on every request, so each http session is filed under its
caller and a request naming a different user on the same pooled connection
opens its own session. The postgres lane names the `user` from the
StartupMessage instead.

A request with no header, or a blank one, names nobody and runs as the
connection: anonymous here, the mTLS subject on a lane that verified one.
It is served, not refused; a policy that needs a named caller denies
`input.context.principal == "anonymous"` itself. `./demo.sh` shows that by
sending one request from the client container straight to
`hoop-inspect:18080`, past Envoy. The header is trusted exactly as far as
the network is, which is why that port is reachable on the compose network
and never published on the host.

`X-Hoop-User` stands in for a verified JWT subject; see Known gaps.

## Known gaps

- **Masking needs a codec that can carry it.** `gate.MaskSupported` asks the
  codec rather than listing protocols. HTTP declares its length in a header
  the gate corrects; postgres rebuilds its length-prefixed row frames around
  the new values. A codec offering neither gets its `mask` section refused at
  startup rather than accepted and silently never fired.
- **Three codecs ship: postgres, http and mssql.** MySQL and MongoDB were
  removed to keep the surface to what is exercised end to end. This base stack
  runs the first two; the overlays in [`mssql/`](mssql/README.md) and
  [`mssql2019/`](mssql2019/README.md) run the third. Adding one is a new
  `codec/<name>` package and nothing else.
- **`psql` must disable SSL** (`PGSSLMODE=disable`) on the CLIENT leg. Nothing
  terminates TLS between psql and the sidecar: Envoy passes that TCP stream
  through untouched. In production Envoy would terminate on that listener too.
  The SIDECAR-to-`appdb` leg is a separate hop and it IS encrypted (TLSv1.3,
  verified against the cert `./run.sh` mints). Check it from a client session:
  `SELECT ssl, version FROM pg_stat_ssl WHERE pid = pg_backend_pid();`
  Masking and policy are unaffected, because the sidecar is the TLS client on
  that hop and decrypts what it reads.
- **OPA runs under `linux/amd64`.** `openpolicyagent/opa:*-envoy` publishes no
  arm64 image. Fine under emulation; drop the `platform:` line on amd64.
- **Identity is a header.** `X-Hoop-User` stands in for a verified JWT
  subject. Real deployments read
  `input.attributes.metadataContext.filterMetadata` populated by Envoy's
  `jwt_authn` filter (same Rego shape, no compose-level IdP).
- **No SSH lane.** hoop's gateway terminates SSH and records both directions;
  sidecar has no SSH codec, so that lane is not in this stack. The point
  stands: Envoy ships **no SSH filter at any fidelity**, so every service
  reached over SSH is unpoliced by the Envoy+OPA layer.

## The claims this stack backs

1. hoop deploys behind Envoy as a plain upstream, with **zero Envoy
   extensions**: no ext_proc, no WASM, no custom filter. Compose config and
   one YAML file.
2. Policy reachability stays in OPA. hoop does not ask to own tier 1.
3. The tier-2 gap is real and structural. On postgres, Envoy forwards bytes it
   cannot parse. On HTTP, `ext_authz` is request-side by construction, so the
   response (the place data leaves the building) is unreachable to it.
   hoop-inspect reads both, denies on content, masks in both directions, and
   records the statement either way.
