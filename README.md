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

A real pgwire error carrying the message you wrote in the config. The agent reads why it was refused instead of guessing at a dropped connection.

The agent never knows the sidecar exists. No SDK, no prompt changes, no agent-side config.

## Install

```bash
brew tap hoophq/brew https://github.com/hoophq/brew.git
brew install hoop
```

On Linux: `curl -s -L https://releases.hoop.dev/release/install-cli.sh | sh`. The container image is `hoophq/hoopsidecar`. On Kubernetes, see [Deploy on Kubernetes](#deploy-on-kubernetes).

## Configure

One file. This one redacts emails and refuses destructive SQL.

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

`--edit` serves a page on `127.0.0.1:9094` (`--edit-listen` moves it) that edits the config file, checks it on this host, and reloads it on save. The log prints its link, with a token that changes at each start. It needs a run that does not log in, which means a license: a logged-in sidecar takes its config from the control plane. See the sidecar README, "Editing the config file in a page".

Point your agent at `127.0.0.1:15432` instead of the database. Your agents change one thing: the port in their connection string. The sidecar runs next to your database, not in place of it.

## Architecture

```
agent / app ──► sidecar listener ──► your database or API
                    │
                    └── outbound HTTPS ──► control plane (optional) ──► PostgreSQL
```

- **Sidecar.** One binary (`hoop start sidecar`) next to each resource. Each listener decodes one wire protocol and forwards to one upstream. Guardrails, Data Masking, the Session Analyzer and the audit trail all run here, in process.
- **Control plane.** Optional. Configures a fleet of sidecars, holds the license, and serves the web app and the Reviews queue. It carries no user traffic. The sidecar opens the connection, so a sidecar host needs no inbound rule.
- **No gateway, no agent, no Presidio.** The sidecar needs none of them.

The full reference is [`sidecar/README.md`](sidecar/README.md).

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

Wire protocols outlive models, frameworks, and MCP. The sidecar works behind whatever interface your agent uses.

## Limits

Read the full list in [`sidecar/README.md`](sidecar/README.md#limits) before you write a policy. The ones that change a design:

- PII detection is pattern-based: neither sound nor complete. Masking does not replace withholding access to a table.
- Each statement is judged alone. There is no transaction context.
- A client that negotiates TLS end to end past the sidecar leaves nothing to inspect. Terminate it on the listener (`downstream_tls`) or in a proxy in front.
- An `ssh` listener records no keystrokes or output for `shell` and `pty`, so there is no replay.
- An `mcp` listener reaches remote MCP servers only; a stdio server needs an HTTP wrapper.
- The sidecar injects no upstream login, password or token: it forwards the client's own login or `Authorization` header, so the application keeps the key and code that skips the sidecar still reaches the upstream. Exceptions: the `ssh` relay holds stored keys, and `upstream_tls` can hold an mTLS client certificate. Credential support is coming.

## Use the gateway when the sidecar does not cover it

hoop.dev began as a gateway for human access to infrastructure. It still ships and is still supported. Use the gateway and its agents, not the sidecar, when you need:

- **Human access with identity:** per-user RBAC, access requests and IdP login for each connection.
- **Session recording and replay**, runbooks, or the web terminal.
- **Resources the sidecar does not reach:** RDP, AWS SSM, generic TCP, custom command-line connections, or a stdio MCP server.
- **Interactive SSH with replay**, which the sidecar `ssh` listener does not record.
- **The upstream credential kept from the application:** the gateway holds it, so the application never has the key. The `client-stdio` MCP transport is the exception: it sends the connection's environment to the client machine.
- **PII detection on RDP screens** (feature flags `experimental.rdp_pii_detection` and `experimental.rdp_pii_guard`), which needs Microsoft Presidio and an OCR engine.

On the gateway, data masking runs on the agent through `DLP_PROVIDER`: `alcatraz` (in process, no extra service), `mspresidio` (Microsoft Presidio) or `gcp` (Google Cloud DLP, used when `DLP_PROVIDER` is unset). Presidio is never required for the sidecar. [Gateway documentation](https://hoop.dev/docs/gateway/overview).

## The Control Plane

One sidecar runs from one config file. A fleet needs one place to see them all.

The control plane is the admin surface for that. Register sidecars and watch the fleet at `/sidecars`, set Guardrails, Data Masking and Session Analyzer rules on their listeners, and approve or reject held operations in Reviews. Slack can deliver reviews. Admins sign in here. A hosted one runs at `https://use.hoop.dev`.

The control plane is the gateway binary: `hoop start control-plane` starts the same process as `hoop start gateway`, with the session storage defaulting to a temporary directory. To run it locally:

```bash
make run-dev-postgres
make run-dev-control-plane                                      # control plane on :8019
cd webapp_v2 && API_URL=http://localhost:8019 npm run dev       # UI on :5173
```

## Why This Exists

Nobody runs agents in production because they want agents in production. They do it because agents need context and data to be useful.

That risk moves at machine speed. An agent that drops a table is not smart. It is fast. A static rule cannot judge intent, and a human cannot review at machine speed.

So the control has to be an agent too. One that moves as fast as yours, with a single job: read every statement live and stop the dangerous one before it lands.

**Not a PAM.** PAM decides who connects. Once a user is connected, PAM is done. hoop.dev controls what every statement does and what comes back.

**Not an MCP gateway.** MCP gateways broker one interface. The sidecar sits on the wire underneath, so it covers the protocols an MCP server never speaks.

**Not an agent sandbox.** Sandboxes isolate the agent. The sidecar governs the connection between the agent and the resource it needs.

**Not a platform you migrate to.** Keep your identity stack, keep your sandbox, keep what you run. The sidecar rides next to it.

## What Is in This Repository

| Directory | What it is |
| --- | --- |
| `sidecar/` | The inspection core. Wire bytes to statements, statements to verdicts. |
| `client/` | The `hoop` CLI, including `hoop start sidecar`. |
| `gateway/` | The control plane and the gateway: one server, REST API on :8009, gRPC on :8010. |
| `webapp_v2/`, `webapp/` | The web app the control plane and the gateway serve. `webapp/` is the legacy ClojureScript app that `webapp_v2/` replaces page by page. |
| `agent/` | The gateway's agent, which runs on your infrastructure and dials the gateway. |
| `agentrs/` | Rust binary for the gateway's RDP proxy and TLS termination. |
| `tunnel/` | Client-side tunnel daemon for gateway connections. |
| `common/` | Shared protocol definitions and utilities. |
| `deploy/` | Helm charts, compose stacks and cloud templates. |

## Contributing

Policy rule types, masking strategies, protocol coverage, documentation. Start with [the docs](https://hoop.dev/docs).

The wire protocol codecs live in a private module, `github.com/hoophq/libhoop`, so building the CLI, the gateway, the agent or the sidecar needs `GOPRIVATE=github.com/hoophq/libhoop` and credentials for it. The `hoop` CLI and the `hoop-inspect` binary (`sidecar/cmd`) also link the Citrix ICA engine, so they need `github.com/hoophq/libhoop-ica` in `GOPRIVATE` too. Development setup is in [`DEV.md`](DEV.md).

Questions and ideas go in [Discussions](https://github.com/hoophq/hoop/discussions).

## License

MIT Licensed.
