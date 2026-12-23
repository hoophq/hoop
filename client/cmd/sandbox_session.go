package cmd

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/proxy"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

const (
	sandboxOwnerLabelKey   = "hoop.dev/owner"
	sandboxRepoKeyLabelKey = "hoop.dev/repo-key"
	sandboxRepoAnnotation  = "hoop.dev/repo"
	sandboxBranchAnnot     = "hoop.dev/branch"
	sandboxHeadAnnot       = "hoop.dev/head"
	sandboxLocalAnnot      = "hoop.dev/local-state"
	sandboxWorkdirAnnot    = "hoop.dev/workdir"
	sandboxPushRuleName    = "hoop_repo_push"
	sandboxRegistryRule    = "hoop_package_registries"
	sandboxRepoReadRule    = "hoop_repo_read"
	sandboxStateDir        = "/tmp/.hoop"
)

// sandboxAgentWrapper is the sandbox's main process. It waits for setup,
// runs the agent in the repository, and never exits: when the agent exits
// it prints a marker the CLI detaches on, then waits for the next attach,
// which starts the agent again and resumes the last conversation. An agent
// that fails at once had nothing to resume, so it starts without the flag.
// $1.. is the agent command.
const sandboxAgentWrapper = `d=` + sandboxStateDir + `
mkdir -p "$d"
while [ ! -e "$d/ready" ]; do sleep 0.2; done
cd "$HOOP_WORKDIR" || exit 1
n=0
while :; do
	n=$((n+1))
	echo "running $n" >"$d/state"
	if [ -n "${HOOP_RESUME_FLAG-}" ] && ls "${CLAUDE_CONFIG_DIR:-$HOME/.claude}"/projects/*/*.jsonl >/dev/null 2>&1; then
		t=$(date +%s)
		"$@" "$HOOP_RESUME_FLAG" || [ $(($(date +%s) - t)) -ge 10 ] || "$@"
	else
		"$@"
	fi
	printf '\033]6973;hoop-exit;%s\007' "$n"
	echo "waiting $n" >"$d/state"
	IFS= read -r _ || sleep 1
done`

// sandboxSetupScript runs once in a new sandbox. It clones the repository
// from GitHub through the OpenShell proxy, which swaps the GITHUB_TOKEN
// placeholder for the developer's token, then replays the Mac's local state.
const sandboxSetupScript = `set -eu
in=` + sandboxStateDir + `/in
. "$in/vars"
if [ -n "$GIT_NAME" ]; then git config --global user.name "$GIT_NAME"; fi
if [ -n "$GIT_EMAIL" ]; then git config --global user.email "$GIT_EMAIL"; fi
git config --global push.autoSetupRemote true
git config --global advice.detachedHead false
if [ ! -d "$REPO_DIR/.git" ]; then
	rm -rf "$REPO_DIR.partial"
	git clone -q --filter=blob:none --no-checkout "$REPO_URL" "$REPO_DIR.partial" || {
		echo "git clone $REPO_URL failed. If the repository is private, run hoop sandbox login github, then run again" >&2
		exit 3
	}
	mv "$REPO_DIR.partial" "$REPO_DIR"
fi
cd "$REPO_DIR"
if [ -e "$in/local.bundle" ]; then
	git bundle verify -q "$in/local.bundle" >/dev/null 2>&1 || {
		echo "your unpushed commits build on commits that GitHub does not have. Run git fetch, then try again" >&2
		exit 3
	}
	git fetch -q "$in/local.bundle" HEAD
fi
git cat-file -e "$HEAD^{commit}" 2>/dev/null || {
	echo "commit $HEAD is not on GitHub. Run git fetch, then try again" >&2
	exit 3
}
if [ -n "$BRANCH" ]; then
	git checkout -q -B "$BRANCH" "$HEAD"
	if git rev-parse -q --verify "refs/remotes/origin/$BRANCH" >/dev/null; then
		git branch -q --set-upstream-to "origin/$BRANCH"
	fi
else
	git checkout -q --detach "$HEAD"
fi
if [ -s "$in/staged.patch" ]; then git apply --index --whitespace=nowarn "$in/staged.patch"; fi
if [ -s "$in/unstaged.patch" ]; then git apply --whitespace=nowarn "$in/unstaged.patch"; fi
if [ -e "$in/untracked.tar" ]; then tar -xf "$in/untracked.tar" -C "$REPO_DIR"; fi
if [ -e .gitmodules ]; then git submodule update -q --init --recursive; fi
rm -rf "$in"
`

// sandboxStatusScript prints the repository state the CLI reports after a
// detach: branch, short HEAD, commits ahead of upstream (-1 without one),
// changed files, the last 50 commits.
const sandboxStatusScript = `cd "$HOOP_WORKDIR" 2>/dev/null || exit 0
b=$(git rev-parse --abbrev-ref HEAD)
h=$(git rev-parse --short HEAD)
u=$(git rev-list --count '@{u}..HEAD' 2>/dev/null || echo -1)
d=$(git status --porcelain | wc -l)
l=$(git log -50 --first-parent --abbrev=12 --format=%h | tr '\n' ,)
echo "$b $h $u $d ${l%,}"`

