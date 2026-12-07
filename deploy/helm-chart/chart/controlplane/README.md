# hoopcontrolplane-chart

Deploys the **hoop control plane**: the gateway, for an install that runs
sidecars and no agents. `hoop start control-plane` starts the same binary as
`hoop start gateway`; the one difference is that `PLUGIN_AUDIT_PATH` defaults
to a temporary directory, because this chart mounts no session volume.
(ADR-0024, the control-plane mode, is superseded.)

With `securityContext.readOnlyRootFilesystem: true` that directory is not
writable. The gateway logs a warning, waits 10 seconds and starts; sessions
through an agent fail with an error that names the directory. To record them,
mount an `emptyDir` on `/tmp` (`extraVolumes` / `extraVolumeMounts`) or set
`PLUGIN_AUDIT_PATH` to a writable volume.

The process is the whole gateway: gRPC on `:8010`, the six transport plugins,
the proxies configured in `serverconfig`. The chart publishes only HTTP 8009,
which is all a sidecar fleet needs.

The per-org `experimental.agents` flag (`common/featureflag`) is off by default
and turned on by migration for every organization that has an agent of its own.
Today it gates the admin onboarding redirect in the web app and whether
`/api/healthz` dials the gRPC port. Admins flip it at Settings → Experimental.

Upgrading from a release that still had the mode needs no change to values:
the chart name, keys, Deployment selector and Service name are the same.

## Install

```sh
cat - > ./values.yaml <<'YAML'
config:
  POSTGRES_DB_URI: 'postgres://<user>:<pwd>@<db-host>:5432/<dbname>'
  API_URL: 'https://cp.yourdomain.tld'
  IDP_ISSUER: 'https://idp-issuer-url'
  IDP_CLIENT_ID: 'client-id'
  IDP_CLIENT_SECRET: 'client-secret'
YAML
```

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoopcontrolplane \
  https://releases.hoop.dev/release/$VERSION/hoopcontrolplane-chart-$VERSION.tgz \
  -f values.yaml
```

The image reference lives only in `values.yaml` (`image.repository`,
`image.tag`). A release installed when the defaults sat in the templates has no
image values, so `helm upgrade --reuse-values` refuses to render. Upgrade it
with `--reset-then-reuse-values`, or set `image.repository` and `image.tag`.

## Authentication

There is no `AUTH_METHOD`. Setting any of `IDP_ISSUER`, `IDP_CLIENT_ID`,
`IDP_CLIENT_SECRET` or `IDP_URI` selects OIDC; setting none leaves local auth.

To sign in with Entra ID without a client secret, set `idpFederatedToken.enabled`
and leave `IDP_CLIENT_SECRET` empty. The chart mounts a projected service
account token and sets `IDP_CLIENT_ASSERTION_FILE` to it. The app registration
needs a federated credential: issuer = the cluster OIDC issuer, subject =
`system:serviceaccount:<namespace>:<service account>`, audience =
`api://AzureADTokenExchange`. Steps in [the chart README](../../README.md#entra-id-without-a-client-secret).

SAML is not configurable by environment at all — `newSamlProvider` reads it
from the database and refuses otherwise, and once that row exists the database
supplies the method too. An `authconfig` row overrides all of the above at
runtime.

## Requirements

- **An external PostgreSQL.** `POSTGRES_DB_URI` is required and `pglite://` is
  refused: it is single-node and serves one connection at a time. The control
  plane runs database migrations and the organization bootstrap at boot.
- **Gateway API CRDs**, only if you set `gatewayApi.enabled`. Without them, set
  `service.type: LoadBalancer` instead.

## The image

The chart sets no `command` and no `args`, and **neither can be configured** —
both are refused at render. `hoophq/hoopcontrolplane` runs
`hoop start control-plane` from its own `CMD`, behind a `tini` `ENTRYPOINT`.
Overriding the entrypoint would drop tini, and the gateway installs no signal
handler of its own (`gateway/api/server.go` ends in gin's blocking
`route.Run()` with no `http.Server.Shutdown`), so it would then ignore
`SIGTERM` and every pod delete would wait out the kill timeout.

To run a different build, point `repository` and `tag` at an image whose `CMD`
already starts the gateway.

