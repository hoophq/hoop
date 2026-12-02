package daemon

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/hoophq/hoop/sidecar/policy"
)

// patternLane is a lane kind a resource pattern reads, with a pattern
// policy.ValidRulePattern refuses and one it accepts. A "*" stands for one
// whole segment, and a gRPC service name is one segment. codec is what an
// analyzer and an http_header rule need on the lane.
type patternLane struct {
	protocol, upstream, codec, bad, good string
}

var patternLanes = []patternLane{
	{"grpc", "h:1", `"grpc":{"raw":{"string_fields":[{"method":"/repro.v1.Alpha/Upload","response":["2"]}]},` +
		`"capture_payload":true}`, "/repro.v1.*/Upload", "/repro.v1.Alpha/*"},
	{"http", "h:80", `"http":{"headers":["x-tenant"]}`, "/api/v1*/users", "/api/v1/**"},
}

// patternSite is one place a config holds a resource pattern that feeds
// policy.MatchResource. In listener, top and want, %[1]s is the pattern.
// top is a top-level block; httpOnly marks a block only an http lane takes.
// resolved marks a site that reads only the resolved resource: a trigger and
// match_ignore. library marks rule_library, which serves every lane.
type patternSite struct {
	name, listener, top, want   string
	httpOnly, resolved, library bool
}

var patternSites = []patternSite{
	{
		name:     "http_resource rule",
		listener: `"guardrails":{"rules":[{"name":"deny-upload","type":"http_resource","resources":["%[1]s"]}]}`,
		want:     `deny-upload: resource "%[1]s" matches no request as written: segment `,
	},
	{
		name: "http_header rule scope",
		listener: `"guardrails":{"rules":[{"name":"deny-upload","type":"http_header",` +
			`"resources":["%[1]s"],"headers":{"x-tenant":[]}}]}`,
		want: `deny-upload: resource "%[1]s" matches no request as written: segment `,
	},
	{
		name:     "analyzer trigger.resources",
		listener: `"analyzer":{"trigger":{"resources":["%[1]s"]},"high":"block"}`,
		want:     `trigger.resources "%[1]s" matches no request as written: segment `,
		resolved: true,
	},
	{
		name:     "analyzer trigger.any",
		listener: `"analyzer":{"trigger":{"any":[{"resources":["%[1]s"]}]},"high":"block"}`,
		want:     `trigger.any[0].resources "%[1]s" matches no request as written: segment `,
		resolved: true,
	},
	{
		name: "analyzer trigger.exclude",
		listener: `"analyzer":{"trigger":{"resources":["/ok/*"],"exclude":[{"resources":["%[1]s"]}]},` +
			`"high":"block"}`,
		want:     `trigger.exclude[0].resources "%[1]s" matches no request as written: segment `,
		resolved: true,
	},
	{
		name: "ai_analysis rule trigger",
		listener: `"guardrails":{"rules":[{"name":"risky","type":"ai_analysis",` +
			`"trigger":{"resources":["%[1]s"]},"high":"block"}]}`,
		want:     `ai_analysis rule "risky": trigger.resources "%[1]s" matches no request as written: segment `,
		resolved: true,
	},
	{
		// At build a library rule that fails to compile is dropped with a
		// note, so the config check is the only place it can be refused.
		name:    "rule_library guardrail",
		top:     `"rule_library":{"guardrails":[{"name":"deny-upload","type":"http_resource","resources":["%[1]s"]}]}`,
		want:    `rule_library.guardrails[0]: deny-upload: resource "%[1]s" matches no request as written: segment `,
		library: true,
	},
	{
		name: "match_ignore",
		listener: `"analyzer":{"trigger":{"resources":["/ok/*"]},"high":"require_review","approval_rule":"r",` +
			`"match_ignore":[{"resources":["%[1]s"],"fields":[["metadata","annotations"]]}]}`,
		want:     `match_ignore[0] resources[0] "%[1]s" matches no request as written: segment `,
		httpOnly: true,
		resolved: true,
	},
}

