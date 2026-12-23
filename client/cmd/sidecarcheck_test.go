package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/client/cmd/sidecartui"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// checkChildEnv makes this test binary the check's process.
const checkChildEnv = "HOOP_TEST_SIDECAR_CHECK"

func TestMain(m *testing.M) {
	if os.Getenv(checkChildEnv) != "" {
		if err := sidecarCheckCmd.RunE(sidecarCheckCmd, nil); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// useCheckProcess runs each check in this test binary, as the CLI runs it in
// its own.
func useCheckProcess(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(daemon.ControlPlaneURLEnv, "")
	t.Setenv("HOOP_LICENSE", "")
	prev := sidecarCheckProcess
	sidecarCheckProcess = func(ctx context.Context) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, exe)
		cmd.Env = append(os.Environ(), checkChildEnv+"=1")
		return cmd, nil
	}
	t.Cleanup(func() { sidecarCheckProcess = prev })
}

const editCheckConfig = `# notes stay
listeners:
  - name: api
    protocol: http
    listen: 127.0.0.1:0
    upstream: 127.0.0.1:1
`

func yamlDraft(text string) sidecartui.Draft {
	return sidecartui.Draft{Text: []byte(text), YAML: true}
}

// The config editor's check is the boot's: it passes what the boot passes,
// refuses a TLS file the host does not have, and writes the text nowhere.
func TestTheEditorCheckIsTheBootCheck(t *testing.T) {
	useCheckProcess(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	check := checkSidecarDraft(path)

	v := check(t.Context(), yamlDraft(editCheckConfig))
	if !v.OK || !v.Parsed || !strings.HasPrefix(v.Summary, "1 listener · limits: ") {
		t.Fatalf("verdict = %+v", v)
	}

	missing := filepath.Join(t.TempDir(), "absent.crt")
	v = check(t.Context(), yamlDraft(editCheckConfig+"    downstream_tls:\n      cert_file: "+missing+"\n      key_file: "+missing+"\n"))
	if v.OK || !strings.Contains(v.Problem, missing) || v.Line != 8 || !v.Parsed {
		t.Fatalf("a missing TLS file: %+v", v)
	}

	v = check(t.Context(), yamlDraft(editCheckConfig+"    upstream_tls:\n      ca_file: "+missing+"\n"))
	if v.OK || !strings.Contains(v.Problem, missing) || v.Line != 8 {
		t.Errorf("a missing CA of the upstream: %+v", v)
	}
	// The set-up page can save a file that runs in a container.
	elsewhere := filepath.Join(t.TempDir(), "sidecar.yaml")
	if err := os.WriteFile(elsewhere, []byte(editCheckConfig+"    upstream_tls:\n      ca_file: "+missing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSidecarConfig(elsewhere); err != nil {
		t.Errorf("the set-up page refuses a CA of another machine: %v", err)
	}
	v = check(t.Context(), yamlDraft(editCheckConfig+"audit:\n  file: "+t.TempDir()+"\n"))
	if v.OK || !strings.Contains(v.Problem, "open audit file") {
		t.Errorf("an audit file that is a folder: %+v", v)
	}
	port := regexp.MustCompile(`listen: \S+`).ReplaceAllString(editCheckConfig, "listen: 127.0.0.1:99999")
	v = check(t.Context(), yamlDraft(port))
	if v.OK || !strings.Contains(v.Problem, "invalid port") || v.Line != 5 {
		t.Errorf("a port that does not exist: %+v", v)
	}

	broken := strings.Replace(editCheckConfig, "protocol: http", "protocol http", 1)
	v = check(t.Context(), sidecartui.Draft{Text: []byte(broken), Good: []byte(editCheckConfig), YAML: true})
	if v.OK || v.Parsed || v.Line != 4 {
		t.Errorf("a YAML slip on line 4: %+v", v)
	}

	v = checkSidecarDraft("sidecar.json")(t.Context(), sidecartui.Draft{Text: []byte(`{"listeners": [}`)})
	if v.OK || v.Parsed || v.Line != 1 {
		t.Errorf("a JSON slip: %+v", v)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the check wrote the file it checks")
	}
	// The text can hold credentials, and a check can be killed at any time.
	_ = filepath.WalkDir(tmp, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			t.Errorf("the check wrote %s", p)
		}
		return nil
	})
}

// The config edit page's check is the dashboard editor's, in the same
// process of its own: the same verdicts on the same lines. require_review
// passes only where the sidecar has a reviewer to file with.
func TestThePageCheckIsTheEditorCheck(t *testing.T) {
	useCheckProcess(t)
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	check := func(text string, reviewer bool) daemon.EditVerdict {
		return checkSidecarPage(t.Context(), path, []byte(text), reviewer)
	}
	if v := check(editCheckConfig, false); !v.OK || !strings.HasPrefix(v.Summary, "1 listener · limits: ") {
		t.Fatalf("verdict = %+v", v)
	}
	junk := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(junk, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	port := regexp.MustCompile(`listen: \S+`).ReplaceAllString(editCheckConfig, "listen: 127.0.0.1:99999")
	for _, c := range []struct {
		name, text, want string
		line             int
	}{
		{"a port that does not exist", port, "invalid port", 5},
		{"a CA file with no certificate", editCheckConfig + "    upstream_tls:\n      ca_file: " + junk + "\n", "no usable certificate", 8},
		{"an audit folder that is not there", editCheckConfig + "audit:\n  file: /no/such/folder/audit.log\n", "audit file", 0},
	} {
		v := check(c.text, false)
		if v.OK || !strings.Contains(v.Problem, c.want) || (c.line != 0 && v.Line != c.line) {
			t.Errorf("%s: %+v, want %q on line %d", c.name, v, c.want, c.line)
		}
		if tui := checkSidecarDraft(path)(t.Context(), yamlDraft(c.text)); tui.Problem != v.Problem || tui.Line != v.Line {
			t.Errorf("%s: the dashboard says %q on line %d, the page %q on line %d", c.name, tui.Problem, tui.Line, v.Problem, v.Line)
		}
	}
	if v := checkSidecarPage(t.Context(), "sidecar.json", []byte(`{"listeners": [}`), false); v.OK || v.Line != 1 {
		t.Errorf("a JSON slip: %+v", v)
	}

	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	review := editCheckConfig + "    analyzer:\n      trigger: {operations: [delete]}\n      high: require_review\n" +
		"analyzer:\n  provider: openai\n  model: m\n  endpoint: http://127.0.0.1:1/v1\n  credentials_file: " + key + "\n"
	if v := check(review, true); !v.OK {
		t.Errorf("require_review beside a reviewer: %+v", v)
	}
	if v := check(review, false); v.OK || !strings.Contains(v.Problem, "require_review") {
		t.Errorf("require_review with no reviewer: %+v", v)
	}
}

// The page's check reads the draft in the check's process: the sidecar
// gets the rows of its host checks from there, and a text that takes
// gigabytes to parse stops the check, not the sidecar.
func TestThePageReadsTheDraftInTheCheckProcess(t *testing.T) {
	useCheckProcess(t)
	ca := filepath.Join(t.TempDir(), "absent.pem")
	text := editCheckConfig + "    upstream_tls:\n      ca_file: " + ca + "\n"
	v := checkSidecarPage(t.Context(), "sidecar.yaml", []byte(text), false)
	if v.Draft == nil || len(v.Draft.Upstreams) != 1 || v.Draft.Upstreams[0].Address != "127.0.0.1:1" ||
		len(v.Draft.TLS) != 1 || v.Draft.TLS[0].Path != ca {
		t.Fatalf("draft = %+v", v.Draft)
	}

	limitCheckMemory(t, 200<<20)
	before := processMemory()
	v = checkSidecarPage(t.Context(), "sidecar.yaml", []byte(hungryText), false)
	if v.OK || !strings.Contains(v.Problem, "this text takes more than") || v.Draft != nil {
		t.Errorf("verdict = %+v", v)
	}
	if grew := processMemory() - before; grew > 50<<20 {
		t.Errorf("this process grew by %d MiB", grew>>20)
	}
}

// A draft the page refuses is not checked: the check would hand a
// control_plane_url's plane the draft.
func TestAPageDraftThatNamesAPlaneReachesNoPlane(t *testing.T) {
	useCheckProcess(t)
	var hits atomic.Int32
	plane := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer plane.Close()
	for _, c := range []struct{ key, line string }{
		{"control_plane_url", "control_plane_url: " + plane.URL + "\n"},
		{"load_from_disk", "load_from_disk: true\n"},
	} {
		text := c.line + editCheckConfig
		v := checkSidecarPage(t.Context(), "sidecar.yaml", []byte(text), false)
		if v.OK || !strings.Contains(v.Problem, c.key) || v.Line != 1 || v.Draft == nil || v.Draft.Refusal == nil {
			t.Errorf("%s: %+v", c.key, v)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the plane got %d requests", n)
	}
}

// One check runs at a time: each may take the memory the sidecar leaves.
// A check that waits for its turn ends with its context.
func TestOneCheckRunsAtATime(t *testing.T) {
	useCheckProcess(t)
	sidecarCheckTurn <- struct{}{}
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	v := checkSidecarDraft("sidecar.yaml")(ctx, yamlDraft(editCheckConfig))
	<-sidecarCheckTurn
	if v.OK || v.Problem != "the check was stopped" {
		t.Errorf("a check while another runs: %+v", v)
	}
	if v := checkSidecarDraft("sidecar.yaml")(t.Context(), yamlDraft(editCheckConfig)); !v.OK {
		t.Errorf("the next check: %+v", v)
	}
}

// hungryText is a log pasted into the config: each line repeats the key of
// the others, and yaml.v3 keeps one error for each pair, gigabytes here.
var hungryText = strings.Repeat("INFO: 2026-12-22 request 1 GET /a/b/c 200 in 12ms\n", 10_000)

// The text a person pastes must not take the sidecar's memory: the check
// stops at its own limit and says so.
func TestAHungryTextStopsItsCheck(t *testing.T) {
	useCheckProcess(t)
	limitCheckMemory(t, 200<<20)
	before := processMemory()
	v := checkSidecarDraft("sidecar.yaml")(t.Context(), yamlDraft(hungryText))
	if v.OK || !strings.Contains(v.Problem, "this text takes more than") {
		t.Errorf("verdict = %+v", v)
	}
	if grew := processMemory() - before; grew > 50<<20 {
		t.Errorf("this process grew by %d MiB", grew>>20)
	}
}

// One number can ask for gigabytes too: the analyzer's cache is made at the
// size the text says.
func TestALargeCacheStopsItsCheck(t *testing.T) {
	useCheckProcess(t)
	limitCheckMemory(t, 200<<20)
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := editCheckConfig + "    analyzer:\n      trigger: {operations: [delete]}\n      high: block\n" +
		"analyzer:\n  provider: openai\n  model: m\n  endpoint: http://127.0.0.1:1/v1\n  credentials_file: " + key + "\n"
	check := checkSidecarDraft("sidecar.yaml")
	if v := check(t.Context(), yamlDraft(text+"  cache: {size: 4096, ttl_sec: 900}\n")); !v.OK {
		t.Fatalf("an ordinary cache: %+v", v)
	}
	if v := check(t.Context(), yamlDraft(text+"  cache: {size: 67108864, ttl_sec: 900}\n")); v.OK || !strings.Contains(v.Problem, "this text takes more than") {
		t.Errorf("verdict = %+v", v)
	}
}

// A check that never ends (here a certificate that is a named pipe) ends with
// its context, and so does its process.
func TestAStoppedCheckEndsItsProcess(t *testing.T) {
	useCheckProcess(t)
	var child *exec.Cmd
	start := sidecarCheckProcess
	sidecarCheckProcess = func(ctx context.Context) (*exec.Cmd, error) {
		cmd, err := start(ctx)
		child = cmd
		return cmd, err
	}
	pipe := filepath.Join(t.TempDir(), "tls.crt")
	if err := mkfifo(pipe); err != nil {
		t.Skip(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	begin := time.Now()
	v := checkSidecarDraft("sidecar.yaml")(ctx, yamlDraft(editCheckConfig+"    downstream_tls:\n      cert_file: "+pipe+"\n      key_file: "+pipe+"\n"))
	if took := time.Since(begin); took < 2*time.Second || took > 10*time.Second {
		t.Errorf("the check took %v", took)
	}
	if v.OK || !strings.Contains(v.Problem, "stopped") {
		t.Errorf("verdict = %+v", v)
	}
	if child.ProcessState == nil {
		t.Error("the check's process still runs")
	}
}

// A sidecar that is gone leaves no check behind: the check ends when its
// stdin does.
func TestACheckEndsWithItsSidecar(t *testing.T) {
	useCheckProcess(t)
	pipe := filepath.Join(t.TempDir(), "tls.crt")
	if err := mkfifo(pipe); err != nil {
		t.Skip(err)
	}
	text := editCheckConfig + "    downstream_tls:\n      cert_file: " + pipe + "\n      key_file: " + pipe + "\n"
	cmd, err := sidecarCheckProcess(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(in).Encode(sidecarCheckRequest{Draft: yamlDraft(text), Path: "sidecar.yaml", Memory: sidecarCheckMemory}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("the check ended with its sidecar there: %v", err)
	case <-time.After(time.Second):
	}
	_ = in.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Error("the check outlived its sidecar")
	}
}

// A check that cannot run or dies is a problem, never a pass.
func TestACheckWithNoVerdictIsAProblem(t *testing.T) {
	useCheckProcess(t)
	for name, tc := range map[string]struct {
		cmd  []string
		want string
	}{
		"no such program": {[]string{filepath.Join(t.TempDir(), "absent")}, "the check could not start"},
		"it dies":         {[]string{"sh", "-c", "echo 'fatal error: out of memory' >&2; exit 2"}, "the check ended before it answered: exit status 2 (fatal error: out of memory)"},
		"it says nothing": {[]string{"true"}, "the check "},
	} {
		sidecarCheckProcess = func(ctx context.Context) (*exec.Cmd, error) {
			return exec.CommandContext(ctx, tc.cmd[0], tc.cmd[1:]...), nil
		}
		if v := checkSidecarDraft("sidecar.yaml")(t.Context(), yamlDraft(editCheckConfig)); v.OK || !strings.Contains(v.Problem, tc.want) {
			t.Errorf("%s: %+v, want %q", name, v, tc.want)
		}
	}
}

func TestTheCheckFitsBesideTheSidecar(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name        string
		limit, used int64
		want        int64
	}{
		{"no limit", math.MaxInt64, 400 * mib, 1024 * mib},
		{"a 256Mi container", 230 * mib, 30 * mib, 150 * mib},
		{"a large container", 8192 * mib, 100 * mib, 1024 * mib},
		{"a 64Mi container", 58 * mib, 30 * mib, 21 * mib},
		{"no room", 230 * mib, 210 * mib, 0},
		{"over the limit", 230 * mib, 300 * mib, 0},
	} {
		got, err := sidecarCheckBudget(tc.limit, tc.used)
		if got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("%s: %d MiB, %v; want %d MiB", tc.name, got/mib, err, tc.want/mib)
		}
	}
}

func TestTheCheckIsThisProgram(t *testing.T) {
	cmd, err := sidecarCheckProcess(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cmd.Args, " "); got != "hoop start sidecar-check" {
		t.Errorf("ps shows %q", got)
	}
	found, _, err := rootCmd.Find(cmd.Args[1:])
	if err != nil || found != sidecarCheckCmd || !found.Hidden {
		t.Errorf("the arguments run %v, %v", found, err)
	}
	this, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a, erra := os.Stat(cmd.Path)
	b, errb := os.Stat(this)
	if erra != nil || errb != nil || !os.SameFile(a, b) {
		t.Errorf("the check runs %s, this is %s", cmd.Path, this)
	}
}

func TestCappedBufferTakesEveryByte(t *testing.T) {
	b := &cappedBuffer{max: 5}
	for range 3 {
		if n, err := io.WriteString(b, "abc"); n != 3 || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if got := b.buf.String(); got != "abcab" || !b.cut {
		t.Errorf("kept %q, cut %v", got, b.cut)
	}
	if b := (&cappedBuffer{max: 3}); func() bool { _, _ = io.WriteString(b, "abc"); return b.cut }() {
		t.Error("a buffer that kept every byte says it cut some")
	}
}

// The page's answer carries a row for each TLS file and upstream, more than
// 1 MiB for a few thousand listeners. An answer past the limit names why.
func TestALargePageAnswerIsRead(t *testing.T) {
	useCheckProcess(t)
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("listeners:\n")
	for i := range 2500 {
		fmt.Fprintf(&b, "  - name: lane-%d-with-a-long-name\n    protocol: http\n    listen: 127.0.0.1:%d\n    upstream: 127.0.0.1:1\n"+
			"    upstream_tls: {ca_file: %s/%s}\n", i, 20000+i, dir, strings.Repeat("x", 300)+".pem")
	}
	text := []byte(b.String())
	start := time.Now()
	v := checkSidecarPage(t.Context(), filepath.Join(dir, "sidecar.yaml"), text, false)
	if strings.Contains(v.Problem, "gave no answer") || v.Draft == nil || len(v.Draft.TLS) != 2500 || len(v.Draft.Upstreams) != 2500 {
		t.Fatalf("verdict = %.300s, draft rows %v (took %v)", v.Problem, v.Draft != nil, time.Since(start))
	}
	// The answer is over 1 MiB, the limit this check once had.
	prev := sidecarCheckAnswerMax
	sidecarCheckAnswerMax = 1 << 20
	t.Cleanup(func() { sidecarCheckAnswerMax = prev })
	v = checkSidecarPage(t.Context(), filepath.Join(dir, "sidecar.yaml"), text, false)
	if v.Draft != nil || !strings.Contains(v.Problem, "the check's answer is larger than 1 MiB") {
		t.Errorf("verdict = %.300s", v.Problem)
	}
}

// The dashboard edits the file only when no control plane runs the process:
// only then does the sidecar re-read its file on an edit.
func TestTheEditorIsOfferedOnlyWithoutAControlPlane(t *testing.T) {
	if path, check := sidecarEditTarget("https://plane.example", "sidecar.yaml"); path != "" || check != nil {
		t.Errorf("under a control plane the editor got %q", path)
	}
	if path, check := sidecarEditTarget("", ""); path != "" || check != nil {
		t.Errorf("with no config file the editor got %q", path)
	}
	if path, check := sidecarEditTarget("", "sidecar.yaml"); path != "sidecar.yaml" || check == nil {
		t.Errorf("standalone with a file: path %q, check set %v", path, check != nil)
	}
}

// limitCheckMemory gives the check about n bytes, through the limit the
// daemon sets from its container's.
func limitCheckMemory(t *testing.T, n int64) {
	t.Helper()
	prev := debug.SetMemoryLimit(processMemory() + n/3*4)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
}
