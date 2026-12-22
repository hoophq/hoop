package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/client/upgrade"
)

// sandboxWork is the state of the repository in a sandbox. Known is false
// when the sandbox cannot be asked.
type sandboxWork struct {
	Branch  string
	Head    string // short commit
	Ahead   int    // -1 for a branch with no upstream
	Dirty   int
	Commits []string // the last commits, HEAD first
	Known   bool
}

// parseSandboxWork reads the output of sandboxStatusScript. Known is false for
// anything else.
func parseSandboxWork(status string) sandboxWork {
	f := strings.Fields(status)
	if len(f) != 5 || strings.ContainsFunc(status, func(r rune) bool { return !unicode.IsPrint(r) && !unicode.IsSpace(r) }) {
		return sandboxWork{}
	}
	ahead, err1 := strconv.Atoi(f[2])
	dirty, err2 := strconv.Atoi(f[3])
	if err1 != nil || err2 != nil {
		return sandboxWork{}
	}
	return sandboxWork{f[0], f[1], ahead, dirty, strings.Split(f[4], ","), true}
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

var githubSlugRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// githubAnswerTTL is how long an answer from GitHub is used again. Without a
// token GitHub answers 60 requests an hour for each network address.
const githubAnswerTTL = 15 * time.Minute

type githubAnswer struct {
	At    time.Time       `json:"at"`
	OK    bool            `json:"ok"`
	Value json.RawMessage `json:"value,omitempty"`
}

// githubMu makes one request at a time, so sandboxes of the same repository
// share the answer.
var githubMu sync.Mutex

// githubGet reads path without a token. ok is false when GitHub does not say,
// for example for a private repository.
func githubGet[T any](ctx context.Context, path string) (v T, ok bool) {
	githubMu.Lock()
	defer githubMu.Unlock()
	file, answers := loadGitHubAnswers()
	if a, found := answers[path]; found {
		return v, a.OK && json.Unmarshal(a.Value, &v) == nil
	}
	if ctx.Err() != nil {
		return v, false // not GitHub's answer
	}
	ok = fetchGitHub(ctx, path, &v)
	if errors.Is(ctx.Err(), context.Canceled) || file == "" {
		return v, ok
	}
	a := githubAnswer{At: time.Now().UTC(), OK: ok}
	if ok {
		a.Value, _ = json.Marshal(v)
	}
	answers[path] = a
	// Without the file the next command asks GitHub again.
	if raw, err := json.Marshal(answers); err == nil {
		_, _ = writeFileAtomicIfChanged(file, raw, 0o600)
	}
	return v, ok
}

func fetchGitHub(ctx context.Context, path string, v any) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sandboxGitHubAPI+path, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(v) == nil
}

// loadGitHubAnswers returns the answers that are not too old.
func loadGitHubAnswers() (file string, answers map[string]githubAnswer) {
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return "", nil
	}
	file = filepath.Join(layout.Home, "sandbox", "github.json")
	if raw, err := os.ReadFile(file); err != nil || json.Unmarshal(raw, &answers) != nil || answers == nil {
		return file, map[string]githubAnswer{}
	}
	maps.DeleteFunc(answers, func(_ string, a githubAnswer) bool {
		age := time.Since(a.At)
		return age < 0 || age > githubAnswerTTL
	})
	return file, answers
}

// githubList reads a list, up to 300 entries.
func githubList[T any](ctx context.Context, path string, q url.Values) (all []T, ok bool) {
	q.Set("per_page", "100")
	for page := 1; page <= 3; page++ {
		q.Set("page", strconv.Itoa(page))
		part, ok := githubGet[[]T](ctx, path+"?"+q.Encode())
		if !ok {
			return nil, false
		}
		all = append(all, part...)
		if len(part) < 100 {
			break
		}
	}
	return all, true
}

type githubRepo struct {
	DefaultBranch string `json:"default_branch"`
	Parent        *struct {
		FullName string `json:"full_name"`
	} `json:"parent"` // of a fork
}

type githubPull struct {
	Number   int       `json:"number"`
	State    string    `json:"state"`
	MergedAt time.Time `json:"merged_at"`
	Head     struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
}

type githubCommit struct {
	SHA string `json:"sha"`
}

type sandboxMergedPR struct {
	Repo     string
	Number   int
	HeadSHA  string
	MergedAt time.Time
}

