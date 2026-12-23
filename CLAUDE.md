# CLAUDE.md

## Product: sidecar first

hoop.dev ships two products from this Go workspace (`go.work`). Lead every answer, doc and design with the first.

1. **The sidecar** (`hoop start sidecar`, code in `sidecar/`). The way to run hoop. One binary next to each database or API, one config file. It decodes the wire protocol and applies Guardrails, Data Masking, the Session Analyzer and Reviews in process. Masking uses the in-process alcatraz engine: no Presidio, no gateway, no agent. An optional **control plane** (`hoop start control-plane`, the gateway binary) manages a fleet.
2. **The gateway** (`hoop start gateway` + `agent/`). The fallback for what the sidecar does not cover: human access with per-user RBAC and access requests, session recording and replay, runbooks, the web terminal, RDP, AWS SSM, generic TCP, custom command connections, and credentials for resources without sidecar credential pools. Gateway masking runs on the agent through `DLP_PROVIDER` (`alcatraz`, `mspresidio` or `gcp`); Presidio is one option, never a requirement.

Asked how hoop masks data, describe the sidecar's in-process path first; the agent-side DLP providers are the gateway fallback. The user-facing version of this split is the "Use the gateway when" section of `README.md`. Keep the two in step.

## Architecture

```
Sidecar (primary)
  agent / app ──► sidecar listener ──► database or API
                       └── outbound HTTPS ──► control plane :8009 ──► PostgreSQL

Gateway (fallback)
  Client (CLI) ──gRPC :8010──► Gateway ◄──gRPC :8010── Agent ──► resource
                               :8009 HTTP API + web app ──► PostgreSQL
```

The control plane carries no user traffic; the sidecar dials it, so sidecar hosts need no inbound rule.

## Modules

- `sidecar/`: wire bytes to statements, statements to verdicts. **Read `sidecar/CLAUDE.md` before changing anything under it**. Keep `sidecar/README.md` focused on setup and tests. Update operator guidance in `hoophq/documentation` and codec internals in `hoophq/libhoop`.
- `client/`: the `hoop` CLI (Cobra; `client/hoop.go` → `client/cmd/root.go`). Hosts `hoop start sidecar|control-plane|gateway|agent`. For output a person reads (help, errors, tables, prompts, TUI), use the `hoop-ui` skill first.
- `gateway/`: the control plane and the gateway, one server. **Read `gateway/CLAUDE.md`** before changing it: plugins, config, migrations, API, live events and analytics rules live there.
- `agent/`: the gateway's agent. `PreConnect` loop, then a long-lived `Connect` stream with backoff. Packets dispatch by type in `agent/controller/agent.go` → `processPacket()`, one file per protocol in `agent/controller/`.
- `agentrs/`: Rust binary for the gateway's RDP proxy, TLS termination and WebSocket proxying. `make build-dev-rust` cross-compiles it with `cross`.
- `tunnel/`: `hsh-tunneld`, which reaches a gateway connection by name (`psql -h pg-prod.hoop`). One `Transport.Connect` stream per TCP flow, so the gateway needs no new protocol.
- `common/`: shared code. Wire contract `common/proto/transport.proto`. Packet types are constants in `common/proto/{agent,client,gateway,system}`, never string literals.
- `webapp_v2/` (React) replaces `webapp/` (ClojureScript) page by page. Read `webapp_v2/CONTEXT_MIGRATION.md` and `webapp_v2/CLAUDE.md` before any frontend change, and the `hoop-ui` skill before any UI or UI text change.
- `deploy/`: Helm charts (`deploy/helm-chart/chart/{sidecar,controlplane,gateway,agent}`), compose stacks, cloud templates.
- `journeys/`: the user journeys the business depends on. Read a journey's file before changing one of its steps or defaults, and update it in the same PR.

## libhoop (private)

`github.com/hoophq/libhoop` holds the protocol proxies, redactors, recorder and the wire codecs (`v2/codec/{postgres,mysql,mssql,http}`; `v2/` is a directory, not a major version). It resolves from the module proxy, so builds need `GOPRIVATE=github.com/hoophq/libhoop,github.com/hoophq/libhoop-ica` and credentials: `client/`, `sidecar/ica` and `sidecar/cmd` also link `libhoop-ica` (Citrix ICA). `make libhoop-dev` works against a local clone.

