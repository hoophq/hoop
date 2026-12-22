package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/fake"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestParseSandboxIdleStop(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": 8 * time.Hour, "off": 0, "5m": 5 * time.Minute, " 90m ": 90 * time.Minute} {
		if got, err := parseSandboxIdleStop(raw); err != nil || got != want {
			t.Errorf("%q: got %s, %v; want %s", raw, got, err, want)
		}
	}
	for _, raw := range []string{"0", "-1h", "4m59s", "8", "never"} {
		if got, err := parseSandboxIdleStop(raw); err == nil {
			t.Errorf("%q: accepted as %s", raw, got)
		}
	}
	for raw, want := range map[string]string{
		"": "after 8h without activity", "off": "off", "90m": "after 1h30m without activity",
		"10m": "after 10m without activity", "20h": "after 20h without activity", "x": "invalid, sandboxes keep running",
	} {
		if got := sandboxIdleLabel(raw); got != want {
			t.Errorf("label of %q = %q, want %q", raw, got, want)
		}
	}
}

func TestSandboxAttachments(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	a := newSandboxAttachments()
	a.now = func() time.Time { return now }
	frame := func(workspace, name string) io.ReadCloser {
		raw, err := proto.Marshal(&openshellv1.TcpForwardFrame{Payload: &openshellv1.TcpForwardFrame_Init{Init: &openshellv1.TcpForwardInit{Workspace: workspace, Sandbox: name}}})
		if err != nil {
			t.Fatal(err)
		}
		return io.NopCloser(iotestOneByte{bytes.NewReader(append(sandboxTestFrame(raw), "rest"...))})
	}
	expect := func(step, name string, connected bool, last time.Time) {
		t.Helper()
		if c, l := a.state("dev-a", name); c != connected || !l.Equal(last) {
			t.Errorf("%s: %s connected=%v last=%s, want %v %s", step, name, c, l, connected, last)
		}
	}
	never := time.Time{}

	body, done := a.track("dev-a", frame("dev-a", "one"))
	if got, _ := io.ReadAll(body); !bytes.HasSuffix(got, []byte("rest")) {
		t.Fatal("the body changed on its way to the gateway")
	}
	expect("just opened", "one", true, never)
	expect("just opened", "two", false, never)
	now = now.Add(10 * time.Second)
	done()
	expect("a short status check", "one", false, never)

	body, done = a.track("dev-a", frame("dev-a", "one"))
	_, _ = io.ReadAll(body)
	now = now.Add(3 * time.Hour)
	expect("silent for hours", "one", true, now)
	done()
	ended := now
	now = now.Add(time.Hour)
	expect("detached", "one", false, ended)

	// A connection that hides its sandbox keeps all of its own workspace.
	for _, b := range []io.ReadCloser{frame("dev-b", "one"), io.NopCloser(strings.NewReader("\x01garbage")), io.NopCloser(strings.NewReader("\x00\xff\xff\xff\xff"))} {
		body, done = a.track("dev-a", b)
		_, _ = io.ReadAll(body)
		now = now.Add(time.Minute)
		expect("unnamed", "two", true, now)
		if c, _ := a.state("dev-b", "one"); c {
			t.Error("a developer keeps a sandbox of another developer running")
		}
		done()
	}
}

type iotestOneByte struct{ r io.Reader }

func (o iotestOneByte) Read(p []byte) (int, error) { return o.r.Read(p[:min(1, len(p))]) }

