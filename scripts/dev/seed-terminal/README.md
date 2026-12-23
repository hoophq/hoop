# Terminal seed

Writes what the Web Terminal needs: real Postgres, MySQL, SQL
Server, MongoDB and Oracle with fixtures, a role on each, plain roles for
Parallel Mode, a role with required metadata, a review rule, an AI session
analyzer on a stub model, an optional Jira template, and three users. Two runs
write the same objects.

## Run

```sh
scripts/dev/run-sandbox.sh start   # gateway + host agent on PGlite, API on :8009
make seed-dev-terminal             # all five engines
SEED_ENGINES=postgres,mysql,mongodb make seed-dev-terminal
```

The web app: `run-sandbox.sh start --ui` serves it on :8009, or
`cd webapp_v2 && npm run dev:full` on :5173.

It needs Node 20+, Go, Docker and a gateway with `AUTH_METHOD=local`. It
writes through the API only. Any license works: the seed uses one access
request rule and one Jira template, the OSS limits. It was run on the sandbox.

The host agent of the sandbox has no `mysql`, `sqlcmd` or `sqlplus` on macOS.
So the seed runs its own agent, `seed-terminal-agent`, in container
`hoop-seed-terminal-agent`: image `hoophq/hoopdev:latest` (every client CLI),
with a linux build of this checkout mounted as `/app/hoop`. It dials the
gateway at `host.docker.internal:8010` and reaches the databases by container
name on the network `hoop-seed-terminal`.

The seed starts what is down, then loads the fixtures again:

| Engine | Container | Image | Host port | Role |
|---|---|---|---|---|
| `postgres` | `hoop-seed-terminal-postgres` | `postgres:17-alpine` | 25501 | `seed-term-postgres` |
| `mysql` | `hoop-seed-terminal-mysql` | `mysql:8.4` | 25502 | `seed-term-mysql` |
| `mssql` | `hoop-seed-terminal-mssql` | `mcr.microsoft.com/mssql/server:2022-latest` (amd64, Rosetta) | 25503 | `seed-term-mssql` |
| `mongodb` | `hoop-seed-terminal-mongodb` | `mongo:7.0` | 25504 | `seed-term-mongodb` |
| `oracle` | `hoop-seed-terminal-oracle` | `gvenzl/oracle-free:23-slim-faststart` | 25505 | `seed-term-oracle` |

Postgres, MySQL, SQL Server and MongoDB have databases `shop` and
`analytics`; Postgres and SQL Server also a schema `billing`. Oracle has
schema `SEED` in `FREEPDB1`. Each has tables (collections) `customers` and
`orders` with columns of several types. Credentials are in `catalog.mjs`. It also runs the runbooks seed's `model-stub.mjs` on
`SEED_MODEL_PORT`, or uses the one already there.

The seed refuses a start that does not fit in the Docker VM: a full disk or
an out-of-memory kill stops other containers too. Measured on Apple Silicon,
in use: Postgres 40 MB, MySQL 140 MB, MongoDB 170 MB, SQL Server 880 MB, the
agent 80 MB. Oracle needs about 1.5 GB of memory and 5 GB of disk for its
image. On a VM without that room the default run stops before Oracle starts:
free room in Docker, or leave Oracle out with
`SEED_ENGINES=postgres,mysql,mssql,mongodb`.

`node scripts/dev/seed-terminal/seed.mjs stop` removes the agent and database
containers, their data and the network, and stops the stub model if it
started it. The gateway keeps running, and the roles show offline.