- libhoop is a leaf: it never imports `github.com/hoophq/hoop/...`. The wire types are defined in `v2/codec/types` and aliased by `sidecar/inspect`, so a codec satisfies `inspect.Codec` without naming it. Behaviour libhoop needs from `sidecar/` (the SQL classifier, the lexer) is injected as func values through the codec's `Options`; `sidecar/codec/*` does the injecting.
- Pin libhoop only to a commit on libhoop `main`: a PR-branch commit dies with the branch. CI job `libhoop Pin On Main` (`scripts/ci/check-libhoop-pins.sh`) enforces it.

## Compatibility

Sidecars and agents run on customer infrastructure and lag what we deploy. A change they cannot process breaks customers we cannot upgrade.

**Sidecar ↔ control plane** (upgrade the control plane first):
- A sidecar refuses a whole document that holds one key it does not decode. Never serve a key an older build cannot read.
- Every config field omits its zero value. A field an older build must not receive carries `cap:"<name>"`; `sidecar/CLAUDE.md` has the details.
- Rename by adding the new field and folding the old one in `normalize`. Remove a field only when no stored document and no sidecar uses it.
- Never change the meaning of a key, value or handshake field a released sidecar sends or reads.

**Gateway ↔ agent** (`common/proto/transport.proto`, packet types, spec keys, payload formats):
- Assume the peer is an older agent. New fields are optional with a safe default.
- Add new packet types or spec keys instead of changing existing ones. Never remove or rename one a released agent uses.
- Gate new behavior on an agent capability (`supports_*` in `gateway/broker/headers.go`) or `pb.SpecAgentVersion`, and fail closed when it is absent.
- A change an old agent cannot process is `major`; say so in the PR description.

## Commands

| Task | Command | Notes |
|------|---------|-------|
| Sidecar tests | `make test-sidecar` | Walks every `go.mod` under `sidecar/`, because `go test github.com/hoophq/hoop/...` matches no module there |
| Sidecar demo stack | `cd deploy/docker-compose/envoy-stack && ./run.sh` | Envoy + sidecar + Postgres + HTTP; no gateway |
| Run a sidecar | `hoop start sidecar --config config.yaml [--validate]` | See `sidecar/README.md` |
| All OSS tests | `make test-oss` | Runs `generate-wasm`, `test-sidecar` and `test-sidecar-plugins` first; restore `gateway/rdp/parser/rdp_parser.wasm` before committing |
| Integration tests | `make test-integration` | Docker; build tag `integration` |
| Postgres for dev | `make run-dev-postgres` | Skip if you have your own |
| Gateway + agent | `make run-dev` | Reads `.env` (copy `.env.sample`). Cloud session: start `dockerd`, set `HOOP_RS_BUILD=0` and `HOOPDEV_CA_CERT` |
| Control plane on the host | `make run-dev-control-plane` | Port 8019 unless `PORT` is set |
| Gateway without Docker | `scripts/dev/run-sandbox.sh start` | Embedded PGlite (`POSTGRES_DB_URI=pglite:///<dir>`), one stack at a time |
| Dev CLI | `make build-dev-client` | Output `$HOME/.hoop/bin/hoop` |
| Web app into the gateway | `make build-dev-webapp` | Then rerun `make run-dev` |
| Frontend dev | `cd webapp_v2 && npm run dev:full` | Vite :5173 + shadow-cljs :8280; hard-reload after a CLJS edit |
| OpenAPI | `make generate-openapi-docs` | After any API route or schema change |
| Presidio for dev | `make run-dev-presidio` | Only for the gateway's `mspresidio` provider or RDP PII analysis |

Toolchain: Go 1.26.12 (`go.work` and the product modules pin it), Rust + `cross`, Docker, Node/npm, Clojure/Java, `golang-migrate`, `swag` v1.16.3. Setup walkthrough: `DEV.md`.

## Coding Conventions

### No Hacks

"Hack" is not a useful word: one reader's workaround is another's correct error handling. Use these four tests. Each has a visible failure mode, so a reviewer can point at the code and name the test it fails.

