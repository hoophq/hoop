# Sidecar default data masking: from a new listener to masked results

## Goal

An admin adds a listener and the most sensitive data in the results is
masked at once, with no rule to write. Success: a contact address, a card
number or a credential never reaches the agent in clear text, and no
ordinary business value is masked by mistake. We optimize for zero inputs
and zero false positives.

## The path

1. Add a listener (web forms, the sidecar's "Edit as YAML" page, API or
   `hoop start sidecar`), or move a sidecar's config file to Hoop: every
   listener of the file is new to the plane. The YAML page lists the bound
   rules beside the text after the save; they are not in the text.
2. The control plane binds the protocol's default mask rule to it. The TUI
   writes the same rule into the config file.
3. Optional: Data Masking > Create. Pick a template from the gallery (filter
   by region or compliance). Pick listeners, and Resource Roles when the org
   runs agents. One click adds it; Customize opens the form with the same picks.
   The gallery leaves out the default (title "Hoop"): the plane binds it. A
   template the org has shows "Added" beside its title.

## Defaults and why

One catalog holds the defaults and the templates:
`sidecar/masking/templates.json`. The TUI, the control plane and the web read
it. The reason ships in each template's `why`. Source: DES-268, approved by
Isabel.

The default is one rule with seven types. One rule because the free plan runs
one mask rule per sidecar, and a rule can name many types.

| Type | Why |
|---|---|
| `EMAIL_ADDRESS` | Personal data under GDPR and LGPD, and in almost every app database. Its shape is exact, so it does not hit business values. It was the TUI default before. |
| `CREDIT_CARD` | PCI DSS forbids showing a full card number. A leak costs fines and reissue. A Luhn check confirms each match. |
| `IBAN_CODE` | A bank account in clear text helps fraud. A mod-97 check confirms each match. |
| `AWS_ACCESS_KEY` | A leaked key gives access to the customer's cloud. Its prefix is fixed, so it does not hit business values. |
| `JWT` | A token in a log or a session row lets the reader act as that user. The engine decodes the header, it does not guess from the shape. |
| `PRIVATE_KEY` | A private key opens servers and signs as the customer. A PEM block cannot be a business value. |
| `PHONE_NUMBER` | Personal data under GDPR and LGPD, and in most customer tables. |

| Protocol | Default | Why |
|---|---|---|
| Postgres, MySQL, SQL Server, Oracle, ClickHouse, MongoDB, HTTP | `hoop-default`, strategy `redact` | The agent sees `[REDACTED:CREDIT_CARD]`, so it knows what was there and can explain it. It also fails towards showing less. |
| SSH | None, and no template. An admin writes an SSH mask rule (strategy `mask`) | SSH masking refuses an upload that holds a match and transfers over 64 MiB, closes the stream on a match with non-ASCII text, and can miss a value split across terminal reads. An admin opts in knowing that. |
| gRPC, Spanner | None | They mask only through `grpc.descriptors`, which no default can supply. |
| MCP, ICA | None | They do not mask. |

| Setting | Default | Why |
|---|---|---|
| Which listeners | A listener new to this write only, or one whose protocol changed | As the guardrail default: removing it sticks without a column that remembers it. |
| Free plan | The first listener only | The free plan runs one mask rule per sidecar. A second default would make the write fail. The guardrail default has its own cap, so the first listener gets both. |
| Free plan rule count | An unedited default does not count | The plane added it, not the admin. An edit to either half makes it count, and must fit the limit. |
| Free plan sidecar slot | The admin's rule takes it | The default holds the sidecar's one mask slot. An admin rule bound to another listener of that sidecar unbinds the unchanged default from it. A mask rule in the YAML editor's text does not: the editor refuses it, on the line of the listener the default is bound to. On that listener the default would replace the rule; on another, the two are over the plan. |
| Kill switch | `experimental.sidecar_default_masking`, on | Off, new listeners get no mask default; bound ones keep it. |
| Org rule of the default's name | Bound as it is saved; none if it has no sidecar half, Hoop manages it, or the lane refuses it | The admin's edit wins. A rule with no sidecar half masks nothing on a lane. |
| Lane that masks (bound rules, its own block, an inherited top-level block), or `mask: {rules: []}` | No default | The admin already decided. |
| Sidecar whose `pii` section leaves out a default type (`entities` or `ignored`) | No default | The sidecar refuses a mask rule that names a type its detector does not run, and with it the whole document. |
| Sidecar on its config file | No default from the plane | The file owns its rules. |
| Listener removed, or moved to a protocol the default does not run | Its default binding goes with it | The plane bound it unasked, so it must not block the change. |

