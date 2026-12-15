package daemon

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"

	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// A grpc or spanner lane holds each message whole while it inspects it.
// Many large messages at one time can use more memory than the container
// has, and the kernel kills the process (ENG-1445). One budget bounds the
// bytes that all these lanes hold together. Without inspection_budget_bytes
// the budget is this share of the cgroup memory limit. The other half holds
// the rest of the process: buffers, rendered statements, the Go runtime.
const inspectionBudgetPercent = 50

// Sources of the inspection budget, as the log line reports them.
const (
	budgetFromConfig = "config"
	budgetFromCgroup = "cgroup"
	budgetNone       = "none"
)

// inspectionBudget is the budget the grpc lanes share and where it came
// from.
type inspectionBudget struct {
	budget *codecgrpc.Budget // nil when source is none
	source string
	cgroup int64  // the cgroup limit; zero unless source is cgroup
	file   string // the file cgroup came from
	reason string // why source is none
	// skipped are the limit files the walk could not read or parse, kept
	// only when GOMEMLIMIT is set: applyMemoryLimit then does not read the
	// cgroup, so it does not log them.
	skipped []error
}

// newInspectionBudget returns the budget of configured bytes, or, when
// configured is zero, inspectionBudgetPercent of the cgroup memory limit
// of this process. With no cgroup limit there is no budget. root, openSelf,
// openMounts and getenv are the seams of applyMemoryLimit.
func newInspectionBudget(configured int64, root fs.FS, openSelf, openMounts func() (io.ReadCloser, error),
	getenv func(string) string) (inspectionBudget, error) {
	if configured > 0 {
		b, err := codecgrpc.NewBudget(configured, 0)
		return inspectionBudget{budget: b, source: budgetFromConfig}, err
	}
	limit, reason, err := processMemoryLimit(root, openSelf, openMounts)
	got := inspectionBudget{source: budgetNone, reason: reason}
	if getenv("GOMEMLIMIT") != "" {
		got.skipped = limit.skipped
	}
	if err != nil || limit.bytes == 0 {
		return got, err
	}
	b, err := codecgrpc.NewBudget(limit.bytes/100*inspectionBudgetPercent, 0)
	if err != nil {
		return got, fmt.Errorf("%s: memory limit of %d bytes is too small", limit.file, limit.bytes)
	}
	got.budget, got.source, got.cgroup, got.file = b, budgetFromCgroup, limit.bytes, limit.file
	return got, nil
}

// logInspectionBudget writes one line: INFO with the budget and its source,
// or WARN when the cgroup limit could not be read, as for the Go memory
// limit. Before it, it writes one WARN line for each file in got.skipped:
// applyMemoryLimit logs the limit files it skipped, and this logs them only
// when applyMemoryLimit did not read the cgroup.
func logInspectionBudget(log *slog.Logger, got inspectionBudget, err error) {
	logSkippedLimitFiles(log, got.skipped)
	const msg = "grpc inspection budget"
	source := slog.String("source", got.source)
	var attrs []slog.Attr
	switch {
	case err != nil:
		log.LogAttrs(context.Background(), slog.LevelWarn, msg+" not set", source, slog.String("error", err.Error()))
		return
	case got.budget == nil && got.reason == noLimitPathUnusable:
		log.LogAttrs(context.Background(), slog.LevelWarn, msg+" not set", source, slog.String("reason", got.reason))
		return
	case got.budget == nil:
		attrs = []slog.Attr{source, slog.String("reason", got.reason)}
	case got.source == budgetFromCgroup:
		attrs = []slog.Attr{source, slog.Int64("bytes", got.budget.Size()),
			slog.Int64("cgroup_limit_bytes", got.cgroup), slog.String("cgroup_file", got.file),
			slog.Int("percent", inspectionBudgetPercent), slog.Duration("wait", got.budget.Wait())}
	default:
		attrs = []slog.Attr{source, slog.Int64("bytes", got.budget.Size()), slog.Duration("wait", got.budget.Wait())}
	}
	log.LogAttrs(context.Background(), slog.LevelInfo, msg, attrs...)
}
