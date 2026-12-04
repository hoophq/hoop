package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
)

func TestForceGroupsAndDistinctApproversConfig(t *testing.T) {
	doc := `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432","analyzer":{"high":"require_approval","approvers":{"high":{"type":"human","owners":true,"groups":["desk-leads"],"all_groups_must_approve":true,"distinct_approvers":true,"force_groups":["break-glass"]}}}}]}`
	cfg, err := LoadConfigBytes([]byte(doc))
	if err != nil {
		t.Fatalf("LoadConfigBytes: %v", err)
	}
	la := cfg.Listeners[0].Analyzer.Approvers.High
	if !la.DistinctApprovers || !slices.Equal(la.ForceGroups, []string{"break-glass"}) {
		t.Fatalf("decoded distinct=%v force=%v", la.DistinctApprovers, la.ForceGroups)
	}

	if !slices.Contains(SidecarCapabilities(), CapabilityApproverForceGroups) {
		t.Fatalf("header lacks %s", CapabilityApproverForceGroups)
	}
	if !slices.Contains(SidecarCapabilities(), CapabilityApproverDistinctApprovers) {
		t.Fatalf("header lacks %s", CapabilityApproverDistinctApprovers)
	}

	// Older build that decodes approvers gets both stripped.
	old := Handshake{Capabilities: []string{
		CapabilityLevelApprovers, CapabilityApproverOwners, CapabilityApproverMinApprovals,
	}}
	served := ServeLevelApprovers(*cfg, old)
	got := served.Listeners[0].Analyzer.Approvers.High
	if got.DistinctApprovers || len(got.ForceGroups) > 0 {
		t.Fatalf("expected force_groups and distinct_approvers stripped, got %+v", got)
	}
	if err := CheckServable(served, old); err != nil {
		t.Fatalf("CheckServable after stripping: %v", err)
	}

	// Refusal cases
	for name, bad := range map[string]*LevelApprover{
		"distinct_without_multi": {Type: analyzer.ApproverHuman, Groups: []string{"a", "b"}, DistinctApprovers: true},
		"blank_force_group":      {Type: analyzer.ApproverHuman, Groups: []string{"a"}, ForceGroups: []string{" "}},
		"force_on_ai_agent":      {Type: analyzer.ApproverAIAgent, ForceGroups: []string{"admin"}},
		"distinct_on_ai_agent":   {Type: analyzer.ApproverAIAgent, DistinctApprovers: true},
	} {
		t.Run(name, func(t *testing.T) {
			la := approverBlock(LevelApprovers{High: bad})
			errs := ValidateLaneAnalyzerBlock(la, "appdb")
			if len(errs) == 0 {
				t.Fatalf("expected validation error for %s, got none", name)
			}
			if !strings.Contains(strings.Join(errs, "; "), "approvers.high") {
				t.Fatalf("unexpected error: %v", errs)
			}
		})
	}
}
