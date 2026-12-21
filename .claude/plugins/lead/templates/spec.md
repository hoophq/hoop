<!-- lead:spec -->
# <Feature>: spec

**Status**: open

## Problem

<Who has the pain, how often, and what it costs them. No solution here.>

**Number**: <what is counted, the target and the date, and where it is read>

## Market

<One line: the feature exists in the market, exists in part, or does not exist.>

| Who | How they do it | Standard or differentiator | Evidence |
|---|---|---|---|
| <product> | <the mechanism, not the marketing> | <standard, differentiator or absent> | E1 |

## Our product

| | What | Evidence |
|---|---|---|
| Have | <what exists today that the feature can stand on> | E1 |
| Missing | <what the feature needs and hoop does not have> | E1 |
| Allows | <what our architecture makes possible that the market's does not> | |
| Prevents | <what our architecture makes hard or impossible> | |

## Proposals

### P1: <name>

- **What**: <one paragraph: what a user gets, and how it works>
- **Differs in**: <the one dimension that separates the proposals>
- **Prototype**: <the evidence ID of its capture, or "not built - reason">
- **Cost**: <S, M or L; the modules; the riskiest contract it touches>
- **Proves**: <what the prototype showed>
- **Does not prove**: <what it leaves open>

### P2: <name>

- **What**: <one paragraph>
- **Differs in**: <the same dimension, the other value>
- **Prototype**: <the evidence ID of its capture, or "not built - reason">
- **Cost**: <S, M or L; the modules; the riskiest contract it touches>
- **Proves**: <what the prototype showed>
- **Does not prove**: <what it leaves open>

## Decision

**Chosen**: <the proposal number, when the decision is made>

- A1 <one argument for the chosen proposal, one sentence> - <evidence IDs>

**Rejected**:

- <proposal number>: <why not> - <evidence IDs>

## Requirements

- **ABC-01** WHEN <trigger> THE <system> SHALL <response with a value a test can assert>
- **ABC-02** IF <unwanted condition> THEN THE <system> SHALL <response>
- **ABC-03** WHILE <state> THE <system> SHALL <behaviour during that state>
- **ABC-04** WHERE <flag or capability is present> THE <system> SHALL <behaviour>
- **ABC-05** THE <system> SHALL <invariant that always holds>

## Constraints

| Dimension | Answer | Requirement |
|---|---|---|
| Sidecar or gateway | <which product gets it, and why> | |
| Old sidecars | <what a released sidecar does with this> | |
| Old agents | <what a released agent does with this> | |
| Deploy window | <what main's code does on the migrated data> | |
| Feature flag | <yes with name and default, or no> | |
| Migration | <yes or no> | |
| Env var | <name, or no> | |
| API | <routes and roles, or no> | |
| Analytics event | <the event that feeds the number> | |
| License | <free tier, Enterprise, or both> | |
| Roles | <standard, admin, auditor: who can do what> | |
| Journeys | <the journey file it changes, or none> | |
| ADR | <needed or not, and why> | |
| Docs | <what a user must read to use this> | |

## Deliveries

| # | Delivery | Requirements | Flag |
|---|---|---|---|
| D1 | <the thinnest complete flow, end to end> | <requirement IDs> | <flag name, or none> |

## Open

| # | Gap | Filled by | Blocks | Status |
|---|---|---|---|---|
| G1 | <what is not known> | <market, proto, code, measure, or ask a named person> | <decision, build or nothing> | open |

## Evidence

| # | Shows | Kind | Where |
|---|---|---|---|
| E1 | <one line: what it shows> | <source, code, capture, measure or words> | <link and date; file:line; a file in evidence/; "their words" - name, date> |