type sandboxRunTarget struct {
	agent     sandboxAgentSpec
	profile   sandboxLaunchProfile
	providers []string
	policy    *openshell.SandboxPolicy
	routes    []sandboxListenerRoute
	repo      *sandboxRepo
}

func runSandboxRepoSession(ctx context.Context, cmd *cobra.Command, client *openshell.Client, t sandboxRunTarget) error {
	out := cmd.ErrOrStderr()
	workspace := t.profile.Workspace
	name := t.repo.SandboxName(t.agent.SandboxPrefix, t.profile.User)

	sb, err := client.Sandboxes().Get(ctx, workspace, name)
	switch {
	case err == nil:
		if sb.Labels[sandboxRepoKeyLabelKey] != t.repo.Key() || sb.Labels[sandboxManagedLabelKey] != "true" {
			return fmt.Errorf("sandbox %s exists but belongs to another repository or tool: delete it with `hoop sandbox delete %s`", name, name)
		}
		if err := resumeSandbox(ctx, out, client, workspace, sb); err != nil {
			return err
		}
		warnSandboxDivergence(out, t.repo, sb)
		syncSandboxSetupOnAttach(ctx, out, client, workspace, name, t)
		noteOldSandboxSettings(ctx, out, client.Config(), sb, t.repo)
		fmt.Fprintf(out, "Attaching to %s (%s on %s).\n", name, t.agent.DisplayName, t.repo.BranchLabel())
	case openshell.IsNotFound(err):
		if err := createRepoSandbox(ctx, out, client, name, t); err != nil {
			return err
		}
	default:
		return sandboxCommandError(ctx, "look up the sandbox", err)
	}

	exited, err := attachSandboxMain(ctx, cmd, client, workspace, name)
	if err != nil {
		return err
	}
	work := printSandboxDetachSummary(ctx, out, client, workspace, name, t, exited)
	mergeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if sb, err := client.Sandboxes().Get(mergeCtx, workspace, name); err == nil && work.Known {
		if m := checkSandboxMerged(mergeCtx, sb, func() sandboxWork { return work }); m != nil {
			fmt.Fprintln(out)
			m.write(out, sb)
		}
	}
	return nil
}

func resumeSandbox(ctx context.Context, out io.Writer, client *openshell.Client, workspace string, sb *openshell.Sandbox) error {
	if sb.Status.Phase == types.SandboxReady {
		return nil
	}
	if sb.DeletionTimestamp != nil {
		return fmt.Errorf("sandbox %s is being deleted: run again in a moment", sb.Name)
	}
	startCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if sb.Status.Phase == types.SandboxError {
		// A host restart or a gateway restart leaves the sandbox in Error. Its
		// files persist, and OpenShell starts it again only after a stop.
		fmt.Fprintf(out, "Sandbox %s stopped with an error (%s). Restarting it; its files are kept.\n", sb.Name, sandboxPhaseReason(sb))
		_, stopErr := client.Sandboxes().Stop(startCtx, workspace, sb.Name)
		if stopErr != nil && !openshell.IsConflict(stopErr) {
			return fmt.Errorf("stop the failed sandbox %s: %w.\nDelete it with `hoop sandbox delete %s`, then run again", sb.Name, stopErr, sb.Name)
		}
		if _, err := client.Sandboxes().WaitStopped(startCtx, workspace, sb.Name); err != nil {
			if stopErr != nil {
				// OpenShell died while it started this sandbox: it refuses a
				// stop, a start and a delete from then on.
				return fmt.Errorf("OpenShell locked sandbox %s: %w.\nIts files are still in its container, and the host admin can copy them out.\nTo go on now, run from another branch", sb.Name, stopErr)
			}
			return sandboxCommandError(ctx, "wait for the sandbox to stop", err)
		}
		sb.Status.Phase = types.SandboxStopped
	} else {
		if at, ok := sandboxIdleStoppedAt(sb); ok {
			fmt.Fprintf(out, "The host stopped sandbox %s for being idle on %s.\nIts files and conversation are kept.\n", sb.Name, at.UTC().Format("2006-01-02 15:04 UTC"))
		}
		if sb.Status.Phase == types.SandboxStopping {
			if _, err := client.Sandboxes().WaitStopped(startCtx, workspace, sb.Name); err != nil {
				return sandboxCommandError(ctx, "wait for the sandbox to stop", err)
			}
		}
		fmt.Fprintf(out, "Starting sandbox %s.\n", sb.Name)
	}
	if sb.Status.Phase != types.SandboxProvisioning && sb.Status.Phase != types.SandboxStarting {
		if _, err := client.Sandboxes().Start(startCtx, workspace, sb.Name); err != nil && !openshell.IsConflict(err) {
			return sandboxCommandError(ctx, "start the sandbox", err)
		}
	}
	if _, err := client.Sandboxes().WaitReady(startCtx, workspace, sb.Name); err != nil {
		return sandboxCommandError(ctx, "wait for the sandbox", err)
	}
	return nil
}

func sandboxPhaseReason(sb *openshell.Sandbox) string {
	for _, c := range sb.Status.Conditions {
		if c.Message != "" {
			return c.Message
		}
	}
	return string(sb.Status.Phase)
}