// findMergedPullRequests returns the merged pull requests of a branch of slug,
// newest first, in the repositories it can be merged into. It returns none
// when one is open, or when GitHub does not say. It asks GitHub, because a
// squash merge leaves no trace of the branch in the git history.
func findMergedPullRequests(ctx context.Context, slug, branch string, into []string) []sandboxMergedPR {
	owner, _, _ := strings.Cut(slug, "/")
	var merged []sandboxMergedPR
	for _, repo := range into {
		prs, ok := githubList[githubPull](ctx, "/repos/"+repo+"/pulls", url.Values{
			"state": {"all"}, "head": {owner + ":" + branch}, "sort": {"created"}, "direction": {"desc"},
		})
		if !ok {
			return nil
		}
		for _, pr := range prs {
			switch {
			case pr.Head.Ref != branch:
			case pr.State == "open":
				return nil // the branch is still in use
			case !pr.MergedAt.IsZero():
				merged = append(merged, sandboxMergedPR{repo, pr.Number, pr.Head.SHA, pr.MergedAt})
			}
		}
	}
	return merged
}

// sandboxMerge is a sandbox whose branch is merged.
type sandboxMerge struct {
	Branch string
	PR     sandboxMergedPR
	Work   sandboxWork
}

// checkSandboxMerged returns nil when the work in the sandbox is not merged or
// that is not known. It calls read, which may need a connection to the
// sandbox, only when the answer can still be yes.
func checkSandboxMerged(ctx context.Context, sb *openshell.Sandbox, read func() sandboxWork) *sandboxMerge {
	slug := sb.Annotations[sandboxRepoAnnotation]
	if !githubSlugRE.MatchString(slug) {
		return nil
	}
	repo, ok := githubGet[githubRepo](ctx, "/repos/"+slug)
	if !ok {
		return nil
	}
	into := []string{slug}
	if repo.Parent != nil && githubSlugRE.MatchString(repo.Parent.FullName) {
		into = append(into, repo.Parent.FullName)
	}
	named := func(branch string) bool {
		return branch != "" && branch != "HEAD" && branch != repo.DefaultBranch
	}
	branch := sb.Annotations[sandboxBranchAnnot]
	// In a sandbox of the default branch the agent makes its own branch, and
	// only the sandbox knows its name.
	if named(branch) && len(findMergedPullRequests(ctx, slug, branch, into)) == 0 {
		return nil
	}
	work := read()
	if work.Known {
		branch = work.Branch
	}
	if !named(branch) {
		return nil
	}
	for _, pr := range findMergedPullRequests(ctx, slug, branch, into) {
		if after, ok := sandboxCommitsAfter(ctx, pr, sb, work); ok {
			if work.Ahead < 0 || after < work.Ahead {
				work.Ahead = after // the merge may have deleted the upstream branch
			}
			return &sandboxMerge{branch, pr, work}
		}
	}
	return nil
}

// sandboxCommitsAfter returns how many commits the sandbox has on top of the
// merged ones. ok is false when nothing shows that its work is in the pull
// request: a branch name can be used again for other work.
func sandboxCommitsAfter(ctx context.Context, pr sandboxMergedPR, sb *openshell.Sandbox, work sandboxWork) (n int, ok bool) {
	commits := work.Commits
	if !work.Known {
		commits = []string{sb.Annotations[sandboxHeadAnnot]}
	}
	if len(commits) == 0 || len(commits[0]) < 7 {
		return 0, false
	}
	n = slices.IndexFunc(commits, func(c string) bool { return len(c) >= 7 && strings.HasPrefix(pr.HeadSHA, c) })
	if n == 0 {
		return 0, true
	}
	if pr.MergedAt.Before(sb.CreatedAt) {
		return 0, false // new work on top of an old merge
	}
	if n > 0 {
		return n, true
	}
	// Commits made elsewhere may have followed the ones of the sandbox.
	list, _ := githubList[githubCommit](ctx, fmt.Sprintf("/repos/%s/pulls/%d/commits", pr.Repo, pr.Number), url.Values{})
	return 0, slices.ContainsFunc(list, func(c githubCommit) bool { return strings.HasPrefix(c.SHA, commits[0]) })
}

func (m *sandboxMerge) write(out io.Writer, sb *openshell.Sandbox) {
	number := fmt.Sprintf("#%d", m.PR.Number)
	if m.PR.Repo != sb.Annotations[sandboxRepoAnnotation] {
		number = m.PR.Repo + number
	}
	fmt.Fprintf(out, "Branch %s in %s is merged (pull request %s).\n", m.Branch, sb.Name, number)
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
			if m := checkSandboxMerged(ctx, sb, func() sandboxWork { return readSandboxWork(ctx, client, sb) }); m != nil {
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
	if !work.Known && sb.Status.Phase != types.SandboxDeleting {
		return fmt.Sprintf("Hoop cannot check sandbox %s (%s) for work that is not pushed.", sb.Name, sb.Status.Phase)
	}
	return ""
}
