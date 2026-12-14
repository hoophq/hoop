# Sidecar default data masking: from a new listener to masked results

Status: approved by Isabel (DES-268). DES-270 applies it to every new sidecar.

## Goal

An admin adds a listener and the most sensitive data in the results is
masked at once, with no rule to write. Success: a contact address, a card
number or a credential never reaches the agent in clear text, and no
ordinary business value is masked by mistake. We optimize for zero inputs
and zero false positives.

## The path

1. Add a listener (web, API or `hoop start sidecar`).
2. The listener gets one default mask rule, `Hoop default`. The control
   plane binds it; the TUI writes it into the config file.
3. Optional: Data Masking > edit the rule, add types, or remove it.

## Defaults and why

One rule, with seven types. One rule because the free plan runs one mask
rule per sidecar, and a rule can name many types.

| Type | Why | Source |
|---|---|---|
| `EMAIL_ADDRESS` | Personal data under GDPR and LGPD, and in almost every app database. Its shape is exact, so it does not hit business values. It was the TUI default before. | DES-268 |
| `CREDIT_CARD` | PCI DSS forbids showing a full card number. A leak costs fines and reissue. A Luhn check confirms each match. | DES-268 |
| `IBAN_CODE` | A bank account in clear text helps fraud. A mod-97 check confirms each match. | DES-268 |
| `AWS_ACCESS_KEY` | A leaked key gives access to the customer's cloud. Its prefix is fixed, so it does not hit business values. | DES-268 |
| `JWT` | A token in a log or a session row lets the reader act as that user. The engine decodes the header, it does not guess from the shape. | DES-268 |
| `PRIVATE_KEY` | A private key opens servers and signs as the customer. A PEM block cannot be a business value. | DES-268 |
| `PHONE_NUMBER` | Personal data under GDPR and LGPD, and in most customer tables. | DES-268 |

| Setting | Default | Why |
|---|---|---|
| Strategy | `redact` | The agent sees `[REDACTED:CREDIT_CARD]`, so it knows what was there and can explain it. It also fails towards showing less. |
| Strategy on SSH | `mask` | An SSH lane rewrites bytes in place, so the value must keep its length. `mask` is the one strategy it accepts. |
| gRPC, Spanner | No default | They mask only through `grpc.descriptors`, which no default can supply. |
| MCP | No default | An MCP lane does not mask yet. |
| Lane with mask rules, or `mask.rules: []` | No default | The admin already decided. |
| Sidecar on its config file | No default from the plane | The file owns its rules. |

### Types we left out, and why

| Type | Why not |
|---|---|
| `US_SSN`, `ABA_ROUTING`, `US_ITIN`, `AU_TFN`, `AU_ACN` | Noisy: they match 2% to 32% of random 9-digit order ids (`alcatraz.Noisy`). A default that masks order ids breaks the agent's work. Mask them per column. |
| `URL`, `DATE_TIME` | Every HTTP body has a URL and every row has a timestamp. Masking them hides most of the result. |
| `IP_ADDRESS` | Ops and security queries need it. Personal data in some cases only. |
| Country ids (`BR_CPF`, `IN_AADHAAR`, `UK_NINO` and others) | Each fits one market. They go in a per-country template, not in every sidecar. |
| `BR_CNPJ`, `IT_VAT_CODE`, `AU_ABN` | Company ids. They are public. |
| `PERSON`, `LOCATION`, `ORGANIZATION`, `NRP` | Need the NER model (`pii.ner`), which a new sidecar does not have. A default that refuses to load is worse than none. |
| `US_PASSPORT`, `US_BANK_NUMBER` | Weak patterns; the engine drops them below its 0.4 threshold. |

## Must stay true

Open items until DES-270 adds the checks.

| Invariant | Held by |
|---|---|
| The default rule names exactly the seven types above, and none from `alcatraz.Noisy`. | Open (DES-270) |
| The default is one rule, so it fits the free plan. | Open (DES-270) |
| An SSH lane gets `mask`; gRPC, Spanner and MCP get no rule. | Open (DES-270); today `newDraft` in `client/cmd/sidecartui/wizard_editors.go` |
| The default loads with no `pii.ner` block. | Open (DES-270) |

## Trade-offs we accepted

- `PHONE_NUMBER` has no checksum. It can match a long digit string in a
  format like a phone number. We accept it: phone numbers are in most
  customer tables, and the cost of a leak is higher.
- `redact` changes the value's length and type. A client that parses a
  masked column as a number gets text. The admin can change the strategy.
- No per-country id by default. A Brazilian customer must add `BR_CPF`.

## Gaps and open questions

- A per-country template set (Brazil, US, EU, India) for the gallery.

## Where it lives in code

- Engine and types: `sidecar/pii/alcatraz/` (`alcatraz.go`, `secrets.go`).
- Free-plan cap: `sidecar/daemon/limits.go`.
- TUI default today: `client/cmd/sidecartui/wizard_editors.go` (`newDraft`).
- Control plane binding (guardrails only today): `gateway/services/sidecardefaults.go`.