// warnSandboxDivergence says when the Mac moved on after the sandbox was
// created: the sandbox is the source, so those changes are not in it.
func warnSandboxDivergence(out io.Writer, r *sandboxRepo, sb *openshell.Sandbox) {
	if want := sb.Annotations[sandboxLocalAnnot]; want != "" && want == sandboxLocalFingerprint(r) {
		return
	}
	fmt.Fprintf(out, "Note: this folder changed since the sandbox started. The sandbox keeps its own copy;\nto start over from this folder, run `hoop sandbox delete` first.\n")
}

// sandboxLocalFingerprint identifies the commit and the uncommitted changes of
// the folder, so a re-attach can tell whether the folder moved on. Changes
// inside untracked files are not covered.
func sandboxLocalFingerprint(r *sandboxRepo) string {
	status, _ := runGit(r.Root, "status", "--porcelain=v1", "-z")
	diff, _ := runGit(r.Root, "diff", "HEAD", "--binary")
	sum := sha256.Sum256([]byte(r.Head + "\x00" + status + "\x00" + diff))
	return hex.EncodeToString(sum[:8])
}

func createRepoSandbox(ctx context.Context, out io.Writer, client *openshell.Client, name string, t sandboxRunTarget) (err error) {
	workspace := t.profile.Workspace
	tmp, err := os.MkdirTemp("", "hoop-sandbox-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	payload := filepath.Join(tmp, "in")
	if err := os.MkdirAll(payload, 0o700); err != nil {
		return err
	}
	state, err := collectSandboxLocalState(t.repo, payload)
	if err != nil {
		return err
	}

	listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	gatewayProviders, err := client.Providers().ListAll(listCtx, workspace)
	cancel()
	if err != nil {
		return sandboxCommandError(ctx, "list the host's providers", err)
	}
	providers := slices.Clone(t.providers)
	var resources []types.ProviderProfile
	var resourceHints []string
	hasGitHub := false
	for _, p := range gatewayProviders {
		switch {
		case p.Name == sandboxGitHubProvider:
			hasGitHub = true
			providers = append(providers, p.Name)
		case strings.HasPrefix(p.Name, sandboxResourcePrefix):
			prof, err := client.Providers().Profiles().Get(ctx, workspace, p.Type)
			if err != nil {
				return sandboxCommandError(ctx, "read the profile of resource "+p.Name, err)
			}
			resources = append(resources, *prof)
			providers = append(providers, p.Name)
			if prof.Description != "" {
				resourceHints = append(resourceHints, "- "+prof.Description)
			}
		}
	}
	policy := t.policy
	if hasGitHub {
		applySandboxRepoPushRule(policy, t.repo)
	} else {
		applySandboxRepoReadRule(policy, t.repo)
	}
	applySandboxRegistryRule(policy)

	// Read before the create: a setup that hoop refuses stops the run here.
	notes := sandboxAgentNotes(t.repo, hasGitHub, resourceHints)
	setup, err := loadSandboxSetup(t.agent, t.repo.Workdir(), notes)
	if err != nil {
		return err
	}
	if err := writeSandboxSetupVars(filepath.Join(payload, "vars"), t.repo); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(payload, "setup.sh"), []byte(sandboxSetupScript), 0o600); err != nil {
		return err
	}

	fmt.Fprintf(out, "Creating sandbox %s for %s on %s.\n", name, t.repo.Slug(), t.repo.BranchLabel())
	fmt.Fprintf(out, "Copying %s.\n", state.Summary())
	if state.IgnoredCount > 0 {
		fmt.Fprintf(out, "Not copied: %s ignored by git (for example %s).\n", plural(state.IgnoredCount, "path", "paths"), strings.Join(state.IgnoredSample, ", "))
	}
	if state.Stashes > 0 {
		fmt.Fprintf(out, "Not copied: %s.\n", plural(state.Stashes, "stash", "stashes"))
	}
	if state.LFS {
		fmt.Fprintln(out, "Not copied: Git LFS objects. LFS files arrive as pointers.")
	}
	if !hasGitHub {
		fmt.Fprintln(out, "You gave no GitHub token: the sandbox clones public repositories only, and cannot push.\nYou bring work back with git fetch over SSH. For private repositories: hoop sandbox login github")
	}

	env := sandboxSessionEnv(t.agent, t.routes)
	if env == nil {
		env = map[string]string{}
	}
	env["HOOP_WORKDIR"] = t.repo.Workdir()
	// OpenShell exec sessions use HOME=/workspace; the images use /tmp. Pin
	// it so git config written by setup is the one the agent reads.
	env["HOME"] = "/tmp"
	goPrivate, err := sandboxGoPrivate(ctx)
	if err != nil {
		fmt.Fprintf(out, sandboxGoPrivateFailed, err)
	}
	if goPrivate != "" {
		env["GOPRIVATE"] = goPrivate
	}
	if t.agent.ResumeFlag != "" {
		env["HOOP_RESUME_FLAG"] = t.agent.ResumeFlag
	}
	labels := map[string]string{
		sandboxManagedLabelKey: "true",
		sandboxAgentLabelKey:   t.agent.ID,
		sandboxRepoKeyLabelKey: t.repo.Key(),
	}
	if t.profile.User != "" {
		labels[sandboxOwnerLabelKey] = t.profile.User
	}
	startCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	command := append([]string{"/bin/sh", "-c", sandboxAgentWrapper, "hoop-agent"}, t.agent.Command...)
	_, err = client.Sandboxes().Create(startCtx, workspace, name, &openshell.SandboxSpec{
		Template:      &openshell.SandboxTemplate{Image: t.profile.Image},
		Environment:   env,
		Providers:     providers,
		Policy:        policy,
		Command:       command,
		TTY:           true,
		RestartPolicy: types.SandboxRestartOnFailure,
	},
		openshell.WithLabels(labels),
		openshell.WithAnnotations(map[string]string{
			sandboxRepoAnnotation: t.repo.Slug(),
			sandboxBranchAnnot:    t.repo.BranchLabel(),
			sandboxHeadAnnot:      t.repo.Head,
			sandboxLocalAnnot:     sandboxLocalFingerprint(t.repo),
			sandboxWorkdirAnnot:   t.repo.Workdir(),
		}),
	)
	if err != nil {
		return sandboxCommandError(ctx, "create the sandbox", err)
	}
	// A sandbox that never finished setup holds nothing worth keeping, and
	// leaving it would make the next run attach to a broken one.
	defer func() {
		if err == nil {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, derr := deleteSandboxIdempotent(cleanupCtx, client.Sandboxes(), workspace, name); derr != nil {
			err = errors.Join(err, fmt.Errorf("delete the unfinished sandbox %s: %w", name, derr))
		}
	}()
	sb, err := client.Sandboxes().WaitReady(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "wait for the sandbox", err)
	}
	config, err := client.Config().GetSandbox(startCtx, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "read the effective sandbox policy", err)
	}
	expect := sandboxPolicyExpectation{
		ModelProviders: len(t.providers),
		Routes:         t.routes,
		GitHub:         hasGitHub,
		Registries:     true,
		RepoRead:       !hasGitHub,
		Resources:      resources,
		Repo:           t.repo,
	}
	if err := checkSandboxPolicyWith(t.agent, config, sb.Status.CurrentPolicyVersion, expect); err != nil {
		return fmt.Errorf("%s was not started: %w.\nCheck the %s policy and providers in OpenShell", t.agent.DisplayName, err, t.agent.DisplayName)
	}

	fmt.Fprintln(out, "Cloning the repository in the sandbox.")
	sc, err := dialSandboxSSH(startCtx, client, workspace, name)
	if err != nil {
		return sandboxCommandError(ctx, "connect to the sandbox", err)
	}
	defer sc.Close()
	exec := func(command string, stdin io.Reader) (string, error) { return sandboxExec(sc, command, stdin) }
	if err := uploadSandboxPayload(exec, sandboxStateDir, payload); err != nil {
		return fmt.Errorf("copy the local state to the sandbox: %w", err)
	}
	if _, err := sandboxExec(sc, "sh "+sandboxStateDir+"/in/setup.sh", nil); err != nil {
		return fmt.Errorf("set up the repository in the sandbox: %w", err)
	}
	if err := setup.sync(out, sandboxSetupSSH(sc)); err != nil {
		return fmt.Errorf("copy your Claude Code setup to the sandbox: %w\nTo try again, run the same command", err)
	}
	return nil
}