// doc is a sidecar config with one listener of this kind, carrying the
// site's blocks with pattern in them. A zero site gives the bare lane.
func (l patternLane) doc(site patternSite, pattern string) string {
	top, listener := "", ""
	if site.top != "" {
		top = fmt.Sprintf(site.top, pattern) + ","
	}
	if site.listener != "" {
		listener = "," + fmt.Sprintf(site.listener, pattern)
	}
	return `{"analyzer":{"provider":"stub","model":"m"},"audit":{"file":"-"},` + top +
		`"listeners":[{"name":"api","protocol":"` + l.protocol + `","listen":"127.0.0.1:0",` +
		`"upstream":"` + l.upstream + `",` + l.codec + listener + `}]}`
}

func (s patternSite) runsOn(l patternLane) bool { return !s.httpOnly || l.protocol == "http" }

// A pattern that can never match is refused where a config is written or
// checked: where the sidecar loads its file (boot and -validate read it the
// same way) and where the control plane checks a document it is about to
// store. A document the plane served still loads (patternreach.go). The
// same document with a pattern that can match loads everywhere.
func TestAResourcePatternThatMatchesNothingIsRefused(t *testing.T) {
	for _, lane := range patternLanes {
		for _, site := range patternSites {
			if !site.runsOn(lane) {
				continue
			}
			name := lane.protocol + "/" + site.name
			assertPatternRefused(t, name, lane, site, lane.bad, fmt.Sprintf(site.want, lane.bad))
			assertPatternLoads(t, name, lane, site, lane.good)
		}
	}
}

// assertPatternRefused checks that a config file and the control plane's
// check refuse the site holding pattern, with want in the reason, and that
// the same document loads when the plane serves it.
func assertPatternRefused(t *testing.T, name string, lane patternLane, site patternSite, pattern, want string) {
	t.Helper()
	bad := lane.doc(site, pattern)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: LoadConfig = %v, want it to contain %q", name, err, want)
	}
	if err := CheckConfigBytes([]byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: CheckConfigBytes = %v, want it to contain %q", name, err, want)
	}
	if _, err := loadServedConfigBytes([]byte(bad)); err != nil {
		t.Errorf("%s: a served document was refused: %v", name, err)
	}
}

// assertPatternLoads checks that the sidecar and the control plane accept
// the site holding pattern.
func assertPatternLoads(t *testing.T, name string, lane patternLane, site patternSite, pattern string) {
	t.Helper()
	doc := lane.doc(site, pattern)
	if _, err := LoadConfigBytes([]byte(doc)); err != nil {
		t.Errorf("%s: LoadConfigBytes(%s) = %v, want it loaded", name, pattern, err)
	}
	if err := CheckConfigBytes([]byte(doc)); err != nil {
		t.Errorf("%s: CheckConfigBytes(%s) = %v, want it accepted", name, pattern, err)
	}
}

// Every pattern that can match a request on any lane still loads at every
// site: escapes and a query string that loaded before.
func TestAResourcePatternThatCanMatchStillLoads(t *testing.T) {
	for _, lane := range patternLanes {
		for _, site := range patternSites {
			if !site.runsOn(lane) {
				continue
			}
			for _, p := range []string{
				"/", "/**", "/api/*/users", "/api/v1/**", "/api/v1/namespaces/*/secrets/**",
				"/files/my%20report", "/api/users?limit=10",
			} {
				assertPatternLoads(t, lane.protocol+"/"+site.name, lane, site, p)
			}
		}
	}
}

