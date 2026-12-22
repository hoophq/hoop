package cmd

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"github.com/hoophq/hoop/common/log"
	"google.golang.org/protobuf/proto"
)

const (
	sandboxIdleDefault = 8 * time.Hour
	// Activity is read once a minute, so a much shorter time is not exact.
	sandboxIdleMin = 5 * time.Minute
	sandboxIdleOff = "off"
	// A shorter connection is a status check, for example from
	// `hoop sandbox list`, and not a person at work.
	sandboxAttachMin = 30 * time.Second
	// A model request whose end is missing in the log counts this long.
	sandboxRequestMax = time.Hour

	sandboxIdleStoppedAnnot = "hoop.dev/idle-stopped" // when, RFC 3339
	sandboxIdleWorkAnnot    = "hoop.dev/idle-work"    // sandboxStatusScript output before the stop
	sandboxForwardTCPPath   = sandboxGatewayAPIPrefix + "ForwardTcp"
	sandboxForwardInitMax   = 64 << 10
)

// parseSandboxIdleStop reads the --idle-stop setting; 0 is off.
func parseSandboxIdleStop(raw string) (time.Duration, error) {
	switch raw = strings.TrimSpace(raw); raw {
	case "":
		return sandboxIdleDefault, nil
	case sandboxIdleOff:
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < sandboxIdleMin {
		return 0, fmt.Errorf("invalid --idle-stop %q: give a time of 5m or more, for example 8h, or %s", raw, sandboxIdleOff)
	}
	return d, nil
}

// sandboxAttachments knows who is connected to which sandbox: every attach,
// SSH session and editor is one ForwardTcp call through the front door.
type sandboxAttachments struct {
	mu   sync.Mutex
	now  func() time.Time
	open map[*sandboxAttachment]struct{}
	last map[string]time.Time // by workspace/name, when a long enough one ended
}

type sandboxAttachment struct {
	workspace string
	name      string // "" until the first message names the sandbox
	since     time.Time
}

func newSandboxAttachments() *sandboxAttachments {
	return &sandboxAttachments{now: time.Now, open: map[*sandboxAttachment]struct{}{}, last: map[string]time.Time{}}
}

// track counts r as attached until done is called.
func (a *sandboxAttachments) track(workspace string, body io.ReadCloser) (wrapped io.ReadCloser, done func()) {
	at := &sandboxAttachment{workspace: workspace, since: a.now()}
	a.mu.Lock()
	a.open[at] = struct{}{}
	a.mu.Unlock()
	named := func(name string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		at.name = name
	}
	return &sandboxForwardBody{ReadCloser: body, workspace: workspace, named: named}, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.open, at)
		if end := a.now(); at.name != "" && end.Sub(at.since) >= sandboxAttachMin {
			a.last[workspace+"/"+at.name] = end
		}
	}
}

// state reports whether anything is connected to the sandbox, and when it was
// last in use. A connection that names no sandbox counts for each sandbox of
// its workspace.
func (a *sandboxAttachments) state(workspace, name string) (connected bool, last time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	last = a.last[workspace+"/"+name]
	now := a.now()
	for at := range a.open {
		if at.workspace != workspace || at.name != "" && at.name != name {
			continue
		}
		connected = true
		if now.Sub(at.since) >= sandboxAttachMin {
			last = now
		}
	}
	return connected, last
}

// sandboxForwardBody reads the sandbox name from the first gRPC message of a
// ForwardTcp call while the proxy copies it.
type sandboxForwardBody struct {
	io.ReadCloser
	workspace string
	named     func(string)
	buf       []byte
	done      bool
}

func (b *sandboxForwardBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !b.done {
		b.buf = append(b.buf, p[:n]...)
		if name, done := sandboxForwardTarget(b.buf, b.workspace); done {
			b.buf, b.done = nil, true
			if name != "" {
				b.named(name)
			}
		}
	}
	return n, err
}

