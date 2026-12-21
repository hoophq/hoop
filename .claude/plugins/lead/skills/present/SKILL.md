---
name: present
description: Turn a part of a project dossier - the brief, a research note, a benchmark, the prototypes, the spec or a follow-up - into one page a stakeholder can decide from, with the decision asked first, and record the answers that come back. Use when a proposal, a prototype or a result must go to the founder, a lead, a reviewer or a customer, or when their answers arrive.
argument-hint: <brief | research | bench | proto | spec | followup> [for <person>]
---

# Present for a decision

Input: which part of the dossier, and for whom. Output: one page, a draft message that carries it,
and later the answers written back into the dossier.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

A stakeholder comes from other work, has two minutes and no context. The page gets a decision out
of those two minutes. It is not a report of what you did.

## 1. Who, and what they decide

Take the people from `brief.md`, "People". For each reader, list the decisions that are theirs:
the rows of the spec's `## Open questions` they own, the choice between prototypes, the go or stop
of a follow-up. A reader with no decision gets a line of status, not a page.

## 2. Write the page

One page, in this order:

1. **The ask.** Each decision as a question, its options, your recommendation, and the default you
   take if no answer comes by a date. It fits on the first screen.
2. **The one-line case.** The problem and the number that shows it, from the brief.
3. **The evidence.** The three strongest items: a capture, a number with its source, a customer's
   words with the date. Prototypes are shown, with their links, not described. Link the dossier
   document for the rest.
4. **What changes for the user.** The flow before and after.
5. **Cost and risk.** The size, what can break (old sidecars, old agents, the deploy window), and
   what is still not known.
6. **What happens after a yes.**

Rules:

- Every number has its source. An `[inferred]` or `[unverified]` claim keeps its tag on the page.
- No process story: not what you tried, only what a reader needs to decide.
- One page for each audience when their decisions differ. Never one page that asks everything of
  everyone.

## 3. Read it as the reader

Call the `lead:cold-reader` agent with the page and the reader's role. It returns the three
questions that person asks first. Answer them on the page, or add them to the ask.

## 4. Publish in the form the session has

Use the first that applies:

1. A published page behind a private link, when the session can publish artifacts.
2. A Linear document on the project.
3. A Notion page, when the reader works there.
4. An HTML file in the dossier folder, `present/<topic>.html`.

When they are installed, the `design-md` skill governs the look and `hoop-editing-playbook` the
words. A deck only when the user asks for one.

## 5. Draft the message, and stop

Write the message that carries the link: two lines, the ask and the date. Show it. The user sends
it. Never post to a person or a channel yourself unless the user asks for that in this turn.

Set `Waiting on` in `STATE.md`: who, what, since when. Save.

## 6. When the answers come back

The user pastes them, or points at a thread, a comment or a meeting transcript. For each answer:

- write the words verbatim, with name and date, in the spec's `## Answers`, or in `STATE.md`,
  "Decisions", when there is no spec yet,
- change what the answer changes: a requirement, an `Out of scope` row, the choice of a variant,
- close its row in `## Open questions`,
- run the gate again when the spec changed.

An answer that is not clear is not an answer: ask again with the two readings side by side. Clear
`Waiting on`. Save.