// Some patterns reach only some lanes or sites, and load only there:
//   - "*.ext" is how the HTTP codec writes a dynamic segment with an
//     extension. A grpc lane keeps the method path as sent, where "*"
//     inside a segment is no wildcard, so /*.Alpha/Upload never matches
//     /repro.v1.Alpha/Upload there. The library serves every lane and
//     accepts it; a grpc lane keeps it with a note
//     (TestALibraryRuleKeepsEveryPatternOnEveryLane).
//   - A dot segment survives only in the unresolved form, which only a rule
//     reads; a trigger and match_ignore read the resolved resource.
//   - An empty segment survives only in the unresolved form, beside a dot
//     segment.
func TestAResourcePatternLoadsOnlyWhereItCanMatch(t *testing.T) {
	normalized := func(l patternLane, s patternSite) bool { return l.protocol == "http" || s.library }
	unresolved := func(_ patternLane, s patternSite) bool { return !s.resolved }
	for _, tc := range []struct {
		pattern, reason string
		loads           func(patternLane, patternSite) bool
	}{
		{"/*.Alpha/Upload", `segment "*.Alpha": "*" stands for one whole segment`, normalized},
		{"/reports/*.pdf", `segment "*.pdf": "*" stands for one whole segment`, normalized},
		{"/admin/../public", `segment "..": a resource arrives with its dot segments resolved`, unresolved},
		{"/admin//../public", "it has an empty segment", unresolved},
		{"/api//users", "it has an empty segment", func(patternLane, patternSite) bool { return false }},
	} {
		for _, lane := range patternLanes {
			for _, site := range patternSites {
				if !site.runsOn(lane) {
					continue
				}
				name := lane.protocol + "/" + site.name + "/" + tc.pattern
				if tc.loads(lane, site) {
					assertPatternLoads(t, name, lane, site, tc.pattern)
					continue
				}
				want := strings.TrimSuffix(fmt.Sprintf(site.want, tc.pattern), "segment ") + tc.reason
				assertPatternRefused(t, name, lane, site, tc.pattern, want)
			}
		}
	}
}

// The control plane never builds a lane, so a pii rule must not hide the
// rule beside it: the rules are compiled as if a scanner were attached.
func TestAPIIRuleDoesNotHideAnInertPatternFromThePlane(t *testing.T) {
	doc := patternLanes[1].doc(patternSite{listener: `"guardrails":{"rules":[` +
		`{"name":"no-cpf","type":"pii","entities":["BR_CPF"]},` +
		`{"name":"deny-upload","type":"http_resource","resources":["%[1]s"]}]}`}, "/api/v1*/users")
	want := `deny-upload: resource "/api/v1*/users" matches no request as written`
	if err := CheckConfigBytes([]byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("CheckConfigBytes = %v, want it to contain %q", err, want)
	}
}

// The control plane saves an analyzer rule through the block export, which
// does not know the lane. A trigger and match_ignore read the resolved
// resource only, so a dot segment is refused there too.
func TestTheAnalyzerBlockExportRefusesAnInertPattern(t *testing.T) {
	for _, bad := range []string{patternLanes[0].bad, patternLanes[1].bad, "/admin/../public", "/api//users"} {
		for site, la := range map[string]*LaneAnalyzerConfig{
			"trigger.resources": {Trigger: &policy.AITrigger{Resources: []string{bad}}},
			"trigger.any[0].resources": {Trigger: &policy.AITrigger{
				Any: []policy.AITriggerItem{{Resources: []string{bad}}}}},
			"trigger.exclude[0].resources": {Trigger: &policy.AITrigger{
				Resources: []string{"/ok/*"},
				Exclude:   []policy.AITriggerItem{{Resources: []string{bad}}}}},
		} {
			la.HighRisk = "block"
			want := fmt.Sprintf(`%s %q matches no request as written`, site, bad)
			if got := strings.Join(ValidateLaneAnalyzerBlock(la, "rule"), "; "); !strings.Contains(got, want) {
				t.Errorf("%s: ValidateLaneAnalyzerBlock = %q, want %q", site, got, want)
			}
		}
	}

	for _, bad := range []string{"/api/v1*/users", "/admin/../public", "/api//users"} {
		la := &LaneAnalyzerConfig{
			HighRisk: "require_review", ApprovalRule: "r",
			MatchIgnore: []analyzer.MatchIgnore{{
				Resources: []string{bad},
				Fields:    [][]string{{"metadata", "annotations"}},
			}},
		}
		want := fmt.Sprintf(`match_ignore[0] resources[0] %q matches no request as written`, bad)
		if got := strings.Join(ValidateLaneAnalyzerBlock(la, "rule"), "; "); !strings.Contains(got, want) {
			t.Errorf("match_ignore: ValidateLaneAnalyzerBlock = %q, want %q", got, want)
		}
	}
}

