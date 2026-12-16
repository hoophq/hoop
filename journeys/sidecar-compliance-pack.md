# Sidecar Compliance Pack: from a pack choice to every sidecar protected

## Goal

An admin picks one Compliance Pack (HIPAA Ready, SOC 2 Type II, Essential,
Balanced, Maximum) and every sidecar runs the pack's rules that a sidecar can
run. Success: one choice covers the fleet, and each sidecar shows what it runs
and what only a gateway agent runs. We optimize for one decision per
organization, not one per sidecar.

## The path

1. Pick a pack at Compliance Packs, or on a sidecar page (Choose a pack, in
   the organization panel above the Sidecar card, while the organization has
   no pack). On the sidecar page a dialog asks to confirm that the pack
   applies to the whole organization. With a pack set, Manage Compliance
   Packs opens Compliance Packs.
2. Hoop creates the pack's rules from the guardrail templates, tags them with
   the pack attribute, and tags every Resource and every sidecar listener.
3. The sidecar gets the rules at its next check-in. Its page shows
   "<Pack> applies to your whole organization", with how many rules run here
   and how many run on agents only. The feature cards list each rule with the
   pack badge and, where it does not run, the reason.
4. Optional: turn off "Apply to this Sidecar", or Edit on the Attributes
   row, to keep one sidecar out. Turning it on puts it back. The switch is
   off limits while the sidecar runs its file, has no listener, or the pack
   is outdated.

## Defaults and why

| Setting | Default | Why | Source |
|---|---|---|---|
| Pack guardrails | Catalog templates (`sidecar/guardrails/templates.json`), both halves | One rule runs on the agent and the sidecar. The template's compliance tags say why it is in the pack. | DES-270 |
| Pack coverage | Every check of the old hand-written rules, through companion templates where one template was narrower | Update pack must not remove a block an org had. | DES-270 |
| An org rule with a template's name and other content | Apply refused (409), the rule untouched | Adopting it would spread a rule a person wrote to every connection. | DES-270 |
| A pack rule Hoop manages whose template changed | `outdated`; Update pack rewrites it | Template fixes reach an org when an admin asks. | DES-270 |
| A template that is a protocol default | Created unmanaged | The default binding of DES-267 must keep working with a pack on, and survive a pack switch. | `sidecar-default-guardrails.md` |
| Where a sidecar carries the pack | The pack attribute on its listener mirrors | No new table. A mirror already carries attributes as any Resource does. | DES-270 |
| A new sidecar | Its first listener takes the active pack | The pack applies everywhere unless an admin opts out. | DES-270 |
| A new listener | Takes the attributes every other listener of the sidecar has | An opt-out survives a new listener. | DES-270 |
| Rule a sidecar cannot run | Skipped, with a reason; never an error | A pack tags the whole fleet. One rule a lane cannot run must not stop the sidecar from getting the rest. | DES-270 |
| Hand-bound rules and protocol defaults | Win the free plan cap | The admin chose them; the pack is a fleet default. | DES-270 |
| Sidecar on its config file | Gets no pack rule | The file owns its rules. | DES-270 |
| Org that applied a pack before the templates | `outdated`; Update pack swaps the rules and tags every sidecar listener once | Existing orgs move when an admin asks, not on deploy. Sidecars created then were never tagged, and no opt-out existed. | DES-270 |
| Opt-out while the pack is outdated | Not offered; Update pack first | The one-time tagging above cannot tell an opt-out made then from an untagged sidecar. | DES-270 |

What a pack runs on a sidecar: its guardrails for the listener's protocol
(SQL, MongoDB, SSH, HTTP, MCP, gRPC), its Data Masking rule (masked in place,
with the entity types every sidecar detects without the NER model), and its
AI Analyzer rule where the sidecar has an AI model (a held statement files
under `Hoop-Sidecar_approval`, a sidecar rule: admins, one approval). Access
rules (JIT, command approval) set gateway access and stay `agent_only`; the
sidecar approval rule ties to no attribute, so it is not listed.

