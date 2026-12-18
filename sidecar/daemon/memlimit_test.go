package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
)

// Main applies the memory limit of the process. A test that boots through
// Main must not change the limit of the test binary, so here the setter
// only reads.
func TestMain(m *testing.M) {
	goMemoryLimit = func(int64) int64 { return debug.SetMemoryLimit(-1) }
	os.Exit(m.Run())
}

// cgroupTree writes files, keyed by path under cgroupRoot, into a test
// directory and returns it as the "/" applyMemoryLimit reads.
func cgroupTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(cgroupRoot), name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// procFile stands in for /proc/self/cgroup or /proc/self/mountinfo. A
// non-nil err fails the open; an empty body is a missing file.
func procFile(body string, err error) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		if err != nil {
			return nil, err
		}
		if body == "" {
			return nil, fs.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(body)), nil
	}
}

// mountLine is one /proc/self/mountinfo line.
func mountLine(root, point, fstype, super string) string {
	return "30 23 0:26 " + root + " " + point + " rw,nosuid,nodev,noexec,relatime shared:4 - " +
		fstype + " " + fstype + " " + super + "\n"
}

// recorder is a debug.SetMemoryLimit stand-in. current is what the runtime
// holds; set records every positive limit applied.
type recorder struct {
	current int64
	set     []int64
}

func (r *recorder) setMemoryLimit(limit int64) int64 {
	prev := r.current
	if limit >= 0 {
		r.current = limit
		r.set = append(r.set, limit)
	}
	return prev
}

func noEnv(string) string { return "" }

