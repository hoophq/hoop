package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/hoophq/hoop/sidecar/policy"
)

func aiRule(name string) policy.Rule {
	return policy.Rule{
		Name: name,
		Type: policy.MatchAIAnalysis,
		Trigger: &policy.AITrigger{
			Operations: []inspect.Operation{inspect.OpDelete},
		},
		HighRisk: "block",
	}
}

func pgLane(rules ...policy.Rule) *Config {
	return &Config{
		Listeners: []ListenerConfig{{
			Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
			Guardrails: &GuardrailsConfig{Rules: rules},
		}},
	}
}

// An omitted trigger now means "classify everything" on an ungated lane:
// declaring the analyzer is the opt-in, and the resolved lane carries a
// startup note naming the per-statement cost.
func TestAIRuleWithoutTriggerClassifiesEverything(t *testing.T) {
	r := aiRule("risky")
	r.Trigger = nil
	cfg := pgLane(r)
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}

	lanes, err := Validate(cfg, nil)
	if err != nil {
		t.Fatalf("an untriggered ai_analysis rule was refused: %v", err)
	}
	var noted bool
	for _, n := range lanes[0].Notes {
		if strings.Contains(n, "no trigger") && strings.Contains(n, "every statement") {
			noted = true
		}
	}
	if !noted {
		t.Errorf("no startup note names the classify-everything cost: %v", lanes[0].Notes)
	}
}

// A rule naming no action for any level would allow every verdict, which
// looks like enforcement and is not.
func TestAIRuleWithoutAnyActionIsRefused(t *testing.T) {
	r := aiRule("risky")
	r.HighRisk = ""
	cfg := pgLane(r)
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("an ai_analysis rule with no actions was accepted")
	}
}

// The listener analyzer block holds statements for approval; the DEPRECATED
// rule form still cannot, and says so by name rather than shipping a config
// that appears to hold and quietly does not.
func TestRequireReviewIsRefusedOnTheDeprecatedRule(t *testing.T) {
	r := aiRule("risky")
	r.HighRisk = "require_review"
	cfg := pgLane(r)
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("require_review was accepted")
	}
	if !strings.Contains(err.Error(), "require_review") {
		t.Errorf("the error does not name the action: %v", err)
	}
}

func TestUnknownActionIsRefused(t *testing.T) {
	r := aiRule("risky")
	r.HighRisk = "explode"
	cfg := pgLane(r)
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}

	if err := cfg.Validate(); err == nil {
		t.Fatal("an unknown action was accepted")
	}
}

// Rules must never evaluate an ai_analysis rule: it needs a provider and a
// deadline. One reaching NewRules means a caller skipped the split, and
// accepting it would leave a rule that parses and matches nothing.
func TestPolicyRulesRefusesAIAnalysisType(t *testing.T) {
	_, err := policy.NewRules([]policy.Rule{aiRule("risky")})
	if err == nil {
		t.Fatal("policy.NewRules accepted an ai_analysis rule")
	}
}

// The split must keep ai rules out of the local set while preserving the
// order of what remains: first match still wins among locals.
func TestSplitAnalyzerRulesPreservesLocalOrder(t *testing.T) {
	local, ai := splitAnalyzerRules([]policy.Rule{
		{Name: "a", Type: policy.MatchOperation},
		aiRule("ai-1"),
		{Name: "b", Type: policy.MatchTable},
		aiRule("ai-2"),
	})

	if len(local) != 2 || local[0].Name != "a" || local[1].Name != "b" {
		t.Errorf("local rules = %v, want [a b] in order", names(local))
	}
	if len(ai) != 2 || ai[0].Name != "ai-1" || ai[1].Name != "ai-2" {
		t.Errorf("ai rules = %v, want [ai-1 ai-2]", names(ai))
	}
}

// An http block on a postgres lane would load and do nothing.
func TestHTTPBlockOnNonHTTPLaneIsRefused(t *testing.T) {
	cfg := &Config{
		Listeners: []ListenerConfig{{
			Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
			HTTP: &HTTPCodecConfig{CaptureBody: true},
		}},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("an http block on a postgres lane was accepted")
	}
	if !strings.Contains(err.Error(), "http") {
		t.Errorf("the error does not explain: %v", err)
	}
}