### Gallery templates (by region)

None of them is bound by default. Each one fits one market.

| Template | Types | Why |
|---|---|---|
| Brazil personal IDs | `BR_CPF`, `BR_RG`, `BR_CNH`, `BR_PIS`, `BR_CNS`, `BR_TITULO_ELEITORAL`, `BR_PIX_KEY` | LGPD. CNPJ stays visible: it is public. |
| United States personal IDs | `US_SSN`, `US_ITIN`, `US_DRIVER_LICENSE`, `US_PASSPORT`, `ABA_ROUTING` | Identity theft. Carries a notice: these match some 9-digit order ids. |
| United Kingdom personal IDs | `UK_NINO`, `UK_NHS` | UK GDPR. |
| European Union personal IDs | Italian, Spanish, Polish and Finnish national IDs | GDPR. |
| India personal IDs | `IN_AADHAAR`, `IN_PAN`, `IN_PASSPORT`, `IN_VOTER` | DPDP Act. |
| Australia personal IDs | `AU_TFN`, `AU_MEDICARE` | Privacy Act. Carries a notice: the TFN matches some order ids. |
| Asia personal IDs | `CN_ID_CARD`, `KR_RRN`, `SG_FIN`, `TH_TNIN` | Each country's privacy law. |

### Types we left out of the default, and why

| Type | Why not |
|---|---|
| `US_SSN`, `ABA_ROUTING`, `US_ITIN`, `AU_TFN`, `AU_ACN` | Noisy: they match 2% to 32% of random 9-digit order ids (`alcatraz.Noisy`). A default that masks order ids breaks the agent's work. They are in the regional templates, with a notice. |
| `URL`, `DATE_TIME` | Every HTTP body has a URL and every row has a timestamp. Masking them hides most of the result. |
| `IP_ADDRESS` | Ops and security queries need it. Personal data in some cases only. |
| Country ids | Each fits one market. They are in the regional templates. |
| `BR_CNPJ`, `IT_VAT_CODE`, `AU_ABN` | Company ids. They are public. |
| `PERSON`, `LOCATION`, `ORGANIZATION`, `NRP` | Need the NER model (`pii.ner`), which a new sidecar does not have. A default that refuses to load is worse than none. |
| `US_PASSPORT` in the default, `US_BANK_NUMBER` | Weak patterns; the engine drops `US_BANK_NUMBER` below its 0.4 threshold. |

## Must stay true

