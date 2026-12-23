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
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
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
	// sidecarCheckOutput bounds what the parent keeps of the check's
	// stderr.
	sidecarCheckOutput = 1 << 20
)

// sidecarCheckAnswerMax bounds the answer the parent reads. The answer to
// the config edit page carries a row for each TLS file and upstream of the
// text: about 1.5 times the text, which the page takes up to 4 MiB of, and
// more where YAML aliases repeat a block. A variable for the tests.
var sidecarCheckAnswerMax = 16 << 20

type sidecarCheckRequest struct {
	Draft sidecartui.Draft
	// Path is the config file being edited: its extension picks the parser.
	// The draft itself is never on disk, where a check that is killed would
	// leave it, credentials included.
	Path string
	// License is --license as the running sidecar got it.
	License string
	// Memory is the most the check may take, in bytes.
	Memory int64
	// NoReviewer: the sidecar that asks has no local reviewer, so a text
	// with require_review would not start. The dashboard always has one;
	// the config edit page has one only beside the dashboard.
	NoReviewer bool `json:",omitempty"`
	// Page: the config edit page asks, and the answer carries what the page
	// needs from the draft (daemon.DescribeEditDraft). A draft the page
	// refuses is not checked.
	Page bool `json:",omitempty"`
}

// sidecarCheckAnswer is the check's answer. Draft is set for a Page request
// whose text parses.
type sidecarCheckAnswer struct {
	sidecartui.Verdict
	Draft *daemon.EditDraft `json:",omitempty"`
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

// sidecarEditTarget is the file the dashboard edits (e) and the check its
// text gets, or "" and nil for no editor. Only a process with no control
// plane re-reads its file on an edit; under a plane, a file in disk mode is
// read again only when the plane answers, so a save would not apply as a
// file edit does.
func sidecarEditTarget(plane, configPath string) (string, func(context.Context, sidecartui.Draft) sidecartui.Verdict) {
	if plane != "" || configPath == "" {
		return "", nil
	}
	return configPath, checkSidecarDraft(configPath)
}

// checkSidecarDraft is the config editor's check of path's text: the boot's
// check (validateSidecarConfig) in a process of its own. A check that gives
// no verdict is a problem with the reason, so nothing unchecked is saved.
func checkSidecarDraft(path string) func(context.Context, sidecartui.Draft) sidecartui.Verdict {
	return func(ctx context.Context, d sidecartui.Draft) sidecartui.Verdict {
		a, err := runSidecarCheck(ctx, sidecarCheckRequest{Draft: d, Path: path})
		if err != nil {
			return sidecartui.Verdict{Problem: err.Error()}
		}
		return a.Verdict
	}
}

// checkSidecarPage is the config edit page's check (daemon.EditChecker): the
// dashboard editor's, in the same process of its own, so both editors give
// a text the same verdict on the same line. That process also reads the
// draft for the page, so the sidecar never parses it.
func checkSidecarPage(ctx context.Context, path string, text []byte, reviewer bool) daemon.EditVerdict {
	a, err := runSidecarCheck(ctx, sidecarCheckRequest{
		Draft:      sidecartui.Draft{Text: text, YAML: configyaml.IsYAML(path)},
		Path:       path,
		NoReviewer: !reviewer,
		Page:       true,
	})
	if err != nil {
		return daemon.EditVerdict{Problem: err.Error()}
	}
	return daemon.EditVerdict{OK: a.OK, Summary: a.Summary, Problem: a.Problem, Line: a.Line, Draft: a.Draft}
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

// sidecarCheckTurn holds the one check that runs. Each check may take what
// memory the sidecar leaves (sidecarCheckBudget), so two at once, from the
// dashboard and the config edit page or from two tabs, could take twice it.
var sidecarCheckTurn = make(chan struct{}, 1)

// runSidecarCheck runs req in `hoop start sidecar-check`, once no other
// check runs. It sets the license and the memory budget.
func runSidecarCheck(ctx context.Context, req sidecarCheckRequest) (v sidecarCheckAnswer, err error) {
	select {
	case sidecarCheckTurn <- struct{}{}:
		defer func() { <-sidecarCheckTurn }()
	case <-ctx.Done():
		return v, errors.New("the check was stopped")
	}
	req.License = sidecarLicenseFlag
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
	stdout, stderr := &cappedBuffer{max: sidecarCheckAnswerMax}, &cappedBuffer{max: sidecarCheckOutput}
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
	if stdout.cut {
		return sidecarCheckAnswer{}, fmt.Errorf("the check's answer is larger than %d MiB, the most the sidecar reads: "+
			"the text names too many TLS files and upstreams for this check", sidecarCheckAnswerMax>>20)
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), &v); err != nil {
		return sidecarCheckAnswer{}, fmt.Errorf("the check gave no answer: %w", err)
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
// that writes is never blocked and cannot fill the sidecar's memory. cut is
// whether it dropped any.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
	cut bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), max(b.max-b.buf.Len(), 0))
	b.buf.Write(p[:keep])
	b.cut = b.cut || keep < len(p)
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
	answer := func(v sidecarCheckAnswer) (err error) {
		once.Do(func() { err = json.NewEncoder(out).Encode(v) })
		return err
	}
	go watchSidecarCheckMemory(req.Memory, func() {
		_ = answer(sidecarCheckAnswer{Verdict: sidecartui.Verdict{Problem: fmt.Sprintf(
			"the check was stopped: this text takes more than %d MiB of memory to load", req.Memory>>20)}})
		os.Exit(0)
	})
	sidecarLicenseFlag = req.License
	var draft *daemon.EditDraft
	if req.Page {
		draft = daemon.DescribeEditDraft(req.Path, req.Draft.Text, configyaml.LoadBytes)
		if draft != nil && draft.Refusal != nil {
			// Not checked: a control_plane_url would hand the draft to
			// that plane.
			return answer(sidecarCheckAnswer{Verdict: sidecartui.Verdict{
				Problem: draft.Refusal.Message, Line: draft.Refusal.Line, Parsed: true}, Draft: draft})
		}
	}
	return answer(sidecarCheckAnswer{Verdict: sidecartui.CheckDraft(req.Draft, func(text []byte) (string, error) {
		// The sidecar that shows the editor boots this file next, on this
		// machine. The set-up page can save a file for another one.
		return validateSidecarText(req.Path, text, !req.NoReviewer, daemon.CheckHost)
	}), Draft: draft})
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
