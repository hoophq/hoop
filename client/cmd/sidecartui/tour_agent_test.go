package sidecartui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/hoophq/hoop/client/cmd/sidecardemo"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// DES-271: the step the AI agent decides shows what it decided and why. It is
// done when the agent decides, a block included, and never by the answer
// alone: a request the model rated low reached no agent.
func TestTheAgentStepShowsTheDecision(t *testing.T) {
	const i = 3
	for _, kind := range []sidecardemo.Kind{sidecardemo.KindHTTP, sidecardemo.KindPostgres} {
		for action, want := range map[string]string{"allow": "allow it", "warn": "allow it with a warning", "block": "block it", "require_approval": "ask for approval"} {
			tr := newTour(&DemoOptions{Kind: kind})
			s := tr.steps[i]
			stmt := s.SQL
			if stmt == "" {
				stmt = s.Method + " " + s.Path
			}
			view := func() string {
				return strings.Join(strings.Fields(ansi.Strip(tr.view(100, 60, time.Now()))), " ")
			}
			tr.cur = i
			ev := audit.Event{Kind: audit.KindStatement, Operation: inspect.Operation(s.SeenOp), Statement: stmt, SessionID: "a",
				Direction: inspect.FromClient, Metadata: map[string]string{"risk_level": "low"}}

			tr.see(ev)
			tr.apply(tourResult{step: i, status: 200, body: "{}"})
			if tr.done[i] || !strings.Contains(view(), "No AI agent decided this one") {
				t.Errorf("%s: an answer with no decision: done %v, view:\n%s", kind, tr.done[i], view())
			}

			status := 200
			if action == "block" {
				ev.Kind, status = audit.KindViolation, 403
			}
			ev.Metadata = map[string]string{"risk_level": "medium", "handoff_decision": action, "handoff_reason": "Income is sensitive."}
			tr.see(ev)
			// The reply is masked, or a command tag: neither is another step.
			tr.see(audit.Event{Kind: "masked", SessionID: "a", Direction: inspect.FromServer})
			tr.apply(tourResult{step: i, status: status, body: "{}"})
			for j, d := range tr.done {
				if d != (j == i) {
					t.Errorf("%s, %s: done = %v, want the agent step only", kind, action, tr.done)
					break
				}
			}
			v := view()
			if !strings.Contains(v, "The AI agent decided: "+want) || !strings.Contains(v, "Its reason: Income is sensitive.") {
				t.Errorf("%s, %s: the view does not show the decision:\n%s", kind, action, v)
			}

			// A new run does not show the last run's decision.
			tr.run(i)
			if tr.agent != nil {
				t.Errorf("%s: a new run kept the decision %+v", kind, tr.agent)
			}
		}
	}
	if d := stepTimeout(sidecardemo.Step{Agent: true}, httpQuickWait); d != quickWait {
		t.Errorf("the agent step waits %v, less than its model calls need (%v)", d, quickWait)
	}
}

// Another read the model rated medium is not the agent step.
func TestAnotherMediumReadDoesNotTickTheAgentStep(t *testing.T) {
	tr := newTour(&DemoOptions{Kind: sidecardemo.KindPostgres})
	tr.see(audit.Event{Kind: audit.KindStatement, Operation: "select", Tables: []string{"customers"}, SessionID: "m", Direction: inspect.FromClient,
		Statement: tr.steps[0].SQL, Metadata: map[string]string{"risk_level": "medium", "handoff_decision": "allow"}})
	tr.see(audit.Event{Kind: "masked", SessionID: "m", Direction: inspect.FromServer})
	if !tr.done[0] || tr.done[3] || tr.agent != nil {
		t.Errorf("done = %v, agent = %v, want See masking only", tr.done, tr.agent)
	}
}
