package daemon

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// ENG-1445: one budget bounds the bytes all grpc and spanner lanes hold
// for inspection.

func TestTheInspectionBudgetSource(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		name       string
		configured int64
		self       string
		selfErr    error
		mountinfo  string // /proc/self/mountinfo; empty: missing
		gomemlimit string // GOMEMLIMIT
		files      map[string]string
		want       inspectionBudget // budget compared by Size
		size       int64
		fails      bool
		skipped    int // limit files kept as skipped
	}{
		{name: "config wins over the cgroup", configured: 64 << 20,
			files: map[string]string{"memory.max": "1073741824\n"},
			want:  inspectionBudget{source: budgetFromConfig}, size: 64 << 20},
		{name: "config without a cgroup limit", configured: 1,
			want: inspectionBudget{source: budgetFromConfig}, size: 1},
		{name: "half the cgroup limit", self: "0::/kubepods/pod1\n", files: map[string]string{
			"kubepods/pod1/memory.max": "1073741824\n", "kubepods/memory.max": "max\n"},
			want: inspectionBudget{source: budgetFromCgroup, cgroup: gib,
				file: cgroupRoot + "/kubepods/pod1/memory.max"}, size: gib / 100 * 50},
		{name: "v1 cgroup limit", files: map[string]string{"memory/memory.limit_in_bytes": "1073741824\n"},
			want: inspectionBudget{source: budgetFromCgroup, cgroup: gib,
				file: cgroupRoot + "/memory/memory.limit_in_bytes"}, size: gib / 100 * 50},
		{name: "no cgroup limit", files: map[string]string{"memory.max": "max\n"},
			want: inspectionBudget{source: budgetNone, reason: noLimitConfigured}},
		{name: "no limit file", want: inspectionBudget{source: budgetNone, reason: noLimitFile}},
		{name: "cgroup path unusable", self: "0::/../..\n", files: map[string]string{"memory.max": "1073741824\n"},
			want: inspectionBudget{source: budgetNone, reason: noLimitPathUnusable}},
		{name: "unreadable cgroup", selfErr: errors.New("input/output error"),
			want: inspectionBudget{source: budgetNone}, fails: true},
		{name: "cgroup limit below 100 bytes", files: map[string]string{"memory.max": "50\n"},
			want: inspectionBudget{source: budgetNone}, fails: true},
		// applyMemoryLimit does not read the cgroup under GOMEMLIMIT, so the
		// budget keeps the files it skipped, to log them.
		{name: "a skipped file under GOMEMLIMIT", gomemlimit: "512MiB", self: "0::/a\n", files: map[string]string{
			"a/memory.max": "lots\n", "memory.max": "1073741824\n"},
			want: inspectionBudget{source: budgetFromCgroup, cgroup: gib, file: cgroupRoot + "/memory.max"},
			size: gib / 100 * 50, skipped: 1},
		{name: "a skipped file without GOMEMLIMIT", self: "0::/a\n", files: map[string]string{
			"a/memory.max": "lots\n", "memory.max": "1073741824\n"},
			want: inspectionBudget{source: budgetFromCgroup, cgroup: gib, file: cgroupRoot + "/memory.max"},
			size: gib / 100 * 50},
		// The budget finds the limit through /proc/self/mountinfo, as
		// applyMemoryLimit does.
		{name: "v1 comounted from mountinfo", self: "4:cpu,memory:/kubepods/pod1\n",
			mountinfo: mountLine("/", "/sys/fs/cgroup/cpu,memory", "cgroup", "rw,cpu,memory"),
			files:     map[string]string{"cpu,memory/kubepods/pod1/memory.limit_in_bytes": "1073741824\n"},
			want: inspectionBudget{source: budgetFromCgroup, cgroup: gib,
				file: cgroupRoot + "/cpu,memory/kubepods/pod1/memory.limit_in_bytes"}, size: gib / 100 * 50},
		{name: "v2 mount root deeper", self: "0::/kubepods/pod1/ctr\n",
			mountinfo: mountLine("/kubepods/pod1", "/sys/fs/cgroup", "cgroup2", "rw"),
			files:     map[string]string{"ctr/memory.max": "1073741824\n", "kubepods/pod1/ctr/memory.max": "268435456\n"},
			want:      inspectionBudget{source: budgetFromCgroup, cgroup: gib, file: cgroupRoot + "/ctr/memory.max"},
			size:      gib / 100 * 50},
		{name: "no cgroup mount", self: "0::/a\n", mountinfo: mountLine("/", "/sys", "sysfs", "rw"),
			files: map[string]string{"a/memory.max": "1073741824\n"},
			want:  inspectionBudget{source: budgetNone, reason: noLimitFile}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "GOMEMLIMIT" {
					return tc.gomemlimit
				}
				return ""
			}
			got, err := newInspectionBudget(tc.configured, os.DirFS(cgroupTree(t, tc.files)),
				procFile(tc.self, tc.selfErr), procFile(tc.mountinfo, nil), getenv)
			if tc.fails != (err != nil) {
				t.Fatalf("error = %v, want error %v", err, tc.fails)
			}
			var size int64
			if got.budget != nil {
				size = got.budget.Size()
				if got.budget.Wait() != codecgrpc.DefaultBudgetWait {
					t.Errorf("wait = %s, want %s", got.budget.Wait(), codecgrpc.DefaultBudgetWait)
				}
			}
			if size != tc.size {
				t.Errorf("budget = %d bytes, want %d", size, tc.size)
			}
			if len(got.skipped) != tc.skipped {
				t.Errorf("skipped %v, want %d files", got.skipped, tc.skipped)
			}
			got.budget, got.skipped = nil, nil
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLogInspectionBudget(t *testing.T) {
	budget := func(n int64) *codecgrpc.Budget {
		b, err := codecgrpc.NewBudget(n, 0)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cases := []struct {
		name  string
		got   inspectionBudget
		err   error
		skips []map[string]any // the lines for skipped files, logged first
		want  map[string]any
	}{
		{name: "config", got: inspectionBudget{budget: budget(64 << 20), source: budgetFromConfig},
			want: map[string]any{"level": "INFO", "msg": "grpc inspection budget", "source": "config",
				"bytes": json.Number("67108864"), "wait": json.Number("30000000000")}},
		{name: "cgroup", got: inspectionBudget{budget: budget(536870912), source: budgetFromCgroup,
			cgroup: 1073741824, file: "/sys/fs/cgroup/memory.max"},
			want: map[string]any{"level": "INFO", "msg": "grpc inspection budget", "source": "cgroup",
				"bytes": json.Number("536870912"), "cgroup_limit_bytes": json.Number("1073741824"),
				"cgroup_file": "/sys/fs/cgroup/memory.max", "percent": json.Number("50"),
				"wait": json.Number("30000000000")}},
		{name: "none", got: inspectionBudget{source: budgetNone, reason: noLimitConfigured},
			want: map[string]any{"level": "INFO", "msg": "grpc inspection budget", "source": "none",
				"reason": "no limit configured"}},
		{name: "path unusable", got: inspectionBudget{source: budgetNone, reason: noLimitPathUnusable},
			want: map[string]any{"level": "WARN", "msg": "grpc inspection budget not set", "source": "none",
				"reason": "cgroup path unusable"}},
		{name: "error", got: inspectionBudget{source: budgetNone}, err: errors.New("bad cgroup"),
			want: map[string]any{"level": "WARN", "msg": "grpc inspection budget not set", "source": "none",
				"error": "bad cgroup"}},
		{name: "skipped files", got: inspectionBudget{budget: budget(536870912), source: budgetFromCgroup,
			cgroup: 1073741824, file: "/sys/fs/cgroup/memory.max",
			skipped: []error{errors.New("/sys/fs/cgroup/a/memory.max: not a memory limit: \"lots\"")}},
			skips: []map[string]any{{"level": "WARN", "msg": "cgroup memory limit file skipped",
				"error": "/sys/fs/cgroup/a/memory.max: not a memory limit: \"lots\""}},
			want: map[string]any{"level": "INFO", "msg": "grpc inspection budget", "source": "cgroup",
				"bytes": json.Number("536870912"), "cgroup_limit_bytes": json.Number("1073741824"),
				"cgroup_file": "/sys/fs/cgroup/memory.max", "percent": json.Number("50"),
				"wait": json.Number("30000000000")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logInspectionBudget(slog.New(slog.NewJSONHandler(&buf, nil)), tc.got, tc.err)
			dec := json.NewDecoder(&buf)
			dec.UseNumber()
			var lines []map[string]any
			for dec.More() {
				var line map[string]any
				if err := dec.Decode(&line); err != nil {
					t.Fatalf("decode %q: %v", buf.String(), err)
				}
				delete(line, "time")
				lines = append(lines, line)
			}
			if want := append(tc.skips, tc.want); !reflect.DeepEqual(lines, want) {
				t.Errorf("logged %v, want %v", lines, want)
			}
		})
	}
}

// inspection_budget_bytes decodes, refuses a negative value, and reaches
// only a build that reports it. A document without it is what every older
// config and control plane writes.
func TestInspectionBudgetBytesConfig(t *testing.T) {
	cfg := pgLane()
	cfg.InspectionBudgetBytes = 64 << 20
	doc, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(doc, []byte(`"inspection_budget_bytes":67108864`)) {
		t.Fatalf("document = %s, want inspection_budget_bytes", doc)
	}
	loaded, err := LoadConfigBytes(doc)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.InspectionBudgetBytes != 64<<20 {
		t.Errorf("inspection_budget_bytes = %d, want %d", loaded.InspectionBudgetBytes, 64<<20)
	}

	old, err := json.Marshal(pgLane())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(old, []byte("inspection_budget_bytes")) {
		t.Errorf("an unset budget is written: %s", old)
	}
	if loaded, err := LoadConfigBytes(old); err != nil || loaded.InspectionBudgetBytes != 0 {
		t.Errorf("a document without the key: %v, budget %d", err, loaded.InspectionBudgetBytes)
	}

	negative := strings.Replace(string(doc), "67108864", "-1", 1)
	if _, err := LoadConfigBytes([]byte(negative)); err == nil || !strings.Contains(err.Error(), "inspection_budget_bytes: -1 is negative") {
		t.Errorf("a negative budget: %v", err)
	}

	if err := CheckServable(*cfg, Handshake{Capabilities: SidecarCapabilities()}); err != nil {
		t.Errorf("a current build was refused: %v", err)
	}
	err = CheckServable(*cfg, Handshake{Version: "99.0.0", Capabilities: []string{CapabilityReviewMode}})
	if err == nil || !strings.Contains(err.Error(), "inspection_budget_bytes") {
		t.Errorf("the budget was served to a build that does not report it: %v", err)
	}
	if err := CheckServable(*pgLane(), Handshake{Capabilities: nil}); err != nil {
		t.Errorf("a document without the budget was refused to an old build: %v", err)
	}
}

// budgetTestUpstream answers each call with an empty message. A call reads
// one byte, reports it on arrived, and reads the rest only after proceed
// closes. The lane holds the call's message until the upstream reads it.
type budgetTestUpstream struct {
	addr    string
	arrived chan string
	proceed chan struct{}
	once    sync.Once
}

func startBudgetTestUpstream(t *testing.T) *budgetTestUpstream {
	t.Helper()
	up := &budgetTestUpstream{arrived: make(chan string, 4), proceed: make(chan struct{})}
	addr, stop := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			return
		}
		up.arrived <- r.URL.Path
		<-up.proceed
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(grpcTestFrame(0, nil))
		w.Header().Set("Grpc-Status", "0")
	}))
	t.Cleanup(stop)
	t.Cleanup(up.release)
	up.addr = addr
	return up
}

