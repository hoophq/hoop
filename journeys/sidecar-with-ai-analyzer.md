# Sidecar with AI Analyzer: from zero to the first verdict

## Goal

An admin puts a sidecar in front of a database and gets the first AI risk
verdict on a statement. Success: a risky statement is held or refused, and a
safe one runs.

We optimize for the fewest required inputs between "no sidecar" and "first
verdict". Target: no API key, no model name, no rule settings to choose. Each
input we remove is a step where a trial can stop.

## The path

Fastest today, through the CLI:

1. `hoop start sidecar`. The wizard turns the analyzer on, on the model Hoop
   hosts, with no key (DES-244). It writes the lane's analyzer block. Not for
   every protocol: an MCP lane refuses an analyzer, and gRPC and Spanner start
   with it off, because they need descriptors that no default can name.
2. The sidecar connects to the control plane and checks in.
3. Optional: AI Analyzer > Create new rule > Sidecar. Type a name, select the
   listener, Save. The defaults below are ready (DES-269).

Through the web: Sidecars > Create (Kubernetes, Docker or CLI), wait for the
check-in, then step 3. CLI > "On my computer" runs the wizard above, which
writes the analyzer section. See "Gaps": the other paths write no analyzer
section, so step 3 cannot bind yet on them.

## Defaults and why

### Who classifies

| Setting | Default | Why | Source |
|---|---|---|---|
| Sidecar analyzer, CLI wizard | On, Hoop-hosted model (`qwen3-4b`). Off for MCP, gRPC and Spanner lanes | The first verdict needs no LLM account or key. A key file the admin already has wins. | DES-244 |
| Sidecar analyzer, no provider set | Hoop model without an Enterprise license; refuses to start with one | Security: Enterprise customers control where statement text goes and do not send it to Hoop by default. A lapsed Enterprise license must not start sending text to Hoop. | `sidecar/daemon/analyzer.go`, confirmed by the design owner (DES-269) |
| Gateway provider, none saved | Hoop-hosted model | "Do not ask the user to select what can be selected by default." Session analysis and approval routing work with no setup. | DES-269, design owner |
| Agents (HTTP, Kubernetes, MCP) | Not analyzed with the Hoop model | Released agents cannot sign requests to it. A provider an agent cannot use would fail open, so the gateway sends none and logs why. | DES-269 |
| Provider failure (error, timeout), `fail_open` unset | Deny | Security: an outage or a lapsed provider bill must not let unrated statements reach the database. Guardrails and OPA fail closed too. | ENG-1265 |
| Provider failure, CLI wizard on the Hoop model | Allow: the wizard writes `fail_open: true` | The analyzer nobody chose must not stop traffic when Hoop's model is out of reach. A lane that holds for approval still denies. | DES-244 |

### What a new sidecar rule does

| Setting | Default | Why | Source |
|---|---|---|---|
| Low risk | Allow | The AI rated the statement low risk. A hold adds friction for the user and no safety. | DES-269 |
| Medium risk | Hand off to an AI agent: allow, warn, block or hold | An agent with the statement in context decides, and nobody is paged. Hold stays possible for unclear cases. | DES-269 |
| Medium hold approver | AI agent | A second AI agent checks the request and rejects it when in doubt. It keeps people out of the medium loop. | DES-269, design owner |
| High risk | Hold for a person | Human in the loop for statements that can break production. This is the ticket's requirement. | DES-269 |
| High approvers | Selected by AI from every group | No group list to maintain before the first save. | DES-269 |
| High notification | Slack, in a channel and by direct message | The approver sees the request where they work. Slack setup is on the same card, so it does not block the save. | DES-269 |
| Model refusal | High | The model gave no verdict for a statement it would not read, so the statement takes the high action, and OPA receives it on a `defer` level. Where `fail_open` would deny, an `allow` or `warn` high level blocks it, a `defer` level needs an explicit Rego allow, and a held level asks a person. | ENG-1412 |
| Denial message | "Refused by risk analysis" | A clear, fixed text. No period: on a hold the sidecar appends ": <reason>". Empty shows the AI's title for each statement it judged; a verdict reused for other values shows "refused by risk analysis". | DES-269, design owner |
| Risk prompt | Shown before Risk evaluation, editable, empty saved | The admin reads what the AI uses before they change it. An edit adds to the default; text equal to the default saves as empty, so the rule follows later default changes. | DES-269 |

