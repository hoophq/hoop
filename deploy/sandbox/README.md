# Remote sandbox for coding agents

`hoop sandbox run claude`, run in a GitHub repository on a developer's machine, starts Claude Code in an OpenShell sandbox on a remote Linux host. The repository, Claude Code and every tool call run on the host. The developer's machine holds only a client certificate.

Each developer has a workspace on the host that no other developer can use, and signs in there with their own Claude account or API key.

All sandbox traffic leaves through OpenShell policy. The model credential, the GitHub token and database credentials stay on the host. The sandbox gets placeholders, which OpenShell swaps for the real value on the allowed hosts only.

## Host requirements

- Ubuntu 24.04, amd64 or arm64, kernel 6.2 or later (Landlock ABI 3).
- 2 vCPU and 8 GB run one developer with two sandboxes. A build inside each sandbox needs more.
- 50 GB disk.
- systemd. The host services run as user units of the account that runs `host init`.
- Inbound: TCP 17671 from developers, or from 35.235.240.0/20 for a Google IAP tunnel. SSH from the admin.
- Outbound TCP 443: `api.anthropic.com`, `platform.claude.com`, `claude.ai`, `github.com`, `api.github.com`, `codeload.github.com`, `objects.githubusercontent.com`, `release-assets.githubusercontent.com`, Docker Hub, `quay.io`, Ubuntu mirrors, and the databases the sidecar reaches.

## Set up the host

Every step runs over `ssh <host> '<command>'` without a terminal. The host needs no model credential and no GitHub token: each developer brings their own.

`deploy/sandbox/setup-host.sh` does steps 1 to 3 and 5 on a fresh Ubuntu 24.04 VM, with a `hoop` user for the services and a sandbox image it builds there. Copy the folder to the VM, give the script a hoop binary, and see `sudo ./setup-host.sh --help`.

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