// sandboxGoPrivate returns the GOPRIVATE setting of this machine, so that Go
// in the sandbox does not send the names of private modules to the public
// proxy. It is empty when Go is not installed.
func sandboxGoPrivate(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "go", "env", "GOPRIVATE")
	// Outside the repository, so that its go.mod cannot start a toolchain download.
	c.Dir = os.TempDir()
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	raw, err := c.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	return strings.TrimSpace(string(raw)), err
}

func writeSandboxSetupVars(path string, r *sandboxRepo) error {
	q := sandboxShellQuote
	vars := fmt.Sprintf("REPO_URL=%s\nREPO_DIR=%s\nBRANCH=%s\nHEAD=%s\nGIT_NAME=%s\nGIT_EMAIL=%s\n",
		q(r.CloneURL()), q(r.Workdir()), q(r.Branch), q(r.Head), q(r.UserName), q(r.UserEmail))
	return os.WriteFile(path, []byte(vars), 0o600)
}

func sandboxAgentNotes(r *sandboxRepo, hasGitHub bool, resources []string) string {
	var b strings.Builder
	b.WriteString("# Remote sandbox (written by hoop)\n\n")
	fmt.Fprintf(&b, "You run in a remote Linux sandbox, not on the developer's machine. The repository %s is at %s, on branch %s.\n", r.Slug(), r.Workdir(), r.BranchLabel())
	if hasGitHub {
		b.WriteString("The developer gets your work through git only: commit it and push the branch. Files you leave uncommitted stay in the sandbox.\n")
		b.WriteString("`git push` and `gh` work without a token: the sandbox adds the credential. You can push to this repository only. Of the `gh` writes, `gh pr create`, `edit`, `comment`, `ready`, `close` and `reopen` work; the policy refuses merge, review and most others.\n")
	} else {
		b.WriteString("The developer gets your work through git only: commit it on a branch. `git push` and `gh` are not available here; the developer fetches the branch from this sandbox. Files you leave uncommitted stay in the sandbox.\n")
	}
	b.WriteString("Network access is limited by policy. A refused connection is the policy, not a bug to work around.\n")
	if len(resources) > 0 {
		b.WriteString("\nResources through Hoop (the sidecar logs in; do not ask for a password):\n")
		b.WriteString(strings.Join(resources, "\n"))
		b.WriteString("\n")
	}
	return b.String()
}