func TestApplyMemoryLimitFromCgroup(t *testing.T) {
	const gib = 1 << 30
	v1Unlimited := "9223372036854771712\n"
	cases := []struct {
		name      string
		self      string // /proc/self/cgroup; empty: missing
		selfErr   error  // the open of /proc/self/cgroup fails
		mountinfo string // /proc/self/mountinfo; empty: missing
		files     map[string]string
		cgroup    int64  // the limit applied; zero: none
		file      string // where cgroup comes from, under cgroupRoot
		reason    string // why none applies, unless the case fails
		fails     bool
		skipped   int // limit files skipped as unreadable
	}{
		{name: "v2 number", files: map[string]string{"memory.max": "1073741824\n"},
			cgroup: gib, file: "memory.max"},
		{name: "v2 max", files: map[string]string{"memory.max": "max\n"}, reason: noLimitConfigured},
		// v2 wins: a v1 file beside it is not consulted.
		{name: "v2 max with v1 limit", files: map[string]string{
			"memory.max": "max\n", "memory/memory.limit_in_bytes": "1073741824\n"}, reason: noLimitConfigured},
		{name: "v2 number with smaller v1 number", files: map[string]string{
			"memory.max": "2147483648\n", "memory/memory.limit_in_bytes": "1073741824\n"},
			cgroup: 2 * gib, file: "memory.max"},
		{name: "v1 number", files: map[string]string{"memory/memory.limit_in_bytes": "1073741824\n"},
			cgroup: gib, file: "memory/memory.limit_in_bytes"},
		{name: "v1 unlimited sentinel", files: map[string]string{
			"memory/memory.limit_in_bytes": v1Unlimited}, reason: noLimitConfigured},
		{name: "largest limit", files: map[string]string{"memory.max": "4611686018427387903\n"},
			cgroup: 1<<62 - 1, file: "memory.max"},
		{name: "smallest unlimited", files: map[string]string{"memory.max": "4611686018427387904\n"},
			reason: noLimitConfigured},
		{name: "missing files", files: map[string]string{"cpu.max": "max 100000\n"}, reason: noLimitFile},
		{name: "v2 zero", files: map[string]string{"memory.max": "0\n"}, fails: true},
		// 90% of 50 bytes is 0, and SetMemoryLimit(0) would stop the process.
		{name: "v2 below 100 bytes", files: map[string]string{"memory.max": "50\n"}, fails: true},
		{name: "v2 garbage", files: map[string]string{"memory.max": "lots\n"}, fails: true},
		{name: "v2 empty", files: map[string]string{"memory.max": ""}, fails: true},
		{name: "v2 too long", files: map[string]string{"memory.max": strings.Repeat("1", 100)}, fails: true},
		{name: "v2 is a directory", files: map[string]string{"memory.max/limit": "1073741824\n"}, fails: true},
		{name: "v1 garbage", files: map[string]string{"memory/memory.limit_in_bytes": "-1\n"}, fails: true},
		{name: "v1 overflow", files: map[string]string{
			"memory/memory.limit_in_bytes": "99999999999999999999\n"}, fails: true},

		// The cgroup of the process, from /proc/self/cgroup.
		{name: "v2 nested, parent smaller", self: "0::/kubepods/pod1/ctr\n", files: map[string]string{
			"kubepods/pod1/ctr/memory.max": "2147483648\n", "kubepods/pod1/memory.max": "1073741824\n",
			"kubepods/memory.max": "max\n"},
			cgroup: gib, file: "kubepods/pod1/memory.max"},
		{name: "v2 nested, own smaller", self: "0::/kubepods/pod1/ctr\n", files: map[string]string{
			"kubepods/pod1/ctr/memory.max": "536870912\n", "kubepods/pod1/memory.max": "1073741824\n"},
			cgroup: gib / 2, file: "kubepods/pod1/ctr/memory.max"},
		{name: "v2 nested, no limit", self: "0::/system.slice/x.service\n", files: map[string]string{
			"system.slice/x.service/memory.max": "max\n", "system.slice/memory.max": "max\n"},
			reason: noLimitConfigured},
		{name: "v1 memory line", self: "12:cpuset:/kubepods/pod1\n9:memory:/kubepods/pod1\n" +
			"1:name=systemd:/kubepods/pod1\n", files: map[string]string{
			"memory/kubepods/pod1/memory.limit_in_bytes": "1073741824\n",
			"memory/memory.limit_in_bytes":               v1Unlimited},
			cgroup: gib, file: "memory/kubepods/pod1/memory.limit_in_bytes"},
		// A v1 container sees its own cgroup at the mount, not at its path.
		{name: "v1 path not mounted", self: "9:cpu,memory:/kubepods/pod1/ctr\n", files: map[string]string{
			"memory/memory.limit_in_bytes": "1073741824\n"},
			cgroup: gib, file: "memory/memory.limit_in_bytes"},
		// Hybrid: the unified hierarchy has no memory controller.
		{name: "hybrid", self: "9:memory:/a\n0::/a\n", files: map[string]string{
			"unified/a/cgroup.procs": "1\n", "memory/a/memory.limit_in_bytes": "1073741824\n"},
			cgroup: gib, file: "memory/a/memory.limit_in_bytes"},
		// Read, but no usable path: the root files are not its ancestor.
		{name: "malformed self", self: "garbage\n0:/a\n", files: map[string]string{
			"memory.max": "1073741824\n", "a/memory.max": "536870912\n"},
			reason: noLimitPathUnusable},
		{name: "self outside the namespace", self: "0::/../..\n", files: map[string]string{
			"memory.max": "1073741824\n"},
			reason: noLimitPathUnusable},
		{name: "self too long", self: "0::/a\n" + strings.Repeat("#", selfCgroupMax), files: map[string]string{
			"memory.max": "1073741824\n", "a/memory.max": "536870912\n"},
			reason: noLimitPathUnusable},
		{name: "self without memory", self: "1:name=systemd:/a\n", files: map[string]string{
			"memory/memory.limit_in_bytes": "1073741824\n"},
			reason: noLimitPathUnusable},
		// Not opened: only the root files are left.
		{name: "self not permitted", selfErr: fs.ErrPermission, files: map[string]string{
			"memory.max": "1073741824\n"},
			cgroup: gib, file: "memory.max"},
		{name: "self open fails", selfErr: errors.New("input/output error"), files: map[string]string{
			"memory.max": "1073741824\n"}, fails: true},

		// A bad file in the walk is skipped; the readable ones decide.
		{name: "v2 bad ancestor", self: "0::/kubepods/pod1/ctr\n", files: map[string]string{
			"kubepods/pod1/ctr/memory.max": "536870912\n", "kubepods/pod1/memory.max": "lots\n",
			"kubepods/memory.max": "1073741824\n"},
			cgroup: gib / 2, file: "kubepods/pod1/ctr/memory.max", skipped: 1},
		{name: "v2 bad own file", self: "0::/kubepods/pod1\n", files: map[string]string{
			"kubepods/pod1/memory.max/x": "1\n", "kubepods/memory.max": "1073741824\n"},
			cgroup: gib, file: "kubepods/memory.max", skipped: 1},
		{name: "v2 bad ancestor, others max", self: "0::/a\n", files: map[string]string{
			"a/memory.max": "max\n", "memory.max": "-5\n"},
			reason: noLimitConfigured, skipped: 1},
		{name: "v2 every file bad", self: "0::/a\n", files: map[string]string{
			"a/memory.max": "lots\n", "memory.max": "0\n"}, fails: true},

		// The mounts, from /proc/self/mountinfo.
		{name: "v1 comounted", self: "4:cpu,memory:/kubepods/pod1\n",
			mountinfo: mountLine("/", "/sys/fs/cgroup", "tmpfs", "rw,mode=755") +
				mountLine("/", "/sys/fs/cgroup/cpu,memory", "cgroup", "rw,cpu,memory"),
			files: map[string]string{
				"cpu,memory/kubepods/pod1/memory.limit_in_bytes": "1073741824\n",
				"cpu,memory/memory.limit_in_bytes":               v1Unlimited},
			cgroup: gib, file: "cpu,memory/kubepods/pod1/memory.limit_in_bytes"},
		{name: "v1 at the cgroup root", self: "9:memory:/a\n",
			mountinfo: mountLine("/", "/sys/fs/cgroup", "cgroup", "rw,memory"),
			files:     map[string]string{"a/memory.limit_in_bytes": "1073741824\n"},
			cgroup:    gib, file: "a/memory.limit_in_bytes"},
		{name: "v1 mount point escaped", self: "9:memory:/a\n",
			mountinfo: mountLine("/", `/sys/fs/cgroup/mem\040ory`, "cgroup", "rw,memory"),
			files:     map[string]string{"mem ory/a/memory.limit_in_bytes": "1073741824\n"},
			cgroup:    gib, file: "mem ory/a/memory.limit_in_bytes"},
		// The mount point shows the cgroup of the pod; its parents are not
		// visible, and its path is not under the mount point.
		{name: "v2 mount root deeper", self: "0::/kubepods/pod1/ctr\n",
			mountinfo: mountLine("/kubepods/pod1", "/sys/fs/cgroup", "cgroup2", "rw"),
			files: map[string]string{
				"ctr/memory.max": "536870912\n", "memory.max": "1073741824\n",
				"kubepods/pod1/ctr/memory.max": "268435456\n"},
			cgroup: gib / 2, file: "ctr/memory.max"},
		// The mount point shows the parent of the namespace root: the limit
		// there is not the limit of the process.
		{name: "v2 mount root above the namespace", self: "0::/\n",
			mountinfo: mountLine("/..", "/sys/fs/cgroup", "cgroup2", "rw"),
			files:     map[string]string{"memory.max": "1073741824\n"},
			reason:    noLimitPathUnusable},
		{name: "v2 mount root beside the path", self: "0::/a\n",
			mountinfo: mountLine("/b", "/sys/fs/cgroup", "cgroup2", "rw"),
			files:     map[string]string{"memory.max": "1073741824\n", "a/memory.max": "536870912\n"},
			reason:    noLimitPathUnusable},
		// Of two mounts that show the path, the one that shows more of its
		// ancestors wins.
		{name: "v2 two mounts", self: "0::/a/b\n",
			mountinfo: mountLine("/a/b", "/sys/fs/cgroup/inner", "cgroup2", "rw") +
				mountLine("/", "/sys/fs/cgroup", "cgroup2", "rw"),
			files: map[string]string{
				"inner/memory.max": "2147483648\n", "a/b/memory.max": "2147483648\n",
				"a/memory.max": "1073741824\n"},
			cgroup: gib, file: "a/memory.max"},
		{name: "hybrid from mountinfo", self: "9:memory:/a\n0::/a\n",
			mountinfo: mountLine("/", "/sys/fs/cgroup/unified", "cgroup2", "rw") +
				mountLine("/", "/sys/fs/cgroup/memory", "cgroup", "rw,memory"),
			files: map[string]string{
				"unified/a/cgroup.procs": "1\n", "memory/a/memory.limit_in_bytes": "1073741824\n"},
			cgroup: gib, file: "memory/a/memory.limit_in_bytes"},
		{name: "no cgroup mount", self: "0::/a\n",
			mountinfo: mountLine("/", "/sys", "sysfs", "rw"),
			files:     map[string]string{"a/memory.max": "1073741824\n"},
			reason:    noLimitFile},
		{name: "self not permitted, v1 comounted", selfErr: fs.ErrPermission,
			mountinfo: mountLine("/", "/sys/fs/cgroup/cpu,memory", "cgroup", "rw,cpu,memory"),
			files:     map[string]string{"cpu,memory/memory.limit_in_bytes": "1073741824\n"},
			cgroup:    gib, file: "cpu,memory/memory.limit_in_bytes"},
		// A cut list can miss the cgroup mounts: the usual mount points apply.
		{name: "mountinfo too long", self: "0::/a\n",
			mountinfo: strings.Repeat("#", mountinfoMax+1),
			files:     map[string]string{"a/memory.max": "1073741824\n"},
			cgroup:    gib, file: "a/memory.max"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{current: math.MaxInt64}
			root := os.DirFS(cgroupTree(t, tc.files))
			got, err := applyMemoryLimit(root, procFile(tc.self, tc.selfErr), procFile(tc.mountinfo, nil),
				noEnv, rec.setMemoryLimit)
			if tc.fails != (err != nil) {
				t.Fatalf("error = %v, want error %v", err, tc.fails)
			}
			if errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("error = %v, want a read or parse error", err)
			}
			if len(got.skipped) != tc.skipped {
				t.Fatalf("skipped %v, want %d files", got.skipped, tc.skipped)
			}
			if tc.cgroup == 0 {
				if got.source != memLimitNone || got.reason != tc.reason || len(rec.set) != 0 {
					t.Fatalf("got %+v, set %v; want source none, reason %q, no limit set",
						got, rec.set, tc.reason)
				}
				return
			}
			want := memLimit{source: memLimitFromCgroup, bytes: tc.cgroup / 100 * 90,
				cgroup: tc.cgroup, file: cgroupRoot + "/" + tc.file, skipped: got.skipped}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			if len(rec.set) != 1 || rec.set[0] != want.bytes {
				t.Fatalf("set %v, want [%d]", rec.set, want.bytes)
			}
		})
	}
}

