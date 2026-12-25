# Sidecar default guardrails: from a new listener to a protected lane

## Goal

An admin adds a listener and the lane is protected at once, with no rule to
write. Success: the most destructive, irreversible call of the protocol is
refused from the first statement. We optimize for zero inputs.

## The path

1. Add a listener (web forms, the sidecar's "Edit as YAML" page, API or
   `hoop start sidecar`), or move a sidecar's config file to Hoop: every
   listener of the file is new to the plane. The YAML page lists the bound
   rules beside the text after the save; they are not in the text.
2. The control plane binds the protocol's default guardrail to it. The TUI
   writes the same rules into the config file.
3. Optional: Guardrails > Create, or the listener's Guardrails > Add. Pick a
   template from the gallery (filter by protocol, what it protects against, or
   compliance). Pick listeners, and Resource Roles when the org runs agents.
   One click adds it; Customize opens the form with the same picks.

## Defaults and why

One catalog holds the defaults: `sidecar/guardrails/templates.json`. The TUI,
the control plane and the web read it. The reason ships in each template's
`why`.

| Protocol | Default | Why |
|---|---|---|
| Postgres, MySQL, SQL Server, Oracle, ClickHouse | Block DROP and TRUNCATE | One statement erases a table and its data, with no undo. Apps rarely need either at run time. |
| MongoDB | Block drops | A drop erases a collection or database with its indexes, with no undo. |
| Redis, Valkey | Block FLUSHALL, FLUSHDB, DEBUG and SHUTDOWN | A flush erases every key in one command, with no undo. The other two stop the server. |
| HTTP | Block DELETE | Removes data in one call. Most agents and apps only read and create. |
| SSH | Block file removal | Removing a file over SFTP is permanent. Copying files rarely needs it. |
| MCP | Block delete tools | An agent that calls one by mistake removes data no one asked it to remove. |
| Spanner | Block DropDatabase | Deletes the database and all its data in one call, with no undo. |
| gRPC | None | Its methods are the service's own, so no rule fits every service. |

| Setting | Default | Why |
|---|---|---|
| Which listeners | A listener new to this write only, or one whose protocol changed | Removing the default must stick without a column that remembers it. A new protocol needs its own default. |
| Free plan | The first listener only | The free plan runs one guardrail rule per sidecar. A second default would make the write fail. |
| Free plan rule count | An unedited default does not count | The plane added it, not the admin, as with the managed rulepacks. An edit to either half makes it count, and must fit the limit. |
| Free plan sidecar slot | The default keeps it | The sidecar counts every rule it runs, the bound default too. The YAML editor refuses a text that adds a guardrail rule beside it, on the line of the listener the default is bound to; binding a rule from its page is refused too. |
| Org rule of the default's name | Bound as it is saved; none if it has no sidecar rule, the sidecar refuses it on the lane, or Hoop manages it | The admin's edit wins. An empty rule would look like protection and enforce nothing; a refused one would stop the sidecar's next load. |
| Lane with guardrails (its own, bound, inherited top-level), or `rules: []` | No default | The admin already decided. |
| Sidecar on its config file | No default | The file owns its rules. |
| Listener removed, or its protocol changed | Its default binding goes with it | The plane bound it unasked, so it must not block the change. Other rules still block it. A listener the write did not change keeps every binding. |
| Template protocols | Every protocol where the rule does something | The web app disables a listener of another protocol, with the reason. One template per rule: the SQL engines share one. |

## Must stay true

| Invariant | Held by |
|---|---|
| Every template passes the sidecar's own rule checks. | `sidecar/guardrails/catalog_test.go` |
| Every template says what it protects against. | `sidecar/guardrails/catalog_test.go`, `webapp_v2/test/guardrailCatalog.test.js` |
| One default per protocol, as in the table. | `sidecar/guardrails/catalog_test.go`, `webapp_v2/test/guardrailCatalog.test.js` |
| A new listener gets its default; a removed default does not come back. | `gateway/api/sidecar/defaults_db_test.go` |
| The free plan gets one default per sidecar. | `gateway/api/sidecar/defaults_db_test.go` |
| Moving a config file to Hoop binds the default to a bare lane only. | `gateway/api/sidecar/defaults_db_test.go`, `handover_test.go` |
| Removing a listener with a default is not refused; a rename gets it again. | `gateway/api/sidecar/defaults_db_test.go` |
| A protocol change swaps the default; an emptied rule is not bound. | `gateway/api/sidecar/defaults_db_test.go` |
| An unedited default does not count toward the free plan. | `gateway/services/sidecardefaults_test.go` |
| The YAML editor refuses a rule the bound default puts over the free plan, and stores nothing. | `gateway/api/sidecar/yaml_db_test.go` |
| An unchanged listener keeps a hand binding; a refused or managed rule is not bound. | `gateway/api/sidecar/defaults_db_test.go` |
| Each protocol a template lists denies a real statement. | `sidecar/guardrails/catalog_test.go` |
| The TUI writes the catalog default. | `client/cmd/sidecartui` tests |

## Trade-offs we accepted

- The gallery has no "Default" tag: it did not say what a template is for. The
  template's details say which listeners get it.
- A renamed listener is a new listener: it gets the default again, even if
  the admin removed it from the old name.
- Compliance tags come from the compliance report and the protection
  profiles. The GDPR tags on the PII templates are our inference.

## Gaps and open questions

- The forms' PUT stores a guardrail rule that the bound default puts over the
  free plan. The check-in then refuses the document, and a restarted sidecar
  opens no listener. The YAML editor and the rule's page refuse it.
- `guardrails: {rules: []}` on a listener with a bound rule does not turn the
  bound rule off: composition adds bound guardrails to the listener's own.
  The YAML editor stores it as written. The mask opt-out, which composition
  replaces, is refused there.
- The CLI has no gallery yet. It can read the same catalog.
- Terraform (terraform-provider-hoop): `bound_rules` does not mark a binding
  the plane made, so the provider still refuses to remove a listener that has
  only its default. A Terraform rule named like a default gets new listeners.

## Where it lives in code

- Catalog: `sidecar/guardrails/` (`templates.json`, `catalog.go`).
- Binding: `gateway/services/sidecardefaults.go`, called from `gateway/api/sidecar/sidecar.go`.
- TUI: `client/cmd/sidecartui/wizard_editors.go`.
- Web: `webapp_v2/src/features/GuardrailCatalog/`, `pages/Guardrails/Gallery/`, `pages/Sidecars/sections/TemplatePicker.jsx`.
