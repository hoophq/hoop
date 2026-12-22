# Remote sandbox for coding agents

`hoop sandbox run claude`, run in a GitHub repository on a developer's machine, starts Claude Code in an OpenShell sandbox on a remote Linux host. The repository, Claude Code and every tool call run on the host. The developer's machine holds only a client certificate.

All sandbox traffic leaves through OpenShell policy. The model credential, the GitHub token and database credentials stay on the host. The sandbox gets placeholders, which OpenShell swaps for the real value on the allowed hosts only.

## Host requirements

- Ubuntu 24.04, amd64 or arm64, kernel 6.2 or later (Landlock ABI 3).
- 2 vCPU and 8 GB run one developer with two sandboxes. A build inside each sandbox needs more.
- 50 GB disk.
- systemd. The host services run as user units of the account that runs `host init`.
- Inbound: TCP 17671 from developers, or from 35.235.240.0/20 for a Google IAP tunnel. SSH from the admin.
- Outbound TCP 443: `api.anthropic.com`, `platform.claude.com`, `claude.ai`, `github.com`, `api.github.com`, `codeload.github.com`, `objects.githubusercontent.com`, `release-assets.githubusercontent.com`, Docker Hub, `quay.io`, Ubuntu mirrors, and the databases the sidecar reaches.

## Set up the host

Every step runs over `ssh <host> '<command>'` without a terminal, except steps 6 and 7.

1. Install Docker and git, let your user run Docker, and turn on lingering so the host services start at boot. Open a new SSH session after it.

   ```sh
   sudo apt-get update && sudo apt-get install -y docker.io git
   sudo usermod -aG docker "$USER"
   sudo loginctl enable-linger "$USER"
   ```

2. Install hoop from its image. Use the tag of a release, or `<PR>.0.0-g<sha>` for a pull request build.

   ```sh
   TAG=<tag>
   docker pull hoophq/hoop:$TAG && docker image inspect --format '{{index .RepoDigests 0}}' hoophq/hoop:$TAG
   docker create --name hoopbin hoophq/hoop:$TAG && docker cp hoopbin:/app/hoop /tmp/hoop && docker rm hoopbin
   sudo install -m 755 /tmp/hoop /usr/local/bin/hoop
   ```

   Compare the printed digest with the one the release or the pull request lists.

3. Pull the sandbox image: `docker pull hoophq/sandbox-claude:<tag>`. A pull request build is `pr-<PR>`.

4. Optional: give sandboxes a database through a Hoop Sidecar that holds its credential. Each listener must listen on `127.0.0.1`.

   ```yaml
   # /etc/hoop-sandbox/sidecar.yaml
   credentials:
     secret_files: {dir: /etc/hoop-sandbox/creds}
   listeners:
     - name: appdb
       protocol: postgres
       listen: 127.0.0.1:15432
       upstream: db.internal:5432
       credentials:
         pool:
           - {name: rw, source: secret_files, user_file: appdb/user, password_file: appdb/password}
         select:
           rules:
             - {credential: rw}
   ```

   Put the user name and password in `/etc/hoop-sandbox/creds/appdb/{user,password}`, mode 0600, owned by the user that runs hoop. A license or control plane token goes in `~/.hoop/sandbox/host/sidecar.env` (`HOOP_LICENSE=...`); without one the sidecar runs the free plan.