// A lane exposing Authorization to policy has put a bearer token into every
// decision log, audit record and prompt. One line of YAML must not be able to
// do that.
func TestForbiddenHeadersAreRefused(t *testing.T) {
	for _, name := range []string{"Authorization", "authorization", "Cookie", "Proxy-Authorization"} {
		cfg := &Config{
			Listeners: []ListenerConfig{{
				Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1",
				HTTP: &HTTPCodecConfig{CaptureBody: true, Headers: []string{name}},
			}},
		}
		if err := cfg.Validate(); err == nil {
			t.Errorf("header %q was accepted into the policy allowlist", name)
		}
	}
}

func TestOrdinaryHeaderIsAccepted(t *testing.T) {
	cfg := &Config{
		Listeners: []ListenerConfig{{
			Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1",
			HTTP: &HTTPCodecConfig{CaptureBody: true, Headers: []string{"Content-Type"}},
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("an ordinary header was refused: %v", err)
	}
}

// A credential in an endpoint URL would be published by GET /config, which
// reports the analyzer endpoint.
func TestEndpointCarryingCredentialsIsRefused(t *testing.T) {
	for _, endpoint := range []string{
		"https://user:pass@llm.internal/v1/messages",
		"https://llm.internal/v1/messages?api_key=secret",
	} {
		cfg := &AnalyzerConfig{Provider: "stub", Model: "m", Endpoint: endpoint}
		if problems := cfg.validate(false, true); len(problems) == 0 {
			t.Errorf("endpoint %q was accepted", endpoint)
		}
	}
}

// endpointHost must never render anything but a host, since that string goes
// into the admin view.
func TestEndpointHostRendersHostOnly(t *testing.T) {
	cfg := &AnalyzerConfig{Endpoint: "https://llm.internal:8443/v1/messages"}
	if got := cfg.endpointHost(); got != "llm.internal:8443" {
		t.Errorf("endpointHost() = %q, want the host only", got)
	}
}

// send=redacted with no detector would transmit raw text under a name that
// promises otherwise.
func TestRedactedSendWithoutDetectorIsRefused(t *testing.T) {
	cfg := &AnalyzerConfig{Provider: "stub", Model: "m", Send: SendRedacted}
	problems := cfg.validate(false, true)
	if len(problems) == 0 {
		t.Fatal("send=redacted with no pii section was accepted")
	}
	if !strings.Contains(strings.Join(problems, " "), "pii") {
		t.Errorf("the error does not name the missing section: %v", problems)
	}
}

func TestRedactedSendWithDetectorIsAccepted(t *testing.T) {
	cfg := &AnalyzerConfig{Provider: "stub", Model: "m", Send: SendRedacted}
	for _, p := range cfg.validate(true, true) {
		if strings.Contains(p, "pii") {
			t.Errorf("send=redacted was refused despite a detector: %v", p)
		}
	}
}

// A provider the binary does not link must be named as such, with the list of
// what IS linked: the usual cause is a config asking for vertex from a build
// that omitted it, and the bare name sends an operator to the wrong file.
func TestUnlinkedProviderNamesWhatIsLinked(t *testing.T) {
	cfg := &AnalyzerConfig{Provider: "definitely-not-linked", Model: "m"}
	problems := cfg.validate(false, true)
	if len(problems) == 0 {
		t.Fatal("an unlinked provider was accepted")
	}
	if !strings.Contains(strings.Join(problems, " "), "not linked") {
		t.Errorf("the error does not say the provider is unlinked: %v", problems)
	}
}

// fail_open defaults to FALSE, as every other evaluator does (ENG-1265): an
// unclassified statement is denied unless an operator chose otherwise.
func TestFailOpenDefaultsFalse(t *testing.T) {
	if (&AnalyzerConfig{}).failOpen() {
		t.Error("fail_open defaulted to true")
	}
	if (*AnalyzerConfig)(nil).failOpen() {
		t.Error("a missing analyzer section resolved fail_open to true")
	}
	if !(&AnalyzerConfig{FailOpen: new(true)}).failOpen() {
		t.Error("an explicit fail_open=true was ignored")
	}
	if (&AnalyzerConfig{FailOpen: new(false)}).failOpen() {
		t.Error("an explicit fail_open=false was ignored")
	}
}

// An http lane with no http block still gets its own codec: the registry's
// knows no credential header, so a lane resolving identity from one would
// see every request as carrying none. The lifted header stays out of what
// policy sees. An http block on a postgres lane changes nothing.
func TestHTTPLaneWithoutHTTPBlockLiftsItsCredential(t *testing.T) {
	f := laneCodecFactory(ListenerConfig{Protocol: "http", IdentityHeader: "authorization"}, nil)
	if f == nil {
		t.Fatal("an http lane with no http block got no codec factory")
	}
	codec := f()
	stmts, _, err := codec.Decode(inspect.FromClient, []byte("GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer tok\r\n\r\n"))
	if err != nil || len(stmts) != 1 {
		t.Fatalf("Decode: %d statements, %v", len(stmts), err)
	}
	if h := stmts[0].HTTP.Headers; h != nil {
		t.Errorf("the credential reached the captured headers: %v", h)
	}
	src, ok := codec.(interface {
		TakeCredential(*inspect.Statement) (string, bool)
	})
	if !ok {
		t.Fatalf("%T lifts no credential", codec)
	}
	if got, ok := src.TakeCredential(&stmts[0]); !ok || got != "Bearer tok" {
		t.Errorf("TakeCredential = %q, %v; want the request's Authorization", got, ok)
	}

	if f := laneCodecFactory(ListenerConfig{Protocol: "postgres", HTTP: &HTTPCodecConfig{CaptureBody: true}}, nil); f != nil {
		t.Error("a postgres lane got an http codec factory")
	}
}

// The factory must produce a FRESH codec per call: two connections sharing one
// stateful codec corrupt each other's reassembly buffer.
func TestCodecFactoryReturnsDistinctCodecs(t *testing.T) {
	f := laneCodecFactory(ListenerConfig{Protocol: "http", HTTP: &HTTPCodecConfig{CaptureBody: true}}, nil)
	if f == nil {
		t.Fatal("no factory for an http lane with capture on")
	}
	a, b := f(), f()
	if a == b {
		t.Error("the factory returned the same codec twice")
	}
	if a.Protocol() != inspect.HTTP {
		t.Errorf("factory produced a %q codec", a.Protocol())
	}
}

// A rule's own prompt beats the analyzer default, which beats the built-in.
// Deployment-wide context lives in analyzer.prompt; what one rule protects
// lives on the rule.
func TestPromptPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rulePrompt string
		cfgPrompt  string
		want       string
	}{
		{"rule wins", "rule text", "cfg text", "rule text"},
		{"config default applies", "", "cfg text", "cfg text"},
		{"built-in when neither", "", "", "Risk levels:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := aiRule("risky")
			r.Prompt = tc.rulePrompt
			cfg := &AnalyzerConfig{Provider: "stub", Model: "m", Prompt: tc.cfgPrompt}

			evs, err := buildAnalyzerEvaluators([]policy.Rule{r},
				&analyzerDeps{cfg: cfg, provider: stubAnalyzerProvider{}}, true, false)
			if err != nil {
				t.Fatalf("buildAnalyzerEvaluators: %v", err)
			}
			ev := evs[0].(*analyzer.Evaluator)
			if got := ev.SystemPrompt(); !strings.Contains(got, tc.want) {
				t.Errorf("prompt = %q, want it to contain %q", got, tc.want)
			}
			// Whatever the source, the contract survives.
			if !strings.Contains(ev.SystemPrompt(), "Never quote a literal value") {
				t.Error("the output contract was dropped")
			}
		})
	}
}

