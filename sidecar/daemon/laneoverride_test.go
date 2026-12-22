package daemon

import (
	"reflect"
	"slices"
	"testing"
)

func TestEveryLaneAnalyzerFieldIsADecisionOrAnOverride(t *testing.T) {
	decisions := []string{"Trigger", "HighRisk", "MediumRisk", "LowRisk", "Approvers", "Handoffs", "AIRules",
		"Prompt", "Message", "ApprovalRule", "ReviewMode", "MatchIgnore", "ApprovalMode"}
	overrides := []string{"TimeoutSec", "FailOpen", "Send", "MaxInputBytes", "MaxCalls", "RateLimit",
		"Cache", "ResourceCheck", "SpendApprovalOn"}
	typ := reflect.TypeFor[LaneAnalyzerConfig]()
	seen := 0
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		var la LaneAnalyzerConfig
		v := reflect.ValueOf(&la).Elem().Field(i)
		switch v.Kind() {
		case reflect.String:
			v.SetString("x")
		case reflect.Int:
			v.SetInt(1)
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Pointer:
			v.Set(reflect.New(f.Type.Elem()))
		case reflect.Slice:
			v.Set(reflect.MakeSlice(f.Type, 1, 1))
		default:
			t.Fatalf("%s: no test value for kind %s", f.Name, v.Kind())
		}
		switch {
		case slices.Contains(overrides, f.Name):
			seen++
			if !la.OverridesOnly() {
				t.Errorf("%s is an override, but Overrides does not keep it", f.Name)
			}
		case slices.Contains(decisions, f.Name):
			seen++
			if la.OverridesOnly() {
				t.Errorf("%s is a decision, but Overrides keeps it", f.Name)
			}
		default:
			t.Errorf("%s is neither a decision nor an override: add it to one list here, and to Overrides if it stays on a lane", f.Name)
		}
	}
	if seen != len(decisions)+len(overrides) {
		t.Errorf("the lists name %d fields, the struct has %d of them", len(decisions)+len(overrides), seen)
	}
}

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