Skip reasons: `not_for_protocol` (template written for other protocols,
checked first; the feature cards leave these out and the pack panel counts
them), `agent_only` (no sidecar half: access rules, and templates only a
gateway agent runs), `config_file`, `refused_on_listener` (the sidecar's own
checks), `analyzer_conflict` (one analyzer rule per lane), `no_ai_model` (the
sidecar names no AI model), `over_plan_limit`, `mask_in_config` (the listener
masks by its config; a served mask block would replace it), `mask_overlap`
(other masks on the listener claim all its entities and columns; the sidecar
refuses two claims, so a partial overlap serves the rest), `needs_upgrade`
(the sidecar's build cannot read the rule).

## Must stay true

| Invariant | Held by |
|---|---|
| Every pack guardrail is a catalog template; HIPAA and SOC 2 templates carry the tag. | `gateway/services/protection_profiles_test.go` |
| Every agent pattern a pack installs compiles as RE2, and each pack denies what its old rules denied. | `gateway/services/protection_profiles_test.go` |
| A custom rule of a template's name is refused; a stale managed rule is outdated, then rewritten. | `gateway/api/sidecar/compliancepack_db_test.go` |
| Update pack on a pre-template pack tags the sidecars created then; a later opt-out stays. | `gateway/api/sidecar/compliancepack_db_test.go` |
| A pack mask rule does not replace a listener's own masking; an older build gets the rest of its rules. | `gateway/services/sidecarattributes_test.go` |
| Every pack mask and analyzer rule has a sidecar half the sidecar accepts; masks name only `pii.NoModelEntities`. | `gateway/services/protection_profiles_test.go`, `sidecar/pii/alcatraz/nomodel_test.go` |
| A pack analyzer's hold files under a sidecar approval rule, checked against the served document; a missing pack rule or link reads outdated. | `gateway/api/sidecar/compliancepack_db_test.go` |
| A pack mask drops the entities and columns another mask on the listener claims, and masks the rest. | `gateway/services/sidecarattributes_test.go` |
| A pack runs its HTTP guardrail and mask on an HTTP sidecar; a pack applied before the sidecar halves is outdated, then fixed. | `gateway/api/sidecar/compliancepack_db_test.go` |
| A pack keeps the protocol default for new listeners. | `gateway/api/sidecar/compliancepack_db_test.go` |
| A pack applied before the templates reads outdated; applying it again fixes it. | `gateway/api/sidecar/compliancepack_db_test.go` |
| Each skip reason, and hand bindings winning the cap. | `gateway/services/sidecarattributes_test.go` |
| A new sidecar takes the pack, its served document carries the rules, an opt-out sticks across a new listener and a re-apply. | `gateway/api/sidecar/attributes_db_test.go` |
| A pack chosen later reaches an existing sidecar. | `gateway/api/sidecar/attributes_db_test.go` |
| A sidecar on its file runs no pack rule. | `gateway/api/sidecar/attributes_db_test.go` |
| The feature cards show where a pack rule runs and why not. | `webapp_v2/test/sidecarFeatureList.test.js`, `sidecarPackRules.test.js` |

## Trade-offs we accepted

- Removing every listener of a sidecar and adding new ones resets an opt-out:
  the first new listener takes the active pack.
- A rule a person wrote under a template's name stops the pack until it is
  renamed or matches the template.
- Regex rules read text: a SELECT whose literal holds the word LIMIT passes
  `sql-require-limit`.
- Moving from Manual to a pack tags every Resource and sidecar again, opted
  out or not, as it did before for Resources.

## Gaps and open questions

- The CLI and the TUI do not show the pack yet.
- A pack mask on a sidecar has no custom regexes (MRN, API key formats) and
  no PERSON or LOCATION: those need a detector a sidecar may not load.
- The pack analyzer classifies every statement on a sidecar with an AI model,
  which costs a model call per statement up to the sidecar's call limit.

## Where it lives in code

- Pack contents: `gateway/services/protection_profiles_catalog.go`, `protection_profiles.go`.
- Sidecar attributes: `gateway/models/sidecar_attributes.go`, `gateway/services/sidecarattributes.go`, `sidecarlisteners.go` (new listeners).
- Served document: `composeDocument` in `gateway/api/sidecar/sidecar.go`; route `PUT /sidecars/:nameOrID/attributes` in `gateway/api/sidecar/attributes.go`.
- Web: `webapp_v2/src/pages/Sidecars/sections/CompliancePack.jsx`, `AttributesRow.jsx`, `AttributesModal.jsx`, `features.js`.