func TestSandboxFrontDoorTracksAttachments(t *testing.T) {
	fx := newFrontDoorFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := openshellv1.NewOpenShellClient(fx.dial("alice", 10)).ForwardTcp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&openshellv1.TcpForwardFrame{Payload: &openshellv1.TcpForwardFrame_Init{Init: &openshellv1.TcpForwardInit{Workspace: "dev-alice", Sandbox: "box"}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := stream.Recv(); err != nil || string(got.GetData()) != "box" {
		t.Fatalf("the stream does not reach the gateway: %v %v", got, err)
	}
	if c, _ := fx.attachments.state("dev-alice", "box"); !c {
		t.Error("the open stream is not counted")
	}
	if c, _ := fx.attachments.state("dev-alice", "other"); c {
		t.Error("the stream counts for another sandbox")
	}
	cancel()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, _ := fx.attachments.state("dev-alice", "box"); !c {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stream still counts after it ended")
		}
	}
}

func TestSandboxAuditTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	tail := &sandboxAuditTail{path: path}
	if got, err := tail.read(); err != nil || len(got) != 0 {
		t.Fatalf("no log yet: %v, %v", got, err)
	}
	row := func(minute int, id, path string) string {
		return fmt.Sprintf(`{"kind":"session_start","timestamp":"2026-01-02T03:%02d:00Z","principal":"sandbox:%s","metadata":{"http.method":"POST","http.path":%q}}`+"\n", minute, id, path)
	}
	write := func(flag int, s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(step string, want map[string]int) {
		t.Helper()
		got, err := tail.read()
		if err != nil {
			t.Fatal(err)
		}
		minutes := map[string]int{}
		for k, v := range got {
			minutes[k] = v.Minute()
		}
		if !maps.Equal(minutes, want) {
			t.Errorf("%s: got %v, want %v", step, minutes, want)
		}
	}
	write(os.O_APPEND, row(1, "a", "/v1/messages")+row(2, "a", "/api/claude_code/settings")+row(3, "b", "/api/claude_code/settings")+"not json\n")
	expect("a settings read is not a model request", map[string]int{"sandbox:a": 1})
	next := row(4, "b", "/v1/messages")
	write(os.O_APPEND, next[:20])
	expect("half a row", map[string]int{"sandbox:a": 1})
	write(os.O_APPEND, next[20:]+`{"timestamp":"2026-01-02T03:05:00Z","principal":"sandbox:c"}`+"\n")
	expect("the rest, and a row without a path", map[string]int{"sandbox:a": 1, "sandbox:b": 4, "sandbox:c": 5})
	write(os.O_TRUNC, row(6, "a", "/v1/messages"))
	expect("a rotated log", map[string]int{"sandbox:a": 6, "sandbox:b": 4, "sandbox:c": 5})
}

func TestSandboxRunsCommand(t *testing.T) {
	const head = "PID                 PPID                STAT                ELAPSED             COMMAND\n"
	const idle = head + `4634 4611 Ssl 165 /.openshell/runtime/openshell-sandbox --bootstrap /.openshell/x
4776 4634 Ss+ 165 /bin/sh -c d=/tmp/.hoop mkdir -p "$d" while [ ! -e "$d/ready
4787 4776 Sl+ 165 /usr/local/bin/claude --continue
`
	for name, tc := range map[string]struct {
		top     string
		want    bool
		wantErr bool
	}{
		"idle agent":                     {top: idle},
		"agent exited, wrapper waits":    {top: head + "10 1 Ssl 9 openshell-sandbox\n11 10 Ss+ 9 /bin/sh -c d=/tmp/.hoop while\n12 11 S+ 0 sleep 1\n"},
		"command of the agent":           {top: idle + "4900 4787 S+ 3 /bin/bash -c go test ./...\n", want: true},
		"left in the background":         {top: idle + "4900 4634 S 3 sleep 1500\n", want: true},
		"zombie":                         {top: idle + "4900 4787 Z+ 3 [git] <defunct>\n"},
		"agent without the wrapper":      {top: head + "10 1 Ssl 9 openshell-sandbox\n11 10 Ss+ 9 /usr/local/bin/claude\n"},
		"command, no wrapper":            {top: head + "10 1 Ssl 9 openshell-sandbox\n11 10 Ss+ 9 /usr/local/bin/claude\n12 11 S 1 sleep 5\n", want: true},
		"another format is not idle":     {top: "UID PID\nroot 1\n", wantErr: true},
		"no process list is not idle":    {top: "", wantErr: true},
		"unknown process tree, not idle": {top: head + "10 1 Ssl 9 a\n11 2 Ssl 9 b\n", wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := sandboxRunsCommand(tc.top)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// idleHost is a sandbox host with one developer and a fake clock.
type idleHost struct {
	now        time.Time
	after      time.Duration
	sandboxes  map[string]*openshell.Sandbox
	attached   map[string]bool
	requests   map[string]time.Time
	busy       map[string]bool
	readErr    error // from Requests
	commandErr error
	onWork     func()
	events     []string
	watch      *sandboxIdleWatch
}

func newIdleHost(names ...string) *idleHost {
	h := &idleHost{
		now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), after: time.Hour,
		sandboxes: map[string]*openshell.Sandbox{}, attached: map[string]bool{}, requests: map[string]time.Time{}, busy: map[string]bool{},
	}
	for _, n := range names {
		h.sandboxes["dev-a/"+n] = &openshell.Sandbox{ID: "id-" + n, Name: n, Workspace: "dev-a", Annotations: map[string]string{}, Status: types.SandboxStatus{Phase: types.SandboxReady}}
	}
	h.watch = &sandboxIdleWatch{
		After: func() (time.Duration, error) { return h.after, nil },
		List: func(context.Context) (map[string]*openshell.Sandbox, error) {
			return maps.Clone(h.sandboxes), nil
		},
		Attached: func(_, name string) (bool, time.Time) {
			if h.attached[name] {
				return true, h.now
			}
			return false, time.Time{}
		},
		Requests: func() (map[string]time.Time, error) { return h.requests, h.readErr },
		Command:  func(_ context.Context, id string) (bool, error) { return h.busy[id], h.commandErr },
		Work: func(context.Context, *openshell.Sandbox) string {
			if h.onWork != nil {
				h.onWork()
			}
			return "main abc1234 0 2"
		},
		Mark: func(_ context.Context, sb *openshell.Sandbox, stopped, work string) error {
			sb.Annotations[sandboxIdleStoppedAnnot], sb.Annotations[sandboxIdleWorkAnnot] = stopped, work
			h.events = append(h.events, "mark "+sb.Name+" "+stopped)
			return nil
		},
		Stop: func(_ context.Context, sb *openshell.Sandbox) error {
			sb.Status.Phase = types.SandboxStopped
			h.events = append(h.events, "stop "+sb.Name)
			return nil
		},
		Now: func() time.Time { return h.now },
	}
	return h
}

// run checks each minute for d and returns what happened.
func (h *idleHost) run(t *testing.T, d time.Duration) []string {
	t.Helper()
	h.events = nil
	for range int(d / time.Minute) {
		if err := h.watch.tick(t.Context()); err != nil && h.readErr == nil && h.commandErr == nil {
			t.Fatal(err)
		}
		h.now = h.now.Add(time.Minute)
	}
	return h.events
}

func TestSandboxIdleWatchStopsAnIdleSandbox(t *testing.T) {
	h := newIdleHost("box")
	if got := h.run(t, 60*time.Minute); got != nil {
		t.Fatalf("stopped too early: %v", got)
	}
	if got := h.run(t, 3*time.Hour); !slices.Equal(got, []string{"mark box 2026-01-02T04:00:00Z", "stop box"}) {
		t.Fatalf("events = %v", got)
	}
	sb := h.sandboxes["dev-a/box"]
	if at, ok := sandboxIdleStoppedAt(sb); !ok || !at.Equal(time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("idle since %s, %v", at, ok)
	}
	if got := readSandboxWork(t.Context(), nil, sb).Pending(); got != "branch main: 2 files not committed" {
		t.Errorf("pending work = %q", got)
	}

	// Started again: the mark goes, and the full idle time counts from here.
	sb.Status.Phase = types.SandboxReady
	if got := h.run(t, 60*time.Minute); !slices.Equal(got, []string{"mark box "}) {
		t.Fatalf("events after a restart = %v", got)
	}
	// Now its developer stops it: that is no idle stop.
	sb.Status.Phase = types.SandboxStopped
	if got := h.run(t, 3*time.Hour); got != nil {
		t.Fatalf("a stopped sandbox: %v", got)
	}
	if _, ok := sandboxIdleStoppedAt(sb); ok {
		t.Error("a stop by the developer shows as idle")
	}
}

func TestSandboxIdleWatchKeepsAWorkingSandbox(t *testing.T) {
	const long = 5 * time.Hour
	for name, set := range map[string]func(h *idleHost){
		"attached but silent":       func(h *idleHost) { h.attached["box"] = true },
		"running a command":         func(h *idleHost) { h.busy["id-box"] = true },
		"off":                       func(h *idleHost) { h.after = 0 },
		"starting":                  func(h *idleHost) { h.sandboxes["dev-a/box"].Status.Phase = types.SandboxProvisioning },
		"unreadable audit log":      func(h *idleHost) { h.readErr = errors.New("no") },
		"unreadable process list":   func(h *idleHost) { h.commandErr = errors.New("no") },
		"attached at the last sec.": func(h *idleHost) { h.onWork = func() { h.attached["box"] = true } },
	} {
		t.Run(name, func(t *testing.T) {
			h := newIdleHost("box")
			set(h)
			if got := h.run(t, long); got != nil {
				t.Errorf("events = %v", got)
			}
		})
	}

	// A detached agent that works makes model requests; the count starts at
	// the last one, and only for that sandbox.
	h := newIdleHost("box", "other")
	for range 6 {
		h.requests["sandbox:id-box"] = h.now
		for _, e := range h.run(t, 50*time.Minute) {
			if strings.HasSuffix(e, " box") {
				t.Fatalf("stopped a working agent: %v", e)
			}
		}
	}
	if h.sandboxes["dev-a/other"].Status.Phase != types.SandboxStopped {
		t.Error("the idle sandbox beside it keeps running")
	}
	if got := h.run(t, 11*time.Minute); len(got) != 2 {
		t.Errorf("not stopped an hour after the last request: %v", got)
	}
}

func TestMarkSandboxIdleSendsOnlyAnnotations(t *testing.T) {
	c := &idleConfig{}
	sb := &openshell.Sandbox{Name: "box", Workspace: "dev-a"}
	if err := markSandboxIdle(t.Context(), c, sb, "2026-01-02T04:00:00Z", "main abc 0 0"); err != nil {
		t.Fatal(err)
	}
	u := c.update
	if c.workspace != "dev-a" || u.Name != "box" || !u.DeleteSetting || u.SettingKey == "" || u.SettingValue != nil || u.Policy != nil || u.MergeOperations != nil || u.Global {
		t.Errorf("update = %+v", u)
	}
	if u.Annotations[sandboxIdleStoppedAnnot] != "2026-01-02T04:00:00Z" || u.Annotations[sandboxIdleWorkAnnot] != "main abc 0 0" {
		t.Errorf("annotations = %v", u.Annotations)
	}
}

type idleConfig struct {
	openshell.ConfigInterface
	workspace string
	update    *types.ConfigUpdate
}

func (c *idleConfig) Update(_ context.Context, workspace string, u *types.ConfigUpdate) (*types.ConfigUpdateResult, error) {
	c.workspace, c.update = workspace, u
	return &types.ConfigUpdateResult{}, nil
}

func TestFindMergedPullRequest(t *testing.T) {
	const merged = `{"number":7,"state":"closed","merged_at":"2026-01-03T00:00:00Z","head":{"ref":"feat","sha":"abc1234def"}}`
	const open = `{"number":9,"state":"open","merged_at":null,"head":{"ref":"feat","sha":"fff"}}`
	const closed = `{"number":8,"state":"closed","merged_at":null,"head":{"ref":"feat","sha":"eee"}}`
	const otherBranch = `{"number":6,"state":"closed","merged_at":"2026-01-03T00:00:00Z","head":{"ref":"feat2","sha":"ddd"}}`
	code, body, calls, query := 200, "", 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		query = r.URL.Path + "?" + r.URL.RawQuery
		if r.Header.Get("Authorization") != "" {
			t.Error("a token was sent")
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	old := sandboxGitHubAPI
	sandboxGitHubAPI = srv.URL
	defer func() { sandboxGitHubAPI = old }()
	home := t.TempDir()
	t.Setenv("HOME", home)
	forget := func() { _ = os.Remove(filepath.Join(home, ".hoop", "sandbox", "merged.json")) }

	for name, tc := range map[string]struct {
		code int
		body string
		want int
	}{
		"merged":                        {200, "[" + merged + "]", 7},
		"closed again after the merge":  {200, "[" + closed + "," + merged + "]", 7},
		"new pull request on the name":  {200, "[" + open + "," + merged + "]", 0},
		"closed without a merge":        {200, "[" + closed + "]", 0},
		"no pull request":               {200, "[]", 0},
		"GitHub ignored the filter":     {200, "[" + otherBranch + "]", 0},
		"private repository":            {404, `{"message":"Not Found"}`, 0},
		"rate limit":                    {403, `{"message":"rate limit"}`, 0},
		"an answer that is not a list":  {200, "<html>", 0},
		"a list next to an error state": {500, "[" + merged + "]", 0},
	} {
		forget()
		code, body = tc.code, tc.body
		pr := findMergedPullRequest(t.Context(), "o/r", "feat")
		if got := 0; pr != nil {
			got = pr.Number
			if got != tc.want {
				t.Errorf("%s: got #%d, want #%d", name, got, tc.want)
			}
		} else if tc.want != 0 {
			t.Errorf("%s: got nothing, want #%d", name, tc.want)
		}
	}
	if !strings.HasPrefix(query, "/repos/o/r/pulls?") || !strings.Contains(query, "head=o%3Afeat") || !strings.Contains(query, "state=all") {
		t.Errorf("query = %s", query)
	}
	calls = 0
	for _, bad := range [][2]string{{"o/r/../x", "feat"}, {"", "feat"}, {"o/r", ""}, {"o/r", "HEAD"}, {"o/r", "main"}} {
		if findMergedPullRequest(t.Context(), bad[0], bad[1]) != nil || calls != 0 {
			t.Errorf("%v was sent to GitHub", bad)
		}
	}

	// A list of the same sandboxes asks once; an answer of no use is not kept.
	for _, tc := range []struct {
		code, calls int
		body        string
	}{{200, 1, "[" + merged + "]"}, {200, 1, "[]"}, {403, 2, ""}} {
		forget()
		calls, code, body = 0, tc.code, tc.body
		first, second := findMergedPullRequest(t.Context(), "o/r", "feat"), findMergedPullRequest(t.Context(), "o/r", "feat")
		if calls != tc.calls || !reflect.DeepEqual(first, second) {
			t.Errorf("%d %s: %d calls, %v then %v", tc.code, tc.body, calls, first, second)
		}
	}
	cache := filepath.Join(home, ".hoop", "sandbox", "merged.json")
	for _, raw := range []string{"null", "{", `{"o/r feat":{"at":"2020-01-01T00:00:00Z","pr":null}}`, `{"o/r feat":{"at":"2999-01-01T00:00:00Z","pr":null}}`} {
		if err := os.WriteFile(cache, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		code, body = 200, "["+merged+"]"
		if findMergedPullRequest(t.Context(), "o/r", "feat") == nil {
			t.Errorf("the saved answer %s was used", raw)
		}
	}
	forget()

	// checkSandboxMerged
	code, body = 200, "["+merged+"]"
	box := func(created string, work string) (*openshell.Sandbox, sandboxWork) {
		at, _ := time.Parse(time.RFC3339, created)
		return &openshell.Sandbox{Name: "box", CreatedAt: at, Annotations: map[string]string{
			sandboxRepoAnnotation: "o/r", sandboxBranchAnnot: "feat", sandboxHeadAnnot: "0000",
		}}, parseSandboxWork(work)
	}
	for name, tc := range map[string]struct {
		created, work string
		want          string
	}{
		"all pushed, upstream branch deleted": {"2026-01-01T00:00:00Z", "feat abc1234 -1 0", `Branch feat in box is merged (pull request #7).
When you no longer need it:
  hoop sandbox delete box
`},
		"holds work": {"2026-01-01T00:00:00Z", "feat 9999999 1 2", `Branch feat in box is merged (pull request #7).
It still holds work that is not pushed: 1 commit not pushed, 2 files not committed.
When you no longer need it:
  hoop sandbox delete box
`},
		"stopped": {"2026-01-01T00:00:00Z", "", `Branch feat in box is merged (pull request #7).
Hoop cannot check it for work that is not pushed: start it to look first.
When you no longer need it:
  hoop sandbox delete box
`},
		"branch name used again":      {"2026-01-04T00:00:00Z", "feat 9999999 1 0", ""},
		"the agent changed branch":    {"2026-01-01T00:00:00Z", "next 9999999 1 0", ""},
		"sandbox of the merged state": {"2026-01-04T00:00:00Z", "feat abc1234 0 0", "Branch feat in box is merged (pull request #7).\nWhen you no longer need it:\n  hoop sandbox delete box\n"},
	} {
		sb, work := box(tc.created, tc.work)
		var out strings.Builder
		if m := checkSandboxMerged(t.Context(), sb, work); m != nil {
			m.write(&out, sb)
		}
		if out.String() != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, out.String(), tc.want)
		}
	}
}

func TestSandboxDeleteWarningForAStoppedSandbox(t *testing.T) {
	sb := &openshell.Sandbox{Name: "box", Labels: map[string]string{sandboxRepoKeyLabelKey: "k"}, Annotations: map[string]string{}}
	sb.Status.Phase = types.SandboxStopped
	if got := sandboxDeleteWarning(t.Context(), nil, sb); got != "Hoop cannot check sandbox box (Stopped) for work that is not pushed." {
		t.Errorf("stopped by its developer: %q", got)
	}
	sb.Annotations[sandboxIdleStoppedAnnot] = "2026-01-02T04:00:00Z"
	sb.Annotations[sandboxIdleWorkAnnot] = "main abc1234 0 3"
	if got := sandboxDeleteWarning(t.Context(), nil, sb); got != "Sandbox box holds work that is not pushed (branch main: 3 files not committed)." {
		t.Errorf("stopped for being idle: %q", got)
	}
	sb.Annotations[sandboxIdleWorkAnnot] = "main abc1234 0 0"
	if got := sandboxDeleteWarning(t.Context(), nil, sb); got != "" {
		t.Errorf("all pushed: %q", got)
	}
}

func TestParseSandboxGitStatusRefusesControlCharacters(t *testing.T) {
	if parseSandboxWork("main\x1b[2J abc1234 0 0").Known {
		t.Error("a sandbox can write to the developer's terminal")
	}
}

func TestSandboxLogoutClearsEachCredential(t *testing.T) {
	base := fake.NewClient()
	defer base.Close()
	preset := sandboxAgents["claude"].ProviderPresets[0]
	if removed, err := removeSandboxProviderCredentials(t.Context(), base.Providers(), "dev-a", preset); removed || err != nil {
		t.Fatalf("nothing stored: %v, %v", removed, err)
	}
	if _, err := base.Providers().Create(t.Context(), "dev-a", &types.Provider{Name: "hoop-claude", Type: "hoop-claude-code"}); err != nil {
		t.Fatal(err)
	}
	if removed, err := removeSandboxProviderCredentials(t.Context(), base.Providers(), "dev-a", preset); !removed || err != nil {
		t.Fatalf("%v, %v", removed, err)
	}
	p, err := base.Providers().Get(t.Context(), "dev-a", "hoop-claude")
	if err != nil {
		t.Fatal("sandboxes are attached to the provider, so it must stay: ", err)
	}
	// OpenShell deletes a credential that is updated to "".
	if want := map[string]string{"ANTHROPIC_API_KEY": "", "CLAUDE_CODE_OAUTH_TOKEN": ""}; !maps.Equal(p.Spec.Credentials, want) {
		t.Errorf("update = %v, want %v", p.Spec.Credentials, want)
	}
}

func TestSandboxFrontDoorLogoutIsPerDeveloper(t *testing.T) {
	fx := newFrontDoorFixture(t)
	bob := openshellv1.NewOpenShellClient(fx.dial("bob", 11))
	logout := func(ws string) error {
		p := sandboxTestCreate(ws).Provider
		p.Credentials = map[string]string{"ANTHROPIC_API_KEY": "", "CLAUDE_CODE_OAUTH_TOKEN": ""}
		_, err := bob.UpdateProvider(t.Context(), &openshellv1.UpdateProviderRequest{WorkspaceScope: sandboxTestScope(ws), Provider: p})
		return err
	}
	if err := logout("dev-bob"); err != nil {
		t.Fatal(err)
	}
	if err := logout("dev-alice"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("bob logs alice out: %v", err)
	}
	if got := fx.gateway.take(); got != "UpdateProvider as bob:credentials" {
		t.Errorf("calls = %s", got)
	}
}

func TestSavedSandboxHostKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ9m5dQyFLzYH0xkQH0m3yq1n9d8J2c1s0a7b6c5d4e3"
	if got := savedSandboxHostKey(path, "box"); got != "" {
		t.Errorf("no file: %q", got)
	}
	if err := upsertSandboxSSHFile(path, "box", "box "+key+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := savedSandboxHostKey(path, "box"); !strings.HasPrefix(got, "SHA256:") {
		t.Errorf("saved key: %q", got)
	}
	if got := savedSandboxHostKey(path, "bo"); got != "" {
		t.Errorf("another sandbox: %q", got)
	}
}

func TestSandboxLogoutArgs(t *testing.T) {
	c := newSandboxLogoutCmd()
	if err := c.Args(c, []string{"claude"}); err != nil {
		t.Error(err)
	}
	if err := c.Args(c, []string{"github"}); err == nil || !strings.Contains(err.Error(), "https://github.com/settings/tokens") {
		t.Errorf("github: %v, want where to revoke the token", err)
	}
	for _, args := range [][]string{nil, {"other"}, {"claude", "github"}} {
		if c.Args(c, args) == nil {
			t.Errorf("%q must be refused", args)
		}
	}
}

func TestApplySandboxHostInitFlagsIdleStop(t *testing.T) {
	saved := sandboxHostConfig{Image: "img", Addresses: []string{"vm.internal"}, IdleStop: "2h"}
	for arg, want := range map[string]string{"": "2h", "--idle-stop=off": "off", "--idle-stop=30m": "30m", "--idle-stop=": "", "--idle-stop=1m": "error"} {
		old := sandboxHostFlags
		t.Cleanup(func() { sandboxHostFlags = old })
		cmd, _, err := newSandboxHostCmd().Find([]string{"init"})
		if err != nil {
			t.Fatal(err)
		}
		if arg != "" {
			if err := cmd.ParseFlags([]string{arg}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := applySandboxHostInitFlags(cmd, saved)
		if want == "error" {
			if err == nil {
				t.Errorf("%s must be refused", arg)
			}
			continue
		}
		if err != nil || got.IdleStop != want {
			t.Errorf("%s: %q, %v, want %q", arg, got.IdleStop, err, want)
		}
	}
}
