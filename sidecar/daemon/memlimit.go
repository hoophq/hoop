package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

// The Go GC does not read the container limit. With no soft limit the heap
// grows to about twice the live data, and the kernel kills the process
// before the GC runs (ENG-1445). ApplyMemoryLimit sets the soft limit to
// this share of the cgroup limit, so the GC works harder near the limit
// instead. The 10% left over holds goroutine stacks, cgo and the memory the
// runtime has not returned yet.
const memLimitPercent = 90

const (
	// cgroupRoot is where the cgroup hierarchy is mounted.
	cgroupRoot = "/sys/fs/cgroup"
	// selfCgroupFile names the cgroup of this process, relative to
	// cgroupRoot.
	selfCgroupFile = "/proc/self/cgroup"
)

// Read bounds: a limit file holds one number, /proc/self/cgroup one short
// line per hierarchy. A file longer than its bound is not cgroupfs.
const (
	limitFileMax  = 64
	selfCgroupMax = 4 << 10
)

// cgroupUnlimited is the smallest value read as "no limit". cgroup v1 writes
// an unlimited memory.limit_in_bytes as the largest page-aligned int64
// (9223372036854771712), and no host has 4 EiB of memory.
const cgroupUnlimited = 1 << 62

// Sources of the soft memory limit, as the log line reports them.
const (
	memLimitFromCgroup = "cgroup"
	memLimitFromEnv    = "GOMEMLIMIT"
	memLimitNone       = "none"
)

// Why no cgroup limit applies, as the log line reports it.
const (
	noLimitConfigured   = "no limit configured"
	noLimitFile         = "no limit file found"
	noLimitPathUnusable = "cgroup path unusable"
)

// goMemoryLimit is debug.SetMemoryLimit. TestMain replaces it, so a test
// that boots through Main does not change the limit of the test process.
var goMemoryLimit = debug.SetMemoryLimit

// memLimit is the soft memory limit the process runs with and where it
// came from.
type memLimit struct {
	source  string
	bytes   int64   // the Go soft limit; zero when source is none
	cgroup  int64   // the cgroup limit it derives from; zero unless source is cgroup
	file    string  // the file cgroup was read from
	env     string  // GOMEMLIMIT as set; empty unless source is GOMEMLIMIT
	reason  string  // why source is none
	skipped []error // limit files the walk could not read or parse
}

// limitFile is the memory limit file of one cgroup version, and the
// directory under cgroupRoot its hierarchy is mounted at.
type limitFile struct{ mount, name string }

var (
	limitV2 = limitFile{mount: ".", name: "memory.max"}
	limitV1 = limitFile{mount: "memory", name: "memory.limit_in_bytes"}

	// rootWalks read the files at the root, for a process that cannot
	// open /proc/self/cgroup.
	rootWalks = []cgroupWalk{{file: limitV2, dir: "."}, {file: limitV1, dir: "."}}
)

// cgroupWalk reads file in dir, relative to the mount of file, and in each
// parent of dir up to the mount.
type cgroupWalk struct {
	file limitFile
	dir  string
}

// cgroupLimit is what a walk found.
type cgroupLimit struct {
	found   bool    // a readable limit file exists
	bytes   int64   // the smallest limit; zero when every file found says no limit
	file    string  // the file bytes came from
	skipped []error // files that exist but could not be read or parsed
}

// ApplyMemoryLimit sets the Go soft memory limit of the process to 90% of
// its cgroup memory limit, unless GOMEMLIMIT is set, and logs one line at
// cfg.LogLevel, plus one WARN line for each limit file it skipped. The entry
// points call it before Run. Run does not, so a program that embeds Run
// keeps its own limit.
func ApplyMemoryLimit(cfg *Config) {
	got, err := applyMemoryLimit(os.DirFS(cgroupRoot), openSelfCgroup, os.Getenv, goMemoryLimit)
	logMemLimit(jsonLogger(os.Stderr, cfg.LogLevel), got, err)
}