// The control plane knows the lane once a rule is bound to it, and asks
// these two. A grpc or spanner lane keeps the method path as sent, so it
// refuses "*.ext"; an http lane takes it. A pattern every lane refuses is
// left to the lane-blind check, so it is not said twice.
func TestThePlaneRefusesAPatternTheBoundLaneCannotReach(t *testing.T) {
	const pattern = "/*.Alpha/Upload"
	for _, tc := range []struct {
		protocol string
		refused  bool
	}{{"grpc", true}, {"spanner", true}, {"http", false}} {
		lc := ListenerConfig{Name: "api", Protocol: tc.protocol,
			Analyzer: &LaneAnalyzerConfig{Trigger: &policy.AITrigger{
				Any: []policy.AITriggerItem{{Resources: []string{pattern}}}}},
			Guardrails: &GuardrailsConfig{Rules: []policy.Rule{{Name: "risky", Type: policy.MatchAIAnalysis,
				Trigger: &policy.AITrigger{Resources: []string{pattern}}}}}}
		triggers := strings.Join(ValidateLaneTriggers(Config{Listeners: []ListenerConfig{lc}}), "; ")
		rules := strings.Join(ValidateRuleResourcesOnLane([]policy.Rule{
			policy.Rule{Name: "deny-upload", Type: policy.MatchHTTPResource}.WithResources(pattern),
			policy.Rule{Name: "inert", Type: policy.MatchHTTPResource}.WithResources("/api/v1*/users"),
		}, lc), "; ")
		for _, c := range [...]struct{ got, want string }{
			{triggers, `api: analyzer block: trigger.any[0].resources "/*.Alpha/Upload" matches no request as written: ` +
				`segment "*.Alpha": "*" stands for one whole segment`},
			{triggers, `api: ai_analysis rule "risky": trigger.resources "/*.Alpha/Upload" matches no request as written`},
			{rules, `deny-upload: resource "/*.Alpha/Upload" matches no request as written: segment "*.Alpha"`},
		} {
			if strings.Contains(c.got, c.want) != tc.refused {
				t.Errorf("%s: got %q, want refused=%v with %q", tc.protocol, c.got, tc.refused, c.want)
			}
		}
		if strings.Contains(rules, "inert") {
			t.Errorf("%s: %q repeats a refusal ValidateRules gives", tc.protocol, rules)
		}
	}
}