The image is the `hoop` binary on a stock rootfs, without `./Dockerfile`'s
agent tooling (tesseract, database clients). A sidecar-only install never
exercises the paths that need them.

Two flavours, same as `hoopsidecar-chart`:

| tag | rootfs |
|---|---|
| `<version>`, `latest` | Ubuntu 24.04 LTS + the binary, ca-certificates and tini |
| `<version>-distroless` | distroless static + the binary and a static tini |

The Ubuntu flavour carries no suffix and keeps a shell, so the tag you reach
for without thinking is the one you can debug. distroless is about two thirds
the size with no package manager and no shell; name it explicitly.

### The web UI is in the binary

`make embed-webapp` stages the webapp into the binary before `make build-go`,
so both flavours serve the UI with **no configuration and no webapp files on
disk** — which is also what makes a distroless flavour possible.

`STATIC_UI_PATH` is therefore **not rendered**, and setting it through
`extraSecret` breaks the UI: `resolveSource()` returns on a non-empty value
*without checking the path exists* and never falls through to the embed, so any
value serves API-only with a 404 at `/` — and nothing shows it, because
`/api/healthz` still answers 200 and the rollout completes.

## Replicas

`replicas` defaults to **1**. Several replicas are supported, with or without
Slack.

The review messages live in the database (`private.slack_review_messages`), so
any replica can rewrite them. A Slack config change reaches the replicas that
did not serve it within 30 seconds.

Slack allows 10 sockets per app. Only `config.SLACK_SOCKET_SLOTS` replicas (3
by default) open one per organization, holding a slot in
`private.slack_socket_slots`; the others post reviews through the Web API.
Slack hands each click to one open socket. A replica that dies frees its slot
within 90 seconds, and the other slots keep taking clicks meanwhile.

**One Slack app per organization and deployment.** Slack hands a click to any
socket of the app, and a socket only answers clicks for its own organization in
its own database. An app shared with another organization, another control
plane (staging, say) or a gateway sends clicks to a socket that cannot find the
review, and the approver sees an error. Sharing also adds sockets toward the
limit of 10. Each slot switch briefly opens one extra socket, which is why
`SLACK_SOCKET_SLOTS` stops at 9.

For the upgrade **into** this release, keep `deploymentStrategy: Recreate`. An
older pod tracks review messages in memory, so a message it posts during a
rolling update is not rewritten when the review settles.

One constraint the chart also cannot see: two deployments pointed at **the
same database** both read the Slack plugin row and both open a socket. One
organization must not have Slack configured on both at once.

## Probes

**Off by default.** `readinessProbe` and `livenessProbe` are both `{}`, and an
empty one renders nothing: the kubelet treats the container as ready as soon as
it starts and never restarts it for health. Whatever you put under either key
is rendered verbatim — any handler the [Probe schema][probe] accepts.

Off rather than a default, because the chart cannot know the listener's
protocol. `TLS_CERT` and `TLS_KEY` decide it, and either can arrive through
`extraSecret` or `existingSecret`, which no template can read. The kubelet does
not negotiate, so an `httpGet` probe must name a scheme that is right: HTTP
against a TLS listener gets a `400` and the pod never becomes ready. Trust is
not the issue — kubelet HTTPS probes always skip certificate verification and
there is no field to change that.

Health is `GET /api/healthz` on 8009, under `API_URL`'s path if it has one. It
answers once the API listens — after migrations, the org bootstrap and the IdP
— so an answer at all means bootstrap finished. It also dials the local gRPC
port, but only while `experimental.agents` is on for the default organization,
or in multi-tenant mode.

```yaml
# plaintext listener
readinessProbe:
  httpGet:
    path: /api/healthz
    port: 8009
  initialDelaySeconds: 10
  periodSeconds: 10
livenessProbe:
  httpGet:
    path: /api/healthz
    port: 8009
  initialDelaySeconds: 10
  periodSeconds: 10
```

For a TLS listener, add `scheme: HTTPS` inside `httpGet`. A `tcpSocket` check
on 8009 serves either listener from one stanza, at the cost of not calling the
endpoint.

Ten seconds and not the sidecar's five, for that bootstrap.

