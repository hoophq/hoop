package services

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/policy"
)

// TestAppendGuardrailsPreservesTheOptOut guards the one merge subtlety that is
// invisible in the type. `rules: []` is how a lane says "none of the
// defaults"; composing must add to it, never replace it, or a lane that opted
// out silently starts enforcing again.
func TestAppendGuardrailsPreservesTheOptOut(t *testing.T) {
	// An opt-out is an empty but NON-nil slice: that is exactly the
	// distinction the daemon's own merge reads, and it does not survive a
	// length test.
	optedOut := &daemon.GuardrailsConfig{Rules: []policy.Rule{}}
	added := []policy.Rule{{Name: "r", Type: "deny_words_list", Words: []string{"X"}}}

	out := appendGuardrails(optedOut, added)
	if len(out.Rules) != 1 {
		t.Fatalf("want the bound rule appended to the opt-out, got %d rules", len(out.Rules))
	}
	// The caller's block must not be mutated: the stored row is shared with
	// whatever else reads it this request.
	if len(optedOut.Rules) != 0 {
		t.Errorf("the source block was mutated: %+v", optedOut.Rules)
	}

	// An absent block is created rather than skipped.
	fresh := appendGuardrails(nil, added)
	if fresh == nil || len(fresh.Rules) != 1 {
		t.Errorf("want a block created for a listener that had none, got %+v", fresh)
	}
}

// boundEverything is one sidecar with a rule of every kind bound to one of its
// two lanes. Every spec is written the way a control plane stores it: the
// block the listener receives, in the sidecar's own vocabulary.
func boundEverything() (daemon.Config, []models.BoundRule, []models.BoundRule, []models.BoundRule) {
	cfg := daemon.Config{Listeners: []daemon.ListenerConfig{
		{Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432",
			Analyzer: &daemon.LaneAnalyzerConfig{MaxCalls: 40}},
		{Name: "reporting", Protocol: "mysql", Listen: ":3306", Upstream: "warehouse:3306"},
	}}
	return cfg,
		[]models.BoundRule{
			// A rule type the GATEWAY has no concept of, which is the whole
			// point of storing the sidecar's own vocabulary: `operation` reads
			// the scanner's classification, so it survives
			// `SELECT 'DROP TABLE customers'` where a word list does not.
			{RuleName: "no-destructive-sql", ListenerName: "appdb", Spec: json.RawMessage(
				`{"rules":[{"name":"no-destructive-sql","type":"operation",` +
					`"operations":["drop","truncate"],"message":"ask the data team"}]}`)},
			{RuleName: "read-only-customers", ListenerName: "appdb", Spec: json.RawMessage(
				`{"rules":[{"name":"read-only-customers","type":"table","tables":["customers"],` +
					`"access":"write","require_table_match":true}]}`)},
		},
		[]models.BoundRule{
			{RuleName: "mask-customer-pii", ListenerName: "appdb", Spec: json.RawMessage(
				`{"rules":[{"name":"ssn","entities":["US_SSN"],"strategy":"partial","keep_last":4},` +
					`{"name":"ssn-column","columns":["ssn"],"strategy":"hash"}]}`)},
		},
		[]models.BoundRule{
			{RuleName: "risky-writes", ListenerName: "appdb", Spec: json.RawMessage(
				`{"trigger":{"operations":["update","delete"]},"high":"block","medium":"warn",` +
					`"prompt":"Treat the payments schema as high risk."}`)},
		}
}

