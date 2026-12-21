# The files of a spec

One feature, one folder: `${LEAD_HOME:-$HOME/lead}/<slug>/`. `<slug>` is the feature name in
kebab-case.

| File | Reader | What it is |
|---|---|---|
| `spec.md` | Agents | The single source of truth. Everything: full sources, rejected proposals, constraints, requirements. Long is correct. |
| `page.md` | People | One page, made from `spec.md`. It says nothing the spec does not hold. Nobody edits it by hand. |
| `evidence/` | Both | What the Evidence table points at: captures, research notes, prototype notes, measurements. |

Templates: `${CLAUDE_PLUGIN_ROOT}/templates/spec.md` and `page.md`. Keep the first line of each:
the gate finds the file by it.

## Which spec

The argument names it: a slug, a folder, a feature name, a Linear project. With no argument: the
one folder under `${LEAD_HOME:-$HOME/lead}` whose spec is not `ready`. With more than one, ask.

## The spec is a document with gaps

- `## Open` lists each gap: what is not known, what fills it, and what it blocks.
- Work fills a gap. A filled gap is a row of `## Evidence`, and the gap is `closed - E<n>`.
- Every claim in Market, Our product, Proposals and Decision points at its evidence row.
- When no gap blocks the decision, the user decides. When no gap blocks the build, it starts.

| Status | Means | The gate checks |
|---|---|---|
| `open` | Gaps remain | Every ID is unique and every reference exists. Evidence files exist. |
| `decided` | Evidence holds the decision | A number, the market, our product, two proposals or more, a chosen one, arguments that cite evidence, no gap that blocks the decision, and the user's words |
| `ready` | The build can start | Testable requirements, every constraint answered, every requirement in one delivery, no gap that blocks the build |

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/validate_spec.py" --next "<folder>/spec.md"   # what to do next
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/validate_spec.py" "<folder>/spec.md"          # the gate
```

Run the gate yourself after each change of Status. A hook also runs it on every edit of a spec or
a page, but not every session loads a plugin's hooks: never count on the hook alone.

## Evidence

| Kind | Is | Where holds |
|---|---|---|
| `source` | A page you read outside hoop | The link and the date read |
| `code` | hoop's own code or history | `file:line`, a commit, a PR number |
| `capture` | An image or a recording | A file in `evidence/` |
| `measure` | A number you measured | The command, and the file in `evidence/` with its output |
| `words` | What a person said | `"their words" - name, YYYY-MM-DD` |

The long version goes in a file in `evidence/`: the full notes of a research, the comparison of
the prototypes. The table row is one line.

## Rules

- **The user decides.** Other people are sources: they unblock, they explain the business, they
  react to a flow. What they say is evidence of kind `words`, verbatim, with name and date. Nobody
  else approves the spec.
- **A decision nobody made is never written.** The `**Decided**` line holds the user's own words.
- **IDs are permanent.** Never renumber evidence, a proposal, a gap, a requirement or a delivery.
- **Facts you look up. Decisions you ask.** A question the code can answer wastes a person's turn.
- **"Not found" is an answer.** A plausible guess is not. Say where you looked.
- **Never in the hoop repository.** It is public, and a spec holds customer names and internal
  hosts. A PR cites a requirement ID, never spec text.
- **English in `spec.md`.** `page.md` is in the language of its reader. IDs are never translated.
- **Draft, then stop.** Never send or post to a person or a channel unless the user asks for that
  in that turn.
- **The folder is on this machine.** In a cloud session it is lost when the session ends: say so
  in your last message, and give the user the files.
