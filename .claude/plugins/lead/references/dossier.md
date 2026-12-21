# The dossier

One project, one dossier: every fact the project rests on, in files. The chat does not survive a
compaction or a new session. The dossier does. Every `lead` skill reads this file first.

## Where it lives

- **Working copy**: `${LEAD_HOME:-$HOME/lead}/<slug>/`. `<slug>` is the project name in kebab-case.
  `/lead:start` picks it and writes it in `STATE.md`.
- **Record**: the Linear project. Each file is a Linear document on that project. `STATE.md` maps
  file to document. Stakeholders read and comment there.
- **Never in the hoop repository.** It is public, and a dossier holds customer names and internal
  hosts. A PR cites a requirement ID, never dossier text.

## Files

| File | Linear document title | Written by |
|---|---|---|
| `STATE.md` | Lead state | every skill |
| `brief.md` | Brief | `/lead:start` |
| `research/<topic>.md` | Research: `<topic>` | `/lead:investigate` |
| `bench/<topic>.md` | Benchmark: `<topic>` | `/lead:bench` |
| `proto/<topic>.md` | Prototypes: `<topic>` | `/lead:proto` |
| `spec.md` | Spec | `/lead:spec` |
| `followup/<YYYY-MM-DD>.md` | Follow-up `<YYYY-MM-DD>` | `/lead:followup` |

Templates are in `${CLAUDE_PLUGIN_ROOT}/templates/`. Write a file only when its skill has content
for it. A missing file is the correct state for a step not done.

## Which project

The argument names it. With no argument: the one dossier that is not `closed`. With more than one,
ask which.

## Load (the start of every skill)

1. **No working copy** (new machine, cloud session): find the Linear project, read its document
   `Lead state` into `STATE.md`, then fetch each document its table lists into its file.
2. **Working copy present**: for each row of the table, compare the document's `updatedAt` in
   Linear with the `Updated` column. A newer Linear copy means a person edited it: fetch it. If the
   local file also changed since `Updated`, show both and ask.
3. **Linear not connected**: work on the local copy and say the dossier is local only. Never say
   it is saved when it is not.
4. Read `STATE.md`, then only the files this step needs. Compare with git and Linear before you
   trust a line: evidence wins over a note.

## Save (the end of every skill, and after every answer from a person)

1. Write the file. Set its `Updated` date in `STATE.md`.
2. Create or update its Linear document, with the title above. Write the document ID in `STATE.md`.
3. Update `Phase`, `Next step` and `Waiting on`. Save `Lead state` last.

## Rules

- English in every file, as in every Linear field. The chat keeps the user's language.
- Every claim carries a tag:
  - `[verified: <file:line | command | link>, <date>]` you saw it at the source.
  - `[inferred: from <what>]` reasoned, not seen.
  - `[unverified]` someone said it, or you could not check.
  A decision that rests on `[inferred]` or `[unverified]` says so.
- A person's answer or approval is written verbatim, with name and date, in the turn it arrives.
  One nobody gave is never written.
- IDs are permanent. Never renumber a requirement, a decision, an unknown or an evidence row.
- Draft, then stop. Never send, post or publish to a person or a channel unless the user asks for
  that action in that turn.
- Facts you look up. Decisions you ask. A question the code could answer wastes a person's turn.

## STATE.md

```markdown
# <Project name>

- **Linear**: <project identifier, for example P-ENG-123>
- **Slug**: <slug>
- **Phase**: discover | propose | build | follow-up | closed
- **Next step**: <one sentence: exactly what to do next>
- **Waiting on**: <person> - <what> - since <YYYY-MM-DD> | none
- **Success metric**: <the number and its target, from brief.md>
- **Updated**: <YYYY-MM-DD>

## Documents

| File | Linear document | Updated |
|---|---|---|

## Decisions

- D1 <YYYY-MM-DD>: <decision> - <name>: "<their words>"

## Evidence

| ID | Question | Answer in one line | File |
|---|---|---|---|

## Cleanup

Spike branches, worktrees, prototype routes and flags to remove when the project closes.
```

Phases: `discover` (brief, research, benchmarks, prototypes), `propose` (spec, until every approver
approved), `build` (`/shape`, `/build-ticket`, review), `follow-up` (real use against the metric),
`closed`.
