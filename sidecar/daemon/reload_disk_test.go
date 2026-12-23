package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
)

// diskAnswerFree is what a plane answers a sidecar whose config file is the
// source: the flag alone, with no license (the free tier).
const diskAnswerFree = `{"load_from_disk":true}`

// testDiskReloader builds a reloader the way a disk-mode Run does: a control
// plane is connected and its answer delegates the config to the file, which
// is what runs. The file's stat and document are seeded as the compare, as a
// standalone boot seeds them. It returns the file's path so a case edits it.
func testDiskReloader(t *testing.T, raw, answer string) (*reloader, string, *bytes.Buffer) {
	t.Helper()
	return buildDiskReloader(t, raw, answer, nil)
}

// buildDiskReloader is testDiskReloader; afterBoot, when set, runs between the
// boot's read of the file and the reloader's start.
func buildDiskReloader(t *testing.T, raw, answer string, afterBoot func(path string)) (*reloader, string, *bytes.Buffer) {
	t.Helper()
	path := writeConfig(t, raw)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	bootDoc, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	planeLicense, ok := delegatesToFile([]byte(answer))
	if !ok {
		t.Fatalf("test bug: %s does not delegate to the file", answer)
	}
	// Under a managing plane the license in force is the plane's, never the
	// file's key (resolveLicenseFor).
	if planeLicense != "" {
		if lerr := cfg.UseLicense(license.Ref{Value: planeLicense, Source: PlaneLicenseSource}); lerr != nil {
			t.Fatalf("UseLicense: %v", lerr)
		}
	}
	report, err := localReport(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The boot keeps the file's control_plane_url and license keys as it
	// read them (resolveConfigSource).
	cfg.cp = &controlPlane{url: "http://plane", cred: tokenCredential("hsc_x"), lastRaw: []byte(answer),
		diskMode: true, fileReport: report, license: planeLicense, licenseManaged: true,
		fileURL: cfg.ControlPlaneURL, fileLicense: cfg.License, fileDoc: bootDoc}
	cfg.configPath = path
	cfg.load = LoadConfig

	lanes, err := buildLanes(cfg, nil, nil)
	if err != nil {
		t.Fatalf("buildLanes: %v", err)
	}
	servers := map[string]ruleSwapper{}
	for _, ln := range lanes {
		srv, serr := buildServer(ln, cfg.Audit, nil, nil, nil, slog.Default())
		if serr != nil {
			t.Fatalf("buildServer: %v", serr)
		}
		servers[ln.name] = relayRules{srv}
	}
	view := &atomic.Pointer[laneState]{}
	view.Store(&laneState{lanes: lanes})
	if afterBoot != nil {
		afterBoot(path)
	}
	rl, err := newReloader(cfg, lanes, servers, nil, nil, view,
		newLicenseState(cfg.lic, cfg.dependsOnLicense()))
	if err != nil {
		t.Fatalf("newReloader: %v", err)
	}
	if !rl.planeOwned || !rl.diskMode || rl.diskAnswer == nil {
		t.Fatalf("not a disk-mode reloader: planeOwned %v diskMode %v answer %q",
			rl.planeOwned, rl.diskMode, rl.diskAnswer)
	}
	var buf bytes.Buffer
	return rl, path, &buf
}

// withFile gives a plane-owned test reloader a config file, as a run with
// --config whose plane serves its own document has one.
func withFile(t *testing.T, rl *reloader, raw string) string {
	t.Helper()
	path := writeConfig(t, raw)
	rl.configPath, rl.load = path, LoadConfig
	return path
}

func logTo(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

// The free plan's default run logs in with --config, and the
// plane answers load_from_disk. A rule edited in the file reaches the lane on
// the next tick, with no restart, and the next check-in reports the file
// that now runs.
func TestADiskModeRuleEditAppliesOnTheNextTick(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1; log:\n%s", rl.gen, buf)
	}
	if !strings.Contains(buf.String(), "configuration applied") {
		t.Errorf("no applied log line:\n%s", buf)
	}
	if !rl.diskMode {
		t.Error("the edit moved the process out of disk mode")
	}
	if rl.lastOutcome != reloadApplied || !bytes.Equal(rl.lastHandled, []byte(diskAnswerFree)) {
		t.Errorf("the outcome was not recorded against the plane's answer: %v, %q", rl.lastOutcome, rl.lastHandled)
	}

	reports := heartbeatReports(t, rl, diskAnswerFree)
	if len(reports) == 0 {
		t.Fatal("no heartbeat ran")
	}
	if !strings.Contains(string(reports[0]), "truncate") {
		t.Errorf("the check-in reports the old file: %s", reports[0])
	}
}

// The file's own license key is not a source under a managing plane.
// A re-read stamps the plane's license, so an edit that keeps a garbage key
// in the file applies, and the license in force stays the plane's.
func TestADiskModeEditRunsUnderThePlanesLicense(t *testing.T) {
	doc := licensetest.Document(t, licensetest.Enterprise())
	answer, err := json.Marshal(map[string]any{"load_from_disk": true, "license": doc})
	if err != nil {
		t.Fatal(err)
	}
	withKey := withLicense(t, reloadBase, "not a license")
	rl, path, buf := testDiskReloader(t, withKey, string(answer))

	editFile(t, path, editJSON(t, withKey, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1; log:\n%s", rl.gen, buf)
	}
	cur := rl.lic.get()
	if cur.State() != license.StateValid || cur.Source != PlaneLicenseSource {
		t.Errorf("license = %q from %q, want valid from the control plane", cur.State(), cur.Source)
	}
	if strings.Contains(buf.String(), "license this build refuses") {
		t.Errorf("the file's key was read as a license:\n%s", buf)
	}
}

// A tick that finds the file untouched does nothing, and so does a
// touch that moves the mtime without changing the document.
func TestADiskModeUntouchedFileTicksSilently(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	pollWith(rl, buf)
	editFile(t, path, reloadBase)
	pollWith(rl, buf)
	if rl.gen != 0 {
		t.Fatalf("generation = %d, want 0", rl.gen)
	}
	if buf.Len() != 0 {
		t.Errorf("an untouched file logged:\n%s", buf)
	}
}

// A file caught mid-write, or left broken, keeps the running rules,
// warns once, and is read again on the next tick without another edit.
func TestADiskModeBrokenFileKeepsTheRulesAndIsRetried(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	editFile(t, path, `{"listeners": [`)
	pollWith(rl, buf)
	if rl.gen != 0 || !rl.filePending {
		t.Fatalf("gen %d pending %v; want 0 and a pending retry; log:\n%s", rl.gen, rl.filePending, buf)
	}
	pollWith(rl, buf)
	if n := strings.Count(buf.String(), "does not load"); n != 1 {
		t.Errorf("the broken file was reported %d times, want once:\n%s", n, buf)
	}

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != 1 || rl.filePending {
		t.Fatalf("gen %d pending %v after the fix; want 1 and no retry; log:\n%s", rl.gen, rl.filePending, buf)
	}
}

// An edit beyond the rules keeps the restart path, and the outcome is
// recorded against the plane's answer, so the next heartbeat reports it
// rather than convergence.
func TestADiskModeTopologyEditIsReportedOnTheNextHeartbeat(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	editFile(t, path, editJSON(t, reloadBase, `"upstream": "h:5432"`, `"upstream": "other:5432"`))
	pollWith(rl, buf)
	if rl.gen != 0 || !strings.Contains(buf.String(), "restart to apply it") {
		t.Fatalf("gen %d; want 0 and a restart line; log:\n%s", rl.gen, buf)
	}
	if got := handleWith(rl, buf, diskAnswerFree); got != reloadRestart {
		t.Errorf("the next heartbeat reports %v, want restart", got)
	}
	if !strings.Contains(rl.lastReason, "beyond its rules") {
		t.Errorf("reason = %q", rl.lastReason)
	}
}

// A file edit that runs is reported at once, not on the next heartbeat. When
// an admin moves the configuration to the control plane, the plane copies the
// last report, so a late report drops a rule this process already runs.
func TestAFileEditThatRunsIsReportedAtOnce(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	var mu sync.Mutex
	var reports []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req handshakeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		reports = append(reports, string(req.LocalConfiguration))
		mu.Unlock()
		_, _ = w.Write([]byte(diskAnswerFree))
	}))
	defer srv.Close()
	// The interval is far beyond the test: every check-in it sees was asked.
	cp := &controlPlane{url: srv.URL, cred: tokenCredential("hsc_x"), every: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); cp.heartbeat(ctx, slog.New(slog.DiscardHandler), rl) }()
	defer func() { cancel(); <-done }()
	count := func() (int, string) {
		mu.Lock()
		defer mu.Unlock()
		if len(reports) == 0 {
			return 0, ""
		}
		return len(reports), reports[len(reports)-1]
	}

	// The watcher holds mu around a tick, as here.
	tick := func() {
		rl.mu.Lock()
		defer rl.mu.Unlock()
		pollWith(rl, buf)
	}
	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	tick()
	if gen := rl.view.Load().gen; gen != 1 {
		t.Fatalf("generation = %d, want 1", gen)
	}
	deadline := time.Now().Add(5 * time.Second)
	for n, _ := count(); n == 0 && time.Now().Before(deadline); n, _ = count() {
		time.Sleep(5 * time.Millisecond)
	}
	n, last := count()
	if n != 1 || !strings.Contains(last, "truncate") {
		t.Fatalf("check-ins after the edit = %d, last report %s; want one with the new rule", n, last)
	}

	// A tick that finds the file untouched asks for nothing.
	tick()
	time.Sleep(50 * time.Millisecond)
	if n, _ := count(); n != 1 {
		t.Errorf("check-ins = %d after an untouched tick, want 1", n)
	}
}

