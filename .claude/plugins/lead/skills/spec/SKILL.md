---
name: spec
description: Create or advance the spec of a hoop feature - the one document every decision of the project stands on. It starts with gaps, says what fills each one (market research, prototypes, the code, a person), checks that evidence holds the decision, turns the chosen proposal into testable requirements and small deliveries, and makes the one-page version for people. Use to start a feature, to see what to do next on one, to record a decision, to prepare the build, or to make the page.
argument-hint: [feature, Linear project or folder] [page]
---

# The spec

The spec is born early, full of gaps. The work is to fill them. Each filled gap is evidence. When
no gap is left, evidence holds the decision and the build starts.

Read `${CLAUDE_PLUGIN_ROOT}/references/files.md` first: the files, the three statuses, the kinds
of evidence and the rules. Then find the spec. What you do depends on where it stands.

## No spec yet: start it

1. Make the folder and `spec.md` from `${CLAUDE_PLUGIN_ROOT}/templates/spec.md`.
2. Fill `## Problem` from what the user said and, for a Linear project, from the project, its
   issues and its customer requests. No solution in it. The `**Number**` says what is counted, the
   target, the date and where it is read. If nobody knows the number, that is gap `G1`.
3. Fill `## Our product` now. It needs only reading: the modules, what exists, the journey file
   (`journeys/`), the past PRs that tried it. Each line gets an evidence row of kind `code`.
4. List the gaps in `## Open`. For each: what is not known, what fills it, what it blocks.

   | Filled by | When |
   |---|---|
   | `market` | Does it exist out there, and how do they do it? Run `/lead:market`. |
   | `proto` | It must be seen to be judged: a flow, a screen, a behaviour. Run `/lead:proto`. |
   | `code` | Reading hoop answers it. Do it now. |
   | `measure` | A number answers it. Write the rule that decides before the first run. |
   | `ask <person>` | Only a person knows: a business fact, a way out of a block, a reaction to a flow. |

5. Report the gaps, the ones that block the decision first, each with its next action. Stop there.

## Status open: fill gaps

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/validate_spec.py" --next "<folder>/spec.md"
```

It prints what stands before `decided`, and the open gaps. Then:

- Close every `code` gap yourself.
- For a `market` or a `proto` gap, say the command to run. Run it when the user says so.
- For an `ask` gap, draft the question: two lines, with what you already know and the one thing
  you need. The user sends it. When the answer comes, write it in `## Evidence` as `words`,
  verbatim, with name and date, and close the gap.
- A gap closes as `closed - E<n>`. A gap with no evidence is not closed.
- New gaps appear as old ones close. Add them. That is the spec working.

## No gap blocks the decision: the user decides

Show the proposals side by side: what each is, its capture, its cost, what it proves. Give your
recommendation, each reason with its evidence ID. Then stop. The decision is the user's.

When the user decides, write in `## Decision`:

- `**Chosen**: P<n>`,
- one line for each argument, `- A1 <argument> - E2, E5`. An argument with no evidence is an
  opinion: find the evidence or drop the argument,
- each other proposal under `**Rejected**:`, with why not,

and under the title, `**Decided**: <YYYY-MM-DD> - <name>: "<their words>"`. Set
`**Status**: decided`, then run the gate and fix what it prints.

## Status decided: prepare the build

1. **Requirements**, for the chosen proposal only, in EARS form. One behaviour, one ID, one
   `SHALL`, a value a test can assert.

   | Pattern | Form |
   |---|---|
   | Event | WHEN `<trigger>` THE `<system>` SHALL `<response>` |
   | State | WHILE `<state>` THE `<system>` SHALL `<response>` |
   | Optional | WHERE `<flag or capability>` THE `<system>` SHALL `<response>` |
   | Unwanted | IF `<condition>` THEN THE `<system>` SHALL `<response>` |
   | Always | THE `<system>` SHALL `<response>` |

   The ID is a prefix of 2 to 5 letters and a number: `LSH-01`. An edge case is a requirement:
   empty, huge, concurrent, unauthorised, the dependency is down.
2. **Constraints**: read `${CLAUDE_PLUGIN_ROOT}/references/hoop-sweep.md` and answer each row from
   the code, or `n/a - <reason>`. The feature flag is the user's call: ask.
3. **Deliveries**: cut the requirements into small deliveries, so that no PR is large at the end.
   - `D1` is the thinnest complete flow, end to end. Each later delivery widens it.
   - One delivery is one PR a person reads in one sitting. Cut by flow, never by layer.
   - A delivery that cannot stand alone goes behind a feature flag.
   - Each requirement is in exactly one delivery.
4. **Read it cold**: call the `lead:cold-reader` agent with the path of `spec.md` and nothing else.
   Close each finding: fixed, contested with a `file:line`, or a new gap.
5. Set `**Status**: ready`, then run the gate and fix what it prints.
6. **Hand to the build**: run `/shape` with the spec as the source. One ticket for each delivery.
   Each `Definition of done` item starts with the requirement ID it proves. The ticket's
   `Constraints` come from `## Constraints`. Then `/build-ticket`, one ticket at a time.

## The page

`/lead:spec page` makes `page.md`: the spec for a person, on one page. Make it at any status. For
an open spec it says what is not decided yet and what blocks it.

1. Write it from `${CLAUDE_PLUGIN_ROOT}/templates/page.md`, with the spec as the only source.
2. Rules for the text:
   - Each sentence carries a fact, a number or a decision. A sentence the reader can lose goes.
   - No adjective without a number: not "fast", but "2 ms".
   - The result, never the process: not what you tried.
   - Evidence is shown, not described: the capture, the number, the short table.
   - Each line of a list ends with its evidence, as `[E2]`.
   - Write for a reader who has two minutes and no context, in their language.
3. Stamp it, then check it:

   ```bash
   python3 "${CLAUDE_PLUGIN_ROOT}/scripts/check_page.py" --stamp "<folder>/spec.md"
   python3 "${CLAUDE_PLUGIN_ROOT}/scripts/check_page.py" "<folder>/spec.md" "<folder>/page.md"
   ```

4. Call the `lead:cold-reader` agent with the path of `page.md` and nothing else. It says what it
   did not understand and what it would cut. Fix the page. When the fix is a fact, fix the spec
   first and make the page again.

Never edit the page to say something the spec does not. Change the spec, then make the page again.

## Changing a decision

Set `**Status**: open`, add the gap that reopened it, and decide again with a new `**Decided**`
line. The old line stays under it. Never renumber.
