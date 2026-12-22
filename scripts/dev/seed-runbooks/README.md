# Runbooks seed

Writes what the runbooks runner and Parallel Mode need (ENG-1313): two runbook
repositories, roles for each runner path, runbook rules, an approval rule, an
AI session analyzer on a stub model, and three users. Two runs write the same
objects.

## Run

```sh
scripts/dev/run-sandbox.sh start   # gateway + agent on PGlite, API on :8009
make seed-dev-runbooks
```

It needs Node 20+, git, Docker and a gateway with `AUTH_METHOD=local`. It
writes through the API only. It was run on the sandbox; on `make run-dev`
(untested), set the `SEED_*_HOST` variables to `host.docker.internal`; on Docker
Engine for Linux, also `SEED_BIND=0.0.0.0`. Any license
works: the seed uses one access request rule and one Jira template, the OSS
limits.

The seed starts what is down, in `SEED_DIR`:

- `git daemon` on `SEED_GIT_PORT`, serving the bare repositories built from
  `repos/`. Each is one commit with fixed dates, so the hash does not change.
- `model-stub.mjs` on `SEED_MODEL_PORT`: OpenAI chat completions with no
  model. It calls the high risk tool, or the level a `hoop_stub_risk=<level>`
  line of the script names.
- Postgres container `hoop-seed-runbooks-pg` (`postgres:15`, 384 MB, data in
  tmpfs) on `SEED_PG_PORT`, loaded with `fixtures.sql`.

`node scripts/dev/seed-runbooks/seed.mjs stop` stops these three. The gateway
keeps running.

| Variable | Default | |
|---|---|---|
| `API_URL` | `http://127.0.0.1:8009` | The gateway. |
| `SEED_AGENT` | the only agent | The agent every role runs on. |
| `SEED_BOOTSTRAP_EMAIL`, `SEED_BOOTSTRAP_PASSWORD` | the sandbox admin | An admin that creates the seed admin when the organization has users. |
| `SEED_DIR` | `$TMPDIR/hoop-seed-runbooks` | Bare repositories, pid files, `model-stub.log`. |
| `SEED_GIT_PORT`, `SEED_MODEL_PORT`, `SEED_PG_PORT` | `19418`, `18781`, `25491` | Host ports. |
| `SEED_GIT_HOST`, `SEED_MODEL_HOST`, `SEED_PG_HOST` | `127.0.0.1` | The host as the gateway (git, model) and the agent (Postgres) reach it. Use `host.docker.internal` for `make run-dev`. |
| `SEED_BIND` | `127.0.0.1` | The address the git daemon, the stub model and Postgres listen on. Docker Desktop reaches `127.0.0.1` through `host.docker.internal`; Docker Engine for Linux needs `0.0.0.0`, which opens them to your network. |
| `ADMIN_USERNAME`, `AUDITOR_USERNAME` | `admin`, `auditor` | The gateway's admin and auditor groups. |
| `JIRA_URL`, `JIRA_USER`, `JIRA_API_TOKEN`, `JIRA_PROJECT_KEY`, `JIRA_REQUEST_TYPE_ID` | none | All five tie `seed-rb-jira` to the Jira issue template `seed-rb-jira`. |

What it does:

1. Logs in as the seed admin. On a new organization it registers it; else
   the bootstrap admin creates it. Upserts the users and turns
   `experimental.agents` on, and `experimental.new_runbooks_runner` when the
   gateway's build has it (a build without it shows the CLJS runner).
2. Builds and pushes the repositories, starts the helpers above.
3. Upserts the roles, the access request rule, the stub provider, the
   analyzer rule and the runbook rules.
4. Replaces the organization's runbook repositories with the two below.
5. Reads `GET /api/runbooks` back: it lists both repositories and the broken
   template with its parse error. The first read clones; on PGlite it can
   take about 45 s.

## Users

Password for all: `hoop-seed-1234`.

| User | Email | Groups | Runbooks |
|---|---|---|---|
| admin | `admin@seed.example.com` | `admin` | All, on every role |
| member | `member@seed.example.com` | `seed-rb-operators` | The two runbook rules below |
| auditor | `auditor@seed.example.com` | `auditor` | None: no rule names the group |

