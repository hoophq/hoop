package analyzer_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

const refusalTitle = "Model refused to classify this statement (category: cyber)"

func cyberRefusal() error {
	return &analyzer.RefusalError{Provider: "stub", Category: "cyber"}
}

// refusalEvaluator rates every delete as the model refusing, with high as
// the refusal level and action on high.
func refusalEvaluator(t *testing.T, action analyzer.Action, failOpen bool, edit func(*analyzer.Config)) *analyzer.Evaluator {
	t.Helper()
	cfg := analyzer.Config{
		Rule:     "payments",
		Provider: &stubProvider{err: cyberRefusal()},
		Trigger:  deleteTrigger(),
		Actions:  analyzer.ActionMap{analyzer.RiskHigh: action},
		FailOpen: failOpen,
	}
	if edit != nil {
		edit(&cfg)
	}
	return fastWait(mustNew(t, cfg))
}

func isRefusal(err error) bool {
	var r *analyzer.RefusalError
	return errors.As(err, &r)
}

// A refusal counts as high: the high action applies, the trail and the
// finding say model_refused, and the refusal still reaches the log. It never
// forwards what the fail mode denies today.
func TestARefusalCountsAsHigh(t *testing.T) {
	for _, tc := range []struct {
		name     string
		action   analyzer.Action
		failOpen bool
		denied   bool
		recorded analyzer.Action
	}{
		{"block under fail open", analyzer.ActionBlock, true, true, analyzer.ActionBlock},
		{"block under fail closed", analyzer.ActionBlock, false, true, analyzer.ActionBlock},
		{"defer under fail closed reaches the policy", analyzer.ActionDefer, false, false, analyzer.ActionDefer},
		{"allow under fail open", analyzer.ActionAllow, true, false, analyzer.ActionAllow},
		{"warn under fail open", analyzer.ActionWarn, true, false, analyzer.ActionWarn},
		{"allow under fail closed stays denied", analyzer.ActionAllow, false, true, analyzer.ActionBlock},
		{"warn under fail closed stays denied", analyzer.ActionWarn, false, true, analyzer.ActionBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := refusalEvaluator(t, tc.action, tc.failOpen, nil)
			ec := &policy.EvalContext{}
			v := ev.EvaluateWith(deleteStatement(), ec)

			if v.Denied != tc.denied {
				t.Fatalf("denied = %v, want %v: %+v", v.Denied, tc.denied, v)
			}
			if tc.denied && v.Message != refusalTitle {
				t.Errorf("message = %q, want %q", v.Message, refusalTitle)
			}
			if !isRefusal(v.Err) {
				t.Errorf("err = %v, want the refusal for the log", v.Err)
			}
			for key, want := range map[string]string{
				analyzer.MetadataAIStatus:  analyzer.StatusModelRefused,
				analyzer.MetadataRiskLevel: "high",
				analyzer.MetadataAction:    string(tc.recorded),
				analyzer.MetadataAITitle:   refusalTitle,
			} {
				if got := v.Annotations[key]; got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			f, ok := ec.Finding(analyzer.Source)
			if !ok || f.Status != policy.FindingOK || f.Reason != analyzer.StatusModelRefused {
				t.Fatalf("finding = %+v, want ok with reason model_refused", f)
			}
			if f.Values["risk_level"] != "high" || f.Values["refusal_category"] != "cyber" {
				t.Errorf("values = %v, want risk_level high and refusal_category cyber", f.Values)
			}
		})
	}
}