// Config.Validate now refuses a provider the binary does not link, so the
// positive-path tests need one registered. Registering from a _test.go file
// keeps it out of the shipped binary.
func init() {
	analyzer.Register("stub", func(analyzer.Options) (analyzer.Provider, error) {
		return stubAnalyzerProvider{}, nil
	})
}

type stubAnalyzerProvider struct{}

func (stubAnalyzerProvider) Name() string { return "stub" }

func (stubAnalyzerProvider) Classify(context.Context, string, string) (*analyzer.Result, error) {
	return &analyzer.Result{RiskLevel: analyzer.RiskLow}, nil
}

// A hot reload that rebuilds a rule's evaluator must not re-arm its call
// budget: the draining generation and the replacement pay from one purse.
// Two builds against one analyzerDeps stand in for two generations.
func TestTheCallBudgetSurvivesAnEvaluatorRebuild(t *testing.T) {
	deps := &analyzerDeps{
		cfg:      &AnalyzerConfig{Provider: "stub", Model: "m", MaxCalls: 1},
		provider: stubAnalyzerProvider{},
	}
	stmt := inspect.Statement{
		Protocol:  inspect.Postgres,
		Direction: inspect.FromClient,
		Text:      "DELETE FROM t",
		Operation: inspect.OpDelete,
	}

	gen1, err := buildAnalyzerEvaluators([]policy.Rule{aiRule("risky")}, deps, false, false)
	if err != nil {
		t.Fatalf("buildAnalyzerEvaluators: %v", err)
	}
	gen1[0].Evaluate(stmt) // spends the whole budget of 1

	gen2, err := buildAnalyzerEvaluators([]policy.Rule{aiRule("risky")}, deps, false, false)
	if err != nil {
		t.Fatalf("buildAnalyzerEvaluators: %v", err)
	}
	gen2[0].Evaluate(stmt)

	// One purse: the second generation saw the budget already spent. The
	// counter never exceeds MaxCalls across generations.
	if got := gen2[0].(*analyzer.Evaluator).Stats().Calls; got != 1 {
		t.Fatalf("calls across generations = %d, want the budget of 1", got)
	}

	// A DIFFERENT rule name is a different identity with its own purse.
	other, err := buildAnalyzerEvaluators([]policy.Rule{aiRule("other")}, deps, false, false)
	if err != nil {
		t.Fatalf("buildAnalyzerEvaluators: %v", err)
	}
	other[0].Evaluate(stmt)
	if got := other[0].(*analyzer.Evaluator).Stats().Calls; got != 1 {
		t.Fatalf("a fresh rule's budget = %d, want its own count of 1", got)
	}
}

