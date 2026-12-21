# The hoop sweep

Each row of `## Hoop constraints` in a spec answers one of these. An answer is a decision with its
requirement ID, or `n/a - <reason>`. A blank is not an answer. Look each one up in the code before
you ask a person: the repo `CLAUDE.md`, `gateway/CLAUDE.md` and `sidecar/CLAUDE.md` hold the rules.

| Dimension | The question | Where the rule is |
|---|---|---|
| Sidecar or gateway | Which product gets it? The sidecar comes first. If only the gateway gets it, say why. | `CLAUDE.md`, "Product: sidecar first"; `README.md`, "Use the gateway when" |
| Old sidecars | Does the control plane serve a key a released sidecar cannot decode? It refuses the whole document. A new field omits its zero value and carries `cap:"<name>"`. A rename adds the new field and folds the old one in `normalize`. | `CLAUDE.md`, "Compatibility"; `sidecar/CLAUDE.md`; ADR-0022 |
| Old agents | What does a released agent do with this? New packet types, spec keys and payload fields are additions, optional, with a safe default. New behaviour is gated on `supports_*` or `pb.SpecAgentVersion`, and fails closed. If an old agent cannot process it, the change is `major`. | `CLAUDE.md`, "Compatibility"; `gateway/broker/headers.go` |
| Deploy window | Gateways roll. Does `origin/main` code run on the migrated database and the new config while they do? | `.claude/skills/evidence/SKILL.md`, DURING DEPLOY |
| Feature flag | Ask the user. If yes: name `<stability>.<snake_case>`, and the default by blast radius: a new code path is born `true`, a change to existing behaviour `false`. A flag is a kill switch, not a place for unfinished work. | `CLAUDE.md`, "Feature flags"; `common/featureflag/featureflag.go` |
| Migration | Needed? The next free number, and `down 1` rolls back. | `gateway/migrations/` |
| Env var | Added, removed or renamed? The Helm chart and `.env.sample` change in the same PR. | `gateway/CLAUDE.md` |
| API | Which routes, which role on each, audit, and the OpenAPI docs regenerated. | `gateway/CLAUDE.md`; `make generate-openapi-docs` |
| Analytics event | Which event feeds the success metric? A new one is a requirement. A removed or renamed one names its dashboard and its successor. | `gateway/analytics/events.go` |
| License | Free tier, Enterprise or both? What does a user without the license see? | `.claude/skills/build-ticket/SKILL.md`, autonomous mode |
| Roles | Standard, admin, auditor: who can read, who can change. | `gateway/api/server.go`, `buildRoutes()` |
| Journeys | Does it change a step or a default of a journey? Then its file changes in the same PR. | `journeys/README.md` |
| ADR | Does it span modules, cost much to reverse, change a wire contract, or pick between real alternatives? Then it needs an ADR in `hoophq/adr`. | `CLAUDE.md`, "Architecture decisions" |
| Docs | What must a user read to use it? The PR's "User-facing impact" line feeds the changelog. | `.github/PULL_REQUEST_TEMPLATE.md` |

Three more questions have no row. Answer them in a requirement when they apply:

- **Sidecar plugins**: a new sidecar capability (a guardrail, a mask, an analyzer) also goes to the
  codec WASM plugins. `sidecar/CLAUDE.md` says how.
- **The page changes now**: one channel only, `GET /api/events/stream`. No new stream, websocket or
  poll loop.
- **UI**: `webapp_v2/` only; the legacy `webapp/` is frozen. The `hoop-ui` skill comes before any
  screen or CLI text.