func openSelfCgroup() (io.ReadCloser, error) { return os.Open(selfCgroupFile) }

// applyMemoryLimit sets the Go soft memory limit from the cgroup memory
// limit of this process. It does nothing when GOMEMLIMIT is set, because the
// runtime has applied it before main. cgroup is cgroupRoot, openSelf opens
// /proc/self/cgroup and set is debug.SetMemoryLimit; they are seams for the
// tests.
func applyMemoryLimit(cgroup fs.FS, openSelf func() (io.ReadCloser, error),
	getenv func(string) string, set func(int64) int64) (memLimit, error) {
	if env := getenv("GOMEMLIMIT"); env != "" {
		// A negative argument reads the limit and does not change it.
		return memLimit{source: memLimitFromEnv, bytes: set(-1), env: env}, nil
	}
	self, ok, err := readSelfCgroup(openSelf)
	if err != nil {
		return memLimit{source: memLimitNone}, err
	}
	walks := rootWalks
	if ok {
		// The root files are not an ancestor of a cgroup outside the
		// namespace, so a path that cannot be used gives no limit.
		if walks = selfCgroupWalks(self); len(walks) == 0 {
			return memLimit{source: memLimitNone, reason: noLimitPathUnusable}, nil
		}
	}
	limit, err := cgroupMemoryLimit(cgroup, walks)
	got := memLimit{source: memLimitNone, skipped: limit.skipped}
	switch {
	case err != nil:
		return got, err
	case !limit.found:
		got.reason = noLimitFile
		return got, nil
	case limit.bytes == 0:
		got.reason = noLimitConfigured
		return got, nil
	}
	soft := limit.bytes / 100 * memLimitPercent
	if soft <= 0 {
		return got, fmt.Errorf("%s: memory limit of %d bytes is too small", limit.file, limit.bytes)
	}
	set(soft)
	got.source, got.bytes, got.cgroup, got.file = memLimitFromCgroup, soft, limit.bytes, limit.file
	return got, nil
}

// readSelfCgroup returns /proc/self/cgroup. ok is false when the file cannot
// be opened: it does not exist or the process may not read it. A file longer
// than selfCgroupMax is not cgroupfs: raw is nil and ok is true.
func readSelfCgroup(open func() (io.ReadCloser, error)) (raw []byte, ok bool, err error) {
	f, err := open()
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	raw, err = io.ReadAll(io.LimitReader(f, selfCgroupMax+1))
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", selfCgroupFile, err)
	}
	if len(raw) > selfCgroupMax {
		return nil, true, nil
	}
	return raw, true, nil
}

// cgroupMemoryLimit returns the memory limit the walks find: the smallest
// limit from the cgroup directory up to the mount, from memory.max under v2
// or memory/.../memory.limit_in_bytes under v1. The first walk that finds a
// limit file decides.
func cgroupMemoryLimit(cgroup fs.FS, walks []cgroupWalk) (cgroupLimit, error) {
	for _, w := range walks {
		got, err := smallestLimit(cgroup, w)
		if err != nil || got.found {
			return got, err
		}
	}
	return cgroupLimit{}, nil
}

// selfCgroupWalks returns the walks for the paths in /proc/self/cgroup:
// the v2 line "0::<path>" first, then the v1 line of the memory controller.
func selfCgroupWalks(self []byte) []cgroupWalk {
	var v2, v1 []cgroupWalk
	for line := range strings.SplitSeq(string(self), "\n") {
		id, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		controllers, p, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		dir, ok := cgroupDir(p)
		switch {
		case !ok:
		case id == "0" && controllers == "":
			v2 = append(v2, cgroupWalk{file: limitV2, dir: dir})
		case slices.Contains(strings.Split(controllers, ","), "memory"):
			v1 = append(v1, cgroupWalk{file: limitV1, dir: dir})
		}
	}
	return append(v2, v1...)
}