// SIGHUP re-reads the file at once, even when its bytes did not move.
func TestSIGHUPRereadsTheFileInDiskMode(t *testing.T) {
	rl, _, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	rl.hangup(logTo(buf))
	if !strings.Contains(buf.String(), "SIGHUP received; re-reading the config file") {
		t.Fatalf("SIGHUP was not taken as a re-read:\n%s", buf)
	}
	if rl.gen != 1 {
		t.Errorf("generation = %d, want 1: a forced re-read runs the document", rl.gen)
	}
}

// The ticker exists under a plane too: watchFile reads the file on its own
// schedule in disk mode, with no heartbeat and no signal.
func TestADiskModeWatcherTicks(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	rl.fileEvery = 5 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		rl.watchFile(ctx, logTo(buf))
	}()
	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	deadline := time.After(5 * time.Second)
	for rl.view.Load().gen == 0 {
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("the watcher did not apply the edit; log:\n%s", buf)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done
}

// A plane that serves its own document owns the config. Its file is
// not read on a tick, and SIGHUP says so and does nothing.
func TestAPlaneOwnedProcessIgnoresItsFile(t *testing.T) {
	rl, buf := testReloader(t, reloadBase)
	path := withFile(t, rl, reloadBase)

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	rl.hangup(logTo(buf))
	if rl.gen != 0 {
		t.Fatalf("generation = %d, want 0; log:\n%s", rl.gen, buf)
	}
	if !strings.Contains(buf.String(), "SIGHUP ignored: the control plane owns the configuration") {
		t.Errorf("SIGHUP was not refused by name:\n%s", buf)
	}
}

