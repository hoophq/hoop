package sidecartui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/hoophq/hoop/client/cmd/sidecardemo"
	"github.com/hoophq/hoop/sidecar/analyzer"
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
	// Rated high by mistake, it waits for the person like the approval step.
	if d := stepTimeout(sidecardemo.Step{Agent: true}, httpQuickWait); d != sidecardemo.HeaderWait {
		t.Errorf("the agent step waits %v, want %v", d, sidecardemo.HeaderWait)
	}
}

// What the screen says when the agent did not simply decide: it failed, it
// asked a second agent, or it was never asked. A small terminal shows it too.
func TestTheAgentStepTellsWhoDecided(t *testing.T) {
	const i = 3
	for name, c := range map[string]struct {
		meta       map[string]string
		want, miss []string
		done       bool
	}{
		"agent failed": {
			meta: map[string]string{"risk_level": "medium", "handoff_decision": "block", "handoff_reason": analyzer.HandoffUndecided},
			want: []string{"The AI agent did not answer, so the sidecar took the safe action: block it."},
			miss: []string{"The AI agent decided"},
		},
		"second agent approved": {
			meta: map[string]string{"risk_level": "medium", "handoff_decision": "require_approval", "handoff_reason": "Not sure.",
				"approver": "ai_agent", "approval_decision": "approved", "approval_reason": "One user only."},
			want: []string{"The AI agent decided: ask for approval", "Its reason: Not sure.", "A second AI agent decided: approved", "Its reason: One user only."},
			done: true,
		},
		"second agent rejected": {
			meta: map[string]string{"risk_level": "medium", "handoff_decision": "require_approval", "handoff_reason": "Not sure.",
				"approver": "ai_agent", "approval_decision": "rejected", "approval_reason": "Too many rows."},
			want: []string{"A second AI agent decided: rejected", "Its reason: Too many rows."},
			done: true,
		},
		"never asked": {
			meta: map[string]string{"risk_level": "low"},
			want: []string{"No AI agent decided this one", "See Wire (1)", "set the demo up again"},
			miss: []string{"rated the request medium risk and handed it"},
		},
	} {
		tr := newTour(&DemoOptions{})
		tr.cur = i
		tr.see(audit.Event{Kind: audit.KindStatement, Operation: "get", Statement: "GET " + tr.steps[i].Path, SessionID: "a",
			Direction: inspect.FromClient, Metadata: c.meta})
		tr.apply(tourResult{step: i, status: 200, body: "{}"})
		if tr.done[i] != c.done {
			t.Errorf("%s: done = %v, want %v", name, tr.done[i], c.done)
		}
		// 19 rows is what an 80x24 terminal leaves the pane.
		for _, size := range [][2]int{{100, 60}, {58, 19}} {
			v := strings.Join(strings.Fields(ansi.Strip(tr.view(size[0], size[1], time.Now()))), " ")
			for _, s := range c.want {
				if !strings.Contains(v, s) {
					t.Errorf("%s at %v: the view lacks %q:\n%s", name, size, s, v)
				}
			}
			for _, s := range c.miss {
				if strings.Contains(v, s) {
					t.Errorf("%s at %v: the view says %q:\n%s", name, size, s, v)
				}
			}
		}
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