// sandboxForwardTarget returns done when buf holds the first message or can
// never hold a valid one.
func sandboxForwardTarget(buf []byte, workspace string) (name string, done bool) {
	if len(buf) < 5 {
		return "", false
	}
	size := binary.BigEndian.Uint32(buf[1:5])
	if buf[0] > 1 || size > sandboxForwardInitMax {
		return "", true
	}
	if uint64(len(buf)-5) < uint64(size) {
		return "", false
	}
	msg := buf[5 : 5+size]
	if buf[0] == 1 { // compressed; gRPC clients use gzip
		z, err := gzip.NewReader(bytes.NewReader(msg))
		if err != nil {
			return "", true
		}
		if msg, err = io.ReadAll(io.LimitReader(z, sandboxForwardInitMax)); err != nil {
			return "", true
		}
	}
	m := &openshellv1.TcpForwardFrame{}
	if err := proto.Unmarshal(msg, m); err != nil || m.GetInit().GetWorkspace() != workspace {
		return "", true
	}
	return m.GetInit().GetSandbox(), true
}

// sandboxAuditTail reads new model requests from the middleware's audit log.
type sandboxAuditTail struct {
	path   string
	offset int64
	file   os.FileInfo
	last   map[string]time.Time          // newest model request by principal
	open   map[string]sandboxOpenRequest // by session
	now    func() time.Time
}

// sandboxOpenRequest is a model request whose answer has not ended.
type sandboxOpenRequest struct {
	principal string
	since     time.Time
}

// read returns the newest model request of each sandbox, as "sandbox:<id>".
func (t *sandboxAuditTail) read() (map[string]time.Time, error) {
	if t.last == nil {
		t.last, t.open = map[string]time.Time{}, map[string]sandboxOpenRequest{}
	}
	defer func() {
		for id, r := range t.open {
			if now := t.now(); now.Sub(r.since) < sandboxRequestMax {
				t.last[r.principal] = now
			} else {
				delete(t.open, id)
			}
		}
	}()
	f, err := os.Open(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return t.last, nil // no model request yet
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() < t.offset || t.file != nil && !os.SameFile(t.file, st) {
		t.offset = 0 // the log was rotated
	}
	t.file = st
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return nil, err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return t.last, nil // a half-written line is read again next time
		}
		if err != nil {
			return nil, err
		}
		t.offset += int64(len(line))
		var ev struct {
			Kind      string            `json:"kind"`
			Session   string            `json:"session_id"`
			Timestamp time.Time         `json:"timestamp"`
			Principal string            `json:"principal"`
			Metadata  map[string]string `json:"metadata"`
		}
		if json.Unmarshal(line, &ev) != nil || !isSandboxModelRequest(ev.Metadata) {
			continue
		}
		if ev.Timestamp.After(t.last[ev.Principal]) {
			t.last[ev.Principal] = ev.Timestamp
		}
		switch ev.Kind {
		case "session_start":
			t.open[ev.Session] = sandboxOpenRequest{ev.Principal, ev.Timestamp}
		case "session_end":
			delete(t.open, ev.Session)
		}
	}
}

// isSandboxModelRequest leaves out calls an idle Claude Code makes on its own,
// such as the hourly read of the organization's settings. A row that does not
// say what it is counts.
func isSandboxModelRequest(md map[string]string) bool {
	path, ok := md["http.path"]
	return !ok || strings.HasPrefix(path, "/v1/messages")
}