1. **Compatibility shims are allowed** when all three hold: isolated in one function or file; a comment names the upstream cause and the version; a test fails when upstream fixes the defect, so the shim gets deleted.
2. **Do not depend on a condition the repo does not enforce.** A required call order, an unversioned upstream behavior or an assumed data shape must be held by a type, a guard or a test. A comment does not enforce it. If you cannot enforce it, the code does not land.
3. **Incomplete work is fine when the incomplete path fails loudly.** Return an error, refuse to start, or fail a test. No empty struct, zero value or `nil, nil` standing in for a path you did not implement. A log line is not loud enough.
4. **Do not expand scope to reach a fix.** If the correct fix needs a module the request did not name, stop and report what is missing.

"I could not do X because the repository has no support for Y" is a good answer. Adding the missing support correctly is a better one.

### Go

- Structured logger from `common/log`, not `fmt.Println` or stdlib `log`.
- Env-first configuration. An env var added, removed or renamed in the gateway or agent changes its Helm chart and `.env.sample` in the same PR (`gateway/CLAUDE.md` lists the files).
- Tests live beside the source (`_test.go`). Run `go test` on the changed packages before the first push; CI runs the full suite.

### Feature flags

Ask the user whether a new feature or behavior change should sit behind a flag. If yes:
1. Add one entry to `catalog` in `common/featureflag/featureflag.go`: name `<stability>.<snake_case>`, `Stability`, `Components`. It appears at Settings → Experimental with no migration or frontend change.
2. Gate every path: gateway `featureflag.IsEnabled(orgID, "...")`; agent `a.flags.IsEnabled("...")` inside an `*Agent` method (flags are per gateway stream and start off); webapp reads `feature_flags` from `/serverinfo`. Keep the old behavior in the `else` branch.
3. Pick the default by blast radius: a new code path is born `Default: true`; a change to existing behavior is born `false` and flipped once it proves out.
4. The flag is a kill switch for customers, not a place to hide unfinished work (No Hacks test 3).

Details: `DEV.md`, "Feature Flags".

### Real-time updates

One channel for "the page should change now": `GET /api/events/stream` (SSE). Do not add a stream, websocket or poll loop. Gateway side in `gateway/CLAUDE.md`; webapp side is `useLiveEvent` (`webapp_v2/CLAUDE.md`). Content streams (session output, logs) keep their own routes.

### Comments and documentation

- Prefer clear names and small functions. Enforce constraints with types, checks or tests. Keep directives, API contracts and short comments about non-obvious constraints. Skip code narration and history.
- Update the relevant guide when usage, configuration, limits or a supported workflow changes. Do not add a README or changelog entry for an internal refactor.
- Keep plans in Linear. Record consequential choices and rejected alternatives in the PR. Look up past decisions in commits and PR discussions.

### PR labels and changelog

Exactly one per PR: `major` (breaking, e.g. wire format), `minor` (new feature or endpoint), `patch` (bug fix), `skip-release` (docs, CI, refactor, tests).

Use `.github/PULL_REQUEST_TEMPLATE.md` for every PR, including drafts. Keep its headings. Put the public changelog entry under `User-facing impact`, or write `None` for internal or flag-gated changes.

### Writing style

Use concise Simplified Technical English. Keep ticket IDs in branch names, commits and PR metadata, not in source, tests or guides. Never publish Linear URLs.

### Versioning

Semantic versioning, injected at build time with `-ldflags` into `common/version`. PR preview builds are tagged `{PR_NUMBER}.0.0-g{SHORT_SHA}` (`.github/workflows/pullrequest-release.yml`).

## Team AI workflow

Shared Claude Code config is in `.claude/` (`.claude/README.md`).
- One ticket, one worktree, one session (`claude --worktree <ticket-id>`).
- `/shape` turns an idea into Linear tickets; `/build-ticket <ID>` runs one to a draft PR gated by the `qa` agent; `/evidence` makes its "Testing" images.
- Branch names come from Linear's `branchName`; commits start with the ticket ID.
- `webapp_v2/` changes: `npm run lint`, `npm test` and `npm run build`.
- Every PR is born draft.