func applySandboxRepoPushRule(policy *openshell.SandboxPolicy, r *sandboxRepo) {
	if policy.NetworkPolicies == nil {
		policy.NetworkPolicies = map[string]types.NetworkPolicyRule{}
	}
	policy.NetworkPolicies[sandboxPushRuleName] = sandboxRepoPushRule(r)
}

// noteOldSandboxSettings names the settings that a new sandbox would get.
// OpenShell keeps the ones of the creation. A failed check does not stop the
// attach: the sandbox runs with the same settings either way.
func noteOldSandboxSettings(ctx context.Context, out io.Writer, configs openshell.ConfigInterface, sb *openshell.Sandbox, r *sandboxRepo) {
	configCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	old := ""
	if config, err := configs.GetSandbox(configCtx, sb.Workspace, sb.Name); err != nil {
		fmt.Fprintf(out, "Note: could not check if the GitHub rule of this sandbox is current (%s).\nTo check again, detach and run the same command.\n", printableLine(err.Error()))
	} else if sandboxPushRuleOutdated(config.Policy, r) {
		old += "Note: this sandbox has an older rule for GitHub.\n"
	}
	if goPrivate, err := sandboxGoPrivate(ctx); err != nil {
		fmt.Fprintf(out, sandboxGoPrivateFailed, err)
	} else if sandboxGoPrivateOutdated(sb, goPrivate) {
		old += "Note: this sandbox has another GOPRIVATE than this machine. Go in the sandbox can\nsend the names of private modules to the public proxy.\n"
	}
	if old != "" {
		fmt.Fprint(out, old+"To update the sandbox, push or fetch your work, run `hoop sandbox delete`, then\nrun again.\n")
	}
}

const sandboxGoPrivateFailed = "Note: could not read GOPRIVATE from Go on this machine (%v).\nGo in the sandbox may ask the public proxy for private modules.\n"

func sandboxGoPrivateOutdated(sb *openshell.Sandbox, local string) bool {
	return local != "" && sb.Spec.Environment["GOPRIVATE"] != local
}

// sandboxPushRuleOutdated says whether the sandbox was made with another
// version of the push rule. OpenShell keeps the policy of the creation.
func sandboxPushRuleOutdated(policy *openshell.SandboxPolicy, r *sandboxRepo) bool {
	if policy == nil {
		return false
	}
	rule, ok := policy.NetworkPolicies[sandboxPushRuleName]
	return ok && !sandboxPushRuleMatches(rule, sandboxRepoPushRule(r))
}

func applySandboxRepoReadRule(policy *openshell.SandboxPolicy, r *sandboxRepo) {
	if policy.NetworkPolicies == nil {
		policy.NetworkPolicies = map[string]types.NetworkPolicyRule{}
	}
	policy.NetworkPolicies[sandboxRepoReadRule] = sandboxRepoReadOnlyRule(r)
}

// sandboxRepoReadOnlyRule lets git clone and fetch the repository without a
// credential, when the host has no GitHub token. It works for a public
// repository only.
func sandboxRepoReadOnlyRule(r *sandboxRepo) types.NetworkPolicyRule {
	repo := "/" + r.Slug() + ".git"
	allow := func(method, path string) types.L7Rule {
		return types.L7Rule{Allow: &types.L7Allow{Method: method, Path: path}}
	}
	return types.NetworkPolicyRule{
		Name: sandboxRepoReadRule,
		Endpoints: []types.PolicyNetworkEndpoint{
			{Host: "github.com", Port: 443, Protocol: "rest", Enforcement: types.NetworkEnforcementModeEnforce, Rules: []types.L7Rule{
				allow("GET", repo+"/info/refs*"), allow("POST", repo+"/git-upload-pack"),
			}},
		},
		Binaries: []types.PolicyNetworkBinary{{Path: "/usr/bin/git"}},
	}
}

func applySandboxRegistryRule(policy *openshell.SandboxPolicy) {
	if policy.NetworkPolicies == nil {
		policy.NetworkPolicies = map[string]types.NetworkPolicyRule{}
	}
	policy.NetworkPolicies[sandboxRegistryRule] = sandboxPackageRegistryRule()
}

// sandboxPackageRegistryRule lets the package managers of the sandbox image
// read from the public npm, PyPI and Go module registries. Reads only: no
// publish, and no npm audit (a POST).
func sandboxPackageRegistryRule() types.NetworkPolicyRule {
	read := []types.L7Rule{
		{Allow: &types.L7Allow{Method: "GET", Path: "**"}},
		{Allow: &types.L7Allow{Method: "HEAD", Path: "**"}},
	}
	var eps []types.PolicyNetworkEndpoint
	for _, host := range []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org"} {
		eps = append(eps, types.PolicyNetworkEndpoint{Host: host, Port: 443, Protocol: "rest", Enforcement: types.NetworkEnforcementModeEnforce, Rules: read})
	}
	return types.NetworkPolicyRule{
		Name:      sandboxRegistryRule,
		Endpoints: eps,
		// npm runs on node, pip on python3, bun install on bun. Paths are
		// those of the Hoop sandbox images (deploy/sandbox/claude and omp).
		Binaries: []types.PolicyNetworkBinary{{Path: "/usr/local/bin/node"}, {Path: "/usr/bin/python3.11"}, {Path: "/usr/local/go/bin/go"}, {Path: "/usr/local/bin/bun"}},
	}
}

