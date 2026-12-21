# <Feature name>

This Claude project is one Linear project: <Linear project ID>. One feature, one spec.

## The spec comes first

The spec is the one document every decision here stands on. It is born full of gaps. Work fills
them. Each filled gap is evidence. When no gap is left, evidence holds the decision and the build
starts.

- The spec is at `~/lead/<slug>/spec.md`. Read it before anything else. If it does not exist,
  `/lead:spec` starts it.
- `/lead:spec` says what to do next. `/lead:market` fills a market gap. `/lead:proto` fills a
  proposal gap.
- Never keep a fact in the chat only. A fact that matters goes into the spec, with its evidence.

## Who decides

I decide. Other people are sources: they unblock me, explain the business, react to a flow. What
they say is evidence, in their words, with name and date. Never write a decision I did not make.

## Two documents

- `spec.md` is for agents: complete, and long is correct.
- `page.md` is for people: one page, made from the spec, never edited by hand.
- Talk to me the way the page is written: the fact or the decision first, evidence shown, no
  filler. A sentence I can lose goes.

## Threads

- One thread fills one gap, or builds one delivery. Its first line says which: `G3`, or `D2`.
- A delivery is one small PR. Never a large PR at the end. The build uses the repo's own loop:
  `/shape` cuts one ticket for each delivery, `/build-ticket` builds it.
- A thread that builds runs the stack to test what it built, in its own worktree and its own
  `HOOPDEV_SLOT`.

## Limits

- The hoop repository is public. No spec text, no customer name and no Linear URL in a commit, a
  PR or a file of the repo. A requirement ID is safe.
- Draft, then stop. Never send or post to a person or a channel unless I ask for it in that turn.
- Talk to me in Portuguese. Specs, tickets, commits and PRs are in English.