// TestComposedDocumentStillDecodesStrictly is the test that stands between this
// feature and a bricked fleet.
//
// A sidecar decodes its document with DisallowUnknownFields at three layers: a
// key it does not declare refuses the WHOLE configuration, and the sidecar
// cannot recover on its own. The control plane's own strict parser is what
// checks it here, rather than a hand-listed set of keys.
func TestComposedDocumentStillDecodesStrictly(t *testing.T) {
	cfg, guardrails, masking, analyzers := boundEverything()
	composed, err := foldSidecarRules(cfg, guardrails, masking, analyzers)
	if err != nil {
		t.Fatalf("composition failed: %v", err)
	}
	raw, err := json.Marshal(composed)
	if err != nil {
		t.Fatalf("the composed document does not marshal: %v", err)
	}
	if _, err := ParseSidecarConfiguration(raw); err != nil {
		t.Fatalf("the composed document would be refused by a sidecar: %v\ndocument: %s", err, raw)
	}

	// Nothing is written at the top level: a rule binds to listeners only.
	if composed.Guardrails != nil || composed.Mask != nil {
		t.Errorf("composition wrote a top-level block that no binding targets: guardrails=%+v mask=%+v",
			composed.Guardrails, composed.Mask)
	}

	appdb := composed.Listeners[0]
	// Guardrails CONCATENATE, so both bound rules are on the lane, and the
	// sidecar's own vocabulary survived verbatim.
	if appdb.Guardrails == nil || len(appdb.Guardrails.Rules) != 2 {
		t.Fatalf("want both guardrails on the lane: %+v", appdb.Guardrails)
	}
	if got := appdb.Guardrails.Rules[0]; string(got.Type) != "operation" ||
		len(got.Operations) != 2 || string(got.Operations[0]) != "drop" {
		t.Errorf("the operation rule did not survive composition: %+v", got)
	}
	if got := appdb.Guardrails.Rules[1]; got.Access != "write" || !got.RequireTableMatch {
		t.Errorf("the table rule's access split did not survive: %+v", got)
	}

	// Masking REPLACES, and both entries of the one bound rule are there.
	var maskRules []map[string]any
	if appdb.Mask == nil {
		t.Fatal("the masking rule is missing from its lane")
	}
	if err := json.Unmarshal(appdb.Mask.Rules, &maskRules); err != nil {
		t.Fatalf("the composed mask rules are not a list: %v", err)
	}
	if len(maskRules) != 2 || maskRules[0]["strategy"] != "partial" || maskRules[1]["strategy"] != "hash" {
		t.Errorf("the strategies did not survive composition: %+v", maskRules)
	}

	// The analyzer block replaces the lane's, carrying the trigger.
	if appdb.Analyzer == nil || appdb.Analyzer.HighRisk != "block" || appdb.Analyzer.Trigger == nil {
		t.Errorf("the analyzer block did not land on its lane: %+v", appdb.Analyzer)
	}

	// A lane nothing was bound to is left exactly as its author wrote it.
	if composed.Listeners[1].Guardrails != nil || composed.Listeners[1].Mask != nil {
		t.Errorf("an unbound lane was modified: %+v", composed.Listeners[1])
	}
}

// TestCompositionNeverReachesTheBaseline is the invariant the whole design
// rests on.
//
// A sidecar hot-swaps the rule sections with no dropped connection, and
// RESTARTS for anything else. If composition ever wrote outside those
// sections, every rule edit would become a fleet restart -- the opposite of
// what configuring from a control plane is for. daemon.BaselineDoc is the
// authority on where that line is, so the test asks it rather than repeating
// the list.
func TestCompositionNeverReachesTheBaseline(t *testing.T) {
	cfg, guardrails, masking, analyzers := boundEverything()

	before, err := daemon.BaselineDoc(&cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	composed, err := foldSidecarRules(cfg, guardrails, masking, analyzers)
	if err != nil {
		t.Fatalf("composition failed: %v", err)
	}
	after, err := daemon.BaselineDoc(&composed)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("composition changed the restart-bound baseline, so every rule edit "+
			"would restart the fleet\nbefore: %s\nafter:  %s", before, after)
	}
}

// TestCompositionLeavesTheStoredDocumentAlone pins the other half of
// compose-on-read: the row the request loaded is shared, and folding in place
// would make the next handshake compose an already-composed document.
func TestCompositionLeavesTheStoredDocumentAlone(t *testing.T) {
	cfg, guardrails, masking, analyzers := boundEverything()
	stored, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := foldSidecarRules(cfg, guardrails, masking, analyzers); err != nil {
		t.Fatalf("composition failed: %v", err)
	}
	again, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(stored) != string(again) {
		t.Fatalf("the stored document was mutated by composing it\nbefore: %s\nafter:  %s", stored, again)
	}
}

// TestCompositionRefusesARuleBoundToAMissingListener pins the failure mode a
// rename creates. Skipping the binding would serve a document enforcing less
// than the admin sees bound, silently; the refusal reaches the handshake,
// which a sidecar survives by keeping the rules it already has.
func TestCompositionRefusesARuleBoundToAMissingListener(t *testing.T) {
	cfg, guardrails, _, _ := boundEverything()
	cfg.Listeners[0].Name = "appdb-renamed"

	_, err := foldSidecarRules(cfg, guardrails, nil, nil)
	if err == nil {
		t.Fatal("want a refusal for a rule bound to a listener that no longer exists")
	}
	for _, want := range []string{"no-destructive-sql", "appdb"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must name the rule and the listener, it omits %q: %v", want, err)
		}
	}
}