| Variable | Default | |
|---|---|---|
| `API_URL` | `http://127.0.0.1:8009` | The gateway. |
| `SEED_ENGINES` | all | A comma list of `postgres`, `mysql`, `mssql`, `mongodb`, `oracle`. Only these start and get a role; the others are not touched. |
| `SEED_AGENT` | none | Run the roles on this agent instead of the seed's container. It must have the client CLIs. |
| `SEED_DB_HOST` | `127.0.0.1` | With `SEED_AGENT`: the host where that agent reaches the host ports. |
| `SEED_DB_BIND` | `127.0.0.1` | The address the database ports listen on. An agent on another host needs that host's reachable address or `0.0.0.0`, which opens the databases to your network. |
| `SEED_REPLACE_AGENT` | none | `1` replaces the `seed-terminal-agent` agent when its key is not in `SEED_DIR`. Its old key stops working. |
| `SEED_AGENT_IMAGE` | `hoophq/hoopdev:latest` | The agent container's image. |
| `SEED_AGENT_BIN` | a build of this checkout | A linux `hoop` binary for the agent container. |
| `SEED_AGENT_GATEWAY_HOST` | `host.docker.internal` | The gateway's host as the container reaches it. |
| `SEED_POSTGRES_PORT` … `SEED_ORACLE_PORT` | the table above | Host ports. |
| `SEED_MODEL_PORT`, `SEED_MODEL_HOST` | `18781`, `127.0.0.1` | The stub model, as the gateway reaches it. |
| `SEED_BIND` | `127.0.0.1` | The address the stub model listens on. Docker Desktop reaches `127.0.0.1` through `host.docker.internal`; Docker Engine for Linux needs `0.0.0.0`, which opens it to your network. |
| `SEED_SKIP_ROOM_CHECK` | none | Start even when the VM looks too small. |
| `SEED_DIR` | `$TMPDIR/hoop-seed-terminal` | The agent build and key, `model-stub.log`. |
| `SEED_BOOTSTRAP_EMAIL`, `SEED_BOOTSTRAP_PASSWORD` | the sandbox admin | An admin that creates the seed admin when the organization has users. |
| `ADMIN_USERNAME` | `admin` | The gateway's admin group. |
| `JIRA_URL`, `JIRA_USER`, `JIRA_API_TOKEN`, `JIRA_PROJECT_KEY`, `JIRA_REQUEST_TYPE_ID` | none | All five tie `seed-term-jira` to the Jira issue template `seed-term-jira`. |
| `JIRA_CMDB_FIELD`, `JIRA_CMDB_OBJECT_TYPE` | none | Add the CMDB field: a custom field and an Assets object type of that Jira. |

What it does:

1. Logs in as the seed admin, upserts the users, and turns
   `experimental.agents` on, and `experimental.new_web_terminal` when the
   gateway's build has it.
2. Starts the database containers, the agent container and the stub model,
   loads the fixtures, and waits for the agent to connect.
3. Upserts the roles, the access request rule, the stub provider and the
   analyzer rule.
4. Runs one query on each engine role with `POST /api/sessions`, and stops
   when one does not return the fixture rows.

## Users

Password for all: `hoop-seed-1234`.

| User | Email | Groups |
|---|---|---|
| admin | `admin@seed.example.com` | `admin`. The runbooks seed's admin. |
| requester | `requester@seed.example.com` | `seed-term-requesters`: a member |
| approver | `approver@seed.example.com` | `seed-term-approvers`: reviews `seed-term-review` |

## Roles

All have exec, connect and runbooks enabled. Database roles show the schema
and take the gateway's default command.

| Role | What it exercises |
|---|---|
| `seed-term-postgres`, `seed-term-mysql`, `seed-term-mssql`, `seed-term-mongodb`, `seed-term-oracle` | One per engine of `SEED_ENGINES`: query output, the schema tree. |
| `seed-term-shell-a`, `seed-term-shell-b`, `seed-term-shell-c` | Plain bash (`seed-term-shell`). Parallel Mode. |
| `seed-term-metadata` | Requires metadata `ticket_id` and `reason`: exec without them answers 422. |
| `seed-term-review` | Access request rule `seed-term-review`: a run waits for one approval from `seed-term-approvers`. |
| `seed-term-analyzer` | Analyzer rule `seed-term-analyzer`: high is blocked, medium needs a review (`seed-term-review`), low runs. The stub answers high, or the level a `hoop_stub_risk=<level>` line of the script names. |
| `seed-term-jira` | Jira issue template with the `JIRA_*` variables: two prompts and, with `JIRA_CMDB_*`, a CMDB field. Plain bash without them. |

## Not covered

- Jira without the `JIRA_*` variables: there is no Jira twin.
- `GET /api/connections/<role>/databases` on Oracle: the gateway answers 400
  for that subtype.
- `make run-dev` (untested): its gateway runs in a container, so set
  `SEED_MODEL_HOST=host.docker.internal` (and `SEED_BIND=0.0.0.0` on Docker Engine for Linux).

A re-run resets the seeded roles, rules and users and reloads the fixtures.
It does not reset a seed user's password.

## Check it

`node scripts/dev/seed-terminal/seed.mjs snapshot` prints the seeded objects
as the API reads them, without ids and times.

`node --test scripts/dev/seed-terminal/seed.test.mjs` checks the catalog, the
fixtures, the room check and that this README names only what the seed has. With `API_URL` set (and
`SEED_ENGINES` as the seed ran), it also seeds that stack twice and after
edits and compares the snapshots, runs a query and the schema routes on each
engine, and runs the paths of the Roles table.