func (u *budgetTestUpstream) release() { u.once.Do(func() { close(u.proceed) }) }

// The path of the next call that reached the upstream, or "" when none
// does within wait.
func (u *budgetTestUpstream) next(wait time.Duration) string {
	select {
	case path := <-u.arrived:
		return path
	case <-time.After(wait):
		return ""
	}
}

// buildBudgetTestLane builds a lane of protocol under budget, with the
// descriptors and payload capture that make it hold messages.
func buildBudgetTestLane(t *testing.T, protocol, upstream string, budget *codecgrpc.Budget, sink audit.Sink) string {
	t.Helper()
	descriptors := writeGRPCTestDescriptors(t)
	if protocol == "spanner" {
		descriptors = writeSpannerTestDescriptors(t)
	}
	server, _, err := buildGRPCServer(lane{
		cfg: ListenerConfig{Name: protocol, Protocol: protocol, Listen: "127.0.0.1:0", Upstream: upstream,
			GRPC: &GRPCCodecConfig{Descriptors: DescriptorPaths{descriptors}, CapturePayload: true}},
		name:             protocol,
		inspectionBudget: budget,
	}, AuditConfig{}, sink, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	addr, stop := startGRPCTestServer(t, server)
	t.Cleanup(stop)
	return addr
}

// budgetTestCall is callOverLimitTestLane for a goroutine: each call has
// its own connection, so one call's flow control does not stop another. A
// call ends after 10 seconds at most.
func budgetTestCall(addr, path string, message []byte) (overLimitTestResult, error) {
	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	return budgetTestCallOn(transport, addr, path, message)
}

// budgetTestCallOn is budgetTestCall on the connections of transport.
func budgetTestCallOn(transport *http.Transport, addr, path string, message []byte) (overLimitTestResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+path, bytes.NewReader(grpcTestFrame(0, message)))
	if err != nil {
		return overLimitTestResult{}, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return overLimitTestResult{}, err
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	h := resp.Trailer
	if h.Get("Grpc-Status") == "" {
		h = resp.Header
	}
	return overLimitTestResult{status: h.Get("Grpc-Status"), message: codecgrpc.DecodeMessage(h.Get("Grpc-Message")),
		denied: h.Get("X-Hoop-Denied"), body: body}, nil
}

type budgetTestResult struct {
	got overLimitTestResult
	err error
}

func goBudgetTestCall(addr, path string, message []byte) <-chan budgetTestResult {
	out := make(chan budgetTestResult, 1)
	go func() {
		got, err := budgetTestCall(addr, path, message)
		out <- budgetTestResult{got, err}
	}()
	return out
}

func awaitBudgetTestCall(t *testing.T, name string, c <-chan budgetTestResult) overLimitTestResult {
	t.Helper()
	select {
	case r := <-c:
		if r.err != nil {
			t.Fatalf("%s: %v", name, r.err)
		}
		return r.got
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not end", name)
		return overLimitTestResult{}
	}
}

// Two calls, on a grpc lane and on a spanner lane, each send a 4 MiB
// message under one 6 MiB budget. The second waits while the first holds
// its message, and goes on once the first is forwarded.
func TestTwoLanesShareTheInspectionBudget(t *testing.T) {
	const budgetBytes = 6 << 20
	budget, err := codecgrpc.NewBudget(budgetBytes, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	up := startBudgetTestUpstream(t)
	grpcSink, spannerSink := newGRPCTestMemorySink(), newGRPCTestMemorySink()
	grpcLane := buildBudgetTestLane(t, "grpc", up.addr, budget, grpcSink)
	spannerLane := buildBudgetTestLane(t, "spanner", up.addr, budget, spannerSink)
	echo := marshalOverLimitTestMessage(strings.Repeat("a", 4<<20), "v")
	sql := budgetTestExecuteSQL(4 << 20)

	first := goBudgetTestCall(grpcLane, "/test.v1.Echo/Say", echo)
	if got := up.next(10 * time.Second); got != "/test.v1.Echo/Say" {
		t.Fatalf("the first call did not reach the upstream: %q", got)
	}
	if got := budget.InUse(); got != int64(len(echo)) {
		t.Fatalf("in use = %d while the first call is held, want %d", got, len(echo))
	}
	second := goBudgetTestCall(spannerLane, "/google.spanner.v1.Spanner/ExecuteSql", sql)
	if got := up.next(500 * time.Millisecond); got != "" {
		t.Fatalf("the second call reached the upstream while the budget was full: %q", got)
	}

	up.release()
	for name, c := range map[string]<-chan budgetTestResult{"the first call": first, "the second call": second} {
		if got := awaitBudgetTestCall(t, name, c); got.status != "0" {
			t.Errorf("%s ended %s %q, want OK", name, got.status, got.message)
		}
	}
	if got := up.next(5 * time.Second); got != "/google.spanner.v1.Spanner/ExecuteSql" {
		t.Errorf("the second call did not reach the upstream: %q", got)
	}
	waitForBudgetTestRelease(t, budget)
	for name, sink := range map[string]*grpcTestMemorySink{"grpc": grpcSink, "spanner": spannerSink} {
		if v := budgetTestViolations(sink); len(v) != 0 {
			t.Errorf("%s lane recorded violations: %+v", name, v)
		}
	}
}

// With a short wait, the second call is refused as RESOURCE_EXHAUSTED with
// `x-hoop-denied: limit` and a message that names the budget, and its
// lane records one inspection-limit violation. The first call is not
// touched.
func TestACallThatWaitsOutTheInspectionBudgetIsRefused(t *testing.T) {
	const budgetBytes = 6 << 20
	budget, err := codecgrpc.NewBudget(budgetBytes, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	up := startBudgetTestUpstream(t)
	grpcSink, spannerSink := newGRPCTestMemorySink(), newGRPCTestMemorySink()
	grpcLane := buildBudgetTestLane(t, "grpc", up.addr, budget, grpcSink)
	spannerLane := buildBudgetTestLane(t, "spanner", up.addr, budget, spannerSink)
	echo := marshalOverLimitTestMessage(strings.Repeat("a", 4<<20), "v")
	sql := budgetTestExecuteSQL(4 << 20)

	first := goBudgetTestCall(grpcLane, "/test.v1.Echo/Say", echo)
	if got := up.next(10 * time.Second); got != "/test.v1.Echo/Say" {
		t.Fatalf("the first call did not reach the upstream: %q", got)
	}
	got, err := budgetTestCall(spannerLane, "/google.spanner.v1.Spanner/ExecuteSql", sql)
	if err != nil {
		t.Fatal(err)
	}
	want := "message of " + strconv.Itoa(len(sql)) + " bytes waited 200ms for the 6291456-byte inspection budget"
	if got.status != "8" || got.message != want || got.denied != "limit" {
		t.Fatalf("refusal = %s %q denied %q, want 8 %q denied limit", got.status, got.message, got.denied, want)
	}

	up.release()
	if got := awaitBudgetTestCall(t, "the first call", first); got.status != "0" {
		t.Errorf("the first call ended %s %q, want OK", got.status, got.message)
	}
	waitForBudgetTestRelease(t, budget)

	select {
	case <-spannerSink.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the refused session end was not audited")
	}
	v := budgetTestViolations(spannerSink)
	if len(v) != 1 || v[0].Rule != grpcOverLimitRule || v[0].Message != want || v[0].Direction != inspect.FromClient {
		t.Fatalf("violations = %+v, want one %s violation %q", v, grpcOverLimitRule, want)
	}
	for _, e := range spannerSink.snapshot() {
		if e.Kind == audit.KindSessionEnd && e.DeniedCount != 1 {
			t.Errorf("session end denied_count = %d, want 1", e.DeniedCount)
		}
	}
	if v := budgetTestViolations(grpcSink); len(v) != 0 {
		t.Errorf("the first call recorded violations: %+v", v)
	}
}

// budgetTestExecuteSQL is an ExecuteSqlRequest whose SQL is about n bytes.
func budgetTestExecuteSQL(n int) []byte {
	sql := "SELECT '" + strings.Repeat("a", n) + "'"
	return append(binary.AppendUvarint([]byte{0x0a}, uint64(len(sql))), sql...)
}

func budgetTestViolations(sink *grpcTestMemorySink) []audit.Event {
	var out []audit.Event
	for _, e := range sink.snapshot() {
		if e.Kind == audit.KindViolation {
			out = append(out, e)
		}
	}
	return out
}

func waitForBudgetTestRelease(t *testing.T, budget *codecgrpc.Budget) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for budget.InUse() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("in use = %d after every call ended", budget.InUse())
		}
		time.Sleep(time.Millisecond)
	}
}