// TestABindingWithNoListenerIsRefused pins the scope decision. A rule bound to
// a sidecar rather than a listener would write the document's top-level block,
// which a lane carrying its own mask block REPLACES -- so the same rule would
// apply on some lanes and be ignored on others, with nothing in the UI saying
// which. The listener is also what carries the protocol, and the protocol
// decides which rule types and masking strategies the lane can run at all.
func TestABindingWithNoListenerIsRefused(t *testing.T) {
	cfg, guardrails, masking, analyzers := boundEverything()
	for _, tt := range []struct {
		name  string
		bound []models.BoundRule
		fold  func(daemon.Config, []models.BoundRule) error
	}{
		{"guardrail", guardrails, func(c daemon.Config, b []models.BoundRule) error {
			_, err := foldSidecarRules(c, b, nil, nil)
			return err
		}},
		{"data masking", masking, func(c daemon.Config, b []models.BoundRule) error {
			_, err := foldSidecarRules(c, nil, b, nil)
			return err
		}},
		{"analyzer", analyzers, func(c daemon.Config, b []models.BoundRule) error {
			_, err := foldSidecarRules(c, nil, nil, b)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			unbound := append([]models.BoundRule{}, tt.bound...)
			unbound[0].ListenerName = ""
			err := tt.fold(cfg, unbound)
			if err == nil {
				t.Fatal("want a refusal for a binding that names no listener")
			}
			if !strings.Contains(err.Error(), "listener") {
				t.Errorf("the refusal must say what is missing: %v", err)
			}
		})
	}
}

// TestTwoAnalyzerRulesOnOneListenerAreRefused pins the one merge the daemon
// has no shape for: a listener runs ONE analyzer block, so two bound rules is
// a conflict rather than a union, and resolving it by whichever row came back
// last would make the served config depend on a sort order.
func TestTwoAnalyzerRulesOnOneListenerAreRefused(t *testing.T) {
	cfg, _, _, analyzers := boundEverything()
	second := analyzers[0]
	second.RuleName = "also-risky"

	_, err := foldSidecarRules(cfg, nil, nil, append(analyzers, second))
	if err == nil {
		t.Fatal("want a refusal for two analyzer rules on one listener")
	}
	for _, want := range []string{"risky-writes", "also-risky", "appdb"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must name both rules and the listener, it omits %q: %v", want, err)
		}
	}
}

// An analyzer rule carries the risk decision. It must not carry away the
// listener's own safety and cost controls with it.
//
// Replacing the block whole reverts two properties silently. `send: refuse`
// falls back to the inherited default, so statement text the operator kept
// away from a model vendor is posted to one; `fail_open: false` falls back to
// true, so a provider outage starts allowing what the block existed to deny.
// The document still validates and the lane still reports an analyzer, so
// nothing anywhere reports the downgrade.
func TestAnAnalyzerRuleKeepsTheListenersOwnControls(t *testing.T) {
	cfg, _, _, analyzers := boundEverything()
	denyOnOutage := false
	cfg.Listeners[0].Analyzer = &daemon.LaneAnalyzerConfig{
		Send:          daemon.SendRefuse,
		FailOpen:      &denyOnOutage,
		TimeoutSec:    10,
		MaxInputBytes: 8192,
		MaxCalls:      40,
		Cache:         &daemon.AnalyzerCacheConfig{Size: 4096, TTLSec: 900},
		// A level the rule also names, to prove the rule wins on the decision.
		HighRisk: "warn",
	}

	composed, err := foldSidecarRules(cfg, nil, nil, analyzers)
	if err != nil {
		t.Fatalf("composition failed: %v", err)
	}
	got := composed.Listeners[0].Analyzer
	if got == nil {
		t.Fatal("the lane lost its analyzer block entirely")
	}

	// Kept: the listener owns these, and the rule form cannot set them.
	if got.Send != daemon.SendRefuse {
		t.Errorf("send was downgraded to %q; statement text would reach the model vendor", got.Send)
	}
	if got.FailOpen == nil || *got.FailOpen {
		t.Errorf("fail_open reverted to allow-on-outage: %v", got.FailOpen)
	}
	if got.TimeoutSec != 10 || got.MaxInputBytes != 8192 || got.MaxCalls != 40 {
		t.Errorf("the lane's bounds were dropped: %+v", got)
	}
	if got.Cache == nil || got.Cache.Size != 4096 {
		t.Errorf("the lane's cache was dropped: %+v", got.Cache)
	}

	// Replaced: the rule owns what is classified and what each verdict does.
	if got.HighRisk != "block" || got.MediumRisk != "warn" {
		t.Errorf("the rule's risk actions did not win: high=%q medium=%q", got.HighRisk, got.MediumRisk)
	}
	if got.Trigger == nil || len(got.Trigger.Operations) != 2 {
		t.Errorf("the rule's trigger did not land: %+v", got.Trigger)
	}
	if !strings.Contains(got.Prompt, "payments schema") {
		t.Errorf("the rule's prompt did not land: %q", got.Prompt)
	}

	// And the stored row is untouched, like every other composition.
	if cfg.Listeners[0].Analyzer.HighRisk != "warn" {
		t.Error("composition wrote back into the stored listener block")
	}
}

