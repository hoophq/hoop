---
name: review
description: Make a hoop pull request cheap to review, or review one. As the author, before the PR leaves draft - build the review map, find what a tool can find, and write the guide that tells the reviewer what to read, in which order and what needs their judgment. As the reviewer, given a PR number - answer the risk questions with evidence and return findings a person can act on. Also measures the team's review latency. Use for "prepare my PR for review", "review PR 1234", or "how slow are our reviews".
argument-hint: [PR number or URL | stats]
---

# Review

Three modes, by the argument:

- none: **author**. Prepare the PR of the current branch for its reviewer.
- a PR number or URL: **reviewer**. Review that PR.
- `stats`: measure the review latency of the repository.

A review is slow when the reviewer must find out alone what the change is, where its risk is and
what proves it. The author knows all three. The author writes them down.

## The map (both modes)

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/pr_map.py"                 # the current branch against origin/main
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/pr_map.py" --pr <number>   # a pull request
```

It sorts the changed files: the ones that need judgment, each with the question to answer (wire
contract, sidecar config, migration, auth and routes, feature flag, analytics event, env and
deploy), the logic by module, the tests, and what is generated and can be skimmed. The questions
are hoop's compatibility rules. The minutes and the split hint are rules of thumb.

## Author mode

1. **Map** the branch.
2. **Size.** When the map prints "Split?", propose a cut by flow, behind a flag, never by layer.
   The user decides. A reviewer reads 200 lines with care and 2,000 lines with hope.
3. **Find what a tool can find first.** Run `/code-review` on the diff and fix what is real. Run
   `/design-review` when `webapp_v2/` or CLI output changed. A person's attention is for what a
   tool cannot judge.
4. **Write the reviewer guide** into the PR description, under the template's own headings:
   - `📋 Changes Made`: the reading order, 3 to 7 lines. Each line is one intent with its files:
     "1. The new config field: `sidecar/daemon/config.go`".
   - `📄 Additional Notes`:
     - **Needs your judgment**: each risk area of the map, with `file:line` and the question, and
       your answer with its evidence. The reviewer checks your answer and does not start from zero.
     - **Skim**: the generated and mechanical files, and the command that generated them.
     - **Not proven**: what no test and no evidence image covers.
   - `🧪 Testing`: each requirement ID, the test whose name carries it, and the evidence image.
     `/build-ticket` fills the rest of this section.
5. **Ask for the review.** Find who last changed the files that need judgment
   (`git log --format=%an -- <file>`), and draft two lines: how many lines to read, how many
   minutes, where to start, and the one thing you need their judgment on. Show the draft. The user
   sends it.

The repository is public: no customer name, no internal host, no Linear URL and no dossier text in
a PR. A requirement ID is safe.

## Reviewer mode

1. **Read the contract first**: the PR title and description, its ticket in Linear (the ID in the
   title), and the requirements it cites. With no contract, say so: the review then covers
   correctness only.
2. **Map** the PR. Read the earlier review comments, the bots' too. Confirm a bot's finding at the
   code before you repeat it.
3. **Review in this order**, and stop when the budget ends, not when the diff ends:
   1. Each "needs judgment" area: answer its question yes or no, with the `file:line` that shows it.
   2. The contract: the diff does what the ticket's `Definition of done` says, and nothing the
      ticket did not ask for.
   3. Bugs: `/code-review <number>`.
   4. The screen or the CLI output, when it changed: `/design-review <number>`.
4. **A finding has evidence**: `file:line`, what is wrong, the input or the probe that shows it,
   and what was expected. Run a probe in a worktree to confirm a suspected bug before you report
   it. Do not run the full suite: CI does. No style finding a formatter or a linter would make.
5. **Return, in the chat**:

   ```
   VERDICT: approve | request changes | comment

   BLOCKS
   <file:line> - <what is wrong> - <how to see it> - <what was expected>

   SHOULD FIX
   ...

   QUESTIONS FOR THE AUTHOR
   ...

   NOT REVIEWED
   <the files and the questions this review did not cover>
   ```

   "Request changes" is correct when one finding blocks. "Not reviewed" is never empty on a large
   PR: an approval that hides what it skipped is worth less than none.
6. **Post only when the user says so**, as one review, not as a stream of comments. The approval
   is the user's own click. Never approve and never merge.

## Stats mode

```bash
python3 "${CLAUDE_PLUGIN_ROOT}/scripts/pr_stats.py" hoophq/hoop 120
```

It prints, for the last merged PRs: size, time from ready to the first human review, time to
merge, and how many got a formal change request. Save the output in
`${LEAD_HOME:-$HOME/lead}/_metrics/review-<YYYY-MM-DD>.md`. Run it before you change how you ask
for reviews, and again a month later. Without the first run there is no "better".
