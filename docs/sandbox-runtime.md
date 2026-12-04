# Hoop sandbox runtime

Keep `hoop sandbox run claude` stable as launch config moves from a local profile to the Hoop control plane. OpenShell owns isolation, and Hoop Sidecar inspects traffic. Neither the Hoop CLI nor the sandbox receives real upstream credentials.

```mermaid
flowchart LR
    CLI[Mac terminal: hoop sandbox run claude]
    Local[Phase 1: local launch profile] --> CLI
    CLI -->|Phase 2: request launch authorization| Plane[Hoop control plane]
    Plane -->|authorized profile and policy revision| CLI
    CLI -->|create and attach| Gateway[OpenShell gateway]
    Gateway --> Claude[Claude Code in a Linux sandbox]
    Claude --> Supervisor[OpenShell supervisor]
    Supervisor -->|inspect before credential injection| Sidecar[Hoop Sidecar]
    Supervisor -->|if allowed: inject key and forward| Anthropic[Anthropic]
    Plane -->|managed inspection config via Sidecar handshake| Sidecar
    Supervisor -->|Phase 3: separately authorized DB route| Sidecar
    Sidecar --> Postgres[Postgres]
```

| Phase | Change | Acceptance |
| --- | --- | --- |
| 1. Local Claude launch | Adapt the Claude image, provider profile, and fail-closed policy from the Hoop OpenShell integration. Wrap a pinned `openshell` CLI against an existing gateway. | Interactive launch, exit status and cleanup work. A policy denial or unavailable middleware sends nothing upstream. |
| 2. Managed launch | Resolve the launch profile after `hoop login`. Bind the authorized user, organization, upstreams, and policy revision to the actual sandbox ID. Reuse the Sidecar handshake for inspection config. | Start only after the required policy is applied. No fallback to local config on denial or outage. |
| 3. Named upstreams | Add a named Postgres resource through an existing Sidecar listener. Authorize it separately from Anthropic. | Claude-only sessions cannot reach Postgres. Authorized sessions reach it only through Sidecar. |

Phase 1 targets an Apple Silicon Mac with Docker Desktop running Linux workloads. It uses an empty workspace: no project mounts, upload, or write-back. Add explicit file upload and reviewed diff export separately. Other agents, host observation, and a native runtime are outside this plan.

## Phase 1 setup

Use [OpenShell 0.1.11](https://docs.nvidia.com/openshell/v0.1.11/about/installation)
with a Docker-backed gateway. On Apple Silicon, use Docker Desktop and an ARM64
Linux image. The gateway needs launch signing, and both the gateway and its
supervisors must reach Hoop's OpenShell middleware over authenticated TLS.

1. Register Hoop with `hoop openshell init` against the gateway's TOML. Set
   `--endpoint` to the middleware HTTPS endpoint and `--tls-ca` if needed.
   Restart the gateway and check `openshell --gateway dev gateway info` for
   `hoop-guard`. Keep the pre-credential HTTP request binding enabled. Run the
   middleware outside the sandbox with the `llm-dlp` profile. For the standalone
   `hoop start openshell` command, use `--audit-redact-statements`.
2. Get the [Claude pack from hoop-openshell](https://github.com/hoophq/hoop-openshell/tree/38167d0c34958ce9d09221697f6f0691026116c3/agents/claude).
   Build the image on the Docker daemon the gateway uses, then import the
   provider profile.
   Set `ANTHROPIC_API_KEY` securely in the operator's environment for provisioning
   only. Do not put the key in launch config or pass it to `hoop sandbox run`.

   ```sh
   git clone https://github.com/hoophq/hoop-openshell.git
   git -C hoop-openshell checkout --detach 38167d0c34958ce9d09221697f6f0691026116c3
   pack=hoop-openshell/agents/claude
   docker build -t hoop-claude:2.1.114 "$pack"
   openshell --gateway dev --workspace default profile import -f "$pack/provider.yaml"
   openshell --gateway dev --workspace default provider create \
     --name hoop-claude --type hoop-claude-code --from-existing
   ```

3. Install the policy and create the local launch profile:

   ```sh
   mkdir -p "$HOME/.hoop/sandbox"
   cp "$pack/policy.yaml" "$HOME/.hoop/sandbox/claude-policy.yaml"
   ```

   `~/.hoop/sandbox/claude.json`:

   ```json
   {
     "gateway": "dev",
     "workspace": "default",
     "image": "hoop-claude:2.1.114",
     "provider": "hoop-claude"
   }
   ```

4. Run `hoop sandbox run claude`. No Hoop login is needed. OpenShell uses the
   credentials configured for the named gateway; they must grant access to
   `gateway info` and sandbox operations in the selected workspace.

The launcher checks the effective policy before starting Claude. The pack
allows `api.anthropic.com` for inference and `platform.claude.com` for Claude
startup. Both require Hoop inspection. Use a trusted gateway without a global
policy override, and leave policy proposal approval manual. The launcher
deletes its sandbox when Claude exits or Hoop receives an interrupt.
If the launcher is killed, OpenShell's ephemeral main process limits the
sandbox to eight hours. If deletion fails, Hoop prints the exact command to
delete that sandbox.
