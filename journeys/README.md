# User journeys

A journey is a path a user takes that the business depends on: first setup,
first value, the step where trials convert. One file per journey. Each file
says what the user does today, which defaults they get, and why.

This is the place for product rationale. Code comments say how; a journey says
why the product behaves this way, so the next person or agent can change it on
purpose and not by accident.

## Rules

- A journey file is living. The PR that changes a step or a default of a
  journey updates its file. A reviewer refuses the PR if it does not.
- Write the reason as a business reason: who it helps, what it costs, which
  trade-off we accepted. "The code does X" is not a reason.
- Each "Must stay true" line names the test or check that holds it. A line
  with no check is an open item, not a guarantee.
- Name the decision's source: a PR, a ticket ID, or the person who decided.
  Never a Linear URL.
- Write in ASD-STE100 Simplified Technical English. Short.

## Template

```markdown
# <Journey>: <from where> to <the value the user gets>

## Goal
Who the user is, what success is, and the number we optimize.

## The path
The steps today, shortest path first.

## Defaults and why
| Setting | Default | Why | Source |

## Must stay true
Each invariant, and the test that holds it.

## Trade-offs we accepted

## Gaps and open questions

## Where it lives in code
```

## Journeys

| Journey | File |
|---|---|
| Sidecar with AI Analyzer: from zero to the first verdict | [sidecar-with-ai-analyzer.md](sidecar-with-ai-analyzer.md) |
| Sidecar default guardrails: from a new listener to a protected lane | [sidecar-default-guardrails.md](sidecar-default-guardrails.md) |
| Sidecar default data masking: from a new listener to masked results | [sidecar-default-data-masking.md](sidecar-default-data-masking.md) |
