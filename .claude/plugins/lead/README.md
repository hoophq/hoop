# lead

A Claude Code plugin to lead a hoop project end to end, spec first.

The team workflow in `.claude/` runs one **ticket**: `/shape` cuts tickets, `/build-ticket` takes
one to a draft PR, the `qa` agent judges it, `/evidence` proves it. `lead` runs the **project**
around those tickets: what to build and why, who decides, what proves it, how it gets reviewed,
and whether anyone uses it after it ships.

It is opt-in. It changes nothing in `.claude/settings.json` and no team skill.

```
 discover                      propose                build                    follow-up
┌────────┐  ┌─────────────┐   ┌──────┐  ┌─────────┐  ┌────────┐  ┌────────┐   ┌──────────┐
│ start  │→ │ investigate │ → │ spec │→ │ present │→ │ /shape │→ │ review │ → │ followup │
│ (brief)│  │ bench       │   └──────┘  └─────────┘  │ /build │  └────────┘   └──────────┘
└────────┘  │ proto       │    gate +    answers     │ -ticket│   map +        metric,
            └─────────────┘    cold read  verbatim   └────────┘   guide        verdict, close
                         status: every project, sorted by what only you can unblock
```

## Commands

| Command | Does | Writes |
|---|---|---|
| `/lead:start <Linear project \| idea>` | Reads the project, gathers signals, looks at the code | `brief.md`: problem, evidence, success metric, people, unknowns |
| `/lead:investigate <question>` | Answers one question with a source on every claim | `research/<topic>.md` |
| `/lead:bench <question>` | Measures, with the decision rule written before the first run | `bench/<topic>.md` and a harness one command runs again |
| `/lead:proto <idea> [n]` | Builds 2 to 4 throwaway variants in parallel, one named difference each | `proto/<topic>.md` with a capture of each and the way to run it |
| `/lead:spec` | EARS requirements with permanent IDs, must-never, external behaviour, the hoop sweep | `spec.md`, gated, read cold, approved in the approver's words |
| `/lead:present <part> [for <person>]` | One page with the decision asked first; records the answers that come back | a page, a draft message |
| `/lead:review` | Author: the review map and the reviewer guide in the PR | PR description |
| `/lead:review <PR>` | Reviewer: answers the risk questions with evidence | findings, and what was not reviewed |
| `/lead:review stats` | Measures review latency | a dated baseline |
| `/lead:followup` | Reads the success metric after release; verdict done, iterate or stop; close-out | `followup/<date>.md` |
| `/lead:status` | Every project you lead: phase, next step, who you wait on, what is late | a table, drafts |

## One thread from the problem to the number

The success metric is written in the brief before any code. Each requirement of the spec gets a
permanent ID. Each ticket's `Definition of done` item starts with the ID it proves. The test that
proves it carries the ID in its name. The reviewer guide lists ID, test and evidence image. The
follow-up reads the same metric the brief named.

## What is enforced, not asked

| Gate | How |
|---|---|
| A spec that goes to a person has every section, EARS requirements with unique IDs, no vague word, each must-never row proven by a requirement, no assumed third-party behaviour, and every hoop constraint answered | `scripts/validate_spec.py`, exit 1 |
| An approval cannot be written on a spec that does not pass, and an approved spec has no blocking question | the same script |
| Every edit of a `ready` or `approved` spec runs the gate | `hooks/spec-gate.sh` (PostToolUse) |
| A new session knows where each project stands | `hooks/session-status.sh` (SessionStart) |
| The review map uses hoop's own risk areas and questions | `scripts/pr_map.py` |

Tests: `python3 scripts/validate_spec_test.py`, `python3 scripts/pr_map_test.py`,
`bash hooks/hooks_test.sh`.

## The dossier

One project, one folder of markdown in `${LEAD_HOME:-$HOME/lead}/<slug>/`, mirrored as Linear
documents on the project. It never goes in this repository: the repo is public and a dossier holds
customer names. `references/dossier.md` is the contract every skill reads first.

## Why review has its own skill

Baseline, measured with `scripts/pr_stats.py hoophq/hoop 120` on 2026-12-21, for the 120 pull
requests merged from 2026-11-10 to 2026-12-21:

| Measure | p50 | p90 |
|---|---|---|
| Lines changed | 700 | 2,927 |
| Ready to first human review | 15.0 h | 96.5 h |
| Ready to merge | 24.5 h | 143.2 h |

- 114 of 120 had a human review. None had a formal change request.
- A PR over 3,000 lines waits 15.0 h for its first review and merges in 24.0 h. A PR of 51 to 300
  lines waits 7.7 h and merges in 21.6 h.

The numbers do not say why. They say where to look: the wait before the first review, and what a
reviewer can check in a 700-line change. `/lead:review` works on both: the author writes down what
to read and what needs judgment, so the reviewer starts sooner and reads less. Run the stats again
after a month of use.

## Install

- **Your account, every surface**: upload this folder at claude.ai/customize/plugins. Cloud
  sessions load it when they start.
- **One local session**: `claude --plugin-dir .claude/plugins/lead`
- **The team, later**: publish it to the organization library, where `design-md` and
  `guia-prototipo` already are.

Needs `python3` (standard library only) and, for `/lead:review`, the `gh` CLI. Linear holds the
record; without it the dossier is local only, and the skills say so.

## Limits

- The dossier's mirror in Linear is done by the model through the Linear connector, not by a
  script. Check `STATE.md`, "Documents", after the first project.
- `sidecar/daemon/` counts as "Sidecar config" as a whole in the review map. That is wider than
  the files that hold `cap:` tags.
- `/lead:followup` reads the metric where the brief says it is. If this session cannot reach that
  place, it says "not readable from here" and stops.

## Credits

The spec method adapts ideas from
[tlc-spec-driven](https://github.com/tech-leads-club/agent-skills/tree/main/packages/skills-catalog/skills/(development)/tlc-spec-driven)
by Felipe Rodrigues (Tech Leads Club, CC-BY-4.0): EARS requirements that start with their ID, the
must-never and external-behaviour tables, answers and approvals recorded verbatim, a cold read
before approval, and deterministic gates before a human reviews. The text, the scripts and the
hoop rules here are new.