// sandboxGitHubMutations are the GraphQL writes that gh pr create, edit,
// comment, ready, close and reopen send. OpenShell sees the name of a write,
// not its repository, so each one works on every repository of the token:
// list none that changes code, merges, approves or deletes.
var sandboxGitHubMutations = []string{
	"addComment",
	"addLabelsToLabelable",
	"closePullRequest",
	"convertPullRequestToDraft",
	"createPullRequest",
	"markPullRequestReadyForReview",
	"removeLabelsFromLabelable",
	"reopenPullRequest",
	"replaceActorsForAssignable",
	"requestReviews",
	"requestReviewsByLogin",
	"updateIssueComment",
	"updatePullRequest",
}

// sandboxRepoPushRule lets git push to the cloned repository only, and gh use
// the REST API of that repository, GraphQL reads and sandboxGitHubMutations.
// A person merges and approves. OpenShell does not see whether a review
// approves, so it refuses every write to a review.
func sandboxRepoPushRule(r *sandboxRepo) types.NetworkPolicyRule {
	repo := "/" + r.Slug() + ".git"
	allow := func(method, path string) types.L7Rule {
		return types.L7Rule{Allow: &types.L7Allow{Method: method, Path: path}}
	}
	api := "/repos/" + r.Slug()
	deny := []types.L7DenyRule{
		{Method: "*", Path: api + "/pulls/*/merge*"}, // merge and merge-async
		{Method: "*", Path: api + "/merges"},
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		deny = append(deny, types.L7DenyRule{Method: method, Path: api + "/pulls/*/reviews*"}, types.L7DenyRule{Method: method, Path: api + "/pulls/*/reviews*/**"})
	}
	return types.NetworkPolicyRule{
		Name: sandboxPushRuleName,
		Endpoints: []types.PolicyNetworkEndpoint{
			{Host: "github.com", Port: 443, Protocol: "rest", Enforcement: types.NetworkEnforcementModeEnforce, Rules: []types.L7Rule{
				allow("GET", repo+"/info/refs*"), allow("POST", repo+"/git-upload-pack"), allow("POST", repo+"/git-receive-pack"),
			}},
			{Host: "api.github.com", Port: 443, Protocol: "rest", Enforcement: types.NetworkEnforcementModeEnforce, Rules: []types.L7Rule{
				allow("*", api+"/**"),
			}, DenyRules: deny},
			{Host: "api.github.com", Port: 443, Path: "/graphql", Protocol: "graphql", Enforcement: types.NetworkEnforcementModeEnforce,
				// A pull request body of GitHub's maximum size is over OpenShell's 64 KiB default.
				GraphqlMaxBodyBytes: 512 << 10,
				Rules: []types.L7Rule{
					{Allow: &types.L7Allow{OperationType: "query"}},
					{Allow: &types.L7Allow{OperationType: "mutation", Fields: slices.Clone(sandboxGitHubMutations)}},
				}},
		},
		Binaries: []types.PolicyNetworkBinary{{Path: "/usr/bin/git"}, {Path: "/usr/bin/gh"}},
	}
}

// uploadSandboxPayload copies the files of dir to in/ under state.
func uploadSandboxPayload(run func(command string, stdin io.Reader) (string, error), state, dir string) error {
	pr, pw := io.Pipe()
	defer pr.Close() // Ends the writer when an upload fails.
	go func() { pw.CloseWithError(writeTarDir(pw, dir)) }()
	if err := uploadToSandbox(run, state+"/in.tar", pr); err != nil {
		return err
	}
	_, err := run("cd "+sandboxShellQuote(state)+" && mkdir -p in && tar -xf in.tar -C in && rm in.tar", nil)
	return err
}

func writeTarDir(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		hdr.Name = filepath.ToSlash(rel)
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.Type().IsRegular() {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// attachSandboxMain attaches the terminal to the sandbox's main process and
// returns when the developer detaches (Ctrl-D, or Ctrl-P then Ctrl-Q) or the
// agent exits. A dropped connection, for example after the laptop slept,
// reconnects for up to a minute.
func attachSandboxMain(ctx context.Context, cmd *cobra.Command, client *openshell.Client, workspace, name string) (agentExited bool, err error) {
	stdin, isFile := cmd.InOrStdin().(*os.File)
	if !isFile || !term.IsTerminal(int(stdin.Fd())) {
		return false, errors.New("attach needs a terminal: run this command in an interactive terminal")
	}
	fd := int(stdin.Fd())
	stdout := cmd.OutOrStdout()
	stderr := cmd.ErrOrStderr()

	// One reader owns the terminal for the whole run, so input typed while a
	// connection is rebuilt is not split across two readers.
	keys := make(chan []byte, 64)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stdin.Read(buf)
			if n > 0 {
				keys <- slices.Clone(buf[:n])
			}
			if err != nil {
				close(keys)
				return
			}
		}
	}()

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return false, err
	}
	defer term.Restore(fd, oldState)

	deadline := time.Time{}
	for {
		res, err := attachSandboxOnce(ctx, client, workspace, name, fd, keys, stdout, stderr)
		if err == nil && !res.lost {
			return res.agentExited, nil
		}
		if !res.lost {
			return false, fmt.Errorf("attach to %s: %w", name, err)
		}
		if ctx.Err() != nil {
			return false, sandboxCommandError(ctx, "attach", ctx.Err())
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(60 * time.Second)
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = errors.New("connection lost")
			}
			return false, fmt.Errorf("lost the connection to %s: %w. The agent keeps running; run the same command to re-attach", name, err)
		}
		fmt.Fprintf(stderr, "\r\nhoop: connection lost (%v), reconnecting...\r\n", err)
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

