# Sidecar guided setup: from a new sidecar to one that runs its protection

## Goal

An admin makes a sidecar in the web app, deploys it as today, and on its
first check-in turns on the Guardrails and the AI Analyzer in one step, or
skips it. Success: no return to the rule pages to protect a new sidecar.
We optimize for the inputs between the check-in and "protected": a free
user changes nothing and clicks Continue.

## The path

Sidecars > Create (`/sidecars/new`), the same page as Connect in create mode.

1. **Deploy.** As today: the name, "Create sidecar", where it runs, and the
   blocks that start it, with its config file or the CLI wizard. The token
   shows once.
2. **Configure.** As today: Continue waits for the first check-in.
3. **Policies.** Opens on the check-in, with the listeners the sidecar
   runs. Optional: Skip goes to the overview with nothing changed. It opens
   with the use case cards alone, named by who connects. A pick shows the AI
   Analyzer model (a select) and rule, then per listener Guardrails and Data
   Masking. Continue stores it, and waits for a pick.
4. **Overview.** As today, with what Hoop stored above it: each change
   added or failed, with Retry.

Sidecars > Connect has no Policies step.

The step is named after the sidebar group that holds these features. It sets
what runs on the traffic, not a protection of the sidecar itself.

### Who owns the configuration

The Policies step puts Hoop in charge of the configuration. A sidecar started with
a config file reports it and keeps running it until an admin moves it
(`Handshake`, `gateway/api/sidecar/sidecar.go`). So Continue first sends
`load_from_disk: false` alone, as the switch on the sidecar page does: Hoop
adopts the reported file with its rules and binds each listener's default
Guardrail. Then it adds the rules of the step. Skip keeps the file in
charge. A sidecar whose configuration Hoop already holds (the CLI wizard's
"configure it in Hoop") skips the move.

## Defaults and why

### Use cases

Who connects is a protection choice, so it is the use case at the top of the
Policies step, not a step of its own. The cards name who sends the traffic:
a question every user can answer, and the input the defaults depend on. The
step shows only the cards until one is picked, so the person makes that one
choice before any rule shows. "Use case" reads plainer than "preset" (design
owner). `presets.js` keeps the code name. The AI Analyzer rule follows the
caller, not the protocol: the caller decides whether a request can wait for a
person. Source: DES-270, design owner.

| Use case | Caller | Suggested Guardrails |
|---|---|---|
| An AI agent or assistant | Can wait | Block unsafe writes, block drop tools, block admin paths |
| An app or service | Cannot wait for a person | Block secrets |
| People with their own tools | Can wait | None |
| Custom | The person's own set | The person's own set |

### AI Analyzer rule

One compact block. The default is ready to use; each part opens on demand,
filled with the default.

| Profile | A caller that can wait | An app or service |
|---|---|---|
| Strict | Low runs, medium waits for a person, high blocked | Low runs, medium and high blocked |
| Balanced (recommended, selected) | Low runs, medium to an AI agent, high waits for a person (DES-269) | Low runs, medium warns, high blocked |
| Permissive | Low and medium run, high warns | Low and medium run, high warns |

- "Your rules" under the profiles lists the org's sidecar analyzer rules,
  three first. A pick binds that rule; the step creates none.
- "Customize levels" opens a select per risk level, filled from the profile.
  A change shows the profile as customized, with a reset.
- "Applies to" lists every listener that can run the AI Analyzer, all checked.
  A listener runs one analyzer rule, so this picks which listeners run this
  one. MCP, gRPC and Spanner listeners show why they are off.
- The listener rows carry no AI Analyzer line: everything about it is here.

- Any edit below the use cases (a Guardrail added, removed or swapped, or the
  AI Analyzer rule) copies the set on screen to Custom and selects it.
- Custom picked first copies the AI agent use case.
- Custom stays in memory until the page closes. Another use case shows its
  own rules; Custom again shows the last edits, so a stray click loses
  nothing. While Custom holds a set and another use case is on screen, the
  step says "Custom keeps your changes."

