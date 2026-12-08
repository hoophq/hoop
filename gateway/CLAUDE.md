# CLAUDE.md: gateway

The gateway is the server behind two products. `hoop start control-plane` runs it as the sidecar control plane; `hoop start gateway` runs it as the gateway for human access, with agents. Both start the same process. Read the root `CLAUDE.md` first.

## Layout

- Entrypoint: `main.go` → `Run()`.
- Startup order: load config (`appconfig.Load`) → DB migrations (`modelsbootstrap.MigrateDB` + `RunGolangMigrations`) → bootstrap org and auth → register transport plugins → start proxy servers → start gRPC (`:8010`) and HTTP API (`:8009`).
- gRPC server: `transport/server.go` (`PreConnect`, bidirectional `Connect`, `HealthCheck`). Stream interceptors in order: `sessionuuid` → `auth`. `accessrequest` is not an interceptor; it runs during packet handling in `transport/client.go`.
- HTTP API: `api/server.go` (Gin), route registration in `buildRoutes()`: `r.<METHOD>(path, [RoleMiddleware], r.AuthMiddleware, [api.AuditMiddleware()], [analytics tracking], handler)`.
- Roles: `AdminOnlyAccessRole`, `AdminAndAuditorAccessRole`, `ReadOnlyAccessRole`, or none (`api/apiroutes/roles.go`). Auth middleware: `api/apiroutes/auth.go`. Audit middleware: `api/middleware.go`.
- Models: `models/` (GORM, one file per entity). Services: `services/` (business logic; keep models on data).
- `storagev2/` is not storage: it holds the request-scoped `Context` (`APIContext` + Segment) that handlers read with `ParseContext(c)`, plus `clientstate/`.
- Auth providers (`idp/core.go`): DB `server_auth_config` overrides env; `local`, `oidc`, `saml`, with 30-minute cached verifiers.

## Transport plugins

Registered in `main.go` (`gatewayPlugins`) in a fixed order, because a plugin reads what the ones before it wrote: `review`, `audit`, `dlp`, `accesscontrol`, `webhooks`, `slack` (`transport/plugins/<name>/`). Interface: `transport/plugins/types/`.

## Proxy servers

Configured through `models.ServerMiscConfig` (`private.serverconfig`, edited at `/api/serverconfig/misc`): Postgres (`proxyproto/postgresproxy/`), SSH (`proxyproto/sshproxy/`), HTTP (`proxyproto/httpproxy/`), SSM (`proxyproto/ssmproxy/`, a Gin route group), RDP (`rdp/`, WASM bitmap parser and IronRDP), gRPC key (`proxyproto/grpckey/`), TLS termination (`proxyproto/tlstermination/`).

## Configuration

- Env first, in `appconfig/appconfig.go`. A malformed `API_URL`, Postgres URI, `AUTH_METHOD`, GCP credential JSON, TLS, SPIFFE, `RDP_PII_GUARD_POLICY`, `HOOP_LICENSE`, `ANALYTICS_TRACKING` or `ORG_ID` stops startup.
- A malformed `HOOP_OTEL_*` value does not stop startup: the gateway logs a warning and treats it as unset. An invalid endpoint or an unreadable CA turns the export off; never fall back to another collector or to the host trust store. Without `HOOP_OTEL_EXPORTER_OTLP_ENDPOINT` the others are not read.
- Never read a variable a platform can inject into every pod, such as `OTEL_*`; use a `HOOP_` prefix. `gateway.Run` removes every `OTEL_*` variable first (`telemetry.DropOTELEnv`), because the OTel SDK reads them by itself. Push only: add no scrape endpoint.
- `RDP_PII_SNAPSHOT_INTERVAL`, `RDP_PII_SCORE_THRESHOLD` and `EVENT_ROUTING_WORKERS` fall back to a default instead of failing.
- `HOOP_LICENSE` is stored on the default org at every boot. Analytics mode at boot (`analytics.ModeAtBoot`): no valid enterprise license → `identified`; enterprise → `ANALYTICS_TRACKING` decides, unset keeps the stored mode. `HOOP_LICENSE`, `ANALYTICS_TRACKING=disabled` and `ORG_ID` are refused with `ORG_MULTI_TENANT`.
- `ORG_ID` is the id the default org gets on a fresh database, so `API_KEY=<org-id>|<secret>` can be written before the first boot. An existing org with another id stops startup.
- `DLP_MODE` is `best-effort` (the default) or `strict`; the agent treats any other value as `best-effort`.
- Data masking on the agent: `DLP_PROVIDER` = `gcp` (the default, `GOOGLE_APPLICATION_CREDENTIALS_JSON`), `mspresidio` (`MSPRESIDIO_ANALYZER_URL`, `MSPRESIDIO_ANONYMIZER_URL`) or `alcatraz` (in process, no credentials). The RDP PII analyzer needs Presidio and OCR whatever the provider.

