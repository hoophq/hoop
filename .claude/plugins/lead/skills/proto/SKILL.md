---
name: proto
description: Build two or three throwaway prototypes of one idea in parallel, each different in one named dimension, capture them the same way and compare them side by side in the project dossier. Use when a decision needs something a person can see or try - a screen, a flow, a CLI, a behaviour in the sidecar or the gateway - before the spec. The prototypes are evidence, never the PR.
argument-hint: <the idea> [number of variants]
---

# Prototype to decide

Input: an idea, and how many variants (default 2, at most 4). Output: `proto/<topic>.md` in the
dossier, with a capture of each variant and the way to run or open it.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

## 1. Say what it must prove

One sentence: what the prototype shows, who looks at it, and which decision it feeds (`U3` in
`brief.md`). If nobody decides anything from it, do not build it.

## 2. Name the dimension

Variants differ in one named dimension: where the setting lives, one step or three, sync or async,
in the sidecar or in the control plane. Three takes that differ in everything teach nothing,
because nobody can say which difference made one better. Show the variants to the user in one line
each before you build.

## 3. Pick where it is built

| It is | Build it in |
|---|---|
| A screen or a flow | `hoophq/prototypes`: one route for each variant, mock data, registered in `lib/prototypes.ts` with status `draft`. Follow that repo's `CLAUDE.md`, `styleguide.md` and its `hoop-webapp-prototype` skill. A PR there does not deploy: the live link exists only after a member of the Design team approves and it merges to `main`. Until then a reader sees the captures of step 5. Never in `webapp_v2/`. |
| A behaviour of the product: protocol, sidecar, gateway, agent | A spike branch of hoop for each variant, `spike/<topic>-<variant>`. Build the whole thing to learn. It is never merged. |
| CLI text or a terminal flow | The spike branch, recorded as `/evidence` records a terminal flow. Read the `hoop-ui` skill first. |

## 4. Build in parallel

One worktree for each variant, one subagent for each worktree, the same brief, the same seed data
and the same time box. Each stack that runs gets its own `HOOPDEV_SLOT`. Each subagent returns
what it built, the command that runs it, what it learned, and what was hard.

Shortcuts are correct here: mock data, no tests, no migration, one happy path. Say which ones each
variant took, so nobody reads a mock as a feature.

## 5. Capture each one the same way

The same flow, the same window size and the same data on every variant. Use the tools of the
`/evidence` skill (`.claude/skills/evidence/`): a recorded flow for a UI or a terminal, a still
for a single state. A reader compares pictures, not descriptions.

## 6. Write

From `${CLAUDE_PLUGIN_ROOT}/templates/proto.md`: the recommendation in one line, the comparison
table, what each variant proved and did not prove, and what it would cost to build for real.

## 7. Save and hand back

Add a row to `STATE.md`, "Evidence". Copy the branches, worktrees and routes to `STATE.md`,
"Cleanup". Remove the worktrees now. Save. Report the recommendation, the captures and how to run
or open each variant, and offer `/lead:present proto`.

Prototype code never becomes the PR. After the decision, `/lead:spec` writes what was learned, and
`/shape` cuts the tickets from the spec.