### Settings

| Setting | Default | Why |
|---|---|---|
| Policies | Optional: Skip, or Continue | A person who only wants the sidecar running is not held up. |
| Configuration owner after Continue | Hoop | One place to edit; the rules of the step need it. The file's own rules come along. |
| Default Guardrail | The plane binds it when it takes over the file (see [sidecar-default-guardrails.md](sidecar-default-guardrails.md)) | One code path for every new listener. The step only shows it first. |
| Free plan Guardrails | The first listener's default, swappable for one suggestion | The free plan runs one Guardrail rule per sidecar. A choice, not a dead end. |
| Enterprise Guardrails | Each listener's default and the use case's suggestions; more from the gallery | Every template is available. |
| Data Masking | None, a placeholder | The defaults are not decided yet (DES-268). |
| AI Analyzer model, free plan | Hoop-hosted, with a notice that statement text goes to an LLM Hoop runs | The first verdict needs no LLM account. |
| AI Analyzer model, multi-tenant with no AI provider in Hoop | Hoop-hosted, with the same notice | Nothing to set up on a Hoop-run control plane. The notice keeps it from being a surprise. Source: design owner. |
| AI Analyzer model, self-hosted Enterprise | Own provider. A provider set in Hoop (Anthropic, OpenAI) fills the provider and model | Enterprise customers control where statement text goes. Source: design owner. |
| Own provider with no provider in Hoop | Selected, with a warning: put a valid key in the file, then restart the sidecar, or it does not start | A missing key stops the sidecar at start. |
| An analyzer section the sidecar already runs | Kept; the model choice is hidden | The person set that provider up on purpose. |
| A listener that already runs an analyzer rule | Kept; the step's rule skips it | A listener runs one analyzer rule. |
| AI Analyzer model, multi-tenant Enterprise with a provider the sidecar cannot run | No preselection | The sidecar refuses the Hoop model on Enterprise without an explicit choice. |
| AI Analyzer on MCP, gRPC, Spanner | Off, with the reason | As the CLI wizard: MCP refuses an analyzer; gRPC and Spanner need descriptors. |
| Own provider key | A file on the host | Hoop does not send its own key to the sidecar, and the key never goes to Hoop. |

## Must stay true

| Invariant | Held by |
|---|---|
| A sidecar that reported its file serves its listeners, each default Guardrail and the AI Analyzer after the Policies step, free and Enterprise. | `gateway/api/sidecar/guidedsetup_db_test.go` |
| The order (the move to Hoop alone, then the analyzer section, then its rule), a refused move keeps the step open, no use case picked at first, each profile per caller, customized levels, an org rule bound to the chosen listeners, Custom kept across use cases, and the free Guardrail slot. | `webapp_v2/test/sidecarCreateWizard.test.js` |
| The wizard and the rule form send the same analyzer rule body. | `webapp_v2/test/sidecarRuleDefaults.test.js` |

## Trade-offs we accepted

- The move and the rules are separate requests, not one transaction. A
  refused move keeps the step open with the reason; a failed rule shows on
  the overview with Retry.
- The sidecar runs when the step opens, and it builds its analyzer once, at
  start: a reload that adds one is held whole (`reload.go`, "restart to
  attach the analyzer"). So turning the AI Analyzer on here needs a restart,
  and the Guardrail changes wait for it too. The step says so.
- After Continue the step is locked. Edits go to the overview or the
  sidecar page.

## Gaps and open questions

- Data Masking defaults (DES-268).
- The analyzer provider cannot be changed on the sidecar page after create.

## Where it lives in code

- Page: `webapp_v2/src/pages/Sidecars/Setup/` (`index.jsx` in create mode, `sections/ProtectionStep.jsx`, `sections/AnalyzerRulePicker.jsx`, `presets.js`, `wizard.js`, `store.js`).
- The move and default binding: `gateway/api/sidecar/sidecar.go` (`Patch`, `adoptConfigurationTx`), `gateway/services/sidecardefaults.go`.
