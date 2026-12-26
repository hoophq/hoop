package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/hoophq/hoop/client/cmd/sidecartui"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// The config editor checks a text that is still being typed, and the check
// builds what a boot builds from it. That can take any amount of memory (a
// pasted log, a large analyzer cache), never return (a certificate that is a
// named pipe) or replace state the live listeners read (a codec plug-in's
// analyzer). The process that serves traffic must not run it, so this binary
// runs again as `hoop start sidecar-check` for each check. The parent writes
// one request to its stdin and reads one sidecartui.Verdict from its stdout.

const (
	// sidecarCheckTimeout is for a check nobody stops. A codec plug-in or a
	// descriptor set behind a URL has two minutes to download.
	sidecarCheckTimeout = 3 * time.Minute
	// sidecarCheckMemory is the most memory a check may take where the
	// sidecar has no memory limit.
	sidecarCheckMemory = 1 << 30
	// sidecarCheckMemoryFloor is the least the check of a small config takes.
	sidecarCheckMemoryFloor = 16 << 20
	// sidecarCheckOutput bounds what the parent keeps of the check's output.
	sidecarCheckOutput = 1 << 20
)

type sidecarCheckRequest struct {
	Draft sidecartui.Draft
	// Path is the config file being edited: its extension picks the parser.
	// The draft itself is never on disk, where a check that is killed would
	// leave it, credentials included.
	Path string
	// License is --license as the running sidecar got it.
	License string
	// Disk is the control plane's last answer while it delegates the
	// configuration to the file, nil with no plane: the text is then checked
	// under it (daemon.WithDiskAnswer), and the check sends the plane nothing.
	Disk *daemon.DiskAnswer
	// LocalFirst is the listeners whose holds the running sidecar files at
	// this terminal under a plane (daemon.WithLocalReviewerFirst). The reload
	// of the file keeps the boot's list, so the check gets the same one.
	LocalFirst []string
	// Memory is the most the check may take, in bytes.
	Memory int64
}

var sidecarCheckCmd = &cobra.Command{
	Use:           "sidecar-check",
	Short:         "Checks a config text for the dashboard's editor",
	Hidden:        true,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(*cobra.Command, []string) error {
		// The answer is the only thing on stdout.
		out := os.Stdout
		os.Stdout = os.Stderr
		return serveSidecarCheck(os.Stdin, out)
	},
}

func init() { startCmd.AddCommand(sidecarCheckCmd) }

// sidecarFileRun is what the running sidecar knows of its config file: the
// control plane it runs under, and that plane's last answer while it
// delegates the configuration to the file. *daemon.Config is one.
type sidecarFileRun interface {
	ControlPlane() (planeURL, source string, ok bool)
	DiskAnswer() (daemon.DiskAnswer, bool)
}

// sidecarEditTarget is the file the dashboard edits (e), the check its text
// gets and whether the file runs now, or "" and nils for no file. The file
// runs with no control plane, and under one while its last answer delegates
// the configuration to the file (load_from_disk): the process then applies an
// edit when it reads the file. While the plane serves its own document the
// file does not run, so the key hides and the check refuses every text.
// localFirst is the boot's daemon.WithLocalReviewerFirst list.
func sidecarEditTarget(configPath string, run sidecarFileRun, localFirst []string) (string, func(context.Context, sidecartui.Draft) sidecartui.Verdict, func() bool) {
	if configPath == "" {
		return "", nil, nil
	}
	if _, _, planed := run.ControlPlane(); !planed {
		return configPath, checkSidecarDraft(configPath), func() bool { return true }
	}
	serves := func() bool {
		_, ok := run.DiskAnswer()
		return ok
	}
	return configPath, checkSidecarDraftUnder(configPath, run, localFirst), serves
}

// checkSidecarDraft is the config editor's check of path's text: the boot's
// check (validateSidecarConfig) in a process of its own. A check that gives
// no verdict is a problem with the reason, so nothing unchecked is saved.
func checkSidecarDraft(path string) func(context.Context, sidecartui.Draft) sidecartui.Verdict {
	return func(ctx context.Context, d sidecartui.Draft) sidecartui.Verdict {
		return verdictOf(runSidecarCheck(ctx, sidecarCheckRequest{Draft: d, Path: path, License: sidecarLicenseFlag}))
	}
}

