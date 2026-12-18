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
	// cgroupRoot is where the cgroup hierarchy is mounted when
	// /proc/self/mountinfo cannot be read.
	cgroupRoot = "/sys/fs/cgroup"
	// selfCgroupFile names the cgroup of this process in each hierarchy.
	selfCgroupFile = "/proc/self/cgroup"
	// selfMountinfoFile names where each hierarchy is mounted, and which
	// cgroup each mount shows at its mount point.
	selfMountinfoFile = "/proc/self/mountinfo"
)

// Read bounds: a limit file holds one number, /proc/self/cgroup one short
// line per hierarchy. A file longer than its bound is not cgroupfs.
// mountinfo holds one line per mount, and a host can have thousands.
const (
	limitFileMax  = 64
	selfCgroupMax = 4 << 10
	mountinfoMax  = 1 << 20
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

// The memory limit file of each cgroup version.
const (
	limitV2 = "memory.max"
	limitV1 = "memory.limit_in_bytes"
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

// cgroupMount is one mount of a cgroup hierarchy. dir is the mount point,
// relative to "/". root is the cgroup dir shows, as a path in the cgroup
// namespace of the process: "/" for the namespace root, "/.." for its
// parent.
type cgroupMount struct{ dir, root string }

// cgroupMounts are the mounts of the hierarchies that hold a memory limit:
// cgroup2, and cgroup v1 with the memory controller.
type cgroupMounts struct{ v2, v1 []cgroupMount }

// defaultMounts are the usual mount points, for a process that cannot read
// /proc/self/mountinfo. Their root is unknown; "/" reads the mount as the
// namespace root, which is what a container with its own cgroup namespace
// sees.
var defaultMounts = cgroupMounts{
	v2: []cgroupMount{{dir: cgroupRoot[1:], root: "/"}},
	v1: []cgroupMount{{dir: cgroupRoot[1:] + "/memory", root: "/"}},
}

// cgroupWalk reads the limit file name in dir, relative to mount, and in
// each parent of dir up to mount.
type cgroupWalk struct {
	mount, dir, name string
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
	got, err := applyMemoryLimit(os.DirFS("/"), openFile(selfCgroupFile), openFile(selfMountinfoFile),
		os.Getenv, goMemoryLimit)
	logMemLimit(jsonLogger(os.Stderr, cfg.LogLevel), got, err)
}

func openFile(name string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return os.Open(name) }
}

// applyMemoryLimit sets the Go soft memory limit from the cgroup memory
// limit of this process. It does nothing when GOMEMLIMIT is set, because the
// runtime has applied it before main. root is "/", openSelf opens
// /proc/self/cgroup, openMounts /proc/self/mountinfo and set is
// debug.SetMemoryLimit; they are seams for the tests.
func applyMemoryLimit(root fs.FS, openSelf, openMounts func() (io.ReadCloser, error),
	getenv func(string) string, set func(int64) int64) (memLimit, error) {
	if env := getenv("GOMEMLIMIT"); env != "" {
		// A negative argument reads the limit and does not change it.
		return memLimit{source: memLimitFromEnv, bytes: set(-1), env: env}, nil
	}
	limit, reason, err := processMemoryLimit(root, openSelf, openMounts)
	got := memLimit{source: memLimitNone, reason: reason, skipped: limit.skipped}
	if err != nil || limit.bytes == 0 {
		return got, err
	}
	soft := limit.bytes / 100 * memLimitPercent
	if soft <= 0 {
		return got, fmt.Errorf("%s: memory limit of %d bytes is too small", limit.file, limit.bytes)
	}
	set(soft)
	got.source, got.bytes, got.cgroup, got.file = memLimitFromCgroup, soft, limit.bytes, limit.file
	return got, nil
}

// processMemoryLimit reads the cgroup memory limit of this process. root,
// openSelf and openMounts are the seams of applyMemoryLimit. When no limit
// applies, limit.bytes is zero and reason tells why.
func processMemoryLimit(root fs.FS, openSelf, openMounts func() (io.ReadCloser, error)) (
	limit cgroupLimit, reason string, err error) {
	self, selfOpened, selfWhole, err := readProcFile(openSelf, selfCgroupFile, selfCgroupMax)
	if err != nil {
		return cgroupLimit{}, "", err
	}
	mounts, err := readMounts(openMounts)
	if err != nil {
		return cgroupLimit{}, "", err
	}
	walks := rootWalks(mounts)
	if selfOpened {
		// The root files are not an ancestor of a cgroup no mount shows, so
		// a path that cannot be used gives no limit. A file too long is not
		// cgroupfs and holds no usable path.
		if !selfWhole {
			self = nil
		}
		var none string
		if walks, none = selfCgroupWalks(self, mounts); len(walks) == 0 {
			return cgroupLimit{}, none, nil
		}
	}
	limit, err = cgroupMemoryLimit(root, walks)
	switch {
	case err != nil:
	case !limit.found:
		reason = noLimitFile
	case limit.bytes == 0:
		reason = noLimitConfigured
	}
	return limit, reason, err
}

// readProcFile reads a file under /proc/self. opened is false when the
// file cannot be opened: it does not exist or the process may not read it.
// whole is false when the file is longer than limit; raw is then a prefix.
func readProcFile(open func() (io.ReadCloser, error), name string, limit int64) (
	raw []byte, opened, whole bool, err error) {
	f, err := open()
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	raw, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, false, false, fmt.Errorf("%s: %w", name, err)
	}
	return raw, true, int64(len(raw)) <= limit, nil
}

