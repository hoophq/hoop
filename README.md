<h1 align="center">Runtime control for agents</h1>

<p align="center">
Data and context make agents useful. Runtime controls make them safe.<br>
An open-source sidecar. One binary, one config file, MIT.
</p>

<p align="center">
<a href="https://github.com/hoophq/hoop/releases"><img src="https://img.shields.io/github/v/release/hoophq/hoop?style=flat-square" alt="release"></a>
<a href="https://github.com/hoophq/hoop/blob/main/LICENSE"><img src="https://img.shields.io/github/license/hoophq/hoop?style=flat-square" alt="license"></a>
<a href="https://hub.docker.com/r/hoophq/hoop"><img src="https://img.shields.io/docker/pulls/hoophq/hoop?style=flat-square" alt="docker pulls"></a>
<a href="https://github.com/hoophq/hoop/stargazers"><img src="https://img.shields.io/github/stars/hoophq/hoop?style=flat-square" alt="stars"></a>
</p>

## What Your Agent Sees

**The query runs. The sensitive fields stay hidden.**

```
> pull the customer list for the churn report

● postgres(SELECT name, email FROM customers)
  ⎿  name           email
     Ada Lovelace   [REDACTED:EMAIL_ADDRESS]
     Grace Hopper   [REDACTED:EMAIL_ADDRESS]
     hoop.dev · emails redacted at the wire
```

Masking rewrites the response in memory. The request itself is never touched.

**The statement never reaches the database.**

```
> clean up the old test rows in customers

● postgres(DELETE FROM customers WHERE id = 1)
  ⎿  FATAL:  destructive statements are not permitted
     hoop.dev · guardrail: no-destructive-sql
```

The agent receives a PostgreSQL error with the configured message. No SDK or prompt changes are needed.

## Install

```bash
brew tap hoophq/brew https://github.com/hoophq/brew.git
brew install hoop
```