// cgroupDir turns an absolute cgroup path into a path under the mount. A
// path outside the cgroup namespace ("/../..") is not usable.
func cgroupDir(p string) (string, bool) {
	rel, ok := strings.CutPrefix(p, "/")
	if !ok {
		return "", false
	}
	if rel == "" {
		return ".", true
	}
	return rel, fs.ValidPath(rel)
}

// smallestLimit reads the limit file of w in w.dir and in each parent up to
// the mount, and returns the smallest limit. A file that cannot be read or
// parsed is skipped and reported in skipped, so one bad ancestor does not
// drop the limits of the others. When no file is readable and one is bad,
// it returns the errors.
func smallestLimit(cgroup fs.FS, w cgroupWalk) (cgroupLimit, error) {
	var got cgroupLimit
	for dir := w.dir; ; dir = path.Dir(dir) {
		name := path.Join(w.file.mount, dir, w.file.name)
		n, exists, err := readLimit(cgroup, name)
		switch {
		case err != nil:
			got.skipped = append(got.skipped, err)
		case exists:
			got.found = true
			if n > 0 && (got.bytes == 0 || n < got.bytes) {
				got.bytes, got.file = n, path.Join(cgroupRoot, name)
			}
		}
		if dir == "." {
			break
		}
	}
	if !got.found && len(got.skipped) > 0 {
		return cgroupLimit{}, errors.Join(got.skipped...)
	}
	return got, nil
}

// readLimit reads one limit file. n is zero when the file says no limit;
// exists is false when there is no file.
func readLimit(cgroup fs.FS, name string) (n int64, exists bool, err error) {
	f, err := cgroup.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limitFileMax+1))
	if err != nil {
		return 0, false, err
	}
	full := path.Join(cgroupRoot, name)
	if len(raw) > limitFileMax {
		return 0, false, fmt.Errorf("%s: longer than %d bytes, not a memory limit", full, limitFileMax)
	}
	value := string(bytes.TrimSpace(raw))
	if value == "max" {
		return 0, true, nil
	}
	n, err = strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 {
		return 0, false, fmt.Errorf("%s: not a memory limit: %q", full, value)
	}
	if n >= cgroupUnlimited {
		return 0, true, nil
	}
	return n, true, nil
}

// memLimitRecord is the log line for the outcome of applyMemoryLimit.
func memLimitRecord(got memLimit, err error) (slog.Level, string, []slog.Attr) {
	source := slog.String("source", got.source)
	switch {
	case err != nil:
		return slog.LevelWarn, "go memory limit not set", []slog.Attr{source, slog.String("error", err.Error())}
	case got.source == memLimitNone && got.reason == noLimitPathUnusable:
		return slog.LevelWarn, "go memory limit not set", []slog.Attr{source, slog.String("reason", got.reason)}
	case got.source == memLimitFromCgroup:
		return slog.LevelInfo, "go memory limit", []slog.Attr{source, slog.Int64("bytes", got.bytes),
			slog.Int64("cgroup_limit_bytes", got.cgroup), slog.String("cgroup_file", got.file),
			slog.Int("percent", memLimitPercent)}
	case got.source == memLimitFromEnv && got.bytes == math.MaxInt64:
		// The runtime holds no limit: GOMEMLIMIT=off or a value that large.
		return slog.LevelInfo, "go memory limit", []slog.Attr{source,
			slog.String("gomemlimit", got.env), slog.String("limit", "off")}
	case got.source == memLimitFromEnv:
		return slog.LevelInfo, "go memory limit", []slog.Attr{source,
			slog.String("gomemlimit", got.env), slog.Int64("bytes", got.bytes)}
	default:
		return slog.LevelInfo, "go memory limit", []slog.Attr{source, slog.String("reason", got.reason)}
	}
}

func logMemLimit(log *slog.Logger, got memLimit, err error) {
	for _, skip := range got.skipped {
		log.LogAttrs(context.Background(), slog.LevelWarn, "cgroup memory limit file skipped",
			slog.String("error", skip.Error()))
	}
	level, msg, attrs := memLimitRecord(got, err)
	log.LogAttrs(context.Background(), level, msg, attrs...)
}