// An analyzer on an HTTP lane no longer needs body capture: a bodiless
// request is judged from its path and headers. The lane loads either way.
func TestHTTPAIRuleLoadsWithoutCaptureBody(t *testing.T) {
	for _, h := range []*HTTPCodecConfig{nil, {Headers: []string{"Accept"}}, {CaptureBody: true}} {
		cfg := &Config{
			Analyzer: &AnalyzerConfig{Provider: "stub", Model: "m"},
			Listeners: []ListenerConfig{{
				Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1",
				HTTP:       h,
				Guardrails: &GuardrailsConfig{Rules: []policy.Rule{aiRule("risky")}},
			}},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("http=%+v: %v", h, err)
		}
	}
}

// An http_header rule reads only what the lane's codec captures. Naming a
// header outside `http.headers` is refused, with the header in the message;
// an inherited top-level rule is checked against each http lane the same
// way, and a lane of another protocol is left alone.
func TestHTTPHeaderRuleMustNameCapturedHeaders(t *testing.T) {
	accept := policy.Rule{Name: "no-secret-contents", Type: policy.MatchHTTPHeader}.
		WithHeaders(map[string][]string{"Accept": {"application/json"}})
	lane := func(h *HTTPCodecConfig, rules ...policy.Rule) ListenerConfig {
		lc := ListenerConfig{Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1", HTTP: h}
		if len(rules) > 0 {
			lc.Guardrails = &GuardrailsConfig{Rules: rules}
		}
		return lc
	}

	err := (&Config{Listeners: []ListenerConfig{lane(&HTTPCodecConfig{Headers: []string{"X-Hoop-User"}}, accept)}}).Validate()
	if err == nil || !strings.Contains(err.Error(), `header "accept"`) {
		t.Fatalf("a rule on an uncaptured header was accepted or not named: %v", err)
	}
	if err := (&Config{Listeners: []ListenerConfig{lane(nil, accept)}}).Validate(); err == nil {
		t.Fatal("a rule on a lane with no http block was accepted")
	}
	if err := (&Config{Listeners: []ListenerConfig{lane(&HTTPCodecConfig{Headers: []string{"accept"}}, accept)}}).Validate(); err != nil {
		t.Errorf("a rule on a captured header was refused: %v", err)
	}

	inherited := &Config{
		Guardrails: &GuardrailsConfig{Rules: []policy.Rule{accept}},
		Listeners:  []ListenerConfig{lane(nil)},
	}
	if err := inherited.Validate(); err == nil {
		t.Fatal("an inherited rule on an uncaptured header was accepted")
	}
	pg := pgLane(accept)
	if err := pg.Validate(); err != nil {
		t.Errorf("an http_header rule on a postgres lane was refused: %v", err)
	}
}

// The validator and the codec must read the same allowlist. A name with
// stray whitespace that the validator accepted but the codec never
// captured would leave a rule that loads and cannot match: the codec gets
// the normalized names, and it captures the header.
func TestHeaderAllowlistIsNormalizedForTheCodec(t *testing.T) {
	h := &HTTPCodecConfig{Headers: []string{"  Accept ", "Kubectl-Command"}}
	rule := policy.Rule{Name: "r", Type: policy.MatchHTTPHeader}.
		WithHeadersNot(map[string][]string{"accept": {"application/json;as=Table;*"}})
	cfg := &Config{Listeners: []ListenerConfig{{
		Name: "api", Protocol: "http", Listen: ":1", Upstream: "h:1", HTTP: h,
		Guardrails: &GuardrailsConfig{Rules: []policy.Rule{rule}},
	}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	codec := newHTTPCodec(h, "", false, false, nil, nil)()
	stmts, _, err := codec.Decode(inspect.FromClient, []byte("GET /x HTTP/1.1\r\nHost: h\r\nAccept: application/json\r\nKubectl-Command: kubectl get\r\n\r\n"))
	if err != nil || len(stmts) != 1 {
		t.Fatalf("Decode: %d statements, %v", len(stmts), err)
	}
	got := stmts[0].HTTP.Headers
	if got["accept"] != "application/json" || got["kubectl-command"] != "kubectl get" {
		t.Fatalf("codec captured %v; the padded allowlist entry was not normalized", got)
	}
}

// The same rule on a postgres lane needs nothing extra: statement text is
// always there.
func TestPostgresAIRuleNeedsNoCaptureBody(t *testing.T) {
	cfg := pgLane(aiRule("risky"))
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}
	if err := cfg.Validate(); err != nil {
		t.Errorf("a postgres ai_analysis rule was refused: %v", err)
	}
}

// The mssql lane is the case that shipped broken: the rule loaded, the lane
// enforced its local rules, and the analyzer classified nothing because no
// content builder was registered for the protocol. Validation must accept it
// now that one is, and must refuse any protocol that still has none rather
// than letting the silence recur.
func TestMSSQLAIRuleIsAccepted(t *testing.T) {
	cfg := pgLane(aiRule("risky"))
	cfg.Listeners[0].Protocol = "mssql"
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}
	if err := cfg.Validate(); err != nil {
		t.Errorf("an mssql ai_analysis rule was refused: %v", err)
	}
}

// A protocol whose statements no builder renders can never be classified, so
// the rule would load and stay silent: the analyzer returns before it has a
// status, leaving no finding and no annotation to notice.
//
// It goes through validateLane rather than Validate because every protocol
// this build ships has a builder. Validate would refuse the lane earlier, for
// the unrelated reason that no codec decodes it, and the test would pass
// without ever reaching the check it is written for.
func TestAIRuleOnALaneWithNoBuilderIsRefused(t *testing.T) {
	cfg := pgLane(aiRule("risky"))
	cfg.Analyzer = &AnalyzerConfig{Provider: "stub", Model: "m"}
	lc := cfg.Listeners[0]
	lc.Protocol = "relay-only"

	problems := strings.Join(cfg.validateLane(lc, "relay", true), "\n")
	if !strings.Contains(problems, "content builder") {
		t.Fatalf("an ai_analysis rule on a lane with no content builder was accepted: %q", problems)
	}
	if !strings.Contains(problems, "relay-only") {
		t.Errorf("the problem does not name the protocol: %q", problems)
	}
}

// Every one of these is a cost or safety bound whose zero value means "off".
// A negative reads as off too, so a typo silently removes the ceiling the
// operator wrote down. max_calls is the sharp one: it is the last line
// against a runaway workload.
func TestNegativeNumericsAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
		cfg  AnalyzerConfig
	}{
		{"max_calls", "max_calls", AnalyzerConfig{MaxCalls: -1}},
		{"max_output_tokens", "max_output_tokens", AnalyzerConfig{MaxOutputTokens: -1}},
		{"cache size", "cache.size", AnalyzerConfig{Cache: AnalyzerCacheConfig{Size: -1}}},
		{"cache ttl", "cache.ttl_sec", AnalyzerConfig{Cache: AnalyzerCacheConfig{TTLSec: -1}}},
		{"timeout", "timeout_sec", AnalyzerConfig{TimeoutSec: -1}},
		{"max_input_bytes", "max_input_bytes", AnalyzerConfig{MaxInputBytes: -1}},
		{"rate_limit calls", "rate_limit.calls", AnalyzerConfig{RateLimit: &AnalyzerRateLimitConfig{Calls: -1, PerSec: 60}}},
		{"rate_limit per_sec", "rate_limit.per_sec", AnalyzerConfig{RateLimit: &AnalyzerRateLimitConfig{Calls: 30, PerSec: -1}}},
		{"rate_limit burst", "rate_limit.burst", AnalyzerConfig{RateLimit: &AnalyzerRateLimitConfig{Calls: 30, PerSec: 60, Burst: -1}}},
		{"max_retries", "max_retries", AnalyzerConfig{MaxRetries: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.cfg
			c.Provider, c.Model = "stub", "m"
			problems := c.validate(false, true)
			if len(problems) == 0 {
				t.Fatalf("a negative %s was accepted", tc.key)
			}
			if !strings.Contains(strings.Join(problems, " "), tc.key) {
				t.Errorf("the error does not name %s: %v", tc.key, problems)
			}
		})
	}
}

