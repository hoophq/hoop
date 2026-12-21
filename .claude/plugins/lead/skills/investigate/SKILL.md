---
name: investigate
description: Answer one question about a feature, a protocol, a dependency, a competitor or a part of hoop's code with sourced evidence - code, history, docs, customers, the web - and file the answer in the project dossier. Use when a project has an unknown that reading can close, before a spec or a proposal. Not for a measurement (use /lead:bench) or for a decision that belongs to a person.
argument-hint: <the question>
---

# Investigate one question

Input: one question. Output: `research/<topic>.md` in the dossier, with the answer first and a
source on every claim.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

## 1. Sharpen the question

Write it so that it has an answer, and name the unknown or the decision it feeds (`U2` in
`brief.md`). "How does X work" becomes "Can X do Y when Z, and what does it cost us". A question
that only a person can answer is not research: put it in the brief for that person and stop.

One question per run. A second question found on the way goes to `brief.md`, "Unknowns".

## 2. Plan the sources

- **Inside**: the code, `git log` and merged PRs, ADRs (`hoophq/adr`), journey files, Linear
  tickets, Slack threads, benchmark results (`hoophq/hoop-benchmarks`).
- **Outside**: the vendor's reference, the protocol's specification, the dependency's source code
  at the version hoop pins, a competitor's public docs.

Prefer the primary source. A blog post about an API is not the API.

## 3. Fan out

One subagent per source family, in parallel. Each returns claims, each with its source: `file:line`
at a commit, a command and its output, a link and the date read.

## 4. Verify what the answer rests on

Do this in the main session, not through a subagent:

- A claim about hoop's code: open the file at that line.
- A claim about a behaviour: run it, if it runs here. A protocol claim: check it against the codec
  (`libhoop`, `v2/codec/`) or a capture.
- A claim about a third party that the project will rely on: it becomes a row of the spec's
  `External behavior` table. Say so in "What it changes".
- A web claim: date it. A doc can describe a version hoop does not run.

"I could not find this" is an answer. A plausible guess is not. Never write `verified` for a claim
you reasoned.

## 5. Write

From `${CLAUDE_PLUGIN_ROOT}/templates/research.md`: the answer in 3 lines, the claims table with
tags, what was not checked, what it changes in the brief or the spec.

## 6. Save and hand back

Add a row to `STATE.md`, "Evidence". Set the unknown to `closed` in `brief.md`, or say what still
keeps it open. Save. Report the answer in 3 lines, how sure, and the next unknown.
