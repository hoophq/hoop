package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/upgrade"
)

// sandboxWork is the state of the repository in a sandbox. Known is false
// when the sandbox cannot be asked.
type sandboxWork struct {
	Branch string
	Head   string // short commit
	Ahead  int    // -1 for a branch with no upstream
	Dirty  int
	Known  bool
}

func parseSandboxWork(status string) sandboxWork {
	branch, head, ahead, dirty, ok := parseSandboxGitStatus(status)
	return sandboxWork{branch, head, ahead, dirty, ok}
}

// Pending names the work only the sandbox holds, or "".
func (w sandboxWork) Pending() string {
	if !w.Known {
		return ""
	}
	if p := sandboxPendingWork(w.Ahead, w.Dirty); p != "" {
		return "branch " + w.Branch + ": " + p
	}
	return ""
}

// readSandboxStatus runs sandboxStatusScript, or returns "".
func readSandboxStatus(ctx context.Context, client *openshell.Client, sb *openshell.Sandbox) string {
	if sb.Labels[sandboxRepoKeyLabelKey] == "" {
		return ""
	}
	sc, err := dialSandboxSSH(ctx, client, sb.Workspace, sb.Name)
	if err != nil {
		return ""
	}
	defer sc.Close()
	stop := context.AfterFunc(ctx, func() { _ = sc.Close() })
	defer stop()
	res, err := sandboxExec(sc, sandboxStatusScript, nil)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(res)
}

// readSandboxWork asks a running sandbox. For one the host stopped for being
// idle, it uses what the host read before the stop.
func readSandboxWork(ctx context.Context, client *openshell.Client, sb *openshell.Sandbox) sandboxWork {
	if sb.Status.Phase == types.SandboxReady {
		return parseSandboxWork(readSandboxStatus(ctx, client, sb))
	}
	if _, idle := sandboxIdleStoppedAt(sb); idle {
		return parseSandboxWork(sb.Annotations[sandboxIdleWorkAnnot])
	}
	return sandboxWork{}
}

// sandboxGitHubAPI is a variable for the tests.
var sandboxGitHubAPI = "https://api.github.com"

type sandboxMergedPR struct {
	Number   int
	HeadSHA  string
	MergedAt time.Time
}

var githubSlugRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// findMergedPullRequest returns the merged pull request of a branch, or nil
// when the branch is not merged or GitHub does not say. It asks GitHub,
// because a squash merge leaves no trace of the branch in the git history. It
// sends no token, so it says nothing about private repositories.
func findMergedPullRequest(ctx context.Context, slug, branch string) *sandboxMergedPR {
	if !githubSlugRE.MatchString(slug) || slices.Contains([]string{"", "HEAD", "main", "master"}, branch) {
		return nil
	}
	if pr, ok := mergedPullRequests.get(slug, branch); ok {
		return pr
	}
	owner, _, _ := strings.Cut(slug, "/")
	q := url.Values{"state": {"all"}, "head": {owner + ":" + branch}, "sort": {"created"}, "direction": {"desc"}, "per_page": {"20"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sandboxGitHubAPI+"/repos/"+slug+"/pulls?"+q.Encode(), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var prs []struct {
		Number   int       `json:"number"`
		State    string    `json:"state"`
		MergedAt time.Time `json:"merged_at"`
		Head     struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&prs); err != nil {
		return nil
	}
	var merged *sandboxMergedPR
	for _, pr := range prs {
		if pr.Head.Ref != branch {
			continue
		}
		if pr.State == "open" {
			merged = nil // the branch is still in use
			break
		}
		if merged == nil && !pr.MergedAt.IsZero() {
			merged = &sandboxMergedPR{pr.Number, pr.Head.SHA, pr.MergedAt}
		}
	}
	mergedPullRequests.put(slug, branch, merged)
	return merged
}

// mergedPullRequests keeps GitHub's answers for a short time: without a token
// GitHub answers 60 requests an hour for each network address.
var mergedPullRequests mergedPullRequestCache

const mergedPullRequestTTL = 15 * time.Minute

type mergedPullRequestCache struct{ mu sync.Mutex }

type cachedPullRequest struct {
	At time.Time        `json:"at"`
	PR *sandboxMergedPR `json:"pr"` // nil: not merged
}

func (c *mergedPullRequestCache) load() (string, map[string]cachedPullRequest) {
	answers := map[string]cachedPullRequest{}
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return "", answers
	}
	path := filepath.Join(layout.Home, "sandbox", "merged.json")
	if raw, err := os.ReadFile(path); err == nil && (json.Unmarshal(raw, &answers) != nil || answers == nil) {
		answers = map[string]cachedPullRequest{}
	}
	maps.DeleteFunc(answers, func(_ string, a cachedPullRequest) bool {
		age := time.Since(a.At)
		return age < 0 || age > mergedPullRequestTTL
	})
	return path, answers
}

func (c *mergedPullRequestCache) get(slug, branch string) (*sandboxMergedPR, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, answers := c.load()
	a, ok := answers[slug+" "+branch]
	return a.PR, ok
}

// put ignores errors: without the file the next command asks GitHub again.
func (c *mergedPullRequestCache) put(slug, branch string, pr *sandboxMergedPR) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path, answers := c.load()
	if path == "" {
		return
	}
	answers[slug+" "+branch] = cachedPullRequest{time.Now(), pr}
	if raw, err := json.Marshal(answers); err == nil {
		_, _ = writeFileAtomicIfChanged(path, raw, 0o600)
	}
}