// Zero stays legal: it is how each of these is turned off.
func TestZeroNumericsAreAccepted(t *testing.T) {
	c := AnalyzerConfig{Provider: "stub", Model: "m"}
	for _, p := range c.validate(false, true) {
		if strings.Contains(p, "negative") {
			t.Errorf("a zero value was refused as negative: %v", p)
		}
	}
}

// Sampling values outside what every provider accepts fail validation, which
// also runs off the host, so the control plane refuses them at save. Zero is
// a value, not "unset": temperature 0 is the deterministic setting.
func TestSamplingRangesAreChecked(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	k := func(v int) *int { return &v }
	for _, tc := range []struct {
		cfg  AnalyzerConfig
		want string // "" means valid
	}{
		{AnalyzerConfig{Temperature: f(0), TopP: f(0), TopK: k(1)}, ""},
		{AnalyzerConfig{Temperature: f(2), TopP: f(1)}, ""},
		{AnalyzerConfig{Temperature: f(2.5)}, "temperature"},
		{AnalyzerConfig{Temperature: f(-0.1)}, "temperature"},
		{AnalyzerConfig{TopP: f(1.1)}, "top_p"},
		{AnalyzerConfig{TopK: k(0)}, "top_k"},
	} {
		c := tc.cfg
		c.Provider, c.Model = "stub", "m"
		got := strings.Join(c.validate(false, false), "; ")
		switch {
		case tc.want == "" && got != "":
			t.Errorf("%+v refused: %s", tc.cfg, got)
		case tc.want != "" && !strings.Contains(got, tc.want):
			t.Errorf("%+v: problems %q, want one naming %s", tc.cfg, got, tc.want)
		}
	}
}