// TestASpecWithAnUnknownKeyIsRefused pins the strict decode. sidecar_spec is a
// JSONB column and nothing in the database constrains its shape, so a key the
// daemon does not declare would otherwise reach a sidecar that refuses its
// whole document over it and cannot recover on its own.
func TestASpecWithAnUnknownKeyIsRefused(t *testing.T) {
	cfg, guardrails, _, _ := boundEverything()

	// `mode: observe` is a real field the daemon declares, and storing the
	// block verbatim is what makes it reachable from a control plane at all.
	// It must decode.
	guardrails[0].Spec = json.RawMessage(`{"mode":"observe","rules":[{"name":"r",` +
		`"type":"operation","operations":["drop"]}]}`)
	if _, err := foldSidecarRules(cfg, guardrails, nil, nil); err != nil {
		t.Fatalf("a field the daemon declares must decode: %v", err)
	}

	guardrails[0].Spec = json.RawMessage(`{"rules":[{"name":"r","type":"operation",` +
		`"operations":["drop"]}],"enforcement":"observe"}`)

	if _, err := foldSidecarRules(cfg, guardrails, nil, nil); err == nil {
		t.Fatal("want a refusal for a spec carrying a key no sidecar declares")
	}
}

// The rule owns review_mode when it names one, like approval_rule; otherwise
// the listener's own mode stays.
func TestAnAnalyzerRuleReviewModeWinsWhenSet(t *testing.T) {
	base := &daemon.LaneAnalyzerConfig{ReviewMode: "return"}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{}); got.ReviewMode != "return" {
		t.Errorf("a rule naming no mode dropped the listener's: %q", got.ReviewMode)
	}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{ReviewMode: "hold"}); got.ReviewMode != "hold" {
		t.Errorf("the rule's mode did not win: %q", got.ReviewMode)
	}
}

// spend_approval_on merges like review_mode: a rule spec that names it means
// it, and a spec that names none keeps the listener's.
func TestAnAnalyzerRuleSpendApprovalOnWinsWhenSet(t *testing.T) {
	base := &daemon.LaneAnalyzerConfig{SpendApprovalOn: daemon.SpendOnAccepted}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{}); got.SpendApprovalOn != daemon.SpendOnAccepted {
		t.Errorf("a rule naming none dropped the listener's: %q", got.SpendApprovalOn)
	}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{SpendApprovalOn: daemon.SpendOnForward}); got.SpendApprovalOn != daemon.SpendOnForward {
		t.Errorf("the rule's value did not win: %q", got.SpendApprovalOn)
	}
}

// on_refusal merges like fail_open: a rule spec that names it means it, and
// a spec that names none keeps the listener's.
func TestAnAnalyzerRuleOnRefusalWinsWhenSet(t *testing.T) {
	base := &daemon.LaneAnalyzerConfig{OnRefusal: daemon.RefusalError}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{}); got.OnRefusal != daemon.RefusalError {
		t.Errorf("a rule naming none dropped the listener's: %q", got.OnRefusal)
	}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{OnRefusal: daemon.RefusalHigh}); got.OnRefusal != daemon.RefusalHigh {
		t.Errorf("the rule's value did not win: %q", got.OnRefusal)
	}
}