// sandboxMerge is a sandbox whose branch is merged.
type sandboxMerge struct {
	Branch string
	PR     sandboxMergedPR
	Work   sandboxWork
}

// checkSandboxMerged returns nil when the branch in the sandbox is not merged
// or that is not known.
func checkSandboxMerged(ctx context.Context, sb *openshell.Sandbox, work sandboxWork) *sandboxMerge {
	branch := work.Branch
	if !work.Known {
		branch = sb.Annotations[sandboxBranchAnnot]
	}
	pr := findMergedPullRequest(ctx, sb.Annotations[sandboxRepoAnnotation], branch)
	if pr == nil {
		return nil
	}
	head := work.Head
	if !work.Known {
		head = sb.Annotations[sandboxHeadAnnot]
	}
	same := head != "" && strings.HasPrefix(pr.HeadSHA, head)
	if !same && pr.MergedAt.Before(sb.CreatedAt) {
		return nil // new work on a branch name that was used before
	}
	if work.Known && same {
		work.Ahead = 0 // the merge deleted the upstream branch, not the commits
	}
	return &sandboxMerge{branch, *pr, work}
}

func (m *sandboxMerge) write(out io.Writer, sb *openshell.Sandbox) {
	fmt.Fprintf(out, "Branch %s in %s is merged (pull request #%d).\n", m.Branch, sb.Name, m.PR.Number)
	switch pending := sandboxPendingWork(m.Work.Ahead, m.Work.Dirty); {
	case !m.Work.Known:
		fmt.Fprintln(out, "Hoop cannot check it for work that is not pushed: start it to look first.")
	case pending != "":
		fmt.Fprintf(out, "It still holds work that is not pushed: %s.\n", pending)
	}
	fmt.Fprintf(out, "When you no longer need it:\n  hoop sandbox delete %s\n", sb.Name)
}

// findMergedSandboxes checks the sandboxes at the same time and gives up on
// the slow ones.
func findMergedSandboxes(ctx context.Context, client *openshell.Client, sandboxes []*openshell.Sandbox) map[string]*sandboxMerge {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	found := map[string]*sandboxMerge{}
	slots := make(chan struct{}, 8)
	for _, sb := range sandboxes {
		if sb.Labels[sandboxRepoKeyLabelKey] == "" {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if m := checkSandboxMerged(ctx, sb, readSandboxWork(ctx, client, sb)); m != nil {
				mu.Lock()
				defer mu.Unlock()
				found[sb.Name] = m
			}
		})
	}
	wg.Wait()
	return found
}

// sandboxDeleteWarning says what a delete would lose, or "".
func sandboxDeleteWarning(ctx context.Context, client *openshell.Client, sb *openshell.Sandbox) string {
	if sb.Labels[sandboxRepoKeyLabelKey] == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	work := readSandboxWork(ctx, client, sb)
	if pending := work.Pending(); pending != "" {
		return fmt.Sprintf("Sandbox %s holds work that is not pushed (%s).", sb.Name, pending)
	}
	if !work.Known && slices.Contains([]types.SandboxPhase{types.SandboxStopped, types.SandboxReady}, sb.Status.Phase) {
		return fmt.Sprintf("Hoop cannot check sandbox %s (%s) for work that is not pushed.", sb.Name, sb.Status.Phase)
	}
	return ""
}
