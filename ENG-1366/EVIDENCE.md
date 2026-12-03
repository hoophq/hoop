# ENG-1366 · A killed bash runbook or console ends its Postgres query

PR #2238 · tested on `9f3176f` against `origin/main` `9ca51d9` · 2026-12-03

**Result: with the flag on, killing a bash runbook ends its `psql` query on Postgres in about 1 s; on `main` it keeps running.**

## What changes, and why it is risky
With `experimental.postgres_connection_check`, the agent adds `-c client_connection_check_interval=1000` to `PGOPTIONS` of Postgres and command-line sessions. Risk: PostgreSQL 13 or older, and poolers that refuse startup options (Neon pooled host), refuse the connection. So the flag is off by default.

## 1. Does a killed bash runbook stop its query on the server?
![kill a bash runbook](1-kill-bash-runbook.gif)

What to look at:
- The `t+Ns after kill` lines: `YES (still running)` on the left, `NO (ended)` on the right.
- The last line, read from `pg_stat_activity`: 1 running query on `main`, 0 on the branch.

The left and right panels run the same agent controller code of each commit, against the same Postgres 16.

## What QA caught on the way
- Embedded agents copied the host env after the option was added, so a host `PGOPTIONS` dropped it. Fixed in `e9baa9f`; guarded by `TestFinalizeSessionEnvPostgresConnectionCheck`.
- No test killed a session. Added `TestPG_KillBashRunbookEndsQuery` (integration, real Postgres): it fails when the call is removed.

## What it solves
PicPay (ENG-1143 follow-up): a runbook that calls `psql` from bash, or the interactive console, no longer leaves its query and locks on the server after a kill.

## Open items
- The full gateway + agent stack could not run here (private `hoop-openshell` module): the video drives the agent controller directly with a mock gateway stream.
- Console case: verified by QA (gone at t+1 s on the branch, still running on `main`), not in the video.
- `9f3176f` (integration test only) came after QA round 2.
- Not covered: pgbouncer; Postgres 13 or older (refuses the connection with the flag on; verified by QA).