type attachResult struct {
	agentExited bool
	lost        bool
}

func attachSandboxOnce(ctx context.Context, client *openshell.Client, workspace, name string, fd int, keys <-chan []byte, stdout, stderr io.Writer) (attachResult, error) {
	sc, err := dialSandboxSSH(ctx, client, workspace, name)
	if err != nil {
		if openshell.IsNotFound(err) || openshell.IsPermissionDenied(err) || openshell.IsUnauthenticated(err) {
			return attachResult{}, err
		}
		return attachResult{lost: true}, err
	}
	defer sc.Close()
	kaCtx, stopKA := context.WithCancel(ctx)
	defer stopKA()
	go sandboxKeepalive(kaCtx, sc)

	// The wrapper's state says which exit markers in the replayed output are
	// old: a marker from before this attach must not detach it.
	stateOut, _ := sandboxExec(sc, "cat "+sandboxStateDir+"/state 2>/dev/null; test -e "+sandboxStateDir+"/ready && echo ready", nil)
	gen, waiting, ready := parseSandboxAgentState(stateOut)
	sandboxTrace("state gen=%d waiting=%v ready=%v", gen, waiting, ready)

	sess, err := sc.NewSession()
	if err != nil {
		return attachResult{lost: true}, err
	}
	defer sess.Close()
	width, height, _ := term.GetSize(fd)
	if width <= 0 || height <= 0 {
		width, height = 80, 24
	}
	termName := os.Getenv("TERM")
	if termName == "" {
		termName = "xterm-256color"
	}
	_ = sess.Setenv("TERM", termName)
	if err := sess.RequestPty(termName, height, width, ssh.TerminalModes{}); err != nil {
		return attachResult{lost: true}, err
	}
	in, err := sess.StdinPipe()
	if err != nil {
		return attachResult{lost: true}, err
	}
	outPipe, err := sess.StdoutPipe()
	if err != nil {
		return attachResult{lost: true}, err
	}
	errPipe, err := sess.StderrPipe()
	if err != nil {
		return attachResult{lost: true}, err
	}
	if err := sess.RequestSubsystem(sandboxMainSubsys); err != nil {
		return attachResult{lost: true}, err
	}

	var mu sync.Mutex
	exited := false
	detach := func() {
		mu.Lock()
		defer mu.Unlock()
		if !exited {
			exited = true
			_, _ = in.Write([]byte{sandboxDetachPrefix, sandboxDetachKey})
		}
	}
	marker := &exitMarker{seen: func(g string) {
		if n, err := strconv.Atoi(g); err == nil && n > gen-boolToInt(!waiting) {
			go detach()
		}
	}}
	if !ready {
		// The first attach of a new sandbox: setup is done, and the agent
		// starts now, at the size of this terminal.
		if _, err := sandboxExec(sc, "touch "+sandboxStateDir+"/ready", nil); err != nil {
			return attachResult{lost: true}, err
		}
	} else {
		// Old output replays first; a resize makes the agent redraw.
		fmt.Fprint(stdout, "\x1b[2J\x1b[H")
		go func() {
			time.Sleep(300 * time.Millisecond)
			_ = sess.WindowChange(height, max(width-1, 20))
			_ = sess.WindowChange(height, width)
		}()
		if waiting {
			_, _ = in.Write([]byte("\r"))
		}
	}

	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		buf := make([]byte, 32*1024)
		for {
			n, err := outPipe.Read(buf)
			if n > 0 {
				if p := marker.filter(buf[:n]); len(p) > 0 {
					_, _ = stdout.Write(p)
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { _, _ = io.Copy(stderr, errPipe) }()

	resize := make(chan os.Signal, 1)
	signal.Notify(resize, proxy.SIGWINCH)
	defer signal.Stop(resize)
	// Session.Wait refuses a session opened with RequestSubsystem, so the
	// end of the output stream marks the end of the attachment.

	for {
		select {
		case <-ctx.Done():
			return attachResult{}, ctx.Err()
		case <-resize:
			if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
				width, height = w, h
				_ = sess.WindowChange(h, w)
			}
		case k, ok := <-keys:
			sandboxTrace("key %q", k)
			if !ok {
				return attachResult{}, errors.New("terminal input closed")
			}
			mu.Lock()
			done := exited
			mu.Unlock()
			if !done {
				if _, err := in.Write(k); err != nil {
					continue
				}
			}
		case <-copyDone:
			sandboxTrace("attachment closed")
			mu.Lock()
			agentExited := exited
			mu.Unlock()
			if agentExited {
				return attachResult{agentExited: true}, nil
			}
			// A clean close is a detach. A dead transport fails the probe.
			probe := make(chan error, 1)
			go func() { _, _, err := sc.SendRequest("keepalive@openssh.com", true, nil); probe <- err }()
			select {
			case perr := <-probe:
				if perr != nil {
					return attachResult{lost: true}, perr
				}
			case <-time.After(5 * time.Second):
				return attachResult{lost: true}, errors.New("no answer from the sandbox")
			}
			return attachResult{}, nil
		}
	}
}

// sandboxTrace writes attach events to $HOOP_SANDBOX_TRACE, for debugging a
// terminal session that cannot print to its own screen.
func sandboxTrace(format string, args ...any) {
	path := os.Getenv("HOOP_SANDBOX_TRACE")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, time.Now().Format("15:04:05.000 ")+format+"\n", args...)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// parseSandboxAgentState reads "running N" or "waiting N", then "ready".
func parseSandboxAgentState(s string) (gen int, waiting, ready bool) {
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && (f[0] == "running" || f[0] == "waiting"):
			gen, _ = strconv.Atoi(f[1])
			waiting = f[0] == "waiting"
		case len(f) == 1 && f[0] == "ready":
			ready = true
		}
	}
	return gen, waiting, ready
}

