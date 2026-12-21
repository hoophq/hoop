---
name: proto
description: Turn the options of a feature into two to four proposals, each different in one named dimension, build a throwaway prototype of each in parallel, capture them the same way, and write them into the feature's spec side by side. Use when a spec has a proto gap, or when a decision needs something a person can see or try - a screen, a flow, a CLI, a behaviour in the sidecar or the gateway. The prototypes are evidence, never the PR.
argument-hint: [feature or folder] [number of proposals]
---

# Proposals and prototypes

Input: a spec, and how many proposals (default 2, at most 4). Output: the `## Proposals` section
of the spec, a capture of each prototype in `evidence/`, and an evidence row for each.

Read `${CLAUDE_PLUGIN_ROOT}/references/files.md` first, then find the spec. With no spec, say that
`/lead:spec` starts one, and stop.

## 1. Name the dimension

Proposals differ in one named dimension: where the state is computed, one step or three, sync or
async, in the sidecar or in the control plane. Three takes that differ in everything teach
nothing, because nobody can say which difference made one better.

Take the dimension from the spec: the market rows show how others chose, and "Allows" and
"Prevents" show where hoop can choose otherwise. Show the proposals to the user, one line each,
before you build anything.

## 2. Write each proposal

In `## Proposals`, as `### P<n>: <name>`, with **What**, **Differs in** and **Cost** (S, M or L,
the modules, the riskiest contract: wire, sidecar config, migration, auth). Read the code to give
the cost. A proposal that needs a new sidecar config key or a new packet type says so.

## 3. Decide what to build

A prototype answers what the page cannot: does the flow make sense, does the behaviour work. A
proposal whose answer is already known is `not built - <reason>`. Do not build to fill a table.

| It is | Build it in |
|---|---|
| A screen or a flow | `hoophq/prototypes`: one route for each proposal, mock data, registered in `lib/prototypes.ts` with status `draft`. Follow that repo's `CLAUDE.md`, `styleguide.md` and its `hoop-webapp-prototype` skill. A PR there does not deploy: the live link exists only after a member of the Design team approves and it merges to `main`. Until then a reader sees the captures. Never in `webapp_v2/`. |
| A behaviour of the product: protocol, sidecar, gateway, agent | A spike branch of hoop for each proposal, `spike/<feature>-p<n>`. Build the whole thing to learn. It is never merged. |
| CLI text or a terminal flow | The spike branch, recorded as `/evidence` records a terminal flow. Read the `hoop-ui` skill first. |

## 4. Build in parallel

One worktree for each proposal, one subagent for each worktree, the same brief, the same seed data
and the same time box. Each stack that runs gets its own `HOOPDEV_SLOT`. Each subagent returns
what it built, the command that runs it, what it learned and what was hard.

Shortcuts are correct here: mock data, no tests, no migration, one happy path. Write which ones
each prototype took, so nobody reads a mock as a feature.

## 5. Capture each one the same way

The same flow, the same window size and the same data on every prototype. Use the tools of the
`/evidence` skill (`.claude/skills/evidence/`): a recorded flow for a UI or a terminal, a still
for a single state. Save each in `evidence/`, named `p<n>-<what>.png` or `.gif`. A reader compares
pictures, not descriptions.

## 6. Write the result

- For each proposal: **Prototype** (its evidence ID, or `not built - <reason>`), **Proves** and
  **Does not prove**.
- One evidence row for each capture, of kind `capture`.
- The long comparison, with the commands that run each prototype, in `evidence/proposals.md`.
- When a person reacts to a prototype, their words are a new evidence row of kind `words`.
- Close the gaps this answered, as `closed - E<n>`. Add the gaps it opened.

## 7. Hand back

Report the proposals side by side, with the captures, and your recommendation with its evidence
IDs. The decision is the user's: `/lead:spec` records it.

Remove the worktrees. List the spike branches and the prototype routes at the end of
`evidence/proposals.md`, so they are deleted when the feature ships.

Prototype code never becomes the PR. After the decision, the spec's requirements say what to
build, and `/shape` cuts the tickets from its deliveries.
