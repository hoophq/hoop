---
name: spec
description: Write the specification of a hoop project before any code - testable requirements in EARS form with permanent IDs, what must never happen, the third-party behaviour it relies on, and hoop's own constraints (old sidecars, old agents, flags, migrations) - pass a deterministic gate, have it read cold, and record each approval in the approver's words. Use after /lead:start, when the unknowns are closed, and before /shape. Use it also to change an approved spec.
argument-hint: [project]
---

# Specify

Input: a dossier with a brief. Output: `spec.md`, approved by the people the brief names, ready for
`/shape`.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

The spec freezes what must be true. It does not say how to build it.

## 1. Check that the ground is ready

Read `brief.md`. Each unknown that closes with `investigate`, `bench` or `proto` is `closed`, or
the user accepts it open: then it becomes a row of `## Open questions`. If the brief has no success
metric, stop and say so. Do not invent one.

## 2. Draft

From `${CLAUDE_PLUGIN_ROOT}/templates/spec.md`. Keep its first line: the gate finds the spec by it.

- **Requirements** use EARS. One behaviour, one ID, one `SHALL`, a value a test can assert.

  | Pattern | Form | For |
  |---|---|---|
  | Event | WHEN `<trigger>` THE `<system>` SHALL `<response>` | A response to an event |
  | State | WHILE `<state>` THE `<system>` SHALL `<response>` | Behaviour during a state |
  | Optional | WHERE `<flag or capability>` THE `<system>` SHALL `<response>` | Behind a flag or a license |
  | Unwanted | IF `<condition>` THEN THE `<system>` SHALL `<response>` | Errors, limits, a refused request |
  | Always | THE `<system>` SHALL `<response>` | An invariant |

- **IDs**: a prefix of 2 to 5 letters for the project, then a number: `LSH-01`. Permanent.
- An edge case is a requirement: empty, huge, concurrent, unauthorised, the dependency is down.
- **Out of scope** names what a reader would expect and will not get.

## 3. The hoop sweep

Read `${CLAUDE_PLUGIN_ROOT}/references/hoop-sweep.md`. Fill each row of `## Hoop constraints` from
the code, with the requirement that carries it, or `n/a - <reason>`. Ask the user about the feature
flag: that decision is theirs.

## 4. Ask what must never happen

Once, with your own list as the recommendation: a user sees data that is not theirs, a released
sidecar refuses its config, a query runs unmasked, a session is lost. Each one is a row of
`## Must never` with the requirement whose test fails if it happens.

## 5. Verify what the outside does

Each third-party behaviour the spec relies on is a row of `## External behavior`, with how it is
known: `sandbox`, `test`, `production`, `doc` or `vendor support`. An `assumed` row does not pass
the gate: verify it with `/lead:investigate`, or make it a blocking open question.

## 6. Ask the decisions

Facts you look up. Decisions you ask. Put every gray area that belongs to the user in one message,
each with your recommendation. Write each reply in `## Answers` in the turn it arrives: the words,
verbatim, with name and date, and the requirement it changes.

A decision that belongs to another person is a row of `## Open questions` with its owner, your
default and whether it blocks. `/lead:present spec` carries it to that person.

## 7. Pass the gate

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/validate_spec.py" "<dossier>/spec.md"
```

Fix until it exits 0. Then set `**Status**: ready`. From here a hook runs the gate on every edit.

Then read the request and the brief again, one sentence at a time. Each sentence lands on a
requirement, an `Out of scope` row or an open question. A sentence that lands nowhere is the
requirement that goes missing.

## 8. Have it read cold

Call the `lead:cold-reader` agent with the path of `spec.md` and nothing else: not the chat, not
your reasons. Close each finding as fixed, contested with a `file:line`, or raised as an open
question. One round.

## 9. Present, and stop

Show the spec: the blocking questions first, then the defaults you picked for the user to correct.
Approval belongs to the people the brief names. When one approves, write
`**Approved**: <YYYY-MM-DD> - <name>: "<their words>"` under the title. When the last one approved
and no question blocks, set `**Status**: approved` and `Phase: build`. Save.

Never write an approval nobody gave. The gate refuses an approval on a spec that does not pass.

## 10. Hand to the build

Run `/shape` on the Linear project, with the spec as the source. Tell it:

- each `Definition of done` item starts with the requirement ID it proves,
- each ticket's `Constraints` come from `## Hoop constraints`,
- each requirement is proven by a test whose name carries its ID.

Then check that every ID is in exactly one ticket:

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/validate_spec.py" --ids "<dossier>/spec.md"
```

An ID in no ticket is a requirement nobody builds. Then `/build-ticket`, one worktree per ticket.

## Changing an approved spec

A changed requirement needs its approver's words again, as a new `## Answers` line. A removed
requirement keeps its ID: move it to `Out of scope` with the reason and who agreed. Never renumber.
