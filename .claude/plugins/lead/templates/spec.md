<!-- lead:spec -->
# <Project>: specification

**Status**: draft

## Problem

<2 or 3 sentences: the pain, who has it, why now. The detail stays in brief.md.>

## Success metric

<The number, its target and date, and where it is read: an event name, a query, a count.>

## Out of scope

| Item | Reason |
|---|---|
| <item> | <why it is excluded> |

## Must never

| # | Must never | Requirement |
|---|---|---|
| N1 | <the harm, as the person said it> | <the ID whose test fails if it happens> |

## External behavior

| Behavior relied on | Verified by | Evidence |
|---|---|---|
| <what the third party does, and what it does besides> | <sandbox, test, production, doc, vendor support or assumed> | <date and command, link, or quote> |

## Hoop constraints

| Dimension | Answer | Requirement |
|---|---|---|
| Sidecar or gateway | <which product gets it, and why> | |
| Old sidecars | <what a released sidecar does with this> | |
| Old agents | <what a released agent does with this> | |
| Deploy window | <what main's code does on the migrated data> | |
| Feature flag | <yes with name and default, or no> | |
| Migration | <yes or no> | |
| Env var | <name, or no> | |
| API | <routes and roles, or no> | |
| Analytics event | <the event that feeds the success metric> | |
| License | <free tier, Enterprise, or both> | |
| Roles | <standard, admin, auditor: who can do what> | |
| Journeys | <the journey file it changes, or none> | |
| ADR | <needed or not, and why> | |
| Docs | <what a user must read to use this> | |

## Requirements

### <Story title> (P1)

- **ABC-01** WHEN <trigger> THE <system> SHALL <response with a concrete value>
- **ABC-02** IF <unwanted condition> THEN THE <system> SHALL <response>
- **ABC-03** WHILE <state> THE <system> SHALL <behaviour during that state>
- **ABC-04** WHERE <flag or capability is present> THE <system> SHALL <behaviour>
- **ABC-05** THE <system> SHALL <invariant that always holds>

## Open questions

| # | Question | Owner | Default if no answer | Blocks |
|---|---|---|---|---|
| Q1 | <a decision that belongs to a person> | <name> | <what you do without an answer> | <yes or no> |

## Answers

- Q1 <the question in a few words>: <name>, <YYYY-MM-DD>: "<their words, verbatim>" - <the ID it changes>

## Sources

- <brief.md, research, bench and proto files, ticket IDs>