On Linux: `curl -s -L https://releases.hoop.dev/release/install-cli.sh | sh`. The container image is `hoophq/hoopsidecar`. On Kubernetes, see [Deploy on Kubernetes](#deploy-on-kubernetes).

## Configure

Save this as `config.yaml`. It redacts emails and refuses destructive SQL.

```yaml
log_level: info

admin:
  listen: 127.0.0.1:19000        # /healthz /readyz
  api_listen: 127.0.0.1:19002    # /stats /config /events, no authentication

mask:                            # Data Masking
  rules:
    - {name: emails, entities: [EMAIL_ADDRESS], strategy: redact}

guardrails:                      # Guardrails
  rules:
    - name: no-destructive-sql
      type: operation
      operations: [drop, delete, truncate]
      message: destructive statements are not permitted

listeners:
  - name: localdb
    protocol: postgres           # see Supported Protocols
    listen: 127.0.0.1:15432      # where clients connect
    upstream: 127.0.0.1:5432     # your real resource
```

## Run

```bash
hoop start sidecar --config config.yaml --validate # check the config, then exit
hoop start sidecar --config config.yaml           # start
hoop start sidecar --config config.yaml --edit    # start, and edit the file in a local page
```

The free plan runs logged in. On the first run the sidecar prints a link and a code; an admin approves the code in the web app at `https://use.hoop.dev` (or at `HOOP_CONTROL_PLANE_URL`), and the login is saved in `~/.hoop/sidecar/credentials.json`. A run with a license, a token or `--no-login` (which needs a license) does not log in. `hoop start sidecar --help` has the full rules.

`--edit` serves a page on `127.0.0.1:9094` that edits the config file, checks it on this host and reloads it on save. It needs a run that does not log in. See [Config edit page](sidecar/README.md#config-edit-page).

Point your agent at `127.0.0.1:15432` instead of the database.

## Architecture

```
agent / app ──► sidecar listener ──► your database or API
                    │
                    └── outbound HTTPS ──► control plane (optional) ──► PostgreSQL
```

- **Sidecar.** One binary (`hoop start sidecar`) next to each resource. Each listener decodes one wire protocol and forwards to one upstream. Guardrails, Data Masking, the Session Analyzer and the audit trail all run here, in process.
- **Control plane.** Optional. Configures a fleet of sidecars, holds the license, and serves the web app and the Reviews queue. It carries no user traffic. The sidecar opens the connection, so a sidecar host needs no inbound rule.
- **No gateway, no agent, no Presidio.** The sidecar needs none of them.

See the [sidecar guide](sidecar/README.md) and [configuration reference](https://hoop.dev/docs/setup/configuration/hoop-sidecar/config-file).

## Deploy on Kubernetes

```sh
VERSION=$(curl -s https://releases.hoop.dev/release/latest.txt)
helm upgrade --install hoopsidecar \
  https://releases.hoop.dev/release/$VERSION/hoopsidecar-chart-$VERSION.tgz \
  -f sidecar-values.yaml
```

Install the chart once per upstream; the config goes under `config:`. To manage a fleet, also install `hoopcontrolplane-chart`. Values and examples: [`deploy/helm-chart/README.md`](deploy/helm-chart/README.md).

## The Four Controls

**Data Masking.** Rewrites sensitive values in the response, in memory, before they reach the client. The request itself is never touched. Detection runs in the sidecar ([alcatraz](https://github.com/hoophq/alcatraz): pattern and checksum recognizers, plus an optional ONNX model for names, places and organizations). No external masking service is needed.

**Guardrails.** An ordered deny list checked against every statement. Destructive ones never reach the database, and the client reads the reason you wrote.

**Session Analyzer.** An agent scores every action's intent and syntax for risk before it executes. Local rules run first, so a statement a guardrail already refuses never costs a model call.

**Reviews.** Risky operations are held for one-off human approval: in the control plane, or in the sidecar's terminal when it runs without one.

Without a license, one sidecar process runs one guardrail rule and one masking rule. A license lifts both caps.

## Supported Protocols

`postgres`, `mysql`, `mssql`, `oracle`, `mongodb`, `clickhouse`, `http` (including Kubernetes API traffic), `grpc`, `spanner`, `ssh`, `mcp` and `ica` (Citrix). A WASM plug-in adds a protocol of your own. What each one reads and masks: [Protocols](sidecar/README.md#protocols).

## Limits

Check the [sidecar limits](sidecar/README.md#limits) before writing a policy.

- PII detection is pattern-based: neither sound nor complete. Masking does not replace withholding access to a table.
- Each statement is judged alone. There is no transaction context.
- A client that negotiates TLS end to end past the sidecar leaves nothing to inspect. Terminate it on the listener (`downstream_tls`) or in a proxy in front.
- An `ssh` listener records no keystrokes or output for `shell` and `pty`, so there is no replay.
- An `mcp` listener reaches remote MCP servers only; a stdio server needs an HTTP wrapper.
- By default, the sidecar forwards the client's login or `Authorization` header. A [credential pool](https://hoop.dev/docs/setup/configuration/hoop-sidecar/credential-injection) lets it log in upstream instead. Restrict access to pooled listeners and block direct access to the upstream.

## Use the gateway when the sidecar does not cover it

Use the gateway and its agents when you need:

- **Human access with identity:** per-user RBAC, access requests and IdP login for each connection.
- **Session recording and replay**, including interactive SSH, runbooks, or the web terminal.
- **Resources the sidecar does not reach:** RDP, AWS SSM, generic TCP, custom command-line connections, or a stdio MCP server.
- **Gateway-managed credentials** for resources without sidecar credential pools. The `client-stdio` MCP transport sends the connection's environment to the client machine.
- **PII detection on RDP screens** (feature flags `experimental.rdp_pii_detection` and `experimental.rdp_pii_guard`), which needs Microsoft Presidio and an OCR engine.

On the gateway, data masking runs on the agent through `DLP_PROVIDER`: `alcatraz` (in process, no extra service), `mspresidio` (Microsoft Presidio) or `gcp` (Google Cloud DLP, used when `DLP_PROVIDER` is unset). Presidio is never required for the sidecar. [Gateway documentation](https://hoop.dev/docs/gateway/overview).

## The Control Plane

Register sidecars at `/sidecars`, configure listener policies and decide pending Reviews. Slack can deliver reviews. Use the [hosted control plane](https://use.hoop.dev) or run your own.

The control plane is the gateway binary: `hoop start control-plane` starts the same process as `hoop start gateway`, with the session storage defaulting to a temporary directory. To run it locally:

```bash
make run-dev-postgres
make run-dev-control-plane                                      # control plane on :8019
cd webapp_v2 && API_URL=http://localhost:8019 npm run dev       # UI on :5173
```

## What Is in This Repository

| Directory | What it is |
| --- | --- |
| `sidecar/` | The inspection core. Wire bytes to statements, statements to verdicts. |
| `client/` | The `hoop` CLI, including `hoop start sidecar`. |
| `gateway/` | The control plane and the gateway: one server, REST API on :8009, gRPC on :8010. |
| `webapp_v2/`, `webapp/` | React and ClojureScript web apps for the control plane and gateway. |
| `agent/` | The gateway's agent, which runs on your infrastructure and dials the gateway. |
| `agentrs/` | Rust binary for the gateway's RDP proxy and TLS termination. |
| `tunnel/` | Client-side tunnel daemon for gateway connections. |
| `common/` | Shared protocol definitions and utilities. |
| `deploy/` | Helm charts, compose stacks and cloud templates. |

## Contributing

Start with [the docs](https://hoop.dev/docs) and [development setup](DEV.md#sidecar). Builds require access to the private `libhoop` module. The CLI and `hoop-inspect` also require `libhoop-ica`.

Questions and ideas go in [Discussions](https://github.com/hoophq/hoop/discussions).

## License

MIT Licensed.