// checkSidecarDraftUnder is checkSidecarDraft for a sidecar under a control
// plane. Each check reads the plane's last answer: one that delegates to the
// file checks the text under it, with no request to the plane; none means the
// plane serves its own document, so a saved text would not run and the check
// refuses it.
func checkSidecarDraftUnder(path string, run sidecarFileRun, localFirst []string) func(context.Context, sidecartui.Draft) sidecartui.Verdict {
	return func(ctx context.Context, d sidecartui.Draft) sidecartui.Verdict {
		a, ok := run.DiskAnswer()
		if !ok {
			return sidecartui.Verdict{Problem: planeOwnsConfigProblem}
		}
		return verdictOf(runSidecarCheck(ctx, sidecarCheckRequest{Draft: d, Path: path, License: sidecarLicenseFlag,
			Disk: &a, LocalFirst: localFirst}))
	}
}

// planeOwnsConfigProblem is the check's answer while the control plane serves
// its own document.
const planeOwnsConfigProblem = "the control plane manages this sidecar's configuration now: the sidecar " +
	"does not read this file, so a save would not apply. Change the configuration in the web app"

// verdictOf is a check's verdict, or its error as the problem.
func verdictOf(v sidecartui.Verdict, err error) sidecartui.Verdict {
	if err != nil {
		return sidecartui.Verdict{Problem: err.Error()}
	}
	return v
}

// sidecarCheckProcess is this binary as `hoop start sidecar-check`. It is a
// variable for the tests, which run the test binary.
var sidecarCheckProcess = func(ctx context.Context) (*exec.Cmd, error) {
	exe, err := sidecarExecutable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "start", sidecarCheckCmd.Name())
	cmd.Args[0] = "hoop" // what ps shows
	return cmd, nil
}

// sidecarExecutable is the program that runs. On Linux /proc/self/exe is that
// one also after an upgrade replaced its file; with no /proc, the name it was
// started with is what is left.
func sidecarExecutable() (string, error) {
	if runtime.GOOS != "linux" {
		return os.Executable()
	}
	const self = "/proc/self/exe"
	if _, err := os.Stat(self); err == nil {
		return self, nil
	}
	return exec.LookPath(os.Args[0])
}

func runSidecarCheck(ctx context.Context, req sidecarCheckRequest) (v sidecartui.Verdict, err error) {
	req.Memory, err = sidecarCheckBudget(debug.SetMemoryLimit(-1), processMemory())
	if err != nil {
		return v, err
	}
	ctx, stop := context.WithTimeout(ctx, sidecarCheckTimeout)
	defer stop()
	cmd, err := sidecarCheckProcess(ctx)
	if err != nil {
		return v, fmt.Errorf("the check could not start: %w", err)
	}
	// One core, so the check of a costly text leaves the others to traffic.
	cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1")
	cmd.WaitDelay = time.Second
	stdout, stderr := &cappedBuffer{max: sidecarCheckOutput}, &cappedBuffer{max: sidecarCheckOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// stdin stays open until the check ends: its end tells a check whose
	// sidecar is gone to stop.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return v, fmt.Errorf("the check could not start: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return v, fmt.Errorf("the check could not start: %w", err)
	}
	sendErr := json.NewEncoder(stdin).Encode(req)
	waitErr := cmd.Wait()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return v, fmt.Errorf("the check did not end in %s and was stopped", sidecarCheckTimeout)
	case ctx.Err() != nil:
		return v, errors.New("the check was stopped")
	case waitErr != nil:
		return v, fmt.Errorf("the check ended before it answered: %w%s", waitErr, lastWords(stderr.buf.Bytes()))
	case sendErr != nil:
		return v, fmt.Errorf("the check did not take the text: %w", sendErr)
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), &v); err != nil {
		return sidecartui.Verdict{}, fmt.Errorf("the check gave no answer: %w", err)
	}
	return v, nil
}

