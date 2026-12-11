package daemon

import (
	"context"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
)

type refusingProvider struct{}

func (refusingProvider) Name() string { return "stub" }

func (refusingProvider) Classify(context.Context, string, string) (*analyzer.Result, error) {
	return nil, &analyzer.RefusalError{Provider: "stub", Category: "cyber"}
}

// A refusal counts as high unless on_refusal says error, and the block's
// value beats the top-level one. fail_open is left at its default, true, so
// an error allows and high: block denies.
func TestOnRefusalDefaultsToHigh(t *testing.T) {
	for _, tc := range []struct {
		name      string
		top, lane OnRefusal
		denied    bool
	}{
		{"default", "", "", true},
		{"top-level error", RefusalError, "", false},
		{"block error", "", RefusalError, false},
		{"block high beats top-level error", RefusalError, RefusalHigh, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			la := laneBlock()
			la.OnRefusal = tc.lane
			deps := &analyzerDeps{
				cfg:      &AnalyzerConfig{Provider: "stub", Model: "m", OnRefusal: tc.top},
				provider: refusingProvider{},
			}
			ev, err := buildLaneAnalyzer("appdb", la, deps, false, false, nil, false)
			if err != nil {
				t.Fatalf("buildLaneAnalyzer: %v", err)
			}
			v := ev.Evaluate(inspect.Statement{
				Protocol: inspect.Postgres, Direction: inspect.FromClient,
				Text: "DELETE FROM customers", Operation: inspect.OpDelete, Tables: []string{"customers"},
			})
			if v.Denied != tc.denied {
				t.Fatalf("denied = %v, want %v: %+v", v.Denied, tc.denied, v)
			}
			if got := v.Annotations[analyzer.MetadataAIStatus]; got != analyzer.StatusModelRefused {
				t.Errorf("ai_status = %q", got)
			}
		})
	}
}

func TestUnknownOnRefusalIsRefused(t *testing.T) {
	la := laneBlock()
	la.OnRefusal = "medium"
	if err := blockLane(la).Validate(); err == nil {
		t.Error("an unknown on_refusal on the block was accepted")
	}
	cfg := blockLane(laneBlock())
	cfg.Analyzer.OnRefusal = "allow"
	if err := cfg.Validate(); err == nil {
		t.Error("an unknown top-level on_refusal was accepted")
	}
}