| Invariant | Held by |
|---|---|
| The default names exactly the seven types, strategy `redact`; no template runs on SSH. | `sidecar/masking/catalog_test.go`, `webapp_v2/test/maskingCatalog.test.js` |
| Every protocol that can mask has a default, except gRPC and Spanner. | `sidecar/masking/catalog_test.go` |
| Every template is one rule, so it fits the free plan. | `sidecar/masking/catalog_test.go` |
| Every template compiles with no `pii.ner`; a noisy type carries a notice; the default names no noisy type. | `sidecar/pii/alcatraz/catalog_test.go` |
| The default masks each of its types and leaves order ids, SKUs and timestamps alone. | `sidecar/pii/alcatraz/catalog_test.go` |
| A new listener gets the default; a removed default does not come back. | `gateway/api/sidecar/masking_defaults_db_test.go` |
| The free plan gets one mask default per sidecar. | `gateway/api/sidecar/masking_defaults_db_test.go` |
| A lane that masks or opts out gets none; an emptied rule is not bound; an edited one is bound as saved. | `gateway/api/sidecar/masking_defaults_db_test.go` |
| A protocol change keeps or swaps the default; a removal takes it. | `gateway/api/sidecar/masking_defaults_db_test.go` |
| Moving a config file to Hoop binds the default. | `gateway/api/sidecar/masking_defaults_db_test.go` |
| A narrowed detector gets no default. | `gateway/api/sidecar/masking_defaults_db_test.go`, `gateway/services/sidecardefaults_mask_test.go` |
| A detector narrowed later unbinds the default. | `TestNarrowingTheDetectorUnbindsTheMaskDefault` |
| The admin's own mask rule on a lane replaces the default there. | `TestTheAdminsMaskRuleDisplacesTheDefault`, `TestTheAdminsRuleDisplacesTheDefault` |
| A write is refused when a lane's rules claim one entity twice, or one the detector does not run. | `TestValidateComposedMasks` |
| An admin rule on a free sidecar takes the default's slot. | `TestTheAdminsRuleTakesTheFreeSlotFromTheDefault` |
| The YAML editor refuses a rule the bound default puts over the free plan, and stores nothing. | `gateway/api/sidecar/yaml_db_test.go` |
| The YAML editor refuses a listener's own mask block, or its `rules: []`, that a bound rule replaces, and a top-level mask block that bound rules keep from every listener, on any plan. | `gateway/api/sidecar/yaml_db_test.go` |
| The gallery leaves out the default. | `webapp_v2/test/maskingCatalog.test.js` |
| Picked Resource Roles get the template's types; types Presidio cannot detect are named. | `webapp_v2/test/maskingCatalog.test.js` |
| The gallery selects no listener for the admin. | `webapp_v2/src/pages/Features/DataMasking/Gallery/index.jsx` |
| An unedited default does not count toward the free plan; an edit makes it count (REST and MCP). | `gateway/api/sidecar/masking_defaults_db_test.go`, `gateway/api/mcpserver/rules_sidecar_db_test.go`, `gateway/services/sidecardefaults_mask_test.go` |
| The TUI writes the catalog default. | `client/cmd/sidecartui/wizard_test.go` |

## Trade-offs we accepted

- `PHONE_NUMBER` has no checksum. It can match a long digit string in a
  format like a phone number. We accept it: phone numbers are in most
  customer tables, and the cost of a leak is higher.
- `redact` changes the value's length and type. A client that parses a
  masked column as a number gets text. The admin can change the strategy.
- No country id by default. A Brazilian customer adds the Brazil template.
- SSH gets no default. Its masking can refuse ordinary transfers, so a new
  SSH listener is not masked until an admin writes an SSH mask rule.

## Gaps and open questions

- The forms' PUT stores a listener's own mask rule that the default bound to
  another listener puts over the free plan. The check-in then refuses the
  document, and a restarted sidecar opens no listener. The YAML editor refuses
  it.
- The listener's Data Masking dialog has no Templates tab yet (the Guardrails
  dialog has one). The gallery is on Data Masking > Create.
- The CLI has no gallery yet. It can read the same catalog.
- A sidecar older than a template's entity types refuses the whole document.
  The seven defaults predate the rename to `sidecar/`; check a regional
  template's types before binding it to an old sidecar.

## Where it lives in code

- Catalog: `sidecar/masking/` (`templates.json`, `catalog.go`).
- Engine checks: `sidecar/pii/alcatraz/catalog_test.go`.
- Binding: `gateway/services/sidecardefaults_mask.go` (`BindDefaultsTx` runs both kinds), called from `gateway/api/sidecar/sidecar.go`.
- Free plan count: `gateway/api/datamasking/datamasking.go` (`CountedOSSRules`).
- TUI: `client/cmd/sidecartui/wizard_editors.go` (`newDraft`).
- Web: `webapp_v2/src/features/MaskingCatalog/`, `pages/Features/DataMasking/Gallery/`.
