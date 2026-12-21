# Handoff

Written on 2026-12-21, at the end of the session that designed this plugin. Read all of it before
you continue. Delete this file when the open gaps below are closed.

## The goal

One engineer leads several projects end to end at hoop. The goal is a way of working, spec first,
that makes each project decided on evidence and delivered in small pieces. It is personal first.
If it works, it is offered to the team later.

## Decisions the owner made

| # | Decision |
|---|---|
| D1 | The spec is the engine. It is born early, full of gaps; work fills them; each filled gap is evidence; when none is left, evidence holds the decision and the build starts. |
| D2 | The owner decides. Stakeholders do not approve: they unblock, explain the business, react to a flow. Their words are evidence. |
| D3 | A project needs several proposals with prototypes, and the answer to "does the market do this, how, and how can our product hold it". |
| D4 | Two documents. One for agents: complete, long is fine. One for people: simple, with evidence, no slop. The second is made from the first. |
| D5 | Three skills, not nine: `spec`, `market`, `proto`. Do not add a skill before these three are used on a real feature. |
| D6 | Small deliveries. A project is large; no large PR at the end. |
| D7 | One Claude project for each Linear project, in the Claude app. Projects do not exist in the terminal CLI. |
| D8 | The skills stay on the owner's machine for now. Not on the claude.ai account, not in the team's `.claude/`. |

The owner asked twice to go slowly: explain the flow before you build, and build only what will be
used. Propose one step, then wait.

## What exists

- This plugin: 3 skills, the `cold-reader` agent, one hook, two scripts with tests. `README.md`
  describes it.
- Verified: `python3 scripts/validate_spec_test.py` (28 tests), `python3 scripts/check_page_test.py`
  (11), `bash hooks/hooks_test.sh` (16), `claude plugin validate .`.
- Not verified: no skill has run on a real feature. The texts of the skills are a first draft.
- Seven skills of the first draft were removed (start, investigate, bench, present, review,
  followup, status), with a review map and a review-latency script. `market` took the place of
  `investigate`. They are in commit `d1035d2` of branch
  `claude/dreamy-thompson-rvuky1`. `review` is the next one to bring back: review of PRs is a
  known pain.

## Facts checked on 2026-12-21

| Fact | How it is known |
|---|---|
| A Claude Code project is a coordinator conversation and the threads it starts. It holds instructions (16,000 characters), memory, repositories, files, a cloud environment. It belongs to one user. | code.claude.com/docs/en/claude-projects.md |
| Projects are in the desktop app, the web and mobile. Not in the terminal CLI. | Same page, "Limitations" |
| A thread on the owner's machine starts with the project instructions, not with the project memory. | Same page, "Run a thread on your own computer" |
| A cloud thread does not read the repository's `.claude/settings.json` hooks or `.mcp.json`. | Same page |
| A default cloud environment cannot build hoop: `go build` in `sidecar/` fails for lack of access to `libhoop`. | Run in the session |
| On a machine, `make run-dev` runs one stack for each worktree, with `HOOPDEV_SLOT` 1 to 9. | `DEV.md`, "Run more than one stack". Not run. |
| In `hoophq/prototypes`, a PR does not deploy. The live link exists after the merge to `main`. | That repo's `README.md` |
| 120 PRs merged from 2026-11-10 to 2026-12-21: 700 lines changed at the median, 15.0 h from ready to the first human review, no formal change request. | `gh api`, with the script in commit `d1035d2` |

## Open gaps

| # | Gap | Filled by | Blocks |
|---|---|---|---|
| G1 | Does a session in the desktop app, on the machine, load a plugin installed from a local folder? | Install it and run `/lead:spec` | everything |
| G2 | Do the threads of one project all read `~/lead/<slug>/spec.md`? A local thread gets no project memory, so the spec is on disk. | Two threads of one test project | the flow |
| G3 | Can a thread start the stack and test what it built, with another thread doing the same? | `HOOPDEV_SLOT` in two worktrees | the build |
| G4 | Are the three skills useful on a real feature? What does the page look like for a real reader? | Run `/lead:spec` on one Linear project the owner picks | the design |
| G5 | How is the page shown to a person: a file, a Linear document, a published page? | The owner, after G4 | nothing yet |
| G6 | How does a delivery of the spec become a ticket? Today the skill tells `/shape` what to do. `/shape` is a team skill and was not changed. | After the first spec is `ready` | the build |
| G7 | A cloud environment that builds hoop, so threads run in the cloud. Needs `libhoop` on the session and the variables the repo's `.claude/README.md` lists, without `HOOP_AGENT`. | Later, if the machine is not enough | nothing yet |

## Next steps, in order

1. Close G1: install the plugin (below) and check that `/lead:spec` is listed.
2. The owner creates one Claude project for one Linear project, and pastes
   `templates/project-instructions.md` into its instructions, with the Linear project ID and the
   slug filled in.
3. Close G4, slowly: run `/lead:spec` there. Stop after the gaps are listed. Show them. Ask what
   was useful and what was noise. Change the skill before the next step.
4. Then one gap at a time: `/lead:market`, then `/lead:proto`. After each, the same question.
5. G2 and G3 close on the way.

## Install on the machine

The plugin folder is also a marketplace with one plugin. From a clone of hoop:

```bash
git fetch origin claude/dreamy-thompson-rvuky1
mkdir -p ~/claude-plugins/lead
git archive FETCH_HEAD:.claude/plugins/lead | tar -x -C ~/claude-plugins/lead
```

Then install it from a terminal. These two commands were run in the design session, on Claude
Code 2.1.353:

```bash
claude plugin marketplace add "$HOME/claude-plugins/lead"
claude plugin install lead@lead-local
```

The install is at user scope. The docs say the terminal, the desktop app's local sessions and the
VS Code extension on one computer read the same settings, so one install serves all three
(code.claude.com/docs/en/plugins/install.md, "Choose an install scope"). Not checked in the desktop
app: that is gap G1.

In the desktop app, start a new session, type `/` in the message box and look for `/lead:spec`. If
it is not there, click **+** next to the message box, then **Plugins**, then **Manage plugins**,
and check that `lead` is listed and on. Adding a marketplace from a local folder inside the
desktop app is not documented.

The plugin is read from the folder: a change to a file there takes effect at the next session
start, or with `/reload-plugins`.

After the copy, `~/claude-plugins/lead` is the working copy. The branch on GitHub is a backup: the
hoop repository is public, so delete the branch when the owner says the local copy is enough.
