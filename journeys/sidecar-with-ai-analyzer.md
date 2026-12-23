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
   hosts, with no key. It writes the lane's analyzer block. Not for
   every protocol: an MCP lane refuses an analyzer, and gRPC and Spanner start
   with it off, because they need descriptors that no default can name.
2. The sidecar connects to the control plane and checks in.
3. Optional: AI Analyzer > Create new rule > Sidecar. Type a name, select the
   listener, Save. The defaults are below.

Through the web: Sidecars > Create (Kubernetes, Docker or CLI), wait for the
check-in, then step 3. CLI > "On my computer" runs the wizard above, which
writes the analyzer section. See "Gaps": the other paths write no analyzer
section, so step 3 cannot bind yet on them.

## Defaults and why

### Who classifies

| Setting | Default | Why |
|---|---|---|
| Sidecar analyzer, CLI wizard | On, Hoop-hosted model (`qwen3-4b`). Off for MCP, gRPC and Spanner lanes | The first verdict needs no LLM account or key. A key file the admin already has wins. |
| Sidecar analyzer, no provider set | Hoop model without an Enterprise license; refuses to start with one | Security: Enterprise customers control where statement text goes and do not send it to Hoop by default. A lapsed Enterprise license must not start sending text to Hoop. |
| Gateway provider, none saved | Hoop-hosted model | "Do not ask the user to select what can be selected by default." Session analysis and approval routing work with no setup. |
| Agents (HTTP, Kubernetes, MCP) | Not analyzed with the Hoop model | Released agents cannot sign requests to it. A provider an agent cannot use would fail open, so the gateway sends none and logs why. |
| Provider failure (error, timeout), `fail_open` unset | Deny | Security: an outage or a lapsed provider bill must not let unrated statements reach the database. Guardrails and OPA fail closed too. |
| Provider failure, CLI wizard on the Hoop model | Allow: the wizard writes `fail_open: true` | The analyzer nobody chose must not stop traffic when Hoop's model is out of reach. A lane that holds for approval still denies. |

### What a new sidecar rule does

| Setting | Default | Why |
|---|---|---|
| Low risk | Allow | The AI rated the statement low risk. A hold adds friction for the user and no safety. |
| Medium risk | Hand off to an AI agent: allow, warn, block or hold | An agent with the statement in context decides, and nobody is paged. Hold stays possible for unclear cases. |
| Medium hold approver | AI agent | A second AI agent checks the request and rejects it when in doubt. It keeps people out of the medium loop. |
| High risk | Hold for a person | A person reviews statements that can break production. |
| High approvers | Selected by AI from every group | No group list to maintain before the first save. |
| High notification | Slack, in a channel and by direct message | The approver sees the request where they work. Slack setup is on the same card, so it does not block the save. |
| Model refusal | High | A refusal takes the high action. Where `fail_open` would deny, `allow` or `warn` blocks it, `defer` requires an explicit Rego allow from OPA, and a hold asks a person. |
| Denial message | "Refused by risk analysis" | A clear, fixed text. No period: on a hold the sidecar appends ": <reason>". Empty shows the AI's title for each statement it judged; a verdict reused for other values shows "refused by risk analysis". |
| Risk prompt | Shown before Risk evaluation, editable, empty saved | The admin reads what the AI uses before they change it. An edit adds to the default; text equal to the default saves as empty, so the rule follows later default changes. |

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
- Agent HTTP, Kubernetes and MCP connections cannot use the default model.
- A provider outage stops analyzed statements on a config that omits
  `fail_open`. The admin writes `fail_open: true` to keep traffic flowing.

## Gaps and open questions

- **Enterprise licenses.** The sidecar requires an explicit provider. The
  gateway uses the Hoop model even for an Enterprise org with no saved provider.
- **Two rule defaults.** The CLI wizard writes high block, medium warn, low
  allow. A rule made in the web uses the table above.
- **Web setup path.** The Kubernetes and Docker samples, and the CLI "On a
  server" file (`webapp_v2/src/pages/Sidecars/Setup/starterConfig.js`), have
  no analyzer section. A rule cannot bind to that sidecar ("No analyzer
  section") until one is added. CLI "On my computer" runs the wizard, which
  writes one.
- **Compliance packs.** Pack analyzer rules (for example HIPAA Ready) use the
  Hoop model when no provider is saved. The pack picker does not say so.
- **Wizard default on failure.** An unset `fail_open` denies, but the CLI wizard
  writes `fail_open: true` for the Hoop model. Product decides which one the
  first-run path gets.
- **Older sidecars.** They read an unset `fail_open` as allow. Write
  `fail_open: false` to deny on every version.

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