[probe]: https://kubernetes.io/docs/reference/kubernetes-api/workload-resources/pod-v1/#Probe

## TLS

Two keys: `config.TLS_CERT` and `config.TLS_KEY`.

**Set both to serve HTTPS, leave both empty to serve plaintext.** That is the
whole rule and it is the one the binary uses — nothing is generated, and half a
pair serves plaintext rather than failing. Nothing here reaches the probes: the
chart renders none, so an `httpGet` probe you write must name `scheme: HTTPS`
itself.

Both values go through `envloader`, so `base64://<b64>` and `file:///path` work;
mount the file with `extraVolumes`.

`USE_TLS` and `HOOP_TLSCA` are not rendered. Nothing reads `USE_TLS` any
longer, and `HOOP_TLSCA` is the CA the in-process gRPC clients verify the
gateway's certificate with, which a sidecar-only install does not use.

## Exposing it

`gatewayApi` renders a `Gateway` (optional) and an `HTTPRoute`. Unlike the
gateway chart, both `parentRefs` and `rules` have working defaults — the default
rule is a `PathPrefix` on `API_URL`'s path backed by this chart's Service on
8009, which is the whole control plane.

```yaml
gatewayApi:
  enabled: true
  gateway:
    gatewayClassName: istio
    listeners:
    - name: http
      hostname: cp.yourdomain.tld
      port: 80
      protocol: HTTP
      allowedRoutes:
        namespaces: {from: Same}
  httpRoute:
    hostnames: [cp.yourdomain.tld]
```

Turning the Service off while the default route is in use is refused too: that
route's backend is the Service, so it would resolve to nothing. Set
`httpRoute.rules` naming a backend of your own, or leave the Service on.

To attach to a Gateway somebody else owns, set `createGateway: false` and name
it in `httpRoute.parentRefs` — the chart refuses to render without it, because
a route with no parent attaches to nothing and looks installed.

There is no Ingress template and no GRPCRoute. A cluster without the Gateway API
CRDs uses `service.type: LoadBalancer`.

## `API_URL` with a path

`appconfig` parses `API_URL` with `url.Parse` and mounts every route under its
path component. `https://cp.example.tld/hoop` serves health at
`/hoop/api/healthz`. The default HTTPRoute match follows it, and so must any
`httpGet` probe you write.

`API_URL` must carry a scheme. Without one the hostname is parsed as a path and
every route is mounted under it; the chart refuses that.

## What this chart does not render

The gateway reads more keys than a sidecar-only install needs. The keys below
are rendered by the gateway chart and not by this one; naming one under
`config` does nothing. Use `extraSecret` to set one anyway.

| Key | Note |
|---|---|
| `GRPC_URL`, `DEFAULT_AGENT_GRPC_*` | the Service publishes no gRPC port and the chart runs no default agent container |
| `USE_TLS`, `HOOP_TLSCA`, `HOOP_TLS_SKIP_VERIFY`, `GATEWAY_ALLOW_PLAINTEXT`, `TLS_CA` | gRPC transport settings; `TLS_CA` is read nowhere in `gateway/` |
| `HOOP_SPIFFE_*` | agent JWT-SVID validation |
| `DLP_*`, `MSPRESIDIO_*`, `GOOGLE_APPLICATION_CREDENTIALS_JSON` | masking runs on the agent and in the sidecar |
| `RDP_*`, `SSH_CLIENT_HOST_KEY` | protocol proxies |
| `PLUGIN_AUDIT_PATH`, `PLUGIN_INDEX_PATH` | this chart mounts no session volume; `hoop start control-plane` defaults the audit path to a temporary directory |
| `AGENTCONTROLLER_CREDENTIALS` | multi-tenant agent controller |
| `ASK_AI_CREDENTIALS` | the analyzer credential belongs with the process that calls the model |
| `WEBHOOK_APPKEY`, `WEBHOOK_APPURL` | webhooks plugin credentials |
| `LICENSE_SIGNING_KEY` | issuer-side. The gateway hands sidecars the signed document it reads from the database; it never signs one |
| `INTEGRATION_AWS_INSTANCE_ROLE_ALLOW` | agent-side credential resolution |
| `EVENT_ROUTING_WORKERS` | falls back to a default |
| `API_KEY` | deprecated |
| `IDP_URI`, `URL_TOKEN_EXCHANGE`, `ORG_MULTI_TENANT` | not exposed by this chart |
| `WEBAPP_USERS_MANAGEMENT`, `DISABLE_SESSIONS_DOWNLOAD`, `DISABLE_CLIPBOARD_COPY_CUT` | web app toggles |
| `AUTH_METHOD` | inferred: any `IDP_*` key selects OIDC, none leaves local. SAML is configured in the database and cannot be selected by environment |
| `STATIC_UI_PATH` | the web UI is compiled into the binary; any path here serves API-only with a 404 at `/` while the pod stays ready. Setting it through `extraSecret` breaks the UI |
| `PGREST_ROLE`, `ADMIN_USERNAME` | dead keys in the gateway chart. Nothing reads the first by that name; `ADMIN_USERNAME` is a constant default in `gateway/storagev2/types/const.go` |