// The runtime applies GOMEMLIMIT before main; the cgroup must not replace it.
func TestApplyMemoryLimitGOMEMLIMITWins(t *testing.T) {
	root := os.DirFS(cgroupTree(t, map[string]string{"memory.max": "1073741824\n"}))
	env := func(k string) string {
		if k == "GOMEMLIMIT" {
			return "512MiB"
		}
		return ""
	}
	rec := &recorder{current: 512 << 20}
	got, err := applyMemoryLimit(root, procFile("0::/\n", nil), procFile("", nil), env, rec.setMemoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	want := memLimit{source: memLimitFromEnv, bytes: 512 << 20, env: "512MiB"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if len(rec.set) != 0 || rec.current != 512<<20 {
		t.Fatalf("set %v, limit now %d; want the runtime's limit unchanged", rec.set, rec.current)
	}
}

func TestLogMemLimit(t *testing.T) {
	cases := []struct {
		name  string
		got   memLimit
		err   error
		skips []map[string]any // the lines for skipped files, logged first
		want  map[string]any
	}{
		{name: "cgroup", got: memLimit{source: memLimitFromCgroup, bytes: 966367641,
			cgroup: 1073741824, file: "/sys/fs/cgroup/memory.max"},
			want: map[string]any{"level": "INFO", "msg": "go memory limit", "source": "cgroup",
				"bytes": json.Number("966367641"), "cgroup_limit_bytes": json.Number("1073741824"),
				"cgroup_file": "/sys/fs/cgroup/memory.max", "percent": json.Number("90")}},
		{name: "GOMEMLIMIT number", got: memLimit{source: memLimitFromEnv, bytes: 512 << 20, env: "512MiB"},
			want: map[string]any{"level": "INFO", "msg": "go memory limit", "source": "GOMEMLIMIT",
				"gomemlimit": "512MiB", "bytes": json.Number("536870912")}},
		{name: "GOMEMLIMIT off", got: memLimit{source: memLimitFromEnv, bytes: math.MaxInt64, env: "off"},
			want: map[string]any{"level": "INFO", "msg": "go memory limit", "source": "GOMEMLIMIT",
				"gomemlimit": "off", "limit": "off"}},
		{name: "none", got: memLimit{source: memLimitNone, reason: noLimitFile},
			want: map[string]any{"level": "INFO", "msg": "go memory limit", "source": "none",
				"reason": "no limit file found"}},
		{name: "path unusable", got: memLimit{source: memLimitNone, reason: noLimitPathUnusable},
			want: map[string]any{"level": "WARN", "msg": "go memory limit not set", "source": "none",
				"reason": "cgroup path unusable"}},
		{name: "cgroup with a skipped file", got: memLimit{source: memLimitFromCgroup, bytes: 966367641,
			cgroup: 1073741824, file: "/sys/fs/cgroup/memory.max",
			skipped: []error{errors.New("/sys/fs/cgroup/a/memory.max: not a memory limit: \"lots\"")}},
			skips: []map[string]any{{"level": "WARN", "msg": "cgroup memory limit file skipped",
				"error": "/sys/fs/cgroup/a/memory.max: not a memory limit: \"lots\""}},
			want: map[string]any{"level": "INFO", "msg": "go memory limit", "source": "cgroup",
				"bytes": json.Number("966367641"), "cgroup_limit_bytes": json.Number("1073741824"),
				"cgroup_file": "/sys/fs/cgroup/memory.max", "percent": json.Number("90")}},
		{name: "error", got: memLimit{source: memLimitNone}, err: errors.New("bad cgroup"),
			want: map[string]any{"level": "WARN", "msg": "go memory limit not set", "source": "none",
				"error": "bad cgroup"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logMemLimit(slog.New(slog.NewJSONHandler(&buf, nil)), tc.got, tc.err)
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
				t.Fatalf("logged %v, want %v", lines, want)
			}
		})
	}
}
