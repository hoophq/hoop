# Development

### Sidecar

Use the Go version in [`go.work`](go.work) and Git credentials for the private
`libhoop` module. The CLI and `hoop-inspect` also need `libhoop-ica`.

```sh
export GOPRIVATE=github.com/hoophq/libhoop,github.com/hoophq/libhoop-ica
go build -o hoop ./client                        # then: ./hoop start sidecar --config config.yaml
make test-sidecar                               # sidecar modules in go.work
cd deploy/docker-compose/envoy-stack && ./run.sh # Docker demo with Postgres and HTTP
```

See the [sidecar guide](sidecar/README.md) for configuration and [tests](sidecar/README.md#testing).
The control plane runs the gateway binary. The sidecar needs neither a gateway nor an agent.

### Gateway

In addition to [Go](https://go.dev/doc/install), install:

- [Rust](https://www.rust-lang.org/tools/install)
- [Rust-Cross](https://github.com/cross-rs/cross)
- [Docker](https://docs.docker.com/engine/install/)
- [Clojure / Java](https://clojure.org/guides/install_clojure)
- [git](https://git-scm.com/book/en/v2/Getting-Started-Installing-Git)
- Postgres Server (remote or local)
- [node / npm](https://nodejs.org/en/download)

### Start a PostgreSQL server

Run `make run-dev-postgres` unless you already have a server.

### Start the server

Copy `.env.sample` to `.env` and configure an identity provider. Then start the
Docker stack, which builds `agentrs` by default:

```sh
make run-dev
```

#### Webapp Setup

Run `make build-dev-webapp` before `make run-dev` to serve the web app from the gateway.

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

Seeds repeatable session data, including sidecar events, using `psql`, `AUTH_METHOD=local` and an Enterprise license. See [users, variables and cases](scripts/dev/seed-sessions/README.md).

### Seed resources

```sh
make seed-dev-resources
make seed-dev-resources-empty
```

The first command seeds resources, roles, tags and users. **The second deletes all connections, resources and the protection profile for the organization** to exercise onboarding. Both need `psql`, `AUTH_METHOD=local` and the stack's agent. See [users and cases](scripts/dev/seed-resources/README.md).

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

Release clients require TLS for remote hosts. For development without TLS, run `make build-dev-client`.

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

Includes WASM generation, sidecar modules and codec plug-ins. See the [Makefile](Makefile) for prerequisites.

### Integration tests

```sh
make test-integration
```

The tests under `agent/integration/` use the `integration` build tag and run the agent against upstream servers in Docker. Start Docker and configure [private module access](#sidecar). To use a clone at `./libhoop`, run `make libhoop-dev`.

## Swagger / OpenAPI

After a gateway route or schema change, run `make generate-openapi-docs` with
[swag](https://github.com/swaggo/swag) v1.16.3. The gateway serves
`/api/openapiv2.json` and `/api/openapiv3.json`.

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

Apply one PR label: `major` for breaking changes, `minor` for new features,
`patch` for fixes or `skip-release` for changes that need no release.
[Auto-release](.github/workflows/auto-release.yml) uses the label on merge.
For a manual release, authenticate `gh`, run `make publish` from current
`main`, choose the version and review the generated notes before confirming.

### Development Production Builds

[PR previews](.github/workflows/pullrequest-release.yml) use
`{PR_NUMBER}.0.0-g{SHORT_SHA}` under `https://releases.hoop.dev/release/`.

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

### Two image trains (AGPL/SSPL)

`Dockerfile.tools` builds two trains, selected by the `INCLUDE_LEGACY_MONGO`
and `INCLUDE_BUILD_HEADERS` build args:

- **legacy** (both args default): includes the legacy MongoDB 5.0 shell, which
  is **SSPL-licensed**, and the Python/unixODBC/kernel build headers. Published
  as `hoophq/agent-tools:noble-<date>-<sha>` and consumed by `hoophq/hoopdev`.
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

**Web app:** read `feature_flags` from `/serverinfo`. An organization admin can switch flags at **Settings > Experimental**.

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
