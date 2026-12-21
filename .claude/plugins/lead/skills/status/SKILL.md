---
name: status
description: Show where every project you lead at hoop stands - phase, next step, who you wait on and since when, late dates, pull requests that wait for a review - sorted by what only you can unblock, and draft the updates and nudges. Use at the start of a day, before a planning meeting, or when asked "what do I owe, and to whom".
argument-hint: [project]
---

# Status of the projects you lead

Input: nothing, or one project. Output: one table in the chat, and drafts.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first.

## 1. Collect

- Each dossier under `${LEAD_HOME:-$HOME/lead}` that is not `closed`: its `STATE.md`.
- The Linear projects you lead that are not Completed or Canceled: status, health, target date,
  progress, last project update. One with no dossier is listed as "no dossier".
- For each project in `build`: its open PRs, each with its age since it left draft and whether a
  human reviewed it.

## 2. Reconcile

A note is a hypothesis. Evidence wins:

- `STATE.md` says `build` and every ticket is merged: the phase is `follow-up`.
- `Waiting on` names a question, and its answer is in the Linear thread: record it
  (`/lead:present`, step 6), and it no longer waits.
- A target date in the past is late, whatever the health field says.

Fix `STATE.md` where the evidence is clear. Ask where it is not.

## 3. Report

One table, sorted by what unblocks the most:

| Project | Phase | Next step | Waiting on | Late | Run |
|---|---|---|---|---|---|

1. First what only the user can do: answer, approve, decide, ask a person.
2. Then what an agent can run now, with the command: `/lead:investigate ...`,
   `/build-ticket <ID>`, `/lead:followup`.
3. Then what waits on someone else, with the number of days.

Under the table, at most 5 lines: the one project that needs attention today, and why.

## 4. Draft

- A nudge for each wait over 3 working days: two lines, the question again, and the default you
  take without an answer.
- A Linear project update for each project with none in 7 days: what moved, what is next, health.
- A review request for each PR with no human review after one working day (`/lead:review`).

Show the drafts. Send nothing: the user sends.
