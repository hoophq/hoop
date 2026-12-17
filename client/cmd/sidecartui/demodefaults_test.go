package sidecartui

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/client/cmd/sidecardemo"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/guardrails"
)

// DES-271: both demos run on the defaults of a new sidecar. The guardrail and
// the mask rule are the ones a new listener of the same protocol gets, and the
// tour names them, so a rename in a catalog cannot leave the text behind.
func TestTheDemoUsesTheDefaultRules(t *testing.T) {
	for id, kind := range map[string]sidecardemo.Kind{demoPGID: sidecardemo.KindPostgres, demoHTTPID: sidecardemo.KindHTTP} {
		demo, err := newDraft(id, noMachine())
		if err != nil {
			t.Fatal(err)
		}
		plain, err := newDraft(demo.protocol, noMachine())
		if err != nil {
			t.Fatal(err)
		}
		if len(demo.rules) == 0 || !reflect.DeepEqual(demo.rules, guardrails.DefaultRules(demo.protocol)) ||
			!reflect.DeepEqual(demo.rules, plain.rules) {
			t.Errorf("%s: guardrails = %+v, want a new listener's %+v", id, demo.rules, plain.rules)
		}
		if len(demo.masks) == 0 || !reflect.DeepEqual(demo.masks, plain.masks) {
			t.Fatalf("%s: masks = %+v, want a new listener's %+v", id, demo.masks, plain.masks)
		}
		steps := sidecardemo.StepsFor(kind)
		for seen, name := range map[string]string{"masked": demo.masks[0].Name, "violation": demo.rules[0].Name} {
			i := slices.IndexFunc(steps, func(s sidecardemo.Step) bool { return s.SeenKind == seen })
			if i < 0 || !strings.Contains(steps[i].Why, `"`+name+`"`) {
				t.Errorf("%s: the %s step does not name the default rule %q", id, seen, name)
			}
		}
	}
}

// DES-271: the demo's AI levels are those of a new rule in the web app
// (DES-269, recommendedForm in useSidecarAiAnalyzerEditor.js, held there by
// webapp_v2/test/sidecarRuleDefaults.test.js).
func TestTheDemoUsesTheDefaultAnalyzerLevels(t *testing.T) {
	for _, id := range []string{demoPGID, demoHTTPID} {
		d, err := newDraft(id, noMachine())
		if err != nil {
			t.Fatal(err)
		}
		cfg, _, err := d.config()
		if err != nil {
			t.Fatal(err)
		}
		la := cfg.Listeners[0].Analyzer
		if la.HighRisk != "require_approval" || la.MediumRisk != "ai-handoff" || la.LowRisk != "allow" ||
			la.Message != "Refused by risk analysis" {
			t.Errorf("%s: high %q, medium %q, low %q, message %q", id, la.HighRisk, la.MediumRisk, la.LowRisk, la.Message)
		}
		h := la.LevelHandoff(analyzer.RiskMedium)
		if h == nil || !slices.Equal(h.AllowedActions, []string{"allow", "warn", "block", "require_approval"}) {
			t.Errorf("%s: medium hand-off = %+v, want all four actions", id, h)
		}
		if la.Approvers == nil || la.Approvers.Medium == nil || la.Approvers.Medium.Type != analyzer.ApproverAIAgent {
			t.Errorf("%s: approvers = %+v, want an AI agent on medium", id, la.Approvers)
		}
	}
	// The rating, the hand-off and its approver can each run to the timeout.
	if quickWait <= 3*sidecardemo.AnalyzerTimeout {
		t.Errorf("a step waits %v, less than three model calls of %v", quickWait, sidecardemo.AnalyzerTimeout)
	}
	if quickWait > time.Minute {
		t.Errorf("a step that is not held waits %v", quickWait)
	}
}

// The analyzer form shows the demo's hand-off and keeps it through Done, and
// choosing another action drops the hand-off's own settings.
func TestTheAnalyzerFormKeepsTheHandoff(t *testing.T) {
	d, err := newDraft(demoPGID, noMachine())
	if err != nil {
		t.Fatal(err)
	}
	f := analyzerForm(d.an)
	if got := f.byID("medium"); !slices.Contains(got.options, got.text) || got.optLabel[got.text] == "" {
		t.Fatalf("medium shows %q, which the form does not offer", got.text)
	}
	if d.an, err = analyzerFromForm(f, d.an); err != nil {
		t.Fatal(err)
	}
	if err := validateDraft(t, d); err != nil {
		t.Errorf("the demo does not validate after Done: %v", err)
	}
	d.an.medium = string(analyzer.ActionWarn)
	cfg, _, err := d.config()
	if err != nil {
		t.Fatal(err)
	}
	if la := cfg.Listeners[0].Analyzer; la.Handoffs != nil || la.Approvers != nil {
		t.Errorf("warn on medium kept handoffs %+v, approvers %+v", la.Handoffs, la.Approvers)
	}
	if err := validateDraft(t, d); err != nil {
		t.Errorf("the demo does not validate with medium on warn: %v", err)
	}
}
