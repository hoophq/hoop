## Development

Start with the sidecar: it is the product, and it needs no gateway, agent or database.

### Sidecar

```sh
make test-sidecar                               # every module under sidecar/
cd deploy/docker-compose/envoy-stack && ./run.sh # Envoy + sidecar + Postgres + HTTP service
```

Building needs the private libhoop modules:

```sh
export GOPRIVATE=github.com/hoophq/libhoop,github.com/hoophq/libhoop-ica
go build -o hoop ./client                        # then: ./hoop start sidecar --config config.yaml
```

`sidecar/CLAUDE.md` has the per-module test commands, and `sidecar/README.md` the config reference. The rest of this file sets up the gateway, which the control plane also runs.

### Gateway

To start a gateway development server it requires the following local tools:

- [Go 1.26.10](https://go.dev/doc/install)
- [Rust](https://www.rust-lang.org/tools/install)
- [Rust-Cross](https://github.com/cross-rs/cross)
- [Docker](https://docs.docker.com/engine/install/)
- [Clojure / Java](https://clojure.org/guides/install_clojure)
- [git](https://git-scm.com/book/en/v2/Getting-Started-Installing-Git)
- Postgres Server (remote or local)
- [node / npm](https://nodejs.org/en/download)

### Start a postgres server

Start and bootstrap a postgres server in background

```sh
make run-dev-postgres
```

> If you already have a postgres server, you don't need to execute this step.

### Start the server

The configuration file to run the development server is located at `.env`.

```sh
# edit .env file with your favorite editor
cp .env.sample .env
```

> The sample configuration file doesn't have a default identity provider. Make sure to configure one to be able to run this project.
> By default this command will build the agentrs and will run inside the docker

```sh
make run-dev
```

#### Webapp Setup

To build the Webapp into the gateway

```sh
make build-dev-webapp
```

### Run more than one stack

`make run-dev` runs one stack per host. To run one stack per git worktree, give each worktree a slot from 1 to 9. Slot 0 is the default and does not change.

| | Slot 0 | Slot N |
|---|---|---|
| Container and image | `hoopdev` | `hoopdev-N` |
| Host ports | 8009, 8010, 15432, 12222, 13389, 18888, 2225 | each port + N*100 |

In the worktree's `.env`, set the slot's URLs. `run.sh` stops if they do not match the slot. Use the `POSTGRES_DB_URI` of slot 0 with a different database name, so that each branch runs its own migrations.

```sh
API_URL=http://127.0.0.1:8109    # 8009 + N*100
GRPC_URL=grpc://127.0.0.1:8110   # 8010 + N*100
```

Create the database once, then start the slot:

```sh
docker exec hoopdevpg createdb hoopdev_slot1
HOOPDEV_SLOT=1 make run-dev
```

- The gateway proxies (Postgres, SSH, RDP, HTTP) are off on a new database. In slot N, give them the slot's ports, for example `0.0.0.0:15532` for Postgres in slot 1. Credentials carry this port, so a proxy left on 15432 sends clients to slot 0.
- Start `make run-dev-postgres` from one checkout only. It stops and replaces the `hoopdevpg` container.
- Slot N reads the Alcatraz model cache but does not fill it. Fill it from slot 0 first.
- The control plane takes its port from the shell: `PORT=8119 make run-dev-control-plane`.
- The SPIFFE scripts target slot 0 only.

### Seed sessions

```sh
make seed-dev-sessions
```

Writes every session kind of the Sessions behavior matrix into the running stack: a user per role, 283 sessions (exec, pty, SSH, wire-proto postgres, httpproxy, RDP, reviews, payloads above 4 MB, a batch, a workflow of 210), and two sidecar sessions sent to `POST /api/sidecars/events`. Two runs write the same rows. It needs `psql`, `AUTH_METHOD=local` and an Enterprise license; no Go. Users, variables and the map from matrix rows to sessions: `scripts/dev/seed-sessions/README.md`.

### Seed resources

```sh
make seed-dev-resources
make seed-dev-resources-empty
```

The first writes the rows of the Resources behavior matrix: a resource per type family of the setup wizard, a resource with 55 roles, a sidecar mirror, an agent-managed role, tags, attributes, a BigQuery federation config, three AWS Connect jobs, an admin and a standard user. Two runs write the same rows. The second deletes every connection and resource of the organization and its protection profile, for the onboarding. Both need `psql`, `AUTH_METHOD=local` and the stack's agent; no Go. Users and the map from matrix rows to rows: `scripts/dev/seed-resources/README.md`.

### Compare two UIs on one stack

To record one flow on the origin/main UI and on a branch UI, run one gateway and one database, and serve each UI from its own origin. Both read the same rows; only the UI differs.

| UI | Served by | URL |
|---|---|---|
| origin/main | the gateway, from `dist/dev/resources` | `http://127.0.0.1:8009` |
| branch | Vite, which sends `/api` to `API_URL` | `http://localhost:5173` (Vite listens on `localhost` only) |

1. Build the origin/main UI in its own worktree, and put it where the stack's gateway reads it:

   ```sh
   git worktree add ../hoop-main origin/main
   (cd ../hoop-main && make build-dev-webapp)
   rm -rf dist/dev/resources && cp -a ../hoop-main/dist/dev/resources dist/dev/resources
   ```

2. Start the stack with `make run-dev`. If it already runs, restart its container: the gateway reads `index.html` once at boot.
3. Seed it: `make seed-dev-sessions`.
4. Serve the branch UI against the same gateway: `cd webapp_v2 && npm run dev:full`.
5. Log in on each origin. The token is in each origin's `localStorage`, so a login on one does not log in the other.

On another port (a slot, say 8109), start the two dev servers apart, so that only Vite gets `API_URL`. The CLJS bundle then calls `/api` on its own origin, through Vite:

```sh
npm --prefix webapp run dev                               # no API_URL in webapp/.env
cd webapp_v2 && API_URL=http://127.0.0.1:8109 npm run dev
```

### Build Dev Client

By default versioned clients are builded to strict connect via TLS. In order to build a client that permits connecting to remote hosts without TLS, execute the instruction below:

```sh
# generate binary at $HOME/.hoop/bin/hoop
make build-dev-client
```

> `make build-dev-client` writes `$HOME/.hoop/bin/hoop`, the path `hoop versions` also manages. `scripts/dev/run-spiffe-agent.sh` still expects `$HOME/.hoop/dev/hoop`; set `HOOP_BIN` to point it at the dev build.

### Data Masking Setup

The sidecar masks in process and needs nothing here. On the gateway, the agent masks through `DLP_PROVIDER`: `alcatraz` runs in process and needs no service. Start Presidio only to work on the `mspresidio` provider or on RDP PII analysis:

```sh
make run-dev-presidio
```

### SPIFFE Agent Setup

Hoop can authenticate agents with SPIFFE JWT-SVIDs instead of DSN tokens. For local development we ship a minter that generates a trust bundle, signing key, and a short-lived JWT on your workstation: no SPIRE server required. See the [SPIFFE docs](https://hoop.dev/docs/setup/deployment/spiffe) for the full feature.

1. Mint the SPIFFE artifacts and patch `.env` with `HOOP_SPIFFE_*` vars:

```sh
make run-dev-spiffe-prep
```

This writes a managed block into `.env`:

```sh
# <<<HOOP_SPIFFE_DEV>>>
HOOP_SPIFFE_MODE=enforce
HOOP_SPIFFE_TRUST_DOMAIN=local.test
HOOP_SPIFFE_BUNDLE_JWKS=<base64-encoded JWKS>
HOOP_SPIFFE_AUDIENCE=http://127.0.0.1:8009
HOOP_SPIFFE_REFRESH_PERIOD=30s
# <<</HOOP_SPIFFE_DEV>>>
```

and emits three files under `dist/dev/spiffe/`:

- `priv.pem`: RSA signing key (reused across runs, so the bundle stays stable)
- `bundle.jwks`: JWKS trust bundle; its contents are base64-encoded into `HOOP_SPIFFE_BUNDLE_JWKS` in `.env`, so no file mount is needed in the gateway container
- `agent.jwt`: JWT-SVID for `spiffe://local.test/agent/local-dev`, 24h TTL (re-minted every run)

2. Start (or restart) the gateway so it picks up the new `HOOP_SPIFFE_*` vars:

```sh
make run-dev
```

> If `run-dev` was already running before step 1, `Ctrl-C` and start it again. SPIFFE configuration is loaded at gateway boot.

3. In another terminal, start a host-side agent that authenticates with the minted JWT:

```sh
make run-dev-spiffe-agent
```

This script:

- rebuilds `$HOME/.hoop/dev/hoop` if source files under `agent/` or `common/clientconfig/` are newer than the binary
- reads `POSTGRES_DB_URI` from `hoopdev`'s env and seeds two rows in `hoopdevpg` (idempotent):
  - `private.agents` → a `spiffe-agent` row
  - `private.agent_spiffe_mappings` → maps `spiffe://local.test/agent/local-dev` to that agent
- launches the agent on your host with `HOOP_SPIFFE_KEY_FILE=dist/dev/spiffe/agent.jwt`, `HOOP_GRPCURL=127.0.0.1:8010`

The trust bundle is delivered to the gateway via `HOOP_SPIFFE_BUNDLE_JWKS` in `.env` (set by `run-dev-spiffe-prep`), so this script does not touch the gateway container's filesystem.

`Ctrl-C` stops only the agent; `run-dev` keeps running.

#### Overriding defaults

| Variable | Default | Where it's used |
|---|---|---|
| `HOOP_SPIFFE_TRUST_DOMAIN` | `local.test` | Embedded in the minted JWT and the gateway config |
| `HOOP_SPIFFE_ID` | `spiffe://local.test/agent/local-dev` | Subject of the minted JWT and the DB mapping |
| `HOOP_SPIFFE_AUDIENCE` | `http://127.0.0.1:8009` | `aud` claim the gateway enforces |
| `HOOP_SPIFFE_TTL` | `24h` | Lifetime of the minted JWT |
| `HOOPDEV_APP_CONTAINER` | `hoopdev` | Gateway container (`POSTGRES_DB_URI` source) |
| `HOOPDEV_DB_CONTAINER` | `hoopdevpg` | Postgres container where `psql` runs |

#### Re-minting / rotating the JWT

The minter always writes a fresh `agent.jwt` while reusing `priv.pem`/`bundle.jwks`. To rotate:

```sh
make run-dev-spiffe-prep         # new agent.jwt, same bundle
# agent picks it up on its next reconnect (Refresh() is called in the backoff loop)
```

To rotate the signing key too, delete `dist/dev/spiffe/priv.pem` before running prep, then restart the gateway so it refreshes the bundle.

#### Disabling SPIFFE

Edit `.env` and change `HOOP_SPIFFE_MODE=enforce` to `HOOP_SPIFFE_MODE=disabled` (or remove the managed block entirely), then restart `run-dev`. `enforce` is the only "on" value: the gateway always rejects invalid SVIDs and never falls back to DSN on a JWT-shaped token.

## Running Tests

### Unit tests

```sh
make test-oss
```

Fast, no external dependencies. Runs in CI on every PR.

### Integration tests

```sh
make test-integration
```

End-to-end tests under `agent/integration/` that drive the real `controller.Agent` against real upstream servers (Postgres today; SSH and MySQL coming). They live behind the `//go:build integration` tag so they're invisible to `make test-oss`.

Requirements:

- **Docker daemon** running on the host: [testcontainers-go](https://golang.testcontainers.org/) manages the upstream container lifecycle.
- **Enterprise `libhoop`.** The integration suite drives real protocol proxying, which lives in the private module `github.com/hoophq/libhoop`. Set `GOPRIVATE=github.com/hoophq/libhoop` and give git credentials for the repo; without them the build fails outright rather than degrading to no-op handlers. To run against a local clone at `./libhoop`, use `make libhoop-dev`. CI authenticates with `secrets.GH_TOKEN` in its `Authenticate private modules` step.

CI runs integration tests on every PR via the `Integration Test` job in `.github/workflows/pullrequest.yml`.

## Swagger / OpenAPI

This project uses [swag](https://github.com/swaggo/swag) to generate the api documentation. Make sure to generate it every time a change is made in the API:

```sh
make generate-openapi-docs
```

The gateway will expose the the openapi spec at `/api/openapiv2.json` and `/api/openapiv3.json`. Use your favorite openapi ui to view the documentation:

- https://swagger.io/tools/swagger-ui/
- https://redocly.github.io/redoc/

### Running Migrations

Install the [golang migrate cli](https://github.com/golang-migrate/migrate/releases/tag/v4.16.2) in your local machine

1. In the root folder of the project, run the following command:

```sh
migrate create -ext sql -dir gateway/migrations -seq my_new_change
```

2. Add the `up` and `down` migrations
3. Start the gateway and it will automatically apply all migrations
4. Test reverting the migration

```sh
migrate -database 'postgres://hoopdevuser:1a2b3c4d@127.0.0.1:5449/hoopdevdb?sslmode=disable' -path gateway/migrations/ down 1
```

### Migration Best Practices

- https://github.com/golang-migrate/migrate/blob/master/MIGRATIONS.md

### How to create a new release

1. After your pull request is merged into the main branch, update your local repository by pulling the latest changes:
```sh
git checkout main
git pull origin main
```

2. Run the release command:
```sh
make publish
```
Note: This step requires the GitHub CLI (gh) installed and authenticated with your GitHub account.

3. The release process automatically gathers all commits added since the last release and includes them in 
the new release notes.

4. Versioning rules `<version>.<minor>.<patch>`
- VERION (X.0.0) – Increment when you make incompatible API changes.
- MINOR (0.X.0) – Increment when you add functionality in a backward-compatible way.
- PATCH (0.0.X) – Increment when you make backward-compatible bug fixes.

### Development Production Builds

Every new commit in a Pull Request generates a production build for testing purporses.
The assets are tagged with the following semantic version:

- `{PR_NUMBER}.0.0-{PR_GIT_SHA_SHORT}`

> SHA_SHORT is the first 8 characters of the commit

To test it, access the [releases page](https://github.com/hoophq/hoop/releases) to see all the available assets.
Make sure to change the version of each asset with the new tag.

## Building Docker Agent Tools Image

The `agent-tools` image is normally built and published by the `agent-tools`
GitHub Actions workflow whenever `Dockerfile.tools` changes. To build it manually
you need Docker and [Docker Buildx](https://github.com/docker/buildx):

```sh
docker buildx build \
  --platform linux/amd64,linux/arm64 \
  -f Dockerfile.tools \
  --tag hoophq/agent-tools:noble-20251013 \
  --push .
```

### Two image trains (AGPL/SSPL, DEP-66)

`Dockerfile.tools` builds two trains, selected by the `INCLUDE_LEGACY_MONGO`
and `INCLUDE_BUILD_HEADERS` build args:

- **legacy** (both args default): includes the legacy MongoDB 5.0 shell, which
  is **SSPL-licensed**, and the Python/unixODBC/kernel build headers. Published
  as `hoophq/agent-tools:noble-<date>-<sha>` and consumed by `hoophq/hoopdev`.
  Its pins stay, except where upstream dropped a version: gcloud 533 → 578,
  the GKE plugin package renamed to `google-cloud-cli-gke-gcloud-auth-plugin`
  (578), `postgresql-client-16` 16.14 → 16.15.
- **clean** (`INCLUDE_LEGACY_MONGO=false`, `INCLUDE_BUILD_HEADERS=false`):
  drops the SSPL shell and relies on `mongosh` (Apache-2.0), drops the build
  headers, and takes newer pins for the bundled CLIs (see the `clean_build_args`
  block in `.github/workflows/agent-tools-build.yml`). Published with a
  `-clean` tag suffix and consumed by the clean image line
  (`hoophq/hoop-ng` / `hoophq/hoopdev-ng`, see the helm `hoop-ng` /
  `hoopagent-ng` charts).

The trains are **not** interchangeable beyond the licence difference. Switching
an image to the clean train also means:

- No `python3-dev`, `unixodbc-dev`, `alien`, `elfutils` or `libelf-dev`. An
  image built `FROM` the clean train that `pip install`s a native extension
  (`pyodbc`, `pymssql`, …) must either install its own build dependencies or
  restrict itself to prebuilt wheels: otherwise any source build fails.
- Newer kubectl / sqlcmd / Node / mongosh / MongoDB tools versions. gcloud and
  the AWS CLI match the legacy train.

`INCLUDE_BUILD_HEADERS=true` on the legacy train is a **compatibility
guarantee**, not an accident: those headers are the single largest CVE
contributor in the image, and they are kept only because published
`hoophq/hoopdev` descendants compile native extensions against them today.
Removing them from the legacy default is a breaking change for those consumers.
Before flipping or deleting that default, an owner must inventory the derived
images that need them, announce the change with a stated migration window, and
name the release it takes effect in. Until that is done, the default stays.

The CI license gate is two-layered: Trivy scans the apt/language layer, and
`scripts/ci/check-manual-binaries.py` covers hand-installed (curl/tarball/zip)
binaries that Trivy cannot see: every such binary must be declared in
`licenses/manual-binaries.toml`, and an AGPL/SSPL binary may only appear on a
train that explicitly allows it. To run the provenance gate against a built
image locally:

```sh
python3 scripts/ci/check-manual-binaries.py \
  --image hoophq/agent-tools:<tag> --train legacy   # or: --train clean
```

## Feature Flags

The codebase has a per-org feature flag system. A flag is a kill switch an org admin can turn off, not a place to hide unfinished work.

### Adding a new flag

Add one entry to the `catalog` map in `common/featureflag/featureflag.go`:

```go
"experimental.my_feature": {
    Name:        "experimental.my_feature",
    Description: "Short description shown to org admins",
    Default:     true, // false when it changes existing behavior
    Stability:   StabilityExperimental, // or StabilityBeta
    Components:  []Component{ComponentGateway, ComponentAgent},
},
```

That's it. No migrations, no frontend changes. The flag appears automatically in the admin UI at **Settings > Experimental**.

**Naming:** `<stability>.<snake_case_name>` (e.g. `experimental.ssh_multiplex`, `beta.new_proxy`).

### Gating code

**Gateway:**

```go
import "github.com/hoophq/hoop/common/featureflag"

if featureflag.IsEnabled(orgID, "experimental.my_feature") {
    // new path
}
```

**Agent:**

```go
// inside an (*controller.Agent) method; flags belong to the current gateway stream
if a.flags.IsEnabled("experimental.my_feature") {
    // new path
}
```

The agent receives flag updates from the gateway in real-time via gRPC: no polling needed.

**Webapp (ClojureScript):** flags are available in the `/serverinfo` response under `feature_flags`.

### Enabling a flag

An org admin goes to **Settings > Experimental** in the webapp and flips the switch. The change persists to the DB, updates the gateway cache, and broadcasts to all connected agents immediately.

### Rules

- Every experimental PR **must** gate its behavior behind `IsEnabled`. No ungated experimental code on `main`.
- Pick `Default` by blast radius: a feature that only adds a code path is born `true`; one that changes existing behavior is born `false`. Unknown flags return `false`.
- Removing a flag from the catalog disables it everywhere automatically.
- License gating is orthogonal: feature flags compose on top of license checks.

### Key files

| What | Path |
|------|------|
| Flag catalog (source of truth) | `common/featureflag/featureflag.go` |
| Gateway: check a flag | `featureflag.IsEnabled(orgID, name)` |
| Agent: check a flag | `agent/controller/featureflagstate/featureflagstate.go` |
| REST API | `gateway/api/featureflags/featureflags.go` |
| DB model | `gateway/models/org_feature_flags.go` |
| Admin UI | `webapp/src/webapp/settings/experimental/` |