## Must stay true

| Invariant | Held by |
|---|---|
| A new sidecar rule saves the defaults above with only a name. | `webapp_v2/test/sidecarRuleDefaults.test.js` |
| An analyzer with no `fail_open` denies a statement whose provider failed; a listener's `fail_open` overrides the top-level one. | `sidecar/daemon/mcpanalyzer_test.go` (`TestLaneFailOpenOverridesTopLevel`) |
| The wizard's Hoop-model default writes `fail_open: true`; the demo does not. | `client/cmd/sidecartui/demoai_test.go` (`TestTheHostedDefaultFailsOpenOutsideTheDemo`) |
| An org with no saved provider gets gateway analysis on the Hoop model. | `gateway/transport/aianalyzer_hoop_test.go` (`aianalyzer.OrgProvider`) |
| The gateway never sends the Hoop provider to an agent. | `gateway/transport/aianalyzer_hoop_test.go` |
| Gateway calls to the Hoop model are signed. | `gateway/aianalyzer/provider_test.go` |
| A sidecar rule with no listener is listed as Sidecar. | `webapp_v2/test/ruleTraffic.test.js` |
| "Explore AI Analyzer" completes with a rule and no saved provider. | `gateway/models/org_onboarding_test.go` |
| Wherever the Hoop model is used, the admin is told that statement text goes to Hoop. | Not tested. Configure tab, agent rule form, sidecar page notice, sidecar log. |

## Trade-offs we accepted

- Statement and session text goes to Hoop by default. The opt out is to select
  another provider. We chose a working first verdict over asking first.
- Agent HTTP, Kubernetes and MCP connections are not analyzed on the default
  until agents can sign.
- A provider outage stops analyzed statements on a config that omits
  `fail_open`. The admin writes `fail_open: true` to keep traffic flowing.

## Gaps and open questions

- **Enterprise license (decided).** An Enterprise license must not default to
  the Hoop model: Enterprise customers control where text goes. The sidecar
  does this. The gateway default (DES-269) does not check the license yet:
  an Enterprise org with no saved provider gets the Hoop model. Fix in a
  later PR.
- **Two rule defaults.** The CLI wizard writes high block, medium warn, low
  allow. A rule made in the web writes the table above. Decide which one is the
  product default.
- **Web setup path.** The Kubernetes and Docker samples, and the CLI "On a
  server" file (`webapp_v2/src/pages/Sidecars/Setup/starterConfig.js`), have
  no analyzer section. A rule cannot bind to that sidecar ("No analyzer
  section") until one is added. CLI "On my computer" runs the wizard, which
  writes one.
- **Compliance packs.** Pack analyzer rules (for example HIPAA Ready) use the
  Hoop model when no provider is saved. The pack picker does not say so.
- **Agents.** The Hoop model for agent analysis needs an agent capability.
- **Fail open or closed on the wizard default (open).** ENG-1265 makes an unset
  `fail_open` deny, but the CLI wizard still writes `fail_open: true` for the
  Hoop model (DES-244). Product decides which one the first-run path gets.
- **Older sidecars (open).** A sidecar from before ENG-1265 reads an unset
  `fail_open` as allow. Write `fail_open: false` to deny on every version.

## Where it lives in code

| Decision | Code |
|---|---|
| CLI analyzer default | `client/cmd/sidecartui/wizard_editors.go` (`d.an`) |
| Sidecar license rule | `sidecar/daemon/analyzer.go` (`UseHoopLLMProvider`, `hostedNeedsOptIn`) |
| Gateway provider default | `gateway/aianalyzer/analyzer.go` (`OrgProvider`, `ProviderConfig`) |
| Agents skip the Hoop model | `gateway/transport/client.go` (`getAISessionAnalyzerParams`) |
| New rule defaults | `webapp_v2/src/pages/Features/AiSessionAnalyzer/Create/useSidecarAiAnalyzerEditor.js` (`RECOMMENDED_*`) |
| Provider tab default | `webapp_v2/src/pages/Features/AiSessionAnalyzer/GatewayConfigureTab.jsx` (`DEFAULT_PROVIDER`) |
| Rule needs an analyzer section | `webapp_v2/src/pages/Sidecars/config.js` (`analyzerBlocked`), `Config.CheckServedAnalyzer` |
| Analyzer failure default | `sidecar/daemon/analyzer.go` (`AnalyzerConfig.failOpen`) |