// readMounts returns the cgroup mounts in /proc/self/mountinfo, or
// defaultMounts when the file cannot be opened or is longer than
// mountinfoMax: a cut list can miss the cgroup mounts.
func readMounts(open func() (io.ReadCloser, error)) (cgroupMounts, error) {
	raw, opened, whole, err := readProcFile(open, selfMountinfoFile, mountinfoMax)
	if err != nil || !opened || !whole {
		return defaultMounts, err
	}
	return parseMountinfo(raw), nil
}

// parseMountinfo returns the cgroup2 mounts and the cgroup v1 mounts with
// the memory controller, whatever their mount point: a v1 controller can be
// comounted ("cpu,memory") or mounted at the cgroup root. A line is
//
//	id parent major:minor root mountpoint options [optional...] - fstype source superoptions
func parseMountinfo(raw []byte) cgroupMounts {
	var mounts cgroupMounts
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Split(line, " ")
		sep := slices.Index(fields, "-")
		if sep < 6 || len(fields) < sep+4 {
			continue
		}
		dir, ok := strings.CutPrefix(unescapeMountinfo(fields[4]), "/")
		if !ok {
			continue
		}
		if dir == "" {
			dir = "."
		}
		if !fs.ValidPath(dir) {
			continue
		}
		m := cgroupMount{dir: dir, root: unescapeMountinfo(fields[3])}
		switch fstype, super := fields[sep+1], fields[sep+3]; {
		case fstype == "cgroup2":
			mounts.v2 = append(mounts.v2, m)
		case fstype == "cgroup" && slices.Contains(strings.Split(super, ","), "memory"):
			mounts.v1 = append(mounts.v1, m)
		}
	}
	return mounts
}

// unescapeMountinfo undoes the octal escapes ("\040") the kernel writes
// for a space, tab, newline or backslash in a path.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// rootWalks read the files at each mount point, for a process that cannot
// open /proc/self/cgroup.
func rootWalks(mounts cgroupMounts) []cgroupWalk {
	var walks []cgroupWalk
	for _, m := range mounts.v2 {
		walks = append(walks, cgroupWalk{mount: m.dir, dir: ".", name: limitV2})
	}
	for _, m := range mounts.v1 {
		walks = append(walks, cgroupWalk{mount: m.dir, dir: ".", name: limitV1})
	}
	return walks
}

// cgroupMemoryLimit returns the memory limit the walks find: the smallest
// limit from the cgroup directory up to the mount, from memory.max under v2
// or memory.limit_in_bytes under v1. The first walk that finds a limit file
// decides.
func cgroupMemoryLimit(root fs.FS, walks []cgroupWalk) (cgroupLimit, error) {
	for _, w := range walks {
		got, err := smallestLimit(root, w)
		if err != nil || got.found {
			return got, err
		}
	}
	return cgroupLimit{}, nil
}

