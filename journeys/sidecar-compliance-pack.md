# Sidecar Compliance Pack: from a pack choice to every sidecar protected

## Goal

An admin picks one Compliance Pack (HIPAA Ready, SOC 2 Type II, Essential,
Balanced, Maximum) and every sidecar runs the pack's rules that a sidecar can
run. Success: one choice covers the fleet, and each sidecar shows what it runs
and what only a gateway agent runs. We optimize for one decision per
organization, not one per sidecar.

## The path

1. Pick a pack at Compliance Packs, or on a sidecar page (Choose a pack). The
   pack belongs to the organization in both places.
2. Hoop creates the pack's rules from the guardrail templates, tags them with
   the pack attribute, and tags every Resource and every sidecar listener.
3. The sidecar gets the rules at its next check-in. Its page shows
   "<Pack> is set for your organization", with how many rules run here and
   how many run on agents only. The feature cards list each rule with the
   pack badge and, where it does not run, the reason.
4. Optional: Do not apply to this Sidecar, or Edit on the Attributes row, to
   keep one sidecar out. Apply to this Sidecar puts it back.

## Defaults and why

| Setting | Default | Why | Source |
|---|---|---|---|
| Pack guardrails | Catalog templates (`sidecar/guardrails/templates.json`), both halves | One rule runs on the agent and the sidecar. The template's compliance tags say why it is in the pack. | DES-270 |
| A template that is a protocol default | Created unmanaged | The default binding of DES-267 must keep working with a pack on, and survive a pack switch. | `sidecar-default-guardrails.md` |
| Where a sidecar carries the pack | The pack attribute on its listener mirrors | No new table. A mirror already carries attributes as any Resource does. | DES-270 |
| A new sidecar | Its first listener takes the active pack | The pack applies everywhere unless an admin opts out. | DES-270 |
| A new listener | Takes the attributes every other listener of the sidecar has | An opt-out survives a new listener. | DES-270 |
| Rule a sidecar cannot run | Skipped, with a reason; never an error | A pack tags the whole fleet. One rule a lane cannot run must not stop the sidecar from getting the rest. | DES-270 |
| Hand-bound rules and protocol defaults | Win the free plan cap | The admin chose them; the pack is a fleet default. | DES-270 |
| Sidecar on its config file | Gets no pack rule | The file owns its rules. | DES-270 |
| Org that applied a pack before the templates | `outdated`; Update pack swaps the rules | Existing orgs move when an admin asks, not on deploy. | DES-270 |

Skip reasons: `agent_only` (no sidecar half: Redis, Kubernetes, AWS, masking,
access and analyzer rules of the pack), `config_file`, `not_for_protocol`
(template written for other protocols), `refused_on_listener` (the sidecar's
own checks), `analyzer_conflict` (one analyzer rule per lane),
`over_plan_limit`.

## Must stay true

| Invariant | Held by |
|---|---|
| Every pack guardrail is a catalog template; HIPAA and SOC 2 templates carry the tag. | `gateway/services/protection_profiles_test.go` |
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
- Two pack rules got narrower when they moved to templates: Destructive DDL
  no longer blocks ALTER TABLE, and Dangerous shell blocks `rm -rf` only.
- Moving from Manual to a pack tags every Resource and sidecar again, opted
  out or not, as it did before for Resources.

## Gaps and open questions

- The CLI and the TUI do not show the pack yet.
- Pack masking, access and analyzer rules have no sidecar half. A sidecar
  masks only with the rules bound to it.

## Where it lives in code

- Pack contents: `gateway/services/protection_profiles_catalog.go`, `protection_profiles.go`.
- Sidecar attributes: `gateway/models/sidecar_attributes.go`, `gateway/services/sidecarattributes.go`, `sidecarlisteners.go` (new listeners).
- Served document: `composeDocument` in `gateway/api/sidecar/sidecar.go`; route `PUT /sidecars/:nameOrID/attributes` in `gateway/api/sidecar/attributes.go`.
- Web: `webapp_v2/src/pages/Sidecars/sections/CompliancePack.jsx`, `AttributesRow.jsx`, `AttributesModal.jsx`, `features.js`.