## Environment variables

Add, remove or rename an env var here (or anything read with `os.Getenv`) and change the Helm chart in the same PR, because the chart is how customers set it:
- `deploy/helm-chart/chart/gateway/templates/secret-configs.yaml`: pass-through entry.
- `deploy/helm-chart/chart/gateway/values.yaml`: example or default under `config:`.
- `deploy/helm-chart/chart/gateway/README.md`: document a user-facing var.
- `.env.sample`, so contributors find it.
- The agent chart (`deploy/helm-chart/chart/agent/`) for agent vars; a follow-up PR in the `infra` repo when an environment must enable it.

## Database and migrations

- SQL migrations in `migrations/` are embedded (`go:embed` + golang-migrate iofs). `MIGRATION_PATH_FILES` is the only way to read them from disk. They run first, then `modelsbootstrap.RunGolangMigrations()`.
- New: `migrate create -ext sql -dir gateway/migrations -seq <description>`. Always both `.up.sql` and `.down.sql`; test `migrate ... down 1`.
- Take the next free number from the directory listing, not from a count: the sequence has gaps (no `000072`-`000076`) and unpaired files (`000084` down-only, `000085` up-only).
- On a merge conflict, check migration numbers first. If `origin/main` took your number and yours is not applied anywhere, rename it higher; if it was applied, remove it.
- Model functions take `*gorm.DB` as a parameter (older files still read the `models.DB` global; do not add more) and propagate `gorm.ErrRecordNotFound`. Older helpers in `models/connections.go` return `nil, nil`; do not copy that.

## API changes

- `make swag-fmt` formats the Swagger annotations.
- Swagger annotations on every new or changed handler, then `make generate-openapi-docs` (output `api/openapi/autogen/`, served at `/api/openapiv2.json` and `/api/openapiv3.json`).
- One package per domain in `api/` (e.g. `api/connections/`).

## Real-time updates

One channel: `GET /api/events/stream` (SSE). Add a type in `liveevents/liveevents.go` and call `liveevents.Publish(orgID, liveevents.Event{Type, ID})`; it never blocks. An event names what changed, never its content, so the page reads it again through a route that keeps its access checks. `allowed` in `api/liveevents/stream.go` lists the types each role sees; an unlisted type reaches admins only. A replica delivers only its own events, so a page that must not miss one keeps a slow poll.

## Product analytics events

A dropped event fails silently: the metric goes to zero with no error.
- Names are constants in `analytics/events.go`, never literals. Emit with `api.TrackRequest(analytics.EventX)` in the route, or `analytics.Track*` in the handler.
- A route that supersedes a tracked one must emit the same event (`hoop-exec-runbook` was lost this way).
- Removing or renaming an `Event*` constant, or its last emission site, goes in the PR description with the dashboard and the successor event.

## Tests

A test that needs a migrated database calls `pglitetest.StartMigrated(t)` (`pglite/pglitetest`), and its package's `TestMain` calls `pglitetest.Main(m)`. Schema-qualify SQL in tests (`private.enum_access_status`): a resumed embedded database loses the migrations' `search_path`.

## Integrations and deployment

- Reviews: Slack (`slack/service.go`), Jira (`jira/`, `api/integrations/`). Webhooks: `transport/plugins/webhooks/`, configured through `api/webhooks/`.
- AI session analysis (`aianalyzer/`): OpenAI-compatible (`openai`, `azure-openai`, `custom`) and Anthropic.
- Monitoring: Sentry, Honeycomb, Segment, Intercom; OTLP push when `HOOP_OTEL_EXPORTER_OTLP_ENDPOINT` is set (`telemetry/`).
- Images: `Dockerfile` (production), `Dockerfile.dev`, `Dockerfile.tools` (agent tools). Charts: `deploy/helm-chart/chart/{gateway,agent,controlplane}`. Local compose: `deploy/docker-compose/docker-compose.yml`.
- AWS CloudFormation template for the gateway platform: `deploy/aws/`.
