---
name: start
description: Open the dossier of a project you lead at hoop - read the Linear project, gather the signals, look at the code, and write the brief with its success metric, the people who decide and the unknowns to close. Use when you take a new project, or to adopt one that is already running. First step of the lead workflow, before /lead:spec.
argument-hint: <Linear project ID or name | a dictated idea>
---

# Open a project

Input: a Linear project (an ID like `P-ENG-123`, or its name), or a dictated idea. Output: a dossier
with `brief.md` and `STATE.md`, and the questions each person must answer.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first. It says where the dossier lives and how
to load and save it.

## 1. Find or adopt

Look for the dossier (dossier.md, "Load"). If it exists, do not overwrite it: report its state and
do only the steps below that are missing.

An idea with no Linear project: write the dossier locally and say so. Create a Linear project only
when the user asks for it.

## 2. Read what exists

From the Linear project: description, milestones, issues, documents, updates, initiative, target
date, members, linked customer requests. A project already running: also its merged PRs and open
tickets, so the brief says what is done.

## 3. Gather the signals

Use subagents in parallel, one per source. Each returns quotes and numbers with source and date.

- **Customers**: customer requests in Linear, support conversations, Slack threads, meeting
  transcripts. Use the connectors this session has. Name each source you could not read: an empty
  search and an unread source are different facts.
- **Code**: the modules it touches, what exists today, the journey file (`journeys/`), ADRs
  (`hoophq/adr`), the past PRs that tried it.
- **Prior work**: prototypes (`hoophq/prototypes`, `lib/prototypes.ts`) and benchmarks
  (`hoophq/hoop-benchmarks`, the table in its README).

## 4. Write the brief

From `${CLAUDE_PLUGIN_ROOT}/templates/brief.md`. Its sections are hoop's problem brief (context,
problem, evidence, hypothesis, flow, success metric, acceptance), plus people and unknowns.

- **Problem** holds no solution. If you cannot state the pain without the feature, the pain is not
  known yet: that is unknown `U1`.
- **Success metric** is a number a person can read after release: what is counted, the target, the
  date, and where it is read. Look for the event in `gateway/analytics/events.go`. "Not
  instrumented" is an answer: the spec then gets a requirement to add the event. "Users like it" is
  not a metric.
- **Stop if** names the signal and the date that end the project. A project with no stop rule
  never ends.
- **People**: take the names from the Linear project and its initiative, then ask the user to
  confirm who decides what. Never guess an approver.
- **Unknowns**: each one closes with exactly one of `investigate` (reading answers it), `bench` (a
  measurement answers it), `proto` (seeing it answers it), or `ask <person>` (a decision).
- Every signal carries its tag.

## 5. Write the state

`STATE.md` from the format in dossier.md. `Phase: discover`. `Next step`: the unknown that blocks
the most.

## 6. Save and hand back

Save (dossier.md, "Save"). Then report in the chat:

- the brief in 5 lines,
- the unknowns as a table, each with the command that closes it:
  `/lead:investigate <question>`, `/lead:bench <question>`, `/lead:proto <idea>`,
- the questions for each person, grouped by person.

Send nothing to anyone. Offer `/lead:present brief` to make the page that carries the questions.