func printSandboxDetachSummary(ctx context.Context, out io.Writer, client *openshell.Client, workspace, name string, t sandboxRunTarget, agentExited bool) (work sandboxWork) {
	fmt.Fprint(out, "\r\n")
	if agentExited {
		fmt.Fprintf(out, "%s exited. The sandbox %s keeps the repository; run `hoop sandbox run %s` here to resume.\n", t.agent.DisplayName, name, t.agent.ID)
	} else {
		fmt.Fprintf(out, "Detached. %s keeps running in %s; run `hoop sandbox run %s` here to re-attach.\n", t.agent.DisplayName, name, t.agent.ID)
	}
	sc, err := dialSandboxSSH(ctx, client, workspace, name)
	if err != nil {
		return
	}
	defer sc.Close()
	res, err := sandboxExec(sc, sandboxStatusScript, nil)
	if err != nil {
		return
	}
	if work = parseSandboxWork(res); !work.Known {
		return
	}
	branch, head, ahead, dirty := work.Branch, work.Head, work.Ahead, work.Dirty
	if !sandboxHostHasGitHub(ctx, client, workspace) {
		// Nothing can push: the developer fetches over the sandbox's SSH host.
		src := name + ":" + t.repo.Workdir()
		get := fmt.Sprintf("git fetch %s %s:%s && git switch %s", src, branch, branch, branch)
		if branch == t.repo.Branch {
			get = fmt.Sprintf("git pull --ff-only %s %s", src, branch)
		}
		switch {
		case branch == "HEAD":
			fmt.Fprintf(out, "The sandbox is on a detached HEAD at %s: ask %s to create a branch.\n", head, t.agent.DisplayName)
		case dirty > 0:
			fmt.Fprintf(out, "Branch %s at %s: %s. Ask %s to commit, then bring it here over SSH:\n  hoop sandbox ssh-config    (once per sandbox)\n  %s\n", branch, head, sandboxPendingWork(0, dirty), t.agent.DisplayName, get)
		default:
			fmt.Fprintf(out, "Branch %s at %s. Bring it here over SSH:\n  hoop sandbox ssh-config    (once per sandbox)\n  %s\n", branch, head, get)
		}
		return work
	}
	get := fmt.Sprintf("git fetch origin %s && git switch %s", branch, branch)
	if branch == t.repo.Branch {
		get = "git pull --ff-only origin " + branch
	}
	switch {
	case branch == "HEAD":
		fmt.Fprintf(out, "The sandbox is on a detached HEAD at %s: ask %s to create and push a branch.\n", head, t.agent.DisplayName)
	case ahead == 0 && dirty == 0:
		fmt.Fprintf(out, "Branch %s at %s is pushed. Bring it here:\n  %s\n", branch, head, get)
	default:
		fmt.Fprintf(out, "Branch %s at %s: %s. Ask %s to commit and push, then:\n  %s\n", branch, head, sandboxPendingWork(ahead, dirty), t.agent.DisplayName, get)
	}
	return work
}

// sandboxHostHasGitHub reports whether the host holds a GitHub token. On an
// error it says yes, which keeps the push hint.
func sandboxHostHasGitHub(ctx context.Context, client *openshell.Client, workspace string) bool {
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	providers, err := client.Providers().ListAll(listCtx, workspace)
	if err != nil {
		return true
	}
	for _, p := range providers {
		if p.Name == sandboxGitHubProvider {
			return true
		}
	}
	return false
}

// sandboxPendingWork names the work that only the sandbox holds; empty when
// everything is pushed. ahead is -1 for a branch with no upstream.
func sandboxPendingWork(ahead, dirty int) string {
	var pending []string
	if ahead < 0 {
		pending = append(pending, "never pushed")
	} else if ahead > 0 {
		pending = append(pending, plural(ahead, "commit", "commits")+" not pushed")
	}
	if dirty > 0 {
		pending = append(pending, plural(dirty, "file", "files")+" not committed")
	}
	return strings.Join(pending, ", ")
}
