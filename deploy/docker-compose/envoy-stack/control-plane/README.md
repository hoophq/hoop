# A control plane, and alerts from what it and its fleet push

This overlay adds a control plane, its Postgres and one sidecar the control
plane manages to the base stack. Both push OTLP to the base stack's
collector, the collector pushes to Prometheus, and Prometheus sends the
alerts in `../telemetry/alerts.yml` to Alertmanager. Nothing scrapes an
endpoint, and no rule reads a log.

```
control plane ──OTLP──┐
managed sidecar ─OTLP─┼─> otel-collector ──OTLP──> prometheus ──> alertmanager
hoop-inspect ───OTLP──┘                                │
                                                       └──> grafana
```

```bash
./control-plane/run.sh            # build hoop, bring everything up, seed the control plane
./control-plane/run.sh stop-cp    # stop the control plane
./control-plane/run.sh start-cp   # start it again
./control-plane/run.sh revoke     # delete the managed sidecar: its token stops working
./control-plane/run.sh alerts     # the alerts Alertmanager holds
./control-plane/run.sh down       # tear down, including the binary, the token and the password
```

`run.sh` works from any directory. Needs Go, `docker`, `curl` and
`python3`.

## What run.sh does

1. Builds `hoop` for linux from this tree into `bin/`. The control plane and
   the managed sidecar both run it, mounted into `alpine`.
2. Runs `../run.sh` with this overlay in `COMPOSE_FILE`: the base stack,
   Postgres (`cp-db`, tmpfs) and the control plane. The control plane pushes
   its metrics with `HOOP_OTEL_EXPORTER_OTLP_ENDPOINT` (`control-plane.env`).
3. Seeds the control plane: registers `admin@example.com` with a random
   password, turns on `experimental.sidecar_session_events`, and creates the
   sidecar `envoy-stack-managed` with `sidecar-config.json`. That
   configuration has a `telemetry` block and one lane, `cp-httpbin`, in front
   of the base stack's httpbin. The token goes to `.state/sidecar.env`.
4. Starts the profile `managed`: the sidecar, and `traffic`, five requests a
   second through `cp-httpbin`.

The control plane is on <http://127.0.0.1:18009> (`CONTROL_PLANE_PORT`
moves it); the rest keeps the base stack's ports. The managed sidecar's
lane is reached over the compose network only.

The admin password is in `.state/admin-password` (mode 0600). The first run
makes it at random; the next runs read it, until `down` removes it. The
control plane allows requests from any origin, so a fixed password would
let any web page you open log in to it.

## The control plane stops

```bash
./control-plane/run.sh stop-cp
./control-plane/run.sh alerts
```

The control plane cannot report its own outage. Its sidecar can: it counts
each heartbeat by outcome, about once a minute, and goes on exporting.
`HoopSidecarsCannotReachControlPlane` fires on the first failed heartbeat.
That heartbeat is at most 72 s away (a minute, ±20% jitter) and can take
its 15 s timeout; add the 5 s export and one 15 s rule evaluation. A test
run saw the alert in Alertmanager 50 s after the stop. The
`cp-httpbin` lane keeps serving its last configuration: "Statements / s" on
the **hoop sidecar** dashboard stays flat. After `start-cp`, the alert
resolves two minutes after the last failed heartbeat.

## A token is revoked

```bash
./control-plane/run.sh revoke
```

The managed sidecar keeps its token and keeps serving. The control plane
refuses it on the next heartbeat and counts the handshake as `rejected`, and
`HoopControlPlaneHandshakesFailing` fires. The sidecar counts the same
heartbeat as `error`, so `HoopSidecarsCannotReachControlPlane` fires too.
`./control-plane/run.sh` again creates a new sidecar and restarts the
managed one with its token.

## Session events shed

`HoopSessionEventsShed` fires when the control plane refuses session event
batches with 503: it is behind on events, or a batch body takes more than 15
seconds to arrive. One sidecar at five requests a second does not cause it;
`../telemetry/alerts.test.yml` tests the rule instead.