// The customer's lane: high defers to a decide-phase policy that denies high.
// On a fail-closed lane the refusal used to deny before the policy ran; now
// the policy reads the refusal and its category, and its denial is the one
// that stands.
func TestADeferredRefusalReachesTheDecidePhase(t *testing.T) {
	var input struct {
		Findings map[string]map[string]any `json:"findings"`
	}
	opa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input json.RawMessage `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.Unmarshal(body.Input, &input)
		_, _ = w.Write([]byte(`{"result":{"denied":true,"message":"high risk denied by policy"}}`))
	}))
	defer opa.Close()

	chain := policy.Chain{
		refusalEvaluator(t, analyzer.ActionDefer, false, nil),
		&policy.OPAClient{URL: opa.URL, Phase: policy.PhaseDecide},
	}
	v := chain.EvaluateWith(deleteStatement(), &policy.EvalContext{})

	if !v.Denied || v.Message != "high risk denied by policy" || !isRefusal(v.Err) {
		t.Fatalf("verdict = %+v, want the policy's denial", v)
	}
	ai := input.Findings[analyzer.Source]
	values, _ := ai["values"].(map[string]any)
	if ai["status"] != "ok" || ai["reason"] != "model_refused" ||
		values["risk_level"] != "high" || values["refusal_category"] != "cyber" {
		t.Errorf("input.findings.ai_analysis = %v", ai)
	}
	if v.Annotations[analyzer.MetadataAIStatus] != analyzer.StatusModelRefused {
		t.Errorf("ai_status = %q", v.Annotations[analyzer.MetadataAIStatus])
	}
}

// A refusal is about these values: it is never cached, and an answer for the
// same shape is not shadowed by it.
func TestARefusalIsNeverCached(t *testing.T) {
	p := &stubProvider{err: cyberRefusal()}
	ev := refusalEvaluator(t, analyzer.ActionBlock, true, func(c *analyzer.Config) {
		c.Provider = p
		c.CacheSize, c.CacheTTL = 16, time.Minute
	})
	ev.Evaluate(deleteStatement())
	ev.Evaluate(deleteStatement())
	if p.calls.Load() != 2 {
		t.Fatalf("provider calls = %d, want every refusal asked again", p.calls.Load())
	}
	p.err, p.level = nil, analyzer.RiskLow
	if v := ev.Evaluate(deleteStatement()); v.Denied || v.Annotations[analyzer.MetadataAIStatus] != analyzer.StatusOK {
		t.Fatalf("an answer after a refusal = %+v", v)
	}
}

// A category the provider did not send, or one that is not an identifier,
// is null: the key is always there, so a Rego rule reading it is defined.
func TestARefusalCategoryIsAnIdentifierOrNull(t *testing.T) {
	for _, category := range []string{"", "DROP TABLE customers", strings.Repeat("a", 65)} {
		ev := refusalEvaluator(t, analyzer.ActionDefer, true, func(c *analyzer.Config) {
			c.Provider = &stubProvider{err: &analyzer.RefusalError{Provider: "stub", Category: category}}
		})
		ec := &policy.EvalContext{}
		v := ev.EvaluateWith(deleteStatement(), ec)
		f, _ := ec.Finding(analyzer.Source)
		if got, ok := f.Values["refusal_category"]; !ok || got != nil {
			t.Errorf("category %q: refusal_category = %v (present %v), want null", category, got, ok)
		}
		if got := v.Annotations[analyzer.MetadataAITitle]; got != "Model refused to classify this statement" {
			t.Errorf("category %q: title = %q", category, got)
		}
	}
}

// A human approver sees the refusal and its category in the hold.
func TestARefusalOnAHeldLevelReachesTheReviewer(t *testing.T) {
	rev := &detailReviewer{}
	ev := refusalEvaluator(t, analyzer.ActionRequireReview, true, func(c *analyzer.Config) { c.Review = rev })
	v := ev.Evaluate(deleteStatement())

	want := analyzer.HoldDetail{Rule: "payments", RiskLevel: analyzer.RiskHigh, Title: refusalTitle}
	if len(rev.got) != 1 || rev.got[0] != want {
		t.Fatalf("filed = %+v, want %+v", rev.got, want)
	}
	if !v.Denied || v.Annotations[analyzer.MetadataAction] != string(analyzer.ActionRequireReview) {
		t.Errorf("verdict = %+v, want the rejected review", v)
	}
}

// A lane that holds for approval fails closed whatever fail_open says, so a
// refusal on an allow level blocks there too.
func TestARefusalOnAHoldingLaneStaysDenied(t *testing.T) {
	rev := &detailReviewer{}
	ev := refusalEvaluator(t, analyzer.ActionAllow, true, func(c *analyzer.Config) {
		c.Actions[analyzer.RiskMedium] = analyzer.ActionRequireReview
		c.Review = rev
	})
	v := ev.Evaluate(deleteStatement())

	if !v.Denied || v.Message != refusalTitle || v.Annotations[analyzer.MetadataAction] != string(analyzer.ActionBlock) {
		t.Fatalf("verdict = %+v, want blocked with the refusal title", v)
	}
	if len(rev.got) != 0 {
		t.Errorf("filed %d review(s) for an allow level", len(rev.got))
	}
}

// opaStub answers every decision with result and keeps the last input.
func opaStub(t *testing.T, result string) (string, *map[string]any) {
	t.Helper()
	var input map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input map[string]any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		input = body.Input
		_, _ = w.Write([]byte(result))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &input
}

// On a lane that fails closed, a deferred refusal passes only on an explicit
// policy allow. An OPA error, an undefined decision or a skipped decision
// denies, whatever OPA's fail_open says.
func TestADeferredRefusalOnAClosedLaneNeedsAnExplicitDecision(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for _, tc := range []struct {
		name     string
		result   string
		url      string
		skip     bool
		failOpen bool
		denied   bool
		message  string
	}{
		{name: "endpoint unavailable", url: down.URL, denied: true, message: "policy engine unavailable; denying"},
		{name: "undefined decision", result: `{}`, denied: true, message: "no policy decision matched this statement"},
		{name: "decision skipped by the gate", result: `{"result":{"allow":true}}`, skip: true, denied: true,
			message: "the policy skipped a statement that needs a decision"},
		{name: "explicit allow", result: `{"result":{"allow":true}}`},
		{name: "explicit deny", result: `{"result":{"denied":true,"message":"refused by policy"}}`,
			denied: true, message: "refused by policy"},
		{name: "fail-open lane keeps OPA's fail_open", result: `{}`, failOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, _ := opaStub(t, tc.result)
			if tc.url != "" {
				url = tc.url
			}
			chain := policy.Chain{
				refusalEvaluator(t, analyzer.ActionDefer, tc.failOpen, nil),
				&policy.OPAClient{URL: url, Phase: policy.PhaseDecide, FailOpen: true},
			}
			ec := &policy.EvalContext{}
			if tc.skip {
				ec.Requested = map[string]bool{policy.SourceOPA: false}
			}
			v := chain.EvaluateWith(deleteStatement(), ec)
			if v.Denied != tc.denied || tc.denied && v.Message != tc.message {
				t.Fatalf("verdict = %+v, want denied %v with %q", v, tc.denied, tc.message)
			}
			if !isRefusal(v.Err) {
				t.Errorf("err = %v, want the refusal for the log", v.Err)
			}
		})
	}
}

// A refusal wins the finding fold over another analyzer's answer, skip or
// failure, in either order: the policy reads the refusal and denies on it,
// and the trail names the refusing analyzer's rule, title and action.
func TestARefusalWinsTheFindingFoldInEitherOrder(t *testing.T) {
	other := func(t *testing.T, edit func(*analyzer.Config)) *analyzer.Evaluator {
		cfg := analyzer.Config{
			Rule: "other", Provider: &stubProvider{level: analyzer.RiskHigh}, Trigger: deleteTrigger(),
			FailOpen: true, Actions: analyzer.ActionMap{analyzer.RiskHigh: analyzer.ActionWarn},
			RecordRedact: func(s string) string { return s },
		}
		edit(&cfg)
		return mustNew(t, cfg)
	}
	for _, tc := range []struct {
		name  string
		build func(t *testing.T) *analyzer.Evaluator
	}{
		{"high", func(t *testing.T) *analyzer.Evaluator {
			return other(t, func(*analyzer.Config) {})
		}},
		{"skipped", func(t *testing.T) *analyzer.Evaluator {
			return other(t, func(c *analyzer.Config) {
				c.Trigger = analyzer.Trigger{Operations: []inspect.Operation{inspect.OpInsert}}
			})
		}},
		{"unavailable", func(t *testing.T) *analyzer.Evaluator {
			ev := other(t, func(c *analyzer.Config) { c.MaxCalls = 1 })
			ev.Evaluate(sqlStmt("DELETE FROM a WHERE x = 'p'", inspect.OpDelete, "a"))
			return ev
		}},
		{"fail-open error", func(t *testing.T) *analyzer.Evaluator {
			return other(t, func(c *analyzer.Config) { c.Provider = &stubProvider{err: errors.New("provider down")} })
		}},
	} {
		for _, refusalFirst := range []bool{true, false} {
			name := tc.name + "/refusal last"
			if refusalFirst {
				name = tc.name + "/refusal first"
			}
			t.Run(name, func(t *testing.T) {
				url, input := opaStub(t, `{"result":{"denied":true,"message":"refused by policy"}}`)
				refused := refusalEvaluator(t, analyzer.ActionDefer, false, nil)
				chain := policy.Chain{tc.build(t), refused}
				if refusalFirst {
					chain = policy.Chain{refused, tc.build(t)}
				}
				chain = append(chain, &policy.OPAClient{URL: url, Phase: policy.PhaseDecide})
				v := chain.EvaluateWith(deleteStatement(), &policy.EvalContext{})

				if !v.Denied || v.Message != "refused by policy" {
					t.Fatalf("verdict = %+v, want the policy's denial", v)
				}
				findings, _ := (*input)["findings"].(map[string]any)
				ai, _ := findings[analyzer.Source].(map[string]any)
				values, _ := ai["values"].(map[string]any)
				if ai["status"] != "ok" || ai["reason"] != "model_refused" ||
					values["risk_level"] != "high" || values["refusal_category"] != "cyber" {
					t.Errorf("input.findings.ai_analysis = %v", ai)
				}
				for key, want := range map[string]string{
					analyzer.MetadataAIStatus:  analyzer.StatusModelRefused,
					analyzer.MetadataAIRule:    "payments",
					analyzer.MetadataAITitle:   refusalTitle,
					analyzer.MetadataRiskLevel: "high",
					analyzer.MetadataAction:    string(analyzer.ActionDefer),
				} {
					if got := v.Annotations[key]; got != want {
						t.Errorf("%s = %q, want %q", key, got, want)
					}
				}
			})
		}
	}
}

// The approval agent is not asked about a refusal: the hold rejects.
func TestARefusalIsNotSentToTheApprovalAgent(t *testing.T) {
	p := &agentProvider{calls: []analyzer.ToolCall{call("approve", `{"reason_code":"in_scope","reason":"ok"}`)}}
	ev := agentEvaluator(t, p, nil)
	p.stubProvider.err = cyberRefusal()
	v := ev.Evaluate(deleteStatement())

	if p.decides != 0 {
		t.Errorf("the approval agent was asked %d time(s)", p.decides)
	}
	if !v.Denied || v.Annotations[analyzer.MetadataApprovalDecision] != analyzer.DecisionRejected ||
		!strings.Contains(v.Annotations[analyzer.MetadataApprovalReason], "model refusal") {
		t.Errorf("verdict = %+v", v)
	}
}

// The hand-off agent is not asked about a refusal: its fail-safe applies,
// and a fail-safe that forwards stays denied where the fail mode denies.
func TestARefusalOnAHandoffLevelAppliesTheFailSafe(t *testing.T) {
	for _, tc := range []struct {
		name     string
		allowed  []analyzer.Action
		failOpen bool
		denied   bool
	}{
		{"block", []analyzer.Action{analyzer.ActionWarn, analyzer.ActionBlock}, true, true},
		{"warn under fail open", []analyzer.Action{analyzer.ActionWarn, analyzer.ActionAllow}, true, false},
		{"warn under fail closed", []analyzer.Action{analyzer.ActionWarn, analyzer.ActionAllow}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &handoffProvider{replies: []decideReply{pick("allow", "fine")}}
			p.stubProvider.err = cyberRefusal()
			ev := refusalEvaluator(t, analyzer.ActionHandoff, tc.failOpen, func(c *analyzer.Config) {
				c.Provider = p
				c.Handoffs = map[analyzer.RiskLevel]analyzer.Handoff{analyzer.RiskHigh: {Allowed: tc.allowed}}
			})
			v := ev.Evaluate(deleteStatement())
			if len(p.asks()) != 0 {
				t.Errorf("the hand-off agent was asked")
			}
			if v.Denied != tc.denied || !isRefusal(v.Err) {
				t.Errorf("verdict = %+v, want denied %v", v, tc.denied)
			}
		})
	}
}

// The outcome metric counts refusals apart, with the level and action.
func TestARefusalIsObservedAsModelRefused(t *testing.T) {
	var got []analyzer.Outcome
	ev := refusalEvaluator(t, analyzer.ActionBlock, true, func(c *analyzer.Config) {
		c.OnOutcome = func(o analyzer.Outcome) { got = append(got, o) }
	})
	ev.Evaluate(deleteStatement())
	want := analyzer.Outcome{Rule: "payments", Status: analyzer.StatusModelRefused,
		RiskLevel: analyzer.RiskHigh, Action: analyzer.ActionBlock}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("outcomes = %+v, want %+v", got, want)
	}
}

// Any other provider error stays an error, whatever the refusal level.
func TestAnotherErrorIsNotARefusal(t *testing.T) {
	ev := refusalEvaluator(t, analyzer.ActionBlock, true, func(c *analyzer.Config) {
		c.Provider = &stubProvider{err: errors.New("stub: model called no risk tool")}
	})
	v := ev.Evaluate(deleteStatement())
	if v.Denied || v.Annotations[analyzer.MetadataAIStatus] != analyzer.StatusError {
		t.Fatalf("verdict = %+v, want a fail-open error", v)
	}
}