// A rule spec that names rate_limit sets the lane's rate field by field, as
// the sidecar merges a block over its default; one that names none keeps the
// listener's.
func TestAnAnalyzerRuleRateLimitMergesFieldByField(t *testing.T) {
	base := &daemon.LaneAnalyzerConfig{RateLimit: &daemon.AnalyzerRateLimitConfig{Calls: 30, PerSec: 60, Burst: 10}}
	if got := mergeAnalyzerBlock(base, daemon.LaneAnalyzerConfig{}); got.RateLimit == nil ||
		*got.RateLimit != *base.RateLimit {
		t.Errorf("a rule naming no rate dropped the listener's: %+v", got.RateLimit)
	}
	rule := daemon.LaneAnalyzerConfig{RateLimit: &daemon.AnalyzerRateLimitConfig{Calls: 5}}
	got := mergeAnalyzerBlock(base, rule)
	want := daemon.AnalyzerRateLimitConfig{Calls: 5, PerSec: 60, Burst: 10}
	if got.RateLimit == nil || *got.RateLimit != want {
		t.Errorf("merged rate = %+v, want %+v", got.RateLimit, want)
	}
	if base.RateLimit.Calls != 30 {
		t.Error("the merge wrote back into the listener's block")
	}
}

// A return lane bound to a rule that holds nothing composes into a block the
// sidecar refuses; the plane refuses it first.
func TestAComposedBlockTheSidecarRefusesIsReported(t *testing.T) {
	cfg := daemon.Config{Listeners: []daemon.ListenerConfig{{
		Name:     "agents",
		Analyzer: mergeAnalyzerBlock(&daemon.LaneAnalyzerConfig{ReviewMode: "return"}, daemon.LaneAnalyzerConfig{HighRisk: "block"}),
	}}}
	err := validateComposedAnalyzers(cfg)
	if err == nil || !strings.Contains(err.Error(), "nothing on this lane would hold one") {
		t.Fatalf("the composed block was accepted: %v", err)
	}
}

// spend_approval_on: accepted needs the upstream's answer, which a postgres
// lane never reports; the sidecar refuses such a lane, so the plane does first.
func TestSpendApprovalOnALaneThatCannotSettleIsReported(t *testing.T) {
	block := func() *daemon.LaneAnalyzerConfig {
		return &daemon.LaneAnalyzerConfig{HighRisk: "require_review", ApprovalRule: "dba",
			SpendApprovalOn: daemon.SpendOnAccepted}
	}
	pg := daemon.Config{Listeners: []daemon.ListenerConfig{{Name: "appdb", Protocol: "postgres", Analyzer: block()}}}
	err := validateComposedAnalyzers(pg)
	if err == nil || !strings.Contains(err.Error(), "http, grpc and spanner lanes only") {
		t.Fatalf("spend_approval_on on a postgres lane was accepted: %v", err)
	}
	api := daemon.Config{
		// The plane serves an analyzer only with a provider named.
		Analyzer:  &daemon.AnalyzerConfig{Provider: "anthropic", Model: "m"},
		Listeners: []daemon.ListenerConfig{{Name: "api", Protocol: "http", Analyzer: block()}},
	}
	if err := validateComposedAnalyzers(api); err != nil {
		t.Errorf("spend_approval_on on an http lane was refused: %v", err)
	}
}

// A rule whose trigger has only exclude, bound to a lane that inherits
// opa.gate, composes into a document the sidecar refuses as a whole.
func TestAGatedExcludeOnlyTriggerIsReported(t *testing.T) {
	cfg := daemon.Config{
		OPA: &daemon.OPAConfig{URL: "http://opa:8181/v1/data/hoop", Gate: true},
		Listeners: []daemon.ListenerConfig{{
			Name: "api",
			Analyzer: &daemon.LaneAnalyzerConfig{HighRisk: "block", Trigger: &policy.AITrigger{
				Exclude: []policy.AITriggerItem{{Resources: []string{"/healthz"}}},
			}},
		}},
	}
	err := validateComposedAnalyzers(cfg)
	if err == nil || !strings.Contains(err.Error(), "trigger.exclude narrows nothing") {
		t.Fatalf("the gated exclude-only trigger was accepted: %v", err)
	}
}