5. Start the host services with the sandbox image every developer gets, and the way developers reach the host: an address, or the VM of a [Google IAP tunnel](#google-iap-tunnel).

   ```sh
   hoop sandbox host init --image hoophq/sandbox-claude:<tag> --address <address>
   hoop sandbox host init --image hoophq/sandbox-claude:<tag> --iap-instance <vm> --iap-zone <zone> --iap-project <project>
   ```

   Add `--sidecar-config /etc/hoop-sandbox/sidecar.yaml` for step 4, and `--profiles` to change the [masking of model traffic](#masking-of-model-traffic).

   It installs systemd user units that start at boot and restart after a crash. Run it again to apply new flags or a new hoop binary; it keeps the PKI, the saved flags and every enrollment. `hoop sandbox host status` shows the units and the developers.

6. Enroll each developer. Nothing secret is printed or pasted: the developer's machine makes the private key and keeps it.

   ```sh
   # developer's machine
   hoop sandbox enroll --request
   # host: paste the line it printed, with the developer's name
   hoop sandbox host enroll alice --request hoopreq1....
   # developer's machine: paste the line the host printed
   hoop sandbox enroll hoopsbx1....
   ```

   `host enroll` prints the host CA fingerprint and `enroll` shows it again. The developer checks that both match: the line travels by hand, and an edited line carries another CA.

7. Each developer signs in, on their own machine:

   ```sh
   hoop sandbox login claude                  # Claude account: open the link, sign in, paste the code
   hoop sandbox login claude --auth api-key   # or an Anthropic API key
   hoop sandbox login github                  # optional
   ```

   The credential goes to the developer's workspace on the host and stays there. hoop does not keep it on the developer's machine. `hoop sandbox logout claude` removes it from the host, see [Sign out](#sign-out).

   Without a GitHub token, sandboxes clone public repositories only and cannot push; developers fetch the work over SSH.

   A new GitHub token reaches only sandboxes made after it, so delete older sandboxes with `hoop sandbox delete` and run them again.

### GitHub token

Use a fine-grained personal access token with Contents and Pull requests set to read and write. Select the repositories the developer works on, and each private repository that their builds download as a Go module. For repositories of an organization, set the organization as the token's resource owner; it may have to approve the token first.

GitHub gives the token the same permissions on each selected repository. The sandbox narrows that:

| On | The agent can |
|---|---|
| The sandbox's own repository | Read, `git push`, and use its REST API, except to merge a pull request or a branch, or to write a review |
| Every other repository of the token | Read, and these pull request writes: open, edit, close, reopen, mark as draft or ready, request reviewers, assign, label, comment and edit a comment. The comment, assign and label writes also work on issues |

A person merges and approves. OpenShell does not see whether a review approves or only comments, so every write to a review is refused; comments on a pull request and on its lines work. `git push` can still change the default branch: protect that branch on GitHub.

The second row of the table exists because `gh pr` uses GraphQL, and OpenShell sees the name of a GraphQL write but not its repository. All other GraphQL writes are refused, on the sandbox's own repository too. So `gh pr merge`, `gh pr review`, `gh pr revert`, `gh pr update-branch`, `gh issue create` and `--project` do not work. For the other writes on the sandbox's own repository, use `gh api` with the REST path, for example `gh api repos/<owner>/<repository>/issues -f title=...`.

A sandbox keeps the rules it was made with. `hoop sandbox run` says when they are older than your hoop. To get the current ones, push or fetch the work, run `hoop sandbox delete`, then `hoop sandbox run` again.

### Idle sandboxes

The host stops a sandbox after 8 hours without activity. It never deletes one: files, changes that are not committed and the conversation stay, and the next `hoop sandbox run` in the same repository and branch starts it again. To change the time, or to turn this off:

```sh
hoop sandbox host init --idle-stop 24h   # 5m or more
hoop sandbox host init --idle-stop off
```

The change applies within a minute and does not stop any sandbox by itself. Any of these is activity:

- A connection to the sandbox: an attached terminal, also when nobody types, SSH, or an editor.
- A model request.
- A running command. A server the agent left running, such as a dev server or a local MCP server, is a running command: that sandbox does not stop.

If the host cannot read one of these, the sandbox keeps running, and `~/.hoop/sandbox/host/logs/frontdoor.log` says why. The time starts again when the host services restart.

### CPU and memory of a sandbox

Each new sandbox gets a limit, so that one build cannot take the whole host. The default is half of the host's CPUs and a quarter of its memory, but at least 4 GiB, or half of the memory on a host with less than 8 GiB. On 8 vCPU and 32 GB that is 4 CPUs and 8 GiB. To change it, or to turn a limit off:

```sh
hoop sandbox host init --sandbox-cpus 2 --sandbox-memory 6Gi
hoop sandbox host init --sandbox-cpus off --sandbox-memory off
```

- The change applies to the next sandbox, without a restart and without a new client on the developers' machines. `hoop sandbox host status` shows the limit.
- When a sandbox goes over the memory limit, the kernel ends a process in that sandbox only. If that is the agent, the next `hoop sandbox run` starts it again with the last conversation. The CPU limit only slows work down.
- A saved value that is larger than the host, for example after you made the VM smaller, counts as the size of the host.
- The limit is for one sandbox. Many busy sandboxes together can still fill the host, so leave room for the number you expect.
- Developers cannot raise it: the front door writes the limit into every create request, over any other value.
- Programs in a sandbox still see all CPUs of the host, for example in `nproc`. Building, vetting and testing the `hoop` client takes up to 3.4 GiB on a 4 CPU host.

Sandboxes that exist keep the limit they were made with, also after a stop or a reboot. Sandboxes from before this version have none. To limit one without deleting it, run this on the host:

```sh
docker ps --filter name=<sandbox name>    # the container without -supervisor
docker update --cpus 4 --memory 8g --memory-swap 8g <container id>
```

It works on a running or a stopped sandbox, and the limit stays after a stop or a reboot. On a running one, stay well above the memory it uses now: the kernel ends processes until it fits.

### Remove a developer

```sh
hoop sandbox host remove alice
```

The host refuses the certificate from the next call, then deletes the developer's sandboxes, credentials and workspace. Work that is not pushed is lost. To replace a lost or expired certificate only, enroll the same name again: the old certificate stops working and the sandboxes stay.

### A locked sandbox

OpenShell 0.1.11 locks a sandbox when the gateway or the VM stops while that sandbox starts. From then on OpenShell refuses to start, stop or delete it, and `hoop sandbox host remove` cannot finish: the developer has no access any more, but the workspace and its credentials stay. The developer goes on from another branch, and revokes the stored credential when they leave.

The files stay in the container. Copy them out on the host:

```sh
docker ps -a --filter name=<sandbox name>
docker cp <container id>:/workspace/<repository> ./rescued
```

`~/.hoop/sandbox/host/logs/resume.log` names each sandbox that did not start after a reboot.

### Upgrade from the first version

In the first version all developers shared one workspace and one model credential.

1. Developers fetch the work that is not pushed. Sandboxes of the first version stay in the shared workspace and do not start again after the upgrade.
2. Install the new hoop and run `hoop sandbox host init --image <image>` once with the image.
3. Enroll every developer again. The old certificates stop working.
4. Each developer runs `hoop sandbox login claude`.
5. On the host, list the old sandboxes with `hoop sandbox list --gateway hoop-host --workspace default` and delete each one with `hoop sandbox delete <name> --gateway hoop-host --workspace default`.

### Change the address

If the host address changes, run `hoop sandbox host init --address <new>` on the host and `hoop sandbox enroll --address <new>` on each developer's machine.

### Google IAP tunnel

The host needs no public IP. Allow TCP 17671 from 35.235.240.0/20, and give each developer `roles/iap.tunnelResourceAccessor` on the VM.

With `--iap-instance`, `--iap-zone` and `--iap-project` on `host init`, hoop opens the tunnel itself for each command. The developer needs `gcloud` on PATH, signed in.

To keep your own tunnel open instead, enroll with its local end: `hoop sandbox enroll hoopsbx1.... --address localhost:27671`. Any free local port works, because the host certificate always accepts `localhost`.

```sh
gcloud compute start-iap-tunnel <vm> 17671 --local-host-port=localhost:27671 --zone <zone> --project <project>
```

## Use it

```sh
cd my-repo
hoop sandbox run claude
```

- The first run makes a sandbox for the repository and branch, clones it at the current commit, and opens Claude Code in it. The next run in the same repository and branch re-attaches.
- Detach with Ctrl-D, or Ctrl-P then Ctrl-Q. Claude Code keeps running. Closing the terminal or sleeping the machine has the same effect.
- After a detach, hoop prints the branch and the command that brings it to your machine. With `hoop sandbox login github` the agent pushes a branch; without one, you `git fetch` it from the sandbox over SSH (`hoop sandbox ssh-config` once). Nothing syncs back on its own.
- npm, pip, Go and Bun download packages from registry.npmjs.org, PyPI and proxy.golang.org, read only. Other hosts and other registries are refused.
- For private Go modules on GitHub, the [GitHub token](#github-token) must cover their repositories. A full build with private modules is not tested yet. When hoop makes a sandbox, it copies `GOPRIVATE` from Go on your machine, so set it there first: `go env -w GOPRIVATE=github.com/<owner>/<repository>`. Without it, Go sends the names of private modules to proxy.golang.org.
- After a reboot of the host, sandboxes that were running start again with their files, and Claude Code continues the last conversation.
- `hoop sandbox list` shows your sandboxes, and which ones the host stopped for being idle, and when.
- `hoop sandbox list`, and a detach, warn when the branch of a sandbox is merged on GitHub, also by a squash merge, and say if the sandbox still holds work that is not pushed. hoop never deletes it for you. A merge from a fork into its parent counts too. The check sends no token, so it says nothing about private repositories, or when GitHub does not answer (it allows 60 requests an hour for each network address). It also says nothing when the commits in the sandbox are not in the pull request, for example after a rebase elsewhere. hoop keeps an answer for 15 minutes.
- `hoop sandbox stop` and `hoop sandbox delete` act on the sandbox of the current repository and branch; `delete` asks first when the sandbox holds work that is not pushed, or when hoop cannot check that because the sandbox is stopped.
- `hoop sandbox ssh-config` writes an SSH host entry. Add `Include ~/.hoop/sandbox/ssh_config` to `~/.ssh/config` once. Then connect VS Code or Cursor with Remote-SSH, or forward a port with `ssh -N -L 3000:localhost:3000 <host name>`.

### Sign out

```sh
hoop sandbox logout claude
```

It removes your Claude sign-in or API key from the host. Your sandboxes stay with their files, and cannot use Claude from then on. It does not revoke the token: do that at [claude.ai](https://claude.ai/settings), under Account ("Where you're logged in") or Claude Code, or delete the API key in the [Claude Console](https://platform.claude.com/settings/keys).

After a new `hoop sandbox login claude`, a Claude Code that is still running keeps the old sign-in. Run `hoop sandbox stop` and `hoop sandbox run claude` in its repository and branch.

For a GitHub token there is no logout: revoke it at [GitHub](https://github.com/settings/tokens).

### What a new sandbox gets from your folder

| Copied | Not copied |
|---|---|
| Unpushed commits | Files git ignores, such as `.env` |
| Staged and unstaged changes | Stashes |
| Untracked files, up to 200 MiB | Git LFS objects (they arrive as pointers) |
| `~/.claude/settings.json`: known safe keys, such as `model` and `permissions` | Every other key, including `mcpServers`, hooks and helpers |
| Known Claude Code `env` settings, such as `ANTHROPIC_MODEL` | Every other `env` name |
| `allow` rules on tools, paths and plain commands | `allow` rules on commands with a digit, quote, assignment, URL or flag value |
| `deny` and `ask` rules | The token in a `deny` or `ask` rule |
| `~/.claude/CLAUDE.md`, `keybindings.json`, skills, agents, commands, output styles, rules, themes. `CLAUDE.md`, `settings.json` and `keybindings.json` can be links to files in your home folder | Files there with a secret-looking name, a token in the text, or `mcpServers` |
| A skill that is a link to a skill in `~/.claude` or `~/.agents/skills`, as a plain folder | Every other link in these folders |
| Skills that your organization shares through claude.ai, unless you have a skill of that name | Anthropic's skills from claude.ai |
| Plugins installed for your user, on or off as on your machine, with their hooks | Plugins that need more than their files: an MCP server, a language server, required options, `node_modules`, a program built for macOS or a hook with a macOS command. Plugins with a file that a filter refuses, over 50 MB, or installed for one project or from a local folder |
| From `~/.claude.json`: theme, editor mode, verbose, auto-update and notification settings | The rest of `~/.claude.json`, including `mcpServers` |

A plugin's hooks run in the sandbox, and only there. hoop cannot see every program a plugin needs: a hook or a skill can still fail for a program that is not in the image. A copied plugin has the version of your machine and does not update itself.

The scan of file text finds known token formats, not every secret: keep secrets out of these files.

A `deny` or `ask` rule with a token becomes a wider rule without it, for example `Bash(curl:*)`. When the rule names no command to keep, hoop does not create the sandbox, and a sandbox that exists keeps the setup it has.

hoop lists what it did not copy or made wider, and never prints a token. `hoop sandbox setup status` shows the list again, with each plugin, and what the next sync would change in the sandbox of the current repository and branch. It changes nothing. A submodule with uncommitted changes stops the run.

### Changes to your Claude Code setup

Each `hoop sandbox run claude` also syncs the setup to a sandbox that exists, through the same filters. The rest of the folder does not sync.

| Changed since the last sync | Result in the sandbox |
|---|---|
| On your machine only | The change or the deletion is applied |
| In the sandbox only | The sandbox's version stays |
| On both sides | Your machine's version wins. The sandbox's version moves to `/tmp/claude/.hoop-setup/kept/<time>/` |
| A file hoop did not put there | It stays |

- `settings.json` follows these rules for each key, so a `/model` or `/theme` choice made in the sandbox stays. A list, such as `permissions.allow`, counts as one value.
- Plugins follow them for each plugin. One that you install in the sandbox stays. One that you remove or switch off there stays that way until it changes on your machine.
- A file that a filter starts to refuse counts as deleted on your machine.
- Claude Code loads changed [skills](https://code.claude.com/docs/en/skills#live-change-detection), commands and [agents](https://code.claude.com/docs/en/sub-agents) in a running session. Claude Code 2.1.345 did the same with `CLAUDE.md` in our tests. For changed plugins, run [`/reload-plugins`](https://code.claude.com/docs/en/plugins/cli-reference#reload-plugins) in it. A new [`model`](https://code.claude.com/docs/en/settings#when-edits-take-effect) applies from the next session.
- Nothing comes back to your machine. The settings from `~/.claude.json` are copied once, when the sandbox is created.
- If hoop cannot read the plugin registry on your machine or in the sandbox, the sandbox keeps the plugins it has, and hoop says so.
- If the sync fails, hoop prints a warning and attaches anyway. Each file is the old version or the new one, and the next sync finishes the rest.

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

- Push: each sandbox gets a rule that allows `git push` and the `gh` REST API for its own repository only, without merges and reviews. GraphQL allows reads and a fixed list of pull request writes, which work on every repository of the token, see [GitHub token](#github-token). Without a token, the rule allows only a credential-free clone of that repository.
- Packages: node, python3, go and bun in the image may GET from registry.npmjs.org, pypi.org, files.pythonhosted.org, proxy.golang.org and sum.golang.org. No other method, binary or host.
- Databases: the sidecar listens on loopback. A sandbox reaches a listener only through the OpenShell rule that hoop adds when it creates the sandbox, from the protocol's client binary only (for example `psql`). The agent cannot change its own policy. Every enrolled developer's sandbox reaches every listener; per-sandbox limits need client identity.
- Developer access: a client certificate per developer, valid one year. The host accepts only the last certificate it signed for each enrolled name.
- Developer isolation: each developer has the OpenShell role User in their own workspace and no role in any other. The gateway enforces it on every call, so a developer cannot list, attach to, stop, delete or use the sign-in of another developer, with this CLI or with the OpenShell API.
- Sandbox tokens: each running sandbox holds a token for the gateway, outside the reach of the agent. It has no expiry, because OpenShell 0.1.11 cannot restart a sandbox whose token expired while the host was off. It ends when the sandbox stops or is deleted, and works only on the host's loopback port.
- Host access: anyone with root, the service account or the Docker group on the host can read every sandbox and every stored credential. Give it to the admins only.

### What the front door can do

The front door is the only port developers reach. It listens on TCP 17671, requires a client certificate that the host signed, and sends each call to the OpenShell gateway on loopback with a token it signs for that developer.

- It signs the tokens the gateway trusts, so it can act as any developer. Its signing key is in `~/.hoop/sandbox/host`, mode 0600.
- It passes OpenShell API calls only, as the developer with the role User. It replaces any `Authorization` header the client sent.
- OpenShell lets only a workspace Admin store a credential. For two calls, `CreateProvider` and `UpdateProvider`, the front door uses a second identity that is Admin of that developer's workspace only.
- It relays these two calls only when the request names the developer's own workspace, the provider `hoop-claude` or `hoop-github` with the profile the host imported, and nothing else than the credential. It refuses any other field, so a developer cannot change where a credential is sent.
- It logs each of these calls, relayed or refused, with the developer, the method and the provider to `~/.hoop/sandbox/host/logs/frontdoor.log`. The credential is never in the log.
