<!-- lead:brief -->
# <Project>: brief

## Context

<What exists today, in 3 lines. The modules, the journey file, the past decision that matters.>

## Problem

<The pain, who has it, how often, what it costs them. No solution here.>

## Evidence

| Signal | Source | Date | Tag |
|---|---|---|---|
| <a quote, a number, a ticket> | <customer request, Intercom, Slack, meeting, code> | <YYYY-MM-DD> | <verified, inferred or unverified> |

Not read: <each source this session could not reach>.

## Hypothesis

If we <change>, then <who> will <behaviour>, and <metric> moves from <now> to <target>.

## Flow

<The path the user takes today, then the path they should take. Shortest first.>

## Success metric

- **Number**: <what is counted>
- **Target and date**: <value> by <YYYY-MM-DD>
- **Read at**: <event name in `gateway/analytics/events.go`, a query, a count of customers>. "Not
  instrumented" is an answer, and becomes a requirement.
- **Stop if**: <the signal, and the date, that end the project>

## Acceptance sketch

<3 to 5 lines a stakeholder can agree with. Not EARS yet: the spec does that.>

## People

| Person | Role | Decides | Asked through |
|---|---|---|---|
| <name> | <founder, design lead, eng lead, customer, reviewer> | <the decision that is theirs> | <Slack, Linear, a meeting> |

## Unknowns

| # | Unknown | Closes with | Status |
|---|---|---|---|
| U1 | <what we do not know> | <investigate, bench, proto, or ask a named person> | open |

## Size and risk

<S, M or L. The modules. The riskiest contract it touches: wire, sidecar config, migration, auth.>
