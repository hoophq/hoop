# lead

A Claude Code plugin for spec-driven work on a hoop feature.

The spec is born early, full of gaps. The work is to fill them. Each filled gap is evidence. When
no gap is left, evidence holds the decision and the build starts.

It is opt-in. It changes nothing in `.claude/settings.json` and no team skill. The build stays
with the team's own loop: `/shape` cuts tickets, `/build-ticket` builds each one.

## Three skills

| Command | Fills | With |
|---|---|---|
| `/lead:spec` | The spec itself: the problem and its number, the gaps, the decision, the requirements, the deliveries. `/lead:spec page` makes the one-page version. | What the user says, and the code |
| `/lead:market` | `Market` and `Our product` | How each product in the market does it, against what hoop's code has, lacks, allows and prevents |
| `/lead:proto` | `Proposals` | Two to four proposals that differ in one named dimension, each with a throwaway prototype and its capture |

## One spec, two readers

| | `spec.md`, for agents | `page.md`, for people |
|---|---|---|
| Size | No limit | One page, 400 words |
| Holds | Everything: full sources, rejected proposals, constraints, requirements | The decision, the strongest arguments, what is open |
| Evidence | Cited in full: file, command, link, date | Shown: the capture, the number, the short table |
| Written by | The skills, as gaps close | Made from the spec. Nobody edits it by hand. |

The spec is the single source of truth. The page says nothing the spec does not hold: a page whose
spec changed is stale, and the check refuses it.

## The spec

| Section | Holds |
|---|---|
| Problem | Who has the pain, and the number that will say it worked |
| Market | Does the feature exist? Who does it, how, standard or differentiator |
| Our product | What hoop has, what is missing, what its architecture allows and prevents |
| Proposals | Two to four ways, each with its prototype, cost and what it proves |
| Decision | The chosen proposal and its arguments, each one pointing at evidence. The user's. |
| Requirements | What must be true, testable, each with a permanent ID |
| Constraints | hoop's own: old sidecars, old agents, the deploy window, flags, migrations |
| Deliveries | Small deliveries, the thinnest complete flow first. Each requirement is in exactly one. |
| Open | The gaps: what is not known, what fills it, what it blocks |
| Evidence | One row for each thing a claim points at: a source, code, a capture, a measure, a person's words |

The user decides. Other people are sources: they unblock, explain the business, react to a flow.
Their words are evidence. Nobody else approves the spec.

## What is enforced, not asked

| Status | The gate refuses the spec unless |
|---|---|
| `open` | Every ID is unique, every evidence reference exists, every evidence file is on disk, a closed gap names its evidence |
| `decided` | It has a number, the market, our product, two proposals or more, a chosen one, arguments that cite evidence, no gap that blocks the decision, and the user's own words |
| `ready` | Requirements are testable (EARS, no vague word), every constraint is answered, every requirement is in exactly one delivery, no gap blocks the build |

`scripts/validate_spec.py` is the gate, and `--next` prints what to do next.
`scripts/check_page.py` checks the page: its size, its stamp, that every line of a list cites
evidence the spec holds, that its decision is the spec's, and that its images exist. The skills
run both. A hook also runs them on every edit, where the session loads plugin hooks. The `cold-reader` agent reads what a script cannot: is the page clear, what
can be cut, does the spec contradict the code.

Tests: `python3 scripts/validate_spec_test.py`, `python3 scripts/check_page_test.py`,
`bash hooks/hooks_test.sh`.

## Install

- **Your account, every surface**: upload this folder at claude.ai/customize/plugins.
- **One local session**: `claude --plugin-dir .claude/plugins/lead`

Needs `python3`, standard library only.

## Not decided yet

- Where a spec folder is kept so that other people and other sessions reach it. Today it is a
  folder on the machine, `${LEAD_HOME:-$HOME/lead}/<slug>/`, and a cloud session loses it when it
  ends.
- How the page is published.
- Where the build runs so that agents can start the stack and test.

## Credits

The spec method adapts ideas from
[tlc-spec-driven](https://github.com/tech-leads-club/agent-skills/tree/main/packages/skills-catalog/skills/(development)/tlc-spec-driven)
by Felipe Rodrigues (Tech Leads Club, CC-BY-4.0): EARS requirements that start with their ID,
decisions recorded in the person's words, a cold read before the build, vertical slices, and
deterministic gates before a human reviews. The text, the scripts and the hoop rules here are new.
