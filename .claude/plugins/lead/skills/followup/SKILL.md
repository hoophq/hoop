---
name: followup
description: After a hoop project ships, read its success metric where the brief said it is read, collect what users did and said, and return a verdict - done, iterate or stop - with the evidence. When the project is done or stopped, close it out - journeys, flags, spike branches, lessons. Use on a schedule while a project is in follow-up, when asked "is anyone using it", or to close a project.
argument-hint: [project]
---

# Follow up on real use

Input: a dossier whose work has shipped. Output: `followup/<date>.md`, a verdict, and, when the
project ends, its close-out.

Read `${CLAUDE_PLUGIN_ROOT}/references/dossier.md` first, then load the dossier.

A project is not done when its last PR merges. It is done when the number in the brief moved, or
when someone decided to stop.

## 1. What shipped, and when

From Linear and GitHub: which tickets merged, in which release, and since when a customer can use
it. Is a feature flag still off by default? Then nobody uses it yet, and that is the finding.

## 2. Read the number

`brief.md`, "Success metric", says what is counted, the target, the date and where it is read.
Read it there: the analytics event, the query, the count of customers.

- Cannot read it, because no event exists or this session has no access: that is the result. Say
  "not instrumented" or "not readable from here", and name what it takes to read it. Never
  estimate adoption from the code.
- Count who, not only how many: which of the target customers, how often, and the step of the flow
  where the others stopped. The journey file names the steps.

## 3. What users said

Support conversations, customer requests in Linear, Slack threads and meeting transcripts since
the release. Quote them, with name and date. Name each source you could not read.

## 4. The verdict

Compare with the target and with "Stop if".

| Verdict | When | Then |
|---|---|---|
| `done` | The target is met | Close out, step 6 |
| `iterate` | A signal, under the target, before the stop date | Name the one change that the evidence points to. It becomes a ticket through `/shape`. |
| `stop` | No signal at the stop date | Close out, and say what is removed or left behind a flag |
| `too early` | Under two weeks of use, or under the number of users that makes a count mean something | Say when the next read is |

The verdict is your recommendation. The decision belongs to the people the brief names.

## 5. Write and report

`followup/<YYYY-MM-DD>.md`: the verdict, the number against its target, who used it, the quotes,
what could not be read, the next read date. Draft the Linear project update with its health (on
track, at risk, off track). Show the draft: the user posts it. Save.

While the phase is `follow-up`, offer once to schedule this check each week.

## 6. Close out

Only when a person decided `done` or `stop`. Write their words in `STATE.md`, "Decisions". Then:

- **Journeys**: a changed step or default is in its journey file, with the business reason.
- **Feature flag**: a ticket flips the default or removes the flag. A flag with no owner stays
  forever.
- **ADR**: written, if the spec said one was needed.
- **Cleanup**: remove each item of `STATE.md`, "Cleanup": spike branches, worktrees, prototype
  routes. Set the prototype's status in `lib/prototypes.ts`.
- **Lessons**: 3 lines at most in `${LEAD_HOME:-$HOME/lead}/LESSONS.md`. What would make the next
  project faster, and which line of a skill or which hook would have caught the problem earlier.
  A lesson that names no change to make is a complaint.
- **Linear**: the project goes to Completed or Canceled when the user says so.

Set `Phase: closed`. Save.