## Values

| Key | Default | Description |
|---|---|---|
| `nameOverride` / `fullnameOverride` | `''` | Override the base resource name. Both feed the immutable Deployment selector |
| `image.repository` | `hoophq/hoopcontrolplane` | |
| `image.tag` | `latest` | |
| `image.pullPolicy` | `Always` | |
| `config.POSTGRES_DB_URI` | — | **Required.** External PostgreSQL |
| `config.POSTGRES_MAX_OPEN_CONNS` | `50` | Most PostgreSQL connections one pod opens. Past it a query waits in process instead of taking a server slot. Set this or `postgresPool.connectionBudget`, not both |
| `config.API_URL` | — | **Required.** Must carry a scheme |
| `config.IDP_ISSUER` | `''` | Setting any `IDP_*` key selects OIDC. Requires `IDP_CLIENT_ID`, and `IDP_CLIENT_SECRET` or a client assertion |
| `config.IDP_CLIENT_ID` / `IDP_CLIENT_SECRET` / `IDP_CUSTOM_SCOPES` / `IDP_GROUPS_CLAIM` / `IDP_AUDIENCE` | `''` | |
| `config.IDP_CLIENT_ASSERTION_FILE` | `''` | Path to a JWT that authenticates the OIDC client in place of `IDP_CLIENT_SECRET`. Set by `idpFederatedToken.enabled` |
| `idpFederatedToken.enabled` | `false` | Mounts a projected service account token for an Entra ID federated credential. See Authentication |
| `idpFederatedToken.audience` / `idpFederatedToken.expirationSeconds` | `api://AzureADTokenExchange` / `3600` | |
| `config.MIGRATION_PATH_FILES` | `''` | Migrations are embedded and the image ships no SQL files; set this only to override them with files you mount |
| `config.GIN_MODE` | `release` | |
| `config.LOG_ENCODING` / `config.LOG_LEVEL` | `json` / `info` | |
| `config.SLACK_SOCKET_SLOTS` | `3` | Replicas that open a Slack socket per organization, 1 to 9. Outside that range falls back to 3 |
| `config.TLS_CERT` / `config.TLS_KEY` | `''` | Both set = HTTPS, both empty = plaintext |
| `config.HOOP_LICENSE` | `''` | The signed license JSON or the path of a file that holds it, stored on the default organization at every boot after the signature, window and `API_URL` host are verified |
| `config.ANALYTICS_TRACKING` | `''` | Without an enterprise license the default organization is always `identified`. With one: `enabled` forces `identified`, `disabled` forces `disabled`, unset keeps the mode set in Settings (a new organization starts `disabled`) |
| `config.ORG_ID` | `''` | UUID the default organization is created with on a fresh database, so `API_KEY` can be written before the first boot. An existing organization with another id stops startup |
| `config.HOOP_OTEL_EXPORTER_OTLP_ENDPOINT` | `''` | Turns on the OTLP push of the control plane's own signals: sidecar handshakes, session event ingest, the database pool, API latency per route. A URL, or `host:port` for `grpc`; `http://` sends in the clear. Nothing scrapes the pod. The standard `OTEL_*` names are not read, because a platform can inject them into every pod; a `config.OTEL_*` key fails the render. Releases 1.325.0 to 1.328.0 read the standard names |
| `config.HOOP_OTEL_EXPORTER_OTLP_PROTOCOL` / `_HEADERS` / `_INSECURE` / `_CERTIFICATE` / `_TIMEOUT` | `grpc` / `''` / `false` / host trust store / `10000` | The standard OTLP exporter variables with a `HOOP_` prefix: `grpc` or `http/protobuf`; `key=value,...` headers, values URL-encoded; the CA as a PEM file; milliseconds per export. A malformed value does not stop the control plane: it logs a warning and treats the value as unset. An invalid endpoint, or a CA file that cannot be read or holds no PEM certificate, turns the export off: the host trust store never replaces a CA you set |
| `config.HOOP_OTEL_METRIC_EXPORT_INTERVAL` | `60000` | Milliseconds between metric exports |
| `config.HOOP_OTEL_TRACES_SAMPLER` / `_ARG` | `''` / `1` | Empty sends no spans. Else a standard sampler, such as `parentbased_traceidratio` with a ratio |
| `config.HOOP_OTEL_LOGS_EXPORTER` | `''` | Empty or `none` sends no log records. `otlp` sends one log record per security audit log row, best effort. Without the endpoint it is not read. Another value is ignored with a warning. The record carries the actor subject, which is an email with local login and often with SAML |
| `config.HOOP_OTEL_SERVICE_NAME` | `hoop-control-plane` | `service.name` on every signal. The gateway chart leaves the binary's default, `hoop-gateway` |
| `config.HOOP_OTEL_RESOURCE_ATTRIBUTES` | `''` | `key=value,...` added to every signal, such as `deployment.environment=prod` |
| `extraSecret` | `{}` | Extra environment variables, rendered into a Secret |
| `existingSecret` | `''` | A Secret the chart references but does not manage. Loaded last, so it overrides |
| `replicas` | `1` | See Replicas |
| `postgresPool.connectionBudget` | unset | PostgreSQL connections for the whole release, 2-4 x the database's vCPUs. Divided by the pods that can run at once (`replicas`, plus `maxSurge` unless the strategy is `Recreate`) into each pod's `POSTGRES_MAX_OPEN_CONNS`. A budget below that pod count, or not a positive integer, fails the render. The sum is the steady state: during a RollingUpdate a stopping pod keeps its pool for up to 10 seconds beside its replacement, and a pod from before a `replicas` change keeps the cap it started with, so for those seconds the sum can reach about twice the budget; keep that below `max_connections` minus the reserved slots. `Recreate` never overlaps |
| `deploymentStrategy.type` | `Recreate` | At one replica, RollingUpdate's default surge runs two Slack sockets per upgrade |
| `readinessProbe` / `livenessProbe` | `{}` / `{}` | Off. Rendered verbatim when set — see Probes |
| `service.enabled` / `service.type` / `service.annotations` | `true` / `ClusterIP` / `{}` | One port, 8009 |
| `gatewayApi.enabled` | `false` | |
| `gatewayApi.createGateway` | `true` | `false` makes `httpRoute.parentRefs` required |
| `gatewayApi.gateway.*` | see `values.yaml` | `name`, `annotations`, `gatewayClassName`, `listeners`, `addresses`, `infrastructure`, `backendTLS` (experimental channel only) |
| `gatewayApi.httpRoute.*` | see `values.yaml` | `name`, `annotations`, `hostnames`, `parentRefs`, `rules` |
| `extraVolumes` / `extraVolumeMounts` | `[]` | |
| `resources` | 1024m/1Gi limits, 256m/512Mi requests | |
| `nodeSelector` / `tolerations` / `affinity` | `{}` / `[]` / `{}` | |
| `podAnnotations` / `deploymentAnnotations` | `{}` | |
| `podSecurityContext` / `securityContext` | `{}` | |
| `serviceAccount.create` / `.name` / `.annotations` | `false` / `''` / `{}` | `name` alone names an existing account |

## The port is 8009 and is not configurable

It is read by the Deployment's `containerPort`, the Service and the default
HTTPRoute backend. `config.PORT` set to anything else is refused: the Service
would route to a closed port, and so would any probe you wrote against 8009.