// sidecarCheckBudget is the memory a check may take. limit is the sidecar's
// Go memory limit, math.MaxInt64 for none: the daemon sets it from the
// container's (daemon.ApplyMemoryLimit), and the check runs in the same
// container. used is what the sidecar holds. A quarter of what is left stays
// free for the traffic of the moment.
func sidecarCheckBudget(limit, used int64) (int64, error) {
	if limit == math.MaxInt64 {
		return sidecarCheckMemory, nil
	}
	budget := min((limit-used)/4*3, sidecarCheckMemory)
	if budget < sidecarCheckMemoryFloor {
		return 0, fmt.Errorf("the check did not run: it needs %d MiB of memory and the sidecar's limit leaves it %d MiB",
			int64(sidecarCheckMemoryFloor)>>20, max(budget, 0)>>20)
	}
	return budget, nil
}

// lastWords is the reason a process that died gave on stderr, "" for none.
func lastWords(stderr []byte) string {
	for l := range strings.Lines(string(stderr)) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "fatal error:") || strings.HasPrefix(l, "panic:") {
			return " (" + l + ")"
		}
	}
	return ""
}

// cappedBuffer keeps the first max bytes and takes the rest, so the process
// that writes is never blocked and cannot fill the sidecar's memory.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.buf.Write(p[:min(len(p), max(b.max-b.buf.Len(), 0))])
	return len(p), nil
}

// serveSidecarCheck is the check's own process: one request, one verdict.
func serveSidecarCheck(in io.Reader, out io.Writer) error {
	// Its life is its parent's: a signal the terminal sends to both must
	// not end the check of a save alone.
	signal.Ignore(os.Interrupt, syscall.SIGHUP)
	var req sidecarCheckRequest
	if err := json.NewDecoder(in).Decode(&req); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	go func() {
		_, _ = io.Copy(io.Discard, in)
		os.Exit(1) // the sidecar is gone
	}()
	var once sync.Once
	answer := func(v sidecartui.Verdict) (err error) {
		once.Do(func() { err = json.NewEncoder(out).Encode(v) })
		return err
	}
	go watchSidecarCheckMemory(req.Memory, func() {
		_ = answer(sidecartui.Verdict{Problem: fmt.Sprintf(
			"the check was stopped: this text takes more than %d MiB of memory to load", req.Memory>>20)})
		os.Exit(0)
	})
	sidecarLicenseFlag = req.License
	var opts []daemon.Option
	if req.Disk != nil {
		opts = append(opts, daemon.WithDiskAnswer(*req.Disk), daemon.WithLocalReviewerFirst(req.LocalFirst...))
	}
	return answer(sidecartui.CheckDraft(req.Draft, func(text []byte) (string, error) {
		// The sidecar that shows the editor boots this file next, on this
		// machine. The set-up page can save a file for another one.
		return validateSidecarText(req.Path, text, daemon.CheckHost, opts...)
	}))
}

// watchSidecarCheckMemory calls over once this process holds more than limit.
// The kernel's own limit is the container's, and passing that one can end
// every process in it, the sidecar too.
func watchSidecarCheckMemory(limit int64, over func()) {
	// Out of memory all the same, the kernel ends this process first.
	if f, err := os.OpenFile("/proc/self/oom_score_adj", os.O_WRONLY, 0); err == nil {
		_, _ = f.WriteString("1000")
		_ = f.Close()
	}
	// The sidecar's GOMEMLIMIT is inherited, and near it this process would
	// collect garbage for minutes. limit is what ends it.
	debug.SetMemoryLimit(math.MaxInt64)
	for range time.Tick(5 * time.Millisecond) {
		if processMemory() > limit {
			over()
			return
		}
	}
}

// processMemory is the memory this process holds and the system cannot take
// back: on Linux its anonymous pages, which count a loaded model's too, and
// elsewhere what the Go runtime holds.
func processMemory() int64 {
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		if _, rest, ok := strings.Cut(string(status), "\nRssAnon:"); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				if kb, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					return kb << 10
				}
			}
		}
	}
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	return int64(s[0].Value.Uint64() - s[1].Value.Uint64())
}