// rule_library serves every lane, so it keeps a "*.ext" pattern, and a
// library rule keeps every pattern on every lane: it is not new authoring.
// On a grpc lane "*" inside a segment is no wildcard, so the lane notes the
// pattern, which matches only a method path holding that literal star. The
// same pattern is refused in a rule the AI creates there.
func TestALibraryRuleKeepsEveryPatternOnEveryLane(t *testing.T) {
	pdf := policy.Rule{Name: "no-pdf", Type: policy.MatchHTTPResource, Message: "m"}.WithResources("/reports/*.pdf")
	mixed := policy.Rule{Name: "no-invoices", Type: policy.MatchHTTPResource, Message: "m"}.
		WithResources("/reports/*.pdf", "/billing.v1.Invoices/Get")
	lib := aiLibrary()
	lib.Guardrails = append(lib.Guardrails, pdf, mixed)
	const reason = `segment "*.pdf": "*" stands for one whole segment`
	for _, tc := range []struct {
		protocol string
		notes    []string
	}{
		{"grpc", []string{
			fmt.Sprintf(libraryRuleFormat, "no-pdf", "/reports/*.pdf", reason),
			fmt.Sprintf(libraryRuleFormat, "no-invoices", "/reports/*.pdf", reason),
		}},
		{"http", nil},
	} {
		la := aiBlock("warn", LevelAIRule{Guardrails: &AIRuleOptions{Mode: "existing_and_new"}})
		out, notes, err := buildLaneAIRules(lib, la, ListenerConfig{Name: "api", Protocol: tc.protocol, Analyzer: la},
			stubPlugin{entities: []string{"EMAIL_ADDRESS"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rules := map[string][]string{}
		for _, r := range out.levels[analyzer.RiskHigh].Guardrails.Rules {
			rules[r.Name] = r.Resources
		}
		if !slices.Equal(out.patternNotes, tc.notes) {
			t.Errorf("%s: pattern notes %q, want %q", tc.protocol, out.patternNotes, tc.notes)
		}
		for _, n := range tc.notes {
			if !slices.Contains(notes, n) {
				t.Errorf("%s: notes %q lack %q", tc.protocol, notes, n)
			}
		}
		if !slices.Equal(rules["no-pdf"], pdf.Resources) || !slices.Equal(rules["no-invoices"], mixed.Resources) {
			t.Errorf("%s: library rules %q, want every pattern kept", tc.protocol, rules)
		}
		if _, err := out.compileLibrary(pdf); err != nil {
			t.Errorf("%s: compiling the library rule: %v", tc.protocol, err)
		}
		ai := pdf
		ai.Name = "ai-guardrail"
		if _, err := out.compileGuardrail(ai); (err != nil) != (tc.protocol == "grpc") {
			t.Errorf("%s: compiling an AI-created *.pdf guardrail: %v, want refused on grpc only", tc.protocol, err)
		}
	}
}

// End to end, through the analyzer: a raw grpc lane whose analyzer may apply
// the library guardrail "/reports/*.pdf" builds from a config file and from
// a served document, and the guardrail denies a call whose method path is
// that literal text. The grpc parser accepts that path and the lane keeps
// it as the resource.
func TestAGRPCLaneAppliesALibraryRuleWithALiteralStar(t *testing.T) {
	lic, err := json.Marshal(licensetest.Document(t, licensetest.Enterprise()))
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"license":` + string(lic) + `,"analyzer":{"provider":"stub","model":"m"},"audit":{"file":"-"},` +
		`"rule_library":{"guardrails":[{"name":"no-pdf","type":"http_resource","resources":["/reports/*.pdf"],` +
		`"message":"no pdf reports"}]},` +
		`"listeners":[{"name":"api","protocol":"grpc","listen":"127.0.0.1:0","upstream":"h:1",` +
		patternLanes[0].codec + `,"analyzer":{"high":"warn","ai_rules":{"high":{"guardrails":{"rules":["no-pdf"]}}}}}]}`
	for name, load := range map[string]func([]byte) (*Config, error){
		"config file": LoadConfigBytes,
		"served":      loadServedConfigBytes,
	} {
		cfg, err := load([]byte(doc))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := cfg.UseLicense(license.Ref{Value: cfg.License, Source: PlaneLicenseSource}); err != nil {
			t.Fatal(err)
		}
		agent := &ruleAgent{calls: []analyzer.ToolCall{toolCall("apply_guardrail", `{"rule":"no-pdf","reason":"pdf"}`)}}
		det := stubPlugin{entities: []string{"EMAIL_ADDRESS"}}
		lanes, err := buildLanes(cfg, det, &analyzerDeps{cfg: cfg.Analyzer, provider: agent})
		if err != nil {
			t.Fatalf("%s: buildLanes: %v", name, err)
		}
		want := fmt.Sprintf(libraryRuleFormat, "no-pdf", "/reports/*.pdf",
			`segment "*.pdf": "*" stands for one whole segment`)
		if !slices.Contains(lanes[0].notes, want) {
			t.Errorf("%s: notes %q lack %q", name, lanes[0].notes, want)
		}
		// The lane's own parser and statement builder: the path is a method,
		// and it reaches the rule as the resource, star and all.
		service, method, ok := splitGRPCMethod("/reports/*.pdf")
		if !ok {
			t.Fatal("the grpc lane refuses /reports/*.pdf as a method path")
		}
		req := httptest.NewRequest(http.MethodPost, "http://h/reports/*.pdf", nil)
		call := newLaneStatements(req, service, method, nil, inspect.GRPC, nil).
			base(inspect.FromClient, req.Header)
		call.HTTP.Body = `{"1":"annual"}`
		if call.HTTP.Resource != "/reports/*.pdf" {
			t.Fatalf("resource %q", call.HTTP.Resource)
		}
		if v := (policy.Chain{lanes[0].policy}).EvaluateWith(call, &policy.EvalContext{}); !v.Denied ||
			v.Message != "no pdf reports" {
			t.Errorf("%s: verdict %+v, want the library guardrail to deny", name, v)
		}
	}
}

// licensedDoc is a document with one listener, licensed as the plane serves
// it, so a test can carry more than the free tier's one rule.
func licensedDoc(t *testing.T, protocol, codec, rules string) string {
	t.Helper()
	lic, err := json.Marshal(licensetest.Document(t, licensetest.Enterprise()))
	if err != nil {
		t.Fatal(err)
	}
	if codec != "" {
		codec = "," + codec
	}
	return `{"license":` + string(lic) + `,"audit":{"file":"-"},"log_level":"info","listeners":[{"name":"api",` +
		`"protocol":"` + protocol + `","listen":"127.0.0.1:0","upstream":"h:1"` + codec +
		`,"guardrails":{"rules":[` + rules + `]}}]}`
}

// servedLanes loads raw as the control plane serves it and builds its lanes.
func servedLanes(t *testing.T, raw string) []lane {
	t.Helper()
	cfg, err := loadServedConfigBytes([]byte(raw))
	if err != nil {
		t.Fatalf("a served document was refused: %v", err)
	}
	if err := cfg.UseLicense(license.Ref{Value: cfg.License, Source: PlaneLicenseSource}); err != nil {
		t.Fatal(err)
	}
	lanes, err := buildLanes(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lanes
}

// assertFileRefuses checks that a config file and the plane's check refuse
// raw with want in the reason.
func assertFileRefuses(t *testing.T, raw, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a config file: LoadConfig = %v, want %q", err, want)
	}
	if err := CheckConfigBytes([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the plane's check: CheckConfigBytes = %v, want %q", err, want)
	}
}

// assertWarnedOnce applies served on a heartbeat twice, from base, and checks
// that each warning is logged exactly once.
func assertWarnedOnce(t *testing.T, base, served string, warnings []string) {
	t.Helper()
	rl, buf := testReloader(t, base)
	for range 2 {
		if got := handleWith(rl, buf, served); got != reloadApplied && got != reloadUnchanged {
			t.Fatalf("outcome = %v, want applied; log:\n%s", got, buf)
		}
	}
	for _, n := range warnings {
		if got := strings.Count(buf.String(), strconv.Quote(n)); got != 1 {
			t.Errorf("%q logged %d times, want once; log:\n%s", n, got, buf)
		}
	}
	if rl.gen != 1 {
		t.Errorf("generation %d, want the document applied once", rl.gen)
	}
}

// A document the control plane served is not refused for a resource pattern
// a config file refuses: the plane may serve one it stored before it checked,
// and one shared lane would stop the whole fleet. The lane runs every
// pattern as the release before the check did and warns once per document.
func TestAServedGRPCDocumentRunsEveryPatternAndWarns(t *testing.T) {
	rules := `{"name":"deny-upload","type":"http_resource","resources":["/*.Alpha/Upload","/repro.v1.Alpha/*"]},` +
		`{"name":"deny-reports","type":"http_resource","resources":["/reports/*.pdf"]}`
	served := licensedDoc(t, "grpc", patternLanes[0].codec, rules)
	warnings := []string{
		`guardrail rule "deny-upload": resource "/*.Alpha/Upload" is refused in a config file ` +
			`(segment "*.Alpha": "*" stands for one whole segment)` + servedSuffix,
		`guardrail rule "deny-reports": resource "/reports/*.pdf" is refused in a config file ` +
			`(segment "*.pdf": "*" stands for one whole segment)` + servedSuffix,
	}
	assertFileRefuses(t, served, `segment "*.Alpha"`)

	ln := servedLanes(t, served)[0]
	if !slices.Equal(ln.patternNotes, warnings) || !slices.Equal(ln.rules, []string{"deny-upload", "deny-reports"}) {
		t.Errorf("pattern notes %q and rules %q, want %q and both rules", ln.patternNotes, ln.rules, warnings)
	}
	for _, n := range warnings {
		if !slices.Contains(ln.notes, n) {
			t.Errorf("startup notes %q lack %q", ln.notes, n)
		}
	}
	call := func(method string) inspect.Statement {
		return inspect.Statement{Protocol: inspect.GRPC, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "POST", Resource: method}}
	}
	if !ln.policy.Evaluate(call("/repro.v1.Alpha/Upload")).Denied {
		t.Error("the reachable pattern no longer denies /repro.v1.Alpha/Upload")
	}
	if ln.policy.Evaluate(call("/repro.v1.Beta/Upload")).Denied {
		t.Error("/repro.v1.Beta/Upload was denied")
	}

	base := licensedDoc(t, "grpc", patternLanes[0].codec,
		`{"name":"deny-upload","type":"http_resource","resources":["/repro.v1.Beta/*"]}`)
	assertWarnedOnce(t, base, served, warnings)
}

// The check refuses /api/v1*/users, and a request whose path holds that
// literal star still matches it: the codec keeps the star
// (TestALiteralStarSegmentCanNoLongerBeNamed). A served document keeps
// denying that request after the upgrade, and warns once.
func TestAServedHTTPDocumentKeepsDenyingALiteralStarPath(t *testing.T) {
	served := licensedDoc(t, "http", "",
		`{"name":"deny-star","type":"http_resource","resources":["/api/v1*/users"]}`)
	warning := `guardrail rule "deny-star": resource "/api/v1*/users" is refused in a config file ` +
		`(segment "v1*": "*" stands for one whole segment, or the name in *.pdf)` + servedSuffix
	assertFileRefuses(t, served, `deny-star: resource "/api/v1*/users" matches no request as written`)

	ln := servedLanes(t, served)[0]
	if !slices.Equal(ln.patternNotes, []string{warning}) {
		t.Errorf("pattern notes %q, want %q", ln.patternNotes, warning)
	}
	req := func(path string) inspect.Statement {
		return inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "GET", Resource: path}}
	}
	if !ln.policy.Evaluate(req("/api/v1*/users")).Denied {
		t.Error("the literal-star path the released sidecar denied is now allowed")
	}
	if ln.policy.Evaluate(req("/api/v1/users")).Denied {
		t.Error("/api/v1/users was denied")
	}

	base := licensedDoc(t, "http", "", `{"name":"deny-star","type":"http_resource","resources":["/api/v2/users"]}`)
	assertWarnedOnce(t, base, served, []string{warning})
}

// A served trigger or match_ignore keeps every pattern too, and the lane
// warns about each one a config file refuses.
func TestAServedScopeKeepsItsPatternsAndWarns(t *testing.T) {
	for _, site := range patternSites {
		if !site.resolved {
			continue
		}
		lane := patternLanes[1]
		cfg, err := loadServedConfigBytes([]byte(lane.doc(site, "/admin/../public")))
		if err != nil {
			t.Fatalf("%s: a served document was refused: %v", site.name, err)
		}
		lc := cfg.Listeners[0]
		gc, _, _ := cfg.resolve(lc)
		notes := strings.Join(servedPatternNotes(lc, gc.Rules), "\n")
		want := `"/admin/../public" is refused in a config file (segment "..": ` +
			`a resource arrives with its dot segments resolved)` + servedSuffix
		if !strings.Contains(notes, want) {
			t.Errorf("%s: notes %q, want %q", site.name, notes, want)
		}
		if site.name == "analyzer trigger.resources" &&
			!slices.Contains(lc.Analyzer.Trigger.Resources, "/admin/../public") {
			t.Errorf("the trigger lost its pattern: %q", lc.Analyzer.Trigger.Resources)
		}
	}
}

// A listener that cannot start makes the same document run again on every
// heartbeat. Its pattern warnings are said once for the document, not once
// per try.
func TestPatternWarningsAreNotRepeatedByARetriedDocument(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	rl, buf, _ := testRunningReloader(t, reloadBase)
	drifted := editJSON(t, reloadBase, `{"name": "r0", "type": "deny_words_list", "words": ["drop table"]}`,
		`{"name": "r0", "type": "http_resource", "resources": ["/api/v1*/users"]}`)
	drifted = editJSON(t, drifted, `"listeners": [{`,
		fmt.Sprintf(`"listeners": [{"name": "second", "protocol": "postgres", "listen": %q, "upstream": "h2:5432"}, {`,
			held.Addr().String()))
	warning := strconv.Quote(`guardrail rule "r0": resource "/api/v1*/users" is refused in a config file ` +
		`(segment "v1*": "*" stands for one whole segment, or the name in *.pdf)` + servedSuffix)

	for range 3 {
		if got := handleWith(rl, buf, drifted); got != reloadRefused {
			t.Fatalf("outcome = %v, want refused while the port is held; log:\n%s", got, buf)
		}
	}
	held.Close()
	if got := handleWith(rl, buf, drifted); got != reloadApplied {
		t.Fatalf("outcome = %v, want applied once the port is free; log:\n%s", got, buf)
	}
	if n := strings.Count(buf.String(), warning); n != 1 {
		t.Errorf("the warning was logged %d times, want once; log:\n%s", n, buf)
	}
}
