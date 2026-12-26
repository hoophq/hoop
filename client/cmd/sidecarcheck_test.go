package cmd

import (
	"context"
	"encoding/json"
	"errors"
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
	if got := b.buf.String(); got != "abcab" {
		t.Errorf("kept %q", got)
	}
}

// fileRun is a sidecarFileRun a test moves: the plane's last answer changes
// while the dashboard runs.
type fileRun struct {
	plane  string
	answer atomic.Pointer[daemon.DiskAnswer]
}

func (f *fileRun) ControlPlane() (string, string, bool) { return f.plane, "test", f.plane != "" }

func (f *fileRun) DiskAnswer() (daemon.DiskAnswer, bool) {
	if a := f.answer.Load(); a != nil {
		return *a, true
	}
	return daemon.DiskAnswer{}, false
}

// noCheckProcess fails the test if a check starts its process.
func noCheckProcess(t *testing.T) {
	t.Helper()
	prev := sidecarCheckProcess
	sidecarCheckProcess = func(context.Context) (*exec.Cmd, error) {
		t.Error("a check started its process")
		return nil, errors.New("no process")
	}
	t.Cleanup(func() { sidecarCheckProcess = prev })
}

// The dashboard edits the file while the sidecar reads it: with no control
// plane, and under one while its last answer delegates the configuration to
// the file. The key follows that answer as it moves.
func TestTheEditorFollowsWhoRunsTheFile(t *testing.T) {
	noCheckProcess(t)
	if path, check, serves := sidecarEditTarget("", &fileRun{plane: "https://plane.example"}, nil); path != "" || check != nil || serves != nil {
		t.Errorf("with no config file the editor got %q", path)
	}
	path, check, serves := sidecarEditTarget("sidecar.yaml", &fileRun{}, nil)
	if path != "sidecar.yaml" || check == nil || serves == nil || !serves() {
		t.Errorf("standalone with a file: path %q, check set %v", path, check != nil)
	}

	run := &fileRun{plane: "https://plane.example"}
	path, check, serves = sidecarEditTarget("sidecar.yaml", run, nil)
	if path != "sidecar.yaml" || check == nil || serves == nil {
		t.Fatalf("under a plane with a file: path %q, check set %v", path, check != nil)
	}
	if serves() {
		t.Error("the editor is offered while the plane serves its own document")
	}
	run.answer.Store(&daemon.DiskAnswer{PlaneURL: run.plane})
	if !serves() {
		t.Error("the editor is not offered while the plane delegates to the file")
	}
	run.answer.Store(nil)
	if serves() {
		t.Error("the editor is still offered after the plane took the configuration")
	}
	// A save after a takeover: the file no longer runs, so nothing is written.
	if v := check(t.Context(), yamlDraft(editCheckConfig)); v.OK || v.Problem != planeOwnsConfigProblem {
		t.Errorf("a check after the takeover: %+v", v)
	}
}

// noRequestPlane is a control plane that fails the test on any request.
func noRequestPlane(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the check sent %s %s to the control plane", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A logged-in run keeps the plane in its environment, and a token run its
// token too. The check of a text is never a handshake: the plane would store
// the draft as the file that runs. It runs under the plane's answer, whose
// license is the one in force, and not the local sources.
func TestALoggedInCheckRunsUnderThePlanesAnswer(t *testing.T) {
	useCheckProcess(t)
	plane := noRequestPlane(t)
	t.Setenv(daemon.ControlPlaneURLEnv, plane)
	t.Setenv(daemon.SidecarTokenEnv, "hsc_x")
	// A managing plane is the only license source: a local one that does not
	// verify is not read.
	prevLicense := sidecarLicenseFlag
	sidecarLicenseFlag = `{"payload": "not a license"}`
	t.Cleanup(func() { sidecarLicenseFlag = prevLicense })

	run := &fileRun{plane: plane}
	run.answer.Store(&daemon.DiskAnswer{PlaneURL: plane, LicenseManaged: true})
	check := checkSidecarDraftUnder("sidecar.yaml", run, nil)

	v := check(t.Context(), yamlDraft(editCheckConfig))
	if !v.OK || !strings.HasPrefix(v.Summary, "1 listener · limits: ") {
		t.Fatalf("verdict = %+v", v)
	}
	// The free plan's caps: the plane serves no license.
	twoRules := editCheckConfig + "guardrails:\n  rules:\n" +
		"    - {name: a, type: deny_words_list, words: [drop]}\n" +
		"    - {name: b, type: deny_words_list, words: [truncate]}\n"
	if v := check(t.Context(), yamlDraft(twoRules)); v.OK {
		t.Errorf("two guardrail rules passed the free plan's check: %+v", v)
	}

	// The keys a restart reads stay as the boot read them.
	for _, u := range []string{"https://other.example", plane} {
		v = check(t.Context(), yamlDraft("control_plane_url: "+u+"\n"+editCheckConfig))
		if v.OK || !strings.Contains(v.Problem, `"control_plane_url" is not in the file this sidecar started with`) || v.Line != 1 {
			t.Errorf("control_plane_url %s added: %+v", u, v)
		}
	}
	v = check(t.Context(), yamlDraft("license: '{\"payload\": \"x\"}'\n"+editCheckConfig))
	if v.OK || !strings.Contains(v.Problem, "license") {
		t.Errorf("a license that does not verify: %+v", v)
	}
}

// demoHTTPConfig is the HTTP demo as the setup screen writes it: its listener
// holds a statement for a person to approve.
const demoHTTPConfig = `x-hoop-demo-api: 127.0.0.1:18081
listeners:
  - name: demo
    protocol: http
    listen: 127.0.0.1:18080
    upstream: 127.0.0.1:18081
    analyzer:
      trigger:
        any:
          - operations: [get]
            resources: [/users/export]
      high: require_approval
      medium: warn
      low: allow
analyzer:
  use_hoop_llm_provider: true
  timeout_sec: 8
  temperature: 0
`

// The free plan runs the demo logged in, and its holds are approved at the
// terminal: the check of its own file passes with the listeners the running
// sidecar files there, as the reload of the file does. Without them the
// plane would file the hold, and a hold the plane files needs a rule.
func TestALoggedInCheckFilesTheDemosHoldsHere(t *testing.T) {
	useCheckProcess(t)
	plane := noRequestPlane(t)
	run := &fileRun{plane: plane}
	run.answer.Store(&daemon.DiskAnswer{PlaneURL: plane, LicenseManaged: true})

	if v := checkSidecarDraftUnder("sidecar.yaml", run, []string{"demo"})(t.Context(), yamlDraft(demoHTTPConfig)); !v.OK {
		t.Errorf("the demo's own file: %+v", v)
	}
	v := checkSidecarDraftUnder("sidecar.yaml", run, nil)(t.Context(), yamlDraft(demoHTTPConfig))
	if v.OK || !strings.Contains(v.Problem, "approval_rule") {
		t.Errorf("a hold the plane files, with no rule: %+v", v)
	}
}

// limitCheckMemory gives the check about n bytes, through the limit the
// daemon sets from its container's.
func limitCheckMemory(t *testing.T, n int64) {
	t.Helper()
	prev := debug.SetMemoryLimit(processMemory() + n/3*4)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })
}