// sandboxRunsCommand reads `docker top -o pid,ppid,stat,etimes,args` of a
// sandbox: anything besides the OpenShell runtime, the main process and, for
// the wrapper, the agent it starts is a command.
func sandboxRunsCommand(top string) (bool, error) {
	type process struct {
		pid, ppid, age int
		stat, args     string
	}
	var procs []process
	pids := map[int]bool{}
	for i, line := range strings.Split(strings.TrimSpace(top), "\n") {
		f := strings.Fields(line)
		if i == 0 {
			if !slices.Equal(f, []string{"PID", "PPID", "STAT", "ELAPSED", "COMMAND"}) {
				return false, fmt.Errorf("unexpected process list %.80q", line)
			}
			continue
		}
		if len(f) < 5 {
			return false, fmt.Errorf("unexpected process %.80q", line)
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		age, err3 := strconv.Atoi(f[3])
		if err := errors.Join(err1, err2, err3); err != nil {
			return false, fmt.Errorf("unexpected process %.80q", line)
		}
		procs = append(procs, process{pid, ppid, age, f[2], strings.Join(f[4:], " ")})
		pids[pid] = true
	}
	expected := map[int]bool{}
	for _, p := range procs {
		if !pids[p.ppid] {
			expected[p.pid] = true // the runtime
		}
	}
	if len(expected) != 1 {
		return false, fmt.Errorf("%d top processes in the sandbox, expected 1", len(expected))
	}
	var main *process
	for i, p := range procs {
		if expected[p.ppid] && (main == nil || p.age > main.age || p.age == main.age && p.pid < main.pid) {
			main = &procs[i]
		}
	}
	if main == nil {
		return false, nil
	}
	expected[main.pid] = true
	wrapper := strings.Contains(main.args, sandboxStateDir)
	for _, p := range procs {
		if !expected[p.pid] && !strings.HasPrefix(p.stat, "Z") && !(wrapper && p.ppid == main.pid) {
			return true, nil
		}
	}
	return false, nil
}

// sandboxHasCommand asks Docker on the host, so it works for each image.
func sandboxHasCommand(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	docker := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		c := exec.CommandContext(ctx, "docker", args...)
		c.Stdout, c.Stderr = &stdout, &stderr
		if err := c.Run(); err != nil {
			return "", fmt.Errorf("docker %s: %w: %.200s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return stdout.String(), nil
	}
	out, err := docker("ps", "-q", "--filter", "label=openshell.ai/sandbox-id="+id, "--filter", "label=openshell.ai/isolation-role=sandbox")
	if err != nil {
		return false, err
	}
	containers := strings.Fields(out)
	if len(containers) != 1 {
		return false, fmt.Errorf("%d containers for sandbox %s, expected 1", len(containers), id)
	}
	top, err := docker("top", containers[0], "-o", "pid,ppid,stat,etimes,args")
	if err != nil {
		return false, err
	}
	return sandboxRunsCommand(top)
}

// sandboxIdleWatch stops sandboxes that nobody is attached to and whose agent
// does nothing. A signal it cannot read keeps the sandbox running.
type sandboxIdleWatch struct {
	After    func() (time.Duration, error) // 0 is off
	List     func(context.Context) (map[string]*openshell.Sandbox, error)
	Attached func(workspace, name string) (connected bool, last time.Time)
	Requests func() (map[string]time.Time, error)
	Command  func(ctx context.Context, id string) (bool, error)
	Work     func(context.Context, *openshell.Sandbox) string
	Mark     func(ctx context.Context, sb *openshell.Sandbox, stopped, work string) error
	Stop     func(context.Context, *openshell.Sandbox) error
	Now      func() time.Time

	last map[string]time.Time // last activity by workspace/name, of running sandboxes
}

func (w *sandboxIdleWatch) tick(ctx context.Context) error {
	after, err := w.After()
	if err != nil {
		return err
	}
	if after == 0 {
		w.last = nil
		return nil
	}
	all, err := w.List(ctx)
	if err != nil {
		return err
	}
	requests, err := w.Requests()
	if err != nil {
		return fmt.Errorf("read the audit log: %w", err)
	}
	if w.last == nil {
		w.last = map[string]time.Time{}
	}
	for key := range w.last {
		if all[key] == nil {
			delete(w.last, key)
		}
	}
	var errs []error
	for key, sb := range all {
		if err := w.check(ctx, key, sb, requests["sandbox:"+sb.ID], after); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	return errors.Join(errs...)
}

func (w *sandboxIdleWatch) check(ctx context.Context, key string, sb *openshell.Sandbox, request time.Time, after time.Duration) error {
	if sb.Status.Phase != types.SandboxReady || sb.DeletionTimestamp != nil {
		delete(w.last, key) // the count starts again with the sandbox
		return nil
	}
	if sb.Annotations[sandboxIdleStoppedAnnot] != "" {
		// It runs again: a later stop by its developer is not an idle stop.
		if err := w.Mark(ctx, sb, "", ""); err != nil {
			return fmt.Errorf("clear the idle mark: %w", err)
		}
	}
	now := w.Now()
	last, seen := w.last[key]
	if !seen {
		last = now
	}
	_, attached := w.Attached(sb.Workspace, sb.Name)
	for _, t := range []time.Time{attached, request} {
		if t.After(last) {
			last = t
		}
	}
	if last.Before(now) {
		busy, err := w.Command(ctx, sb.ID)
		if err != nil {
			w.last[key] = now
			return err
		}
		if busy {
			last = now
		}
	}
	w.last[key] = last
	if now.Sub(last) < after {
		return nil
	}
	work := w.Work(ctx, sb)
	// Reading the work takes a moment, and someone may have come back.
	connected, attached := w.Attached(sb.Workspace, sb.Name)
	requests, err := w.Requests()
	if err != nil {
		return fmt.Errorf("read the audit log: %w", err)
	}
	if connected || attached.After(last) || requests["sandbox:"+sb.ID].After(last) {
		return nil // the next check counts it
	}
	w.last[key] = w.Now() // a stop that fails is tried again after the idle time
	if err := w.Mark(ctx, sb, w.Now().UTC().Format(time.RFC3339), work); err != nil {
		return fmt.Errorf("set the idle mark: %w", err)
	}
	if err := w.Stop(ctx, sb); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	log.With("sandbox", key).Infof("stopped after %s without activity", after)
	return nil
}

// runSandboxIdleWatch checks the sandboxes each minute until ctx ends.
func runSandboxIdleWatch(ctx context.Context, paths localSandboxPaths, attachments *sandboxAttachments) {
	client, err := newSandboxClient(sandboxHostGatewayName)
	if err != nil {
		log.Errorf("idle sandboxes are not stopped: %v", err)
		return
	}
	defer client.Close()
	tail := &sandboxAuditTail{path: paths.AuditLog, now: time.Now}
	if st, err := os.Stat(paths.AuditLog); err == nil {
		tail.offset = st.Size() // the count starts now, so older requests do not matter
	}
	w := &sandboxIdleWatch{
		After: func() (time.Duration, error) {
			cfg, err := loadSandboxHostConfig()
			if err != nil {
				return 0, err
			}
			return parseSandboxIdleStop(cfg.IdleStop)
		},
		List: func(ctx context.Context) (map[string]*openshell.Sandbox, error) {
			return listDeveloperSandboxes(ctx, client)
		},
		Attached: attachments.state,
		Requests: tail.read,
		Command:  sandboxHasCommand,
		Work: func(ctx context.Context, sb *openshell.Sandbox) string {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return readSandboxStatus(ctx, client, sb)
		},
		Mark: func(ctx context.Context, sb *openshell.Sandbox, stopped, work string) error {
			return markSandboxIdle(ctx, client.Config(), sb, stopped, work)
		},
		Stop: func(ctx context.Context, sb *openshell.Sandbox) error {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			if _, err := client.Sandboxes().Stop(ctx, sb.Workspace, sb.Name); err != nil {
				return err
			}
			_, err := client.Sandboxes().WaitStopped(ctx, sb.Workspace, sb.Name)
			return err
		},
		Now: time.Now,
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.tick(ctx); err != nil && ctx.Err() == nil {
				log.Warnf("idle check: %v", err)
			}
		}
	}
}

// markSandboxIdle writes the annotations `hoop sandbox list` reads. OpenShell
// 0.1.11 changes annotations only together with a setting, so this deletes one
// that does not exist.
func markSandboxIdle(ctx context.Context, config openshell.ConfigInterface, sb *openshell.Sandbox, stopped, work string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := config.Update(ctx, sb.Workspace, &types.ConfigUpdate{
		Name: sb.Name, SettingKey: "hoop_idle_mark", DeleteSetting: true,
		Annotations: map[string]string{sandboxIdleStoppedAnnot: stopped, sandboxIdleWorkAnnot: work},
	})
	return err
}

// sandboxIdleStoppedAt returns when the host stopped the sandbox for being
// idle, or false when it runs or its developer stopped it.
func sandboxIdleStoppedAt(sb *openshell.Sandbox) (time.Time, bool) {
	if sb.Status.Phase != types.SandboxStopped {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, sb.Annotations[sandboxIdleStoppedAnnot])
	return t, err == nil
}

// sandboxIdleLabel is the idle setting for `hoop sandbox host status`.
func sandboxIdleLabel(raw string) string {
	d, err := parseSandboxIdleStop(raw)
	switch {
	case err != nil:
		return "invalid, sandboxes keep running"
	case d == 0:
		return sandboxIdleOff
	}
	s := d.String() // 8h0m0s
	if d%time.Minute == 0 {
		s = strings.TrimSuffix(s, "0s")
	}
	if d%time.Hour == 0 {
		s = strings.TrimSuffix(s, "0m")
	}
	return "after " + s + " without activity"
}