// Many calls on one client connection share a budget smaller than what
// they hold together. A call that waits for space does not read its
// request, and the lane's HTTP/2 windows keep such calls from taking the
// whole connection window: the calls that hold space finish, the waiting
// ones go on as space frees, and none waits out the budget. There are no
// more calls than the budget lets wait, so none is refused for that.
func TestCallsOnOneConnectionShareTheInspectionBudget(t *testing.T) {
	const messageBytes = 256 << 10
	budget, err := codecgrpc.NewBudget(4*messageBytes, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	calls := budget.MaxWaiters()
	upstream, stop := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(grpcTestFrame(0, nil))
		w.Header().Set("Grpc-Status", "0")
	}))
	t.Cleanup(stop)
	sink := newGRPCTestMemorySink()
	lane := buildBudgetTestLane(t, "grpc", upstream, budget, sink)
	message := marshalOverLimitTestMessage(strings.Repeat("a", messageBytes), "v")

	transport := grpcTestTransport()
	defer transport.CloseIdleConnections()
	var dials atomic.Int64
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return dialer.DialContext(ctx, network, addr)
	}
	// The first call opens the connection the others share.
	if got, err := budgetTestCallOn(transport, lane, "/test.v1.Echo/Say", message); err != nil || got.status != "0" {
		t.Fatalf("the first call: %+v, %v", got, err)
	}

	start := time.Now()
	results := make(chan budgetTestResult, calls)
	for range calls {
		go func() {
			got, err := budgetTestCallOn(transport, lane, "/test.v1.Echo/Say", message)
			results <- budgetTestResult{got, err}
		}()
	}
	failed, refused := 0, 0
	for range calls {
		r := <-results
		if r.err == nil && r.got.status == "0" {
			continue
		}
		if failed++; failed == 1 {
			t.Errorf("a call failed: %s %q, %v", r.got.status, r.got.message, r.err)
		}
		if r.got.denied == "limit" {
			refused++
		}
	}
	elapsed := time.Since(start)
	t.Logf("%d calls on one connection: %d failed, %d refused, in %s", calls, failed, refused, elapsed)
	if n := dials.Load(); n != 1 {
		t.Errorf("the calls used %d connections, want 1", n)
	}
	if elapsed >= budget.Wait() {
		t.Errorf("the calls took %s: a call waited out the budget", elapsed)
	}
	waitForBudgetTestRelease(t, budget)
	if v := budgetTestViolations(sink); len(v) != 0 {
		t.Errorf("%d violations, the first %+v", len(v), v[0])
	}
}