func boolp(b bool) *bool { return &b }

// Without a provider, the license decides: a sidecar without an Enterprise
// license uses the hosted model and says why, an Enterprise one refuses to
// start and names both ways out, and false turns the default off.
func TestHostedDefaultFollowsTheLicense(t *testing.T) {
	lane := []ListenerConfig{{Name: "pg", Protocol: "postgres", Analyzer: &LaneAnalyzerConfig{HighRisk: "warn"}}}
	expired := licensetest.Status(t, licensetest.Expiring(-time.Hour))

	free := &Config{Listeners: lane}
	if a, err := free.effectiveAnalyzer(); err != nil || a == nil || !a.hostedDefault || a.providerName() != hostedProvider {
		t.Errorf("no license, no section: %+v, %v; want the hosted default", a, err)
	}
	var b strings.Builder
	ReportHostedAnalyzer(&b, free)
	if !strings.Contains(b.String(), "PII") || !strings.Contains(b.String(), "use_hoop_llm_provider: false") {
		t.Errorf("default notice = %q, want the PII warning and the way to turn it off", b.String())
	}

	for name, lic := range map[string]license.Status{"valid": licensed(t), "expired": expired} {
		ent := &Config{Listeners: lane, lic: lic}
		if _, err := ent.effectiveAnalyzer(); err == nil || !strings.Contains(err.Error(), "use_hoop_llm_provider: true") {
			t.Errorf("%s enterprise license, no provider: %v, want a refusal naming the opt-in", name, err)
		}
		ent.Analyzer = &AnalyzerConfig{UseHoopLLMProvider: boolp(true)}
		if a, err := ent.effectiveAnalyzer(); err != nil || !a.hosted() || a.hostedDefault {
			t.Errorf("%s enterprise license, opted in: %+v, %v", name, a, err)
		}
	}

	withCred := &Config{Listeners: lane, Analyzer: &AnalyzerConfig{CredentialsFile: "/k"}}
	if a, _ := withCred.effectiveAnalyzer(); len(a.validate(false, false)) == 0 {
		t.Error("the hosted default accepted a credentials_file it would try to read")
	}

	off := &Config{Listeners: lane, Analyzer: &AnalyzerConfig{UseHoopLLMProvider: boolp(false)}}
	if a, _ := off.effectiveAnalyzer(); a.hosted() || len(a.validate(false, false)) == 0 {
		t.Errorf("use_hoop_llm_provider: false with no provider: hosted=%v, want off and a validation problem", a.hosted())
	}

	if a, err := (&Config{}).effectiveAnalyzer(); a != nil || err != nil {
		t.Errorf("no lane analyzes: %+v, %v; want no analyzer", a, err)
	}
}

