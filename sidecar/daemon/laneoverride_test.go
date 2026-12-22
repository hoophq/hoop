package daemon

import (
	"slices"
	"testing"
)

func TestLaneOverrideProblemsNeedNoAction(t *testing.T) {
	if p := LaneOverrideProblems(&LaneAnalyzerConfig{MaxCalls: 50, Send: SendRefuse}, "appdb"); len(p) != 0 {
		t.Errorf("an override-only block was refused: %v", p)
	}
	got := LaneOverrideProblems(&LaneAnalyzerConfig{MaxCalls: -5, SpendApprovalOn: "later"}, "appdb")
	want := []string{
		"appdb: analyzer block: max_calls is negative",
		`appdb: analyzer block: unknown spend_approval_on "later" (forward or accepted)`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAnUnknownSpendApprovalOnIsReportedOnce(t *testing.T) {
	p := validateLaneBlock(&LaneAnalyzerConfig{HighRisk: "block", SpendApprovalOn: "later"}, "appdb", true)
	n := 0
	for _, s := range p {
		if s == `appdb: analyzer block: unknown spend_approval_on "later" (forward or accepted)` {
			n++
		}
	}
	if n != 1 {
		t.Errorf("reported %d times: %q", n, p)
	}
}