## Roles

All run on the agent, with exec and connect enabled.

| Role | What it exercises |
|---|---|
| `seed-rb-shell-a`, `seed-rb-shell-b`, `seed-rb-shell-c` | Plain bash. Parallel Mode. |
| `seed-rb-postgres` | Postgres: SQL runbooks, tabular output. |
| `seed-rb-metadata` | Requires metadata `ticket_id` and `reason`: exec without them answers 422. Parallel Mode pre-fails it. |
| `seed-rb-approval` | Access request rule `seed-rb-approval`: every run needs one approval from `admin`. |
| `seed-rb-analyzer` | Analyzer rule `seed-rb-analyzer`: low runs, medium needs a review (`seed-rb-approval`), high is blocked. Any runbook but `ai/risk-check.runbook.sh` is high. |
| `seed-rb-jira` | Jira issue template with the `JIRA_*` variables; plain bash without them. |
| `seed-rb-runbooks-off` | Runbooks disabled: the runner hides it. |
| `seed-rb-tcp` | TCP with runbooks enabled: the runner hides the subtype. |

## Repositories

`git://127.0.0.1:19418/<name>.git`; the gateway names them
`127.0.0.1/<name>`.

`seed-runbooks-ops`:

| Path | |
|---|---|
| `hello.runbook.sh` | No inputs. Same path as in `seed-runbooks-data`. |
| `ops/params/every-type.runbook.sh` | One input per type: text, number, tel, time, date, url, email, select, textarea, password (`asenv`), file. Exec needs every key, empty or not. |
| `ops/params/required-and-defaults.runbook.sh` | Required, default, placeholder, description. |
| `ops/params/order.runbook.sh` | `order` puts the inputs in reverse of the file. |
| `ops/params/length-limits.runbook.sh` | `minlength`, `maxlength`. |
| `ops/long/sleep-60.runbook.sh` | `sleep 60`: exec answers 202 `running` after 50 s. |
| `ops/output/exit-non-zero.runbook.sh` | Exit code 3, a stderr line. |
| `ops/deploy/eu-west/k8s/restart-service.runbook.sh` | Three folders deep. |
| `ops/broken/unclosed-action.runbook.sh` | Template parse error, listed with `error`. |
| `ai/risk-check.runbook.sh` | Input `risk` picks the stub model's answer. |

`seed-runbooks-data`:

| Path | |
|---|---|
| `hello.runbook.sh` | No inputs. |
| `sql/customers/list.runbook.sql` | Number input with a default. |
| `sql/customers/by-country.runbook.sql` | Required select. |
| `sql/reports/orders-by-status.runbook.sql` | No inputs. The member may not run it. |

## Runbook rules

| Rule | Group | Roles | Runbooks |
|---|---|---|---|
| `seed-rb-operators-ops` | `seed-rb-operators` | the shell, metadata, approval, analyzer and Jira roles | `seed-runbooks-ops`: `hello.runbook.sh`, `ops/`, `ai/` |
| `seed-rb-operators-sql` | `seed-rb-operators` | `seed-rb-postgres` | `seed-runbooks-data`: `sql/customers/` |

## Not covered

- Jira without the five `JIRA_*` variables: there is no Jira twin.
- A repository that fails to clone (`errors` in `GET /api/runbooks`).
- The UI's local storage: the runner shows the Parallel Mode promotion until
  `parallel-mode-promotion-seen` is `true`.

A re-run force-pushes the repositories (a file the UI committed is lost),
replaces the organization's repository list, and resets the seeded roles,
rules and users. It does not reset a seed user's password.

## Check it

`node scripts/dev/seed-runbooks/seed.mjs snapshot` prints the seeded objects
as the API reads them, without ids and times.

`make test-seed-runbooks` checks the repositories hold every input type and
attribute, the broken template, the stub model's answers, and that this
README names only what the seed has. With `API_URL` set, it also seeds that
stack twice and after edits and compares the snapshots, and runs the paths of
the Roles table. `SEED_TEST_SLOW=1` adds the `sleep 60` run.