// selfCgroupWalks returns the walks for the paths in /proc/self/cgroup:
// the v2 line "0::<path>" first, then the v1 line of the memory controller,
// each in the mount of its hierarchy that shows the path. With no walk,
// reason says why: a hierarchy has no mount, or a path is missing or no
// mount shows it.
func selfCgroupWalks(self []byte, mounts cgroupMounts) (walks []cgroupWalk, reason string) {
	var v2, v1 []cgroupWalk
	unmounted, unusable := false, false
	add := func(walks []cgroupWalk, mounts []cgroupMount, p, name string) []cgroupWalk {
		if len(mounts) == 0 {
			unmounted = true
			return walks
		}
		m, dir, ok := cgroupDir(mounts, p)
		if !ok {
			unusable = true
			return walks
		}
		return append(walks, cgroupWalk{mount: m.dir, dir: dir, name: name})
	}
	for line := range strings.SplitSeq(string(self), "\n") {
		id, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		controllers, p, ok := strings.Cut(rest, ":")
		switch {
		case !ok:
		case id == "0" && controllers == "":
			v2 = add(v2, mounts.v2, p, limitV2)
		case slices.Contains(strings.Split(controllers, ","), "memory"):
			v1 = add(v1, mounts.v1, p, limitV1)
		}
	}
	if walks = append(v2, v1...); len(walks) == 0 && unmounted && !unusable {
		return nil, noLimitFile
	}
	return walks, noLimitPathUnusable
}

// cgroupDir returns the mount that shows the cgroup path p, and the
// directory of p under it. A mount shows p when its root is p or an
// ancestor of p; when more than one does, the one with the most ancestors
// of p wins. ok is false when no mount shows p: p is outside the namespace
// ("/../.."), or each mount is rooted below or beside it.
func cgroupDir(mounts []cgroupMount, p string) (m cgroupMount, dir string, ok bool) {
	for _, c := range mounts {
		rel, in := underRoot(p, c.root)
		if in && (!ok || len(c.root) < len(m.root)) {
			m, dir, ok = c, rel, true
		}
	}
	return m, dir, ok
}

// underRoot returns p relative to root. Both are cgroup paths as the kernel
// writes them, so they are compared as written: path.Clean("/..") is "/".
func underRoot(p, root string) (string, bool) {
	if p == root {
		return ".", true
	}
	prefix := root
	if prefix != "/" {
		prefix += "/"
	}
	rel, ok := strings.CutPrefix(p, prefix)
	return rel, ok && fs.ValidPath(rel)
}

// smallestLimit reads the limit file of w in w.dir and in each parent up to
// the mount, and returns the smallest limit. A file that cannot be read or
// parsed is skipped and reported in skipped, so one bad ancestor does not
// drop the limits of the others. When no file is readable and one is bad,
// it returns the errors.
func smallestLimit(root fs.FS, w cgroupWalk) (cgroupLimit, error) {
	var got cgroupLimit
	for dir := w.dir; ; dir = path.Dir(dir) {
		name := path.Join(w.mount, dir, w.name)
		n, exists, err := readLimit(root, name)
		switch {
		case err != nil:
			got.skipped = append(got.skipped, err)
		case exists:
			got.found = true
			if n > 0 && (got.bytes == 0 || n < got.bytes) {
				got.bytes, got.file = n, "/"+name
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

// readLimit reads one limit file, name relative to "/". n is zero when the
// file says no limit; exists is false when there is no file.
func readLimit(root fs.FS, name string) (n int64, exists bool, err error) {
	f, err := root.Open(name)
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
	full := "/" + name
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
	logSkippedLimitFiles(log, got.skipped)
	level, msg, attrs := memLimitRecord(got, err)
	log.LogAttrs(context.Background(), level, msg, attrs...)
}

// logSkippedLimitFiles writes one WARN line for each limit file the cgroup
// walk skipped.
func logSkippedLimitFiles(log *slog.Logger, skipped []error) {
	for _, skip := range skipped {
		log.LogAttrs(context.Background(), slog.LevelWarn, "cgroup memory limit file skipped",
			slog.String("error", skip.Error()))
	}
}