// The watch follows the plane's word: a handover to the file mid-run starts
// it, and a takeover by the plane stops it.
func TestTheFileWatchFollowsHandoverAndTakeover(t *testing.T) {
	rl, buf := testReloader(t, reloadBase)
	path := withFile(t, rl, reloadBase)

	if got := handleWith(rl, buf, diskAnswerFree); got != reloadApplied || !rl.diskMode {
		t.Fatalf("handover = %v, disk mode %v; want applied and disk mode; log:\n%s", got, rl.diskMode, buf)
	}
	gen := rl.gen
	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != gen+1 {
		t.Fatalf("after the handover the file edit did not apply: generation %d, want %d; log:\n%s", rl.gen, gen+1, buf)
	}

	takeover := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	if got := handleWith(rl, buf, takeover); got != reloadApplied || rl.diskMode {
		t.Fatalf("takeover = %v, disk mode %v; want applied and plane-owned; log:\n%s", got, rl.diskMode, buf)
	}
	gen = rl.gen
	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["alter"]`))
	pollWith(rl, buf)
	if rl.gen != gen {
		t.Errorf("after the takeover a file edit applied: generation %d, want %d; log:\n%s", rl.gen, gen, buf)
	}
}

// A handover whose first read of the file failed keeps watching: the plane
// says the file is the source, so the fixed file applies on the next tick
// and the process moves to disk mode then, with no restart.
func TestAFixedFileCompletesAFailedHandover(t *testing.T) {
	rl, buf := testReloader(t, reloadBase)
	path := withFile(t, rl, `{"listeners": [`)

	if got := handleWith(rl, buf, diskAnswerFree); got != reloadRestart || rl.diskMode {
		t.Fatalf("handover over a broken file = %v, disk mode %v; want restart and plane-owned", got, rl.diskMode)
	}
	if !strings.Contains(buf.String(), "the next read of the file applies it") {
		t.Errorf("the refusal does not say the fix applies with no restart:\n%s", buf)
	}

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if !rl.diskMode || rl.lastOutcome != reloadApplied {
		t.Fatalf("the fixed file did not complete the handover: disk mode %v, outcome %v; log:\n%s",
			rl.diskMode, rl.lastOutcome, buf)
	}
	// The plane holds the restart it heard, so the next check-in says the
	// fix applied, and the one after reports the steady state.
	if got := handleWith(rl, buf, diskAnswerFree); got != reloadApplied {
		t.Errorf("the next heartbeat = %v, want applied", got)
	}
	if got := handleWith(rl, buf, diskAnswerFree); got != reloadUnchanged {
		t.Errorf("the heartbeat after = %v, want unchanged", got)
	}
}

// withRuntime gives a test reloader a laneRuntime, so a document that adds or
// removes a listener has sockets to open and close.
func withRuntime(t *testing.T, rl *reloader) *laneRuntime {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	rt := &laneRuntime{cfg: rl.running, log: slog.New(slog.DiscardHandler), set: &laneSet{}, tokens: &tokenWatch{},
		ctx: ctx, wg: &wg, fail: func(err error) { panic("listener failed: " + err.Error()) }}
	t.Cleanup(func() { cancel(); rt.set.closeAll(rt.log); wg.Wait() })
	rl.rt = rt
	return rt
}

// A listener added to the file starts in place, and one removed stops,
// as in a standalone process.
func TestADiskModeFileEditAddsAndRemovesAListener(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	rt := withRuntime(t, rl)

	editFile(t, path, editJSON(t, reloadBase, `"listeners": [{`, `"listeners": [`+secondListener(t)+`{`))
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1; log:\n%s", rl.gen, buf)
	}
	c, err := net.Dial("tcp", laneAddr(t, rt, "second"))
	if err != nil {
		t.Fatalf("the added listener does not accept: %v", err)
	}
	c.Close()
	secondAddr := laneAddr(t, rt, "second")

	editFile(t, path, reloadBase)
	pollWith(rl, buf)
	if rl.gen != 2 {
		t.Fatalf("generation = %d, want 2; log:\n%s", rl.gen, buf)
	}
	if !strings.Contains(buf.String(), `msg="listener stopped" listener=second`) {
		t.Errorf("no stopped line:\n%s", buf)
	}
	if c, err := net.DialTimeout("tcp", secondAddr, time.Second); err == nil {
		c.Close()
		t.Error("the removed listener still accepts")
	}
}

// A listener that could not start is retried on each tick, and said
// once, as in a standalone process: the port is a fact about the host, not a
// new document.
func TestADiskModeListenerThatCouldNotStartIsSaidOnce(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	rt := withRuntime(t, rl)

	editFile(t, path, editJSON(t, reloadBase, `"listeners": [{`,
		fmt.Sprintf(`"listeners": [{"name": "second", "protocol": "postgres", "listen": %q, "upstream": "h2:5432"}, {`, held.Addr().String())))
	for range 3 {
		pollWith(rl, buf)
	}
	if rl.gen != 0 || rl.lastOutcome != reloadRefused {
		t.Fatalf("generation = %d, outcome = %v; want the document refused; log:\n%s", rl.gen, rl.lastOutcome, buf)
	}
	if n := strings.Count(buf.String(), "could not start"); n != 1 {
		t.Errorf("the held port was reported %d times, want once:\n%s", n, buf)
	}
	held.Close()
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1 on the tick after the port is free; log:\n%s", rl.gen, buf)
	}
	if names := laneNames(rt); len(names) != 1 || names[0] != "second" {
		t.Errorf("running lanes = %v, want [second]", names)
	}
}

// A file left broken and then put back to the document that runs is
// not an edit. Nothing runs and nothing but the one warning is logged, as in
// a standalone process.
func TestADiskModeBrokenFilePutBackRunsNothing(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)

	editFile(t, path, `{"listeners": [`)
	pollWith(rl, buf)
	editFile(t, path, reloadBase)
	pollWith(rl, buf)
	if rl.gen != 0 || rl.filePending {
		t.Fatalf("generation = %d, pending %v; want 0 and no retry; log:\n%s", rl.gen, rl.filePending, buf)
	}
	if strings.Contains(buf.String(), "configuration applied") {
		t.Errorf("the document that runs was applied again:\n%s", buf)
	}
}

// The file watcher and the heartbeat are two goroutines in a disk-mode
// process, and both now write the reloader. Under -race this fails on any
// field the heartbeat reads outside mu (runningFile, lastReason, diskMode).
func TestTheDiskModeWatcherAndHeartbeatShareNoUnlockedState(t *testing.T) {
	rl, path, _ := testDiskReloader(t, reloadBase, diskAnswerFree)
	rl.fileEvery = time.Millisecond

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(diskAnswerFree))
	}))
	defer srv.Close()
	cp := &controlPlane{url: srv.URL, cred: tokenCredential("hsc_x"), every: time.Millisecond}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	quiet := slog.New(slog.DiscardHandler)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); rl.watchFile(ctx, quiet) }()
	go func() { defer wg.Done(); cp.heartbeat(ctx, quiet, rl) }()

	// Rule edits move runningFile; a topology edit sets lastReason.
	words := []string{"truncate", "alter", "grant"}
	for i := 0; ctx.Err() == nil; i++ {
		body := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["`+words[i%len(words)]+`"]`)
		if i%3 == 2 {
			body = editJSON(t, body, `"upstream": "h:5432"`, `"upstream": "other:5432"`)
		}
		editFile(t, path, body)
		time.Sleep(3 * time.Millisecond)
	}
	wg.Wait()
	if rl.view.Load().gen == 0 {
		t.Error("no edit applied while the heartbeat ran")
	}
}

// The plane's URL and license are fixed for the life of the process, but a
// restart reads the file's control_plane_url and license keys (the hoop CLI
// picks its plane and its plan from them). An edit to either one is
// restart-bound: it is said once, reported, and never reads as applied. Put
// back, the next rule edit applies.
func TestADiskModeEditToAKeyOnlyAStartReadsIsRestartBound(t *testing.T) {
	withURL := editJSON(t, reloadBase, `"log_level": "info"`, `"log_level": "info", "control_plane_url": "http://plane-a"`)
	cases := []struct {
		name, base, edit, key string
	}{
		{"control_plane_url changed", withURL, editJSON(t, withURL, `http://plane-a`, `http://plane-b`), "control_plane_url"},
		{"control_plane_url added", reloadBase, withURL, "control_plane_url"},
		{"control_plane_url removed", withURL, reloadBase, "control_plane_url"},
		{"license added", reloadBase, withLicense(t, reloadBase, "not a license"), "license"},
		{"license changed", withLicense(t, reloadBase, "one"), withLicense(t, reloadBase, "two"), "license"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rl, path, buf := testDiskReloader(t, tc.base, diskAnswerFree)

			editFile(t, path, tc.edit)
			pollWith(rl, buf)
			if rl.gen != 0 || rl.lastOutcome != reloadRestart {
				t.Fatalf("generation = %d, outcome = %v; want 0 and restart; log:\n%s", rl.gen, rl.lastOutcome, buf)
			}
			want := fmt.Sprintf("the config file changed %q, which this process reads only when it starts; "+
				"restart to apply it", tc.key)
			if rl.lastReason != want {
				t.Errorf("reason = %q, want %q", rl.lastReason, want)
			}
			if out, reason := rl.heartbeatAnswer(logTo(buf), []byte(diskAnswerFree), true); out != reloadRestart || reason != want {
				t.Errorf("check-in = %v (%q), want restart with the reason", out, reason)
			}
			said := buf.String()
			editFile(t, path, tc.edit)
			pollWith(rl, buf)
			if buf.String() != said {
				t.Errorf("a tick over the same file said it again:\n%s", buf)
			}

			editFile(t, path, editJSON(t, tc.base, `"words": ["drop table"]`, `"words": ["truncate"]`))
			pollWith(rl, buf)
			if rl.gen != 1 {
				t.Fatalf("generation = %d, want 1 once the key is put back; log:\n%s", rl.gen, buf)
			}
		})
	}
}

// A pending edit to the file's license key holds nothing back. The plane's
// license rotation and a rule edit still apply; the outcome stays restart,
// because the next start reads the key.
func TestAPendingKeyEditLetsThePlaneLicenseAndRulesApply(t *testing.T) {
	doc := licensetest.Document(t, licensetest.Enterprise())
	rotated, err := json.Marshal(map[string]any{"load_from_disk": true, "license": doc})
	if err != nil {
		t.Fatal(err)
	}
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	log := logTo(buf)
	withKey := withLicense(t, reloadBase, "not a license")

	editFile(t, path, withKey)
	pollWith(rl, buf)
	if rl.gen != 0 || rl.lastOutcome != reloadRestart {
		t.Fatalf("key edit: generation %d, outcome %v; want 0 and restart; log:\n%s", rl.gen, rl.lastOutcome, buf)
	}

	out, reason := rl.heartbeatAnswer(log, rotated, true)
	if out != reloadRestart || !strings.Contains(reason, `"license"`) {
		t.Errorf("rotation with the key edit pending = %v (%q), want restart for the key", out, reason)
	}
	if cur := rl.lic.get(); cur.State() != license.StateValid || cur.Source != PlaneLicenseSource {
		t.Fatalf("license = %q from %q, want the rotated one from the control plane; log:\n%s",
			cur.State(), cur.Source, buf)
	}

	gen := rl.gen
	editFile(t, path, editJSON(t, withKey, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != gen+1 || rl.lastOutcome != reloadRestart {
		t.Errorf("rule edit with the key edit pending: generation %d, outcome %v; want %d and restart",
			rl.gen, rl.lastOutcome, gen+1)
	}
	if cur := rl.lic.get(); cur.State() != license.StateValid {
		t.Errorf("the rule edit dropped the plane's license: %q", cur.State())
	}
}

// A key edit that waits for a restart does not stop a later handover: after
// the plane takes the config and hands it back, the file runs again.
func TestAPendingKeyEditDoesNotStopAHandover(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	editFile(t, path, withLicense(t, reloadBase, "not a license"))
	pollWith(rl, buf)

	takeover := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	if got := handleWith(rl, buf, takeover); got != reloadApplied || rl.diskMode {
		t.Fatalf("takeover = %v, disk mode %v; want applied and plane-owned; log:\n%s", got, rl.diskMode, buf)
	}
	gen := rl.gen
	if got := handleWith(rl, buf, diskAnswerFree); got != reloadRestart {
		t.Errorf("handover with the key edit pending = %v, want restart for the key", got)
	}
	if !rl.diskMode || rl.gen != gen+1 {
		t.Errorf("the file did not take over again: disk mode %v, generation %d, want %d; log:\n%s",
			rl.diskMode, rl.gen, gen+1, buf)
	}
}

// An edit made while the process boots, after the boot read the file and
// before the watch starts, is read on the first tick.
func TestAnEditDuringTheBootIsReadOnTheFirstTick(t *testing.T) {
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	rl, _, buf := buildDiskReloader(t, reloadBase, diskAnswerFree, func(path string) {
		editFile(t, path, edited)
	})
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1: the edit made during the boot was not read; log:\n%s", rl.gen, buf)
	}
}

// A file removed and put back with an edit, but with its old size and mtime,
// is read again.
func TestARestoredFileIsReadAgain(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	pollWith(rl, buf)

	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["drop tabl!"]`)
	if int64(len(edited)) != st.Size() {
		t.Fatalf("test bug: the edit changes the size (%d, want %d)", len(edited), st.Size())
	}
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1: the restored file was not read; log:\n%s", rl.gen, buf)
	}
}

// The boot keeps the file's control_plane_url and license keys as it read
// them, before the plane's URL replaces the first: they are what a restart
// reads, so the reloader compares each read of the file against them. Here
// the environment outranks the file's URL, which a logged-in CLI run does.
func TestTheBootKeepsTheFileKeysARestartReads(t *testing.T) {
	for _, answer := range []string{`{"load_from_disk":true}`, planeConfigWith(t, "")} {
		srv, _ := planeServer(t, http.StatusOK, answer)
		t.Setenv(ControlPlaneURLEnv, srv.URL)
		t.Setenv(SidecarTokenEnv, "hsc_x")

		local, err := LoadConfigBytes([]byte(minimalConfig +
			`,"control_plane_url":"https://file-plane.example","license":"FILE"}`))
		if err != nil {
			t.Fatalf("LoadConfigBytes: %v", err)
		}
		cfg, err := resolveConfigSource(context.Background(), local, "", "", true, nil, nil)
		if err != nil {
			t.Fatalf("resolveConfigSource(%s): %v", answer, err)
		}
		if cfg.ControlPlaneURL != srv.URL {
			t.Errorf("%s: control plane URL = %q, want the environment's", answer, cfg.ControlPlaneURL)
		}
		if cfg.cp.fileURL != "https://file-plane.example" || cfg.cp.fileLicense != "FILE" {
			t.Errorf("%s: kept keys = %q, %q; want the file's", answer, cfg.cp.fileURL, cfg.cp.fileLicense)
		}
		if cfg.cp.diskMode && !bytes.Contains(cfg.cp.fileDoc, []byte("https://file-plane.example")) {
			t.Errorf("%s: the boot's file document is not the file as read: %s", answer, cfg.cp.fileDoc)
		}
	}
}

// The plane holds a refused or restart outcome through a check-in that
// reports unchanged. The heartbeat after a tick that applies a later edit
// records applied, so the plane learns the fix landed (on the check-in after
// that one, as for every outcome), and the heartbeat after records unchanged.
func TestAFileEditAppliedByATickIsReportedAsApplied(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	log := logTo(buf)

	editFile(t, path, editJSON(t, reloadBase, `"upstream": "h:5432"`, `"upstream": "other:5432"`))
	pollWith(rl, buf)
	if out, _ := rl.heartbeatAnswer(log, []byte(diskAnswerFree), true); out != reloadRestart {
		t.Fatalf("check-in after the topology edit = %v, want restart", out)
	}

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1; log:\n%s", rl.gen, buf)
	}
	if out, reason := rl.heartbeatAnswer(log, []byte(diskAnswerFree), true); out != reloadApplied || reason != "" {
		t.Errorf("check-in after the fix = %v (%q), want applied with no reason", out, reason)
	}
	if out, _ := rl.heartbeatAnswer(log, []byte(diskAnswerFree), true); out != reloadUnchanged {
		t.Errorf("the next check-in = %v, want unchanged", out)
	}
}

// A tick reads the file once. A second read could catch a write the
// first one missed and answer for a file the tick did not compare.
func TestADiskModeTickReadsTheFileOnce(t *testing.T) {
	rl, path, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	reads := 0
	rl.load = func(p string) (*Config, error) {
		reads++
		return LoadConfig(p)
	}

	editFile(t, path, editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`))
	pollWith(rl, buf)
	if rl.gen != 1 {
		t.Fatalf("generation = %d, want 1; log:\n%s", rl.gen, buf)
	}
	if reads != 1 {
		t.Errorf("the tick read the file %d times, want once", reads)
	}
}