// The hosted provider is chosen by use_hoop_llm_provider, never by name, and
// cannot be combined with a provider or a credential.
func TestHostedProviderOptInIsExclusive(t *testing.T) {
	joined := func(c *AnalyzerConfig) string { return strings.Join(c.validate(false, false), "\n") }
	if got := joined(&AnalyzerConfig{Provider: hostedProvider, Model: "m"}); !strings.Contains(got, "use_hoop_llm_provider") {
		t.Errorf("provider %q accepted directly: %q", hostedProvider, got)
	}
	if got := joined(&AnalyzerConfig{UseHoopLLMProvider: boolp(true)}); got != "" {
		t.Errorf("opt-in without model or endpoint refused: %q", got)
	}
	for name, c := range map[string]*AnalyzerConfig{
		"with provider":    {UseHoopLLMProvider: boolp(true), Provider: "openai", Model: "m"},
		"with credentials": {UseHoopLLMProvider: boolp(true), CredentialsFile: "/k"},
	} {
		if joined(c) == "" {
			t.Errorf("opt-in %s accepted", name)
		}
	}
}

// The hosted model is named everywhere an operator looks.
func TestHostedProviderIsReported(t *testing.T) {
	a := &AnalyzerConfig{UseHoopLLMProvider: boolp(true)}
	if a.providerName() != hostedProvider || a.modelName() != analyzer.HostedModel || a.endpointHost() != "ai-session-analyzer-default.hoop.dev" {
		t.Errorf("reported %q %q %q", a.providerName(), a.modelName(), a.endpointHost())
	}
	var b strings.Builder
	ReportHostedAnalyzer(&b, &Config{Analyzer: &AnalyzerConfig{Provider: "openai", Model: "m"}})
	if b.Len() != 0 {
		t.Errorf("own provider got the hosted notice: %q", b.String())
	}
}