5. Start the host services. Give the address developers use: a DNS name or an IP address. For a Google IAP tunnel, give `localhost`.

   ```sh
   hoop sandbox host init --address <address> [--sidecar-config /etc/hoop-sandbox/sidecar.yaml] [--profiles /etc/hoop-sandbox/profiles.yaml]
   ```

   It installs systemd user units: they start at boot, restart after a crash, and restart the sandboxes a reboot stopped. Run it again to apply new flags or a new hoop binary; it keeps the PKI, the saved flags and every enrollment. `hoop sandbox host status` shows the units. `--profiles` changes the masking of model traffic; see [Masking of model traffic](#masking-of-model-traffic).

6. Model credential, in a terminal (`ssh -t`). An Anthropic API key:

   ```sh
   hoop sandbox init claude --gateway hoop-host --image hoophq/sandbox-claude:<tag> --auth anthropic=api-key
   ```

   It asks for the key with hidden input. For a Claude account, use `--auth anthropic=login`: it runs `claude setup-token` in the image and prints a link. Open the link in any browser, sign in, and paste the code back. Either way the secret goes to OpenShell and is never drawn on the terminal.

7. Optional: GitHub token, in a terminal: `hoop sandbox host github` asks for the token with hidden input. Without a token, sandboxes clone public repositories only and cannot push; developers fetch the work over SSH.

   - Use a fine-grained personal access token, limited to the repositories developers work on, with Contents and Pull requests set to read and write.
   - For repositories of an organization, set the organization as the token's resource owner. If the organization requires approval, the token reads only public repositories until an organization owner approves it. The organization must allow fine-grained tokens.
   - Any fine-grained token also reads public repositories.
   - All developers on the host share this token. Commits carry each developer's own git name and email.

8. Enroll each developer. Nothing secret is printed or pasted: the developer's machine makes the private key and keeps it.

   ```sh
   # developer's machine
   hoop sandbox enroll --request
   # host: paste the line it printed, with the developer's name
   hoop sandbox host enroll alice --request hoopreq1....
   # developer's machine: paste the line the host printed
   hoop sandbox enroll hoopsbx1....
   ```

   `host enroll` prints the host CA fingerprint and `enroll` shows it again. The developer checks that both match: the line travels by hand, and an edited line carries another CA.

If the host address changes, run `hoop sandbox host init --address <new>` on the host and `hoop sandbox enroll --address <new>` on each developer's machine.

### Google IAP tunnel

The host needs no public IP. Each developer needs `roles/iap.tunnelResourceAccessor` on the VM, and keeps a tunnel open while they work:

```sh
gcloud compute start-iap-tunnel <vm> 17671 --local-host-port=localhost:27671 --zone <zone> --project <project>
```

Any free local port works. Enroll with the local end: `hoop sandbox enroll hoopsbx1.... --address localhost:27671`. The host certificate always accepts `localhost`.

## Use it

```sh
cd my-repo
hoop sandbox run claude
```

- The first run makes a sandbox for the repository and branch, clones it at the current commit, and opens Claude Code in it. The next run in the same repository and branch re-attaches.
- Detach with Ctrl-D, or Ctrl-P then Ctrl-Q. Claude Code keeps running. Closing the terminal or sleeping the machine has the same effect.
- After a detach, hoop prints the branch and the command that brings it to your machine. With a GitHub token on the host the agent pushes a branch; without one, you `git fetch` it from the sandbox over SSH (`hoop sandbox ssh-config` once). Nothing syncs back on its own.
- npm, pip, Go and Bun download packages from registry.npmjs.org, PyPI and proxy.golang.org, read only. Other hosts are refused. Private Go modules and other registries do not work.
- `hoop sandbox list` shows your sandboxes. `hoop sandbox stop` and `hoop sandbox delete` act on the sandbox of the current repository and branch; `delete` asks first when the sandbox holds work that is not pushed, also for a sandbox named on the command line.
- `hoop sandbox ssh-config` writes an SSH host entry. Add `Include ~/.hoop/sandbox/ssh_config` to `~/.ssh/config` once. Then connect VS Code or Cursor with Remote-SSH, or forward a port with `ssh -N -L 3000:localhost:3000 <host name>`.

What a new sandbox gets from your folder:

| Copied | Not copied |
|---|---|
| Unpushed commits | Files git ignores, such as `.env` |
| Staged and unstaged changes | Stashes |
| Untracked files, up to 200 MiB | Git LFS objects (they arrive as pointers) |
| `~/.claude/settings.json`: known safe keys, such as `model` and `permissions` | Every other key, including `mcpServers`, hooks, helpers and plugins |
| Known Claude Code `env` settings, such as `ANTHROPIC_MODEL` | Every other `env` name |
| `allow` rules on tools, paths and plain commands | `allow` rules on commands with a digit, quote, assignment, URL or flag value |
| `deny` and `ask` rules | The token in a `deny` or `ask` rule |
| `~/.claude/CLAUDE.md`, skills, agents, commands | Files there with a secret-looking name, a token in the text, or `mcpServers` |
| From `~/.claude.json`: theme, editor mode, verbose, auto-update and notification settings | The rest of `~/.claude.json`, including `mcpServers` |

The scan of file text finds known token formats, not every secret: keep secrets out of `CLAUDE.md`, skills, agents and commands.

A `deny` or `ask` rule with a token becomes a wider rule without it, for example `Bash(curl:*)`. The run stops when the rule names no command to keep.

hoop lists what it did not copy or made wider, and never prints a token. A submodule with uncommitted changes stops the run.

## Masking of model traffic

The host masks sensitive values in model traffic by default, in both directions: the request the model reads and the response Claude Code reads. The default masks these entities:

`EMAIL_ADDRESS`, `CREDIT_CARD`, `BR_CPF`, `BR_CNPJ`, `IBAN_CODE`, `AWS_ACCESS_KEY`, `JWT`, `PRIVATE_KEY`

Masking replaces the text on the wire with a label. For example, Claude Code's commit instructions hold `noreply@anthropic.com`, so the model reads `[REDACTED:EMAIL_ADDRESS]` and writes that label into a `Co-Authored-By` trailer. Emails in `git log`, `gh` or `psql` output reach the model the same way. The git author of a commit is not affected: hoop sets it outside model traffic.

Each masked exchange adds a `masked` row to `~/.hoop/sandbox/host/logs/audit.jsonl`.

To change it, write a profiles file with the profile `llm-dlp` and start the host with it:

```yaml
# /etc/hoop-sandbox/profiles.yaml
profiles:
  llm-dlp:
    request_pii_action: redact    # allow, redact or deny
    response_pii_action: redact
    pii:
      entities: [CREDIT_CARD, AWS_ACCESS_KEY, JWT, PRIVATE_KEY]
```

To turn masking off, set both actions to `allow`.

```sh
hoop sandbox host init --profiles /etc/hoop-sandbox/profiles.yaml
```

- `host init` refuses a file without `llm-dlp`, and saves the path for the next run.
- Edits to the file apply within 5 seconds, without a restart. An edit that removes `llm-dlp` stops model traffic until you put it back.
- `hoop sandbox host status` shows the file in use.
- `--profiles ""` goes back to the default.

## Security model

- Push: each sandbox gets a rule that allows `git push` and the `gh` REST API for its own repository only. GraphQL cannot be limited by path, so the token's own repository list bounds it. Without a token, the rule allows only a credential-free clone of that repository.
- Packages: node, python3, go and bun in the image may GET from registry.npmjs.org, pypi.org, files.pythonhosted.org, proxy.golang.org and sum.golang.org. No other method, binary or host.
- Databases: the sidecar listens on loopback. A sandbox reaches a listener only through the OpenShell rule that hoop adds when it creates the sandbox, from the protocol's client binary only (for example `psql`). The agent cannot change its own policy. Every enrolled developer's sandbox reaches every listener; per-sandbox limits need client identity.
- Developer access: a client certificate per developer, valid one year. There is no revocation yet.
- No isolation between developers yet. `hoop sandbox list`, `stop`, `delete` and `ssh-config` act only on your own sandboxes, but the client enforces that, not the gateway: every enrolled certificate can reach every sandbox through the OpenShell API. Server-side isolation comes in a later release.
