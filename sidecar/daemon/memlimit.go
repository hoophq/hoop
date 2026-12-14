package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
)

// The Go GC does not read the container limit. With no soft limit the heap
// grows to about twice the live data, and the kernel kills the process
// before the GC runs (ENG-1445). Run sets the soft limit to this share of
// the cgroup limit, so the GC works harder near the limit instead. The 10%
// left over holds goroutine stacks, cgo and the memory the runtime has not
// returned yet.
const memLimitPercent = 90

// cgroupRoot is where a container sees its own cgroup.
const cgroupRoot = "/sys/fs/cgroup"

// cgroupUnlimited is the smallest value read as "no limit". cgroup v1 writes
// an unlimited memory.limit_in_bytes as the largest page-aligned int64
// (9223372036854771712), and no host has 4 EiB of memory.
const cgroupUnlimited = 1 << 62

// Sources of the soft memory limit, as the start log line reports them.
const (
	memLimitFromCgroup = "cgroup"
	memLimitFromEnv    = "GOMEMLIMIT"
	memLimitNone       = "none"
)

// memLimit is the soft memory limit the process runs with and where it
// came from.
type memLimit struct {
	source string
	bytes  int64 // the Go soft limit; zero when source is none
	cgroup int64 // the cgroup limit it derives from; zero unless source is cgroup
}

// applyMemoryLimit sets the Go soft memory limit from the cgroup memory
// limit under cgroup. It does nothing when GOMEMLIMIT is set, because the
// runtime has applied it before main. set is debug.SetMemoryLimit; the
// arguments are seams for the tests.
func applyMemoryLimit(cgroup fs.FS, getenv func(string) string, set func(int64) int64) (memLimit, error) {
	if getenv("GOMEMLIMIT") != "" {
		// A negative argument reads the limit and does not change it.
		return memLimit{source: memLimitFromEnv, bytes: set(-1)}, nil
	}
	limit, ok, err := cgroupMemoryLimit(cgroup)
	if err != nil || !ok {
		return memLimit{source: memLimitNone}, err
	}
	soft := limit / 100 * memLimitPercent
	set(soft)
	return memLimit{source: memLimitFromCgroup, bytes: soft, cgroup: limit}, nil
}

// cgroupMemoryLimit reads the memory limit of the cgroup mounted at the
// root of cgroup: memory.max under v2, memory/memory.limit_in_bytes under
// v1. ok is false when neither file exists or the file says "no limit".
func cgroupMemoryLimit(cgroup fs.FS) (limit int64, ok bool, err error) {
	for _, name := range []string{"memory.max", "memory/memory.limit_in_bytes"} {
		raw, err := fs.ReadFile(cgroup, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		value := string(bytes.TrimSpace(raw))
		if value == "max" {
			return 0, false, nil
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n <= 0 {
			return 0, false, fmt.Errorf("%s/%s: not a memory limit: %q", cgroupRoot, name, value)
		}
		if n >= cgroupUnlimited {
			return 0, false, nil
		}
		return n, true, nil
	}
	return 0, false, nil
}

// setMemoryLimit applies the soft memory limit for this process and logs
// one line that names its value and source.
func setMemoryLimit(log *slog.Logger) {
	got, err := applyMemoryLimit(os.DirFS(cgroupRoot), os.Getenv, debug.SetMemoryLimit)
	switch {
	case err != nil:
		log.Warn("go memory limit not set", "source", got.source, "error", err)
	case got.source == memLimitFromCgroup:
		log.Info("go memory limit", "source", got.source, "bytes", got.bytes,
			"cgroup_limit_bytes", got.cgroup, "percent", memLimitPercent)
	case got.source == memLimitFromEnv && got.bytes == math.MaxInt64:
		// GOMEMLIMIT=off, the runtime default.
		log.Info("go memory limit", "source", got.source, "bytes", "off")
	case got.source == memLimitFromEnv:
		log.Info("go memory limit", "source", got.source, "bytes", got.bytes)
	default:
		log.Info("go memory limit", "source", got.source)
	}
}
