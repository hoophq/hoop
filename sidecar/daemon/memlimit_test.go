package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// cgroupDir writes files, keyed by path under the cgroup root, into a
// test directory and returns it as the root applyMemoryLimit reads.
func cgroupDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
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
	cases := []struct {
		name   string
		files  map[string]string
		cgroup int64 // zero: no limit applies
		fails  bool
	}{
		{name: "v2 number", files: map[string]string{"memory.max": "1073741824\n"}, cgroup: gib},
		{name: "v2 max", files: map[string]string{"memory.max": "max\n"}},
		// v2 wins: a v1 file beside it is not consulted.
		{name: "v2 max with v1 limit", files: map[string]string{
			"memory.max": "max\n", "memory/memory.limit_in_bytes": "1073741824\n"}},
		{name: "v1 number", files: map[string]string{"memory/memory.limit_in_bytes": "1073741824\n"}, cgroup: gib},
		{name: "v1 unlimited sentinel", files: map[string]string{
			"memory/memory.limit_in_bytes": "9223372036854771712\n"}},
		{name: "missing files", files: map[string]string{"cpu.max": "max 100000\n"}},
		{name: "v2 garbage", files: map[string]string{"memory.max": "lots\n"}, fails: true},
		{name: "v2 empty", files: map[string]string{"memory.max": ""}, fails: true},
		{name: "v1 garbage", files: map[string]string{"memory/memory.limit_in_bytes": "-1\n"}, fails: true},
		{name: "v1 overflow", files: map[string]string{
			"memory/memory.limit_in_bytes": "99999999999999999999\n"}, fails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{current: 1<<63 - 1}
			got, err := applyMemoryLimit(os.DirFS(cgroupDir(t, tc.files)), noEnv, rec.setMemoryLimit)
			if tc.fails != (err != nil) {
				t.Fatalf("error = %v, want error %v", err, tc.fails)
			}
			if tc.cgroup == 0 {
				if got.source != memLimitNone || len(rec.set) != 0 {
					t.Fatalf("got %+v, set %v; want source none and no limit set", got, rec.set)
				}
				return
			}
			want := tc.cgroup / 100 * 90
			if got.source != memLimitFromCgroup || got.bytes != want || got.cgroup != tc.cgroup {
				t.Fatalf("got %+v, want cgroup source, bytes %d, cgroup %d", got, want, tc.cgroup)
			}
			if len(rec.set) != 1 || rec.set[0] != want {
				t.Fatalf("set %v, want [%d]", rec.set, want)
			}
		})
	}
}

// The runtime applies GOMEMLIMIT before main; the cgroup must not replace it.
func TestApplyMemoryLimitGOMEMLIMITWins(t *testing.T) {
	root := os.DirFS(cgroupDir(t, map[string]string{"memory.max": "1073741824\n"}))
	env := func(k string) string {
		if k == "GOMEMLIMIT" {
			return "512MiB"
		}
		return ""
	}
	rec := &recorder{current: 512 << 20}
	got, err := applyMemoryLimit(root, env, rec.setMemoryLimit)
	if err != nil {
		t.Fatal(err)
	}
	if got.source != memLimitFromEnv || got.bytes != 512<<20 {
		t.Fatalf("got %+v, want GOMEMLIMIT source with the runtime's limit", got)
	}
	if len(rec.set) != 0 || rec.current != 512<<20 {
		t.Fatalf("set %v, limit now %d; want the runtime's limit unchanged", rec.set, rec.current)
	}
}
