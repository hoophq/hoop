package services

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/policy"
)

// effectiveLane is what one lane enforces, resolved the way the daemon's
// config.go resolve does: guardrails are the lane's rules then the top-level
// ones unless the lane says `rules: []`; a lane mask list replaces the
// top-level one.
type effectiveLane struct {
	Guardrails []string
	Mask       string
	Analyzer   *daemon.LaneAnalyzerConfig
}

func resolveForTest(t *testing.T, cfg daemon.Config) map[string]effectiveLane {
	t.Helper()
	out := map[string]effectiveLane{}
	for _, l := range cfg.Listeners {
		var rules []policy.Rule
		if cfg.Guardrails != nil {
			rules = cfg.Guardrails.Rules
		}
		if o := l.Guardrails; o != nil && o.Rules != nil {
			if len(o.Rules) == 0 {
				rules = nil
			} else {
				rules = append(append([]policy.Rule{}, o.Rules...), rules...)
			}
		}
		var names []string
		for _, r := range rules {
			names = append(names, r.Name)
		}
		var mask json.RawMessage
		if cfg.Mask != nil {
			mask = cfg.Mask.Rules
		}
		if l.Mask != nil && len(l.Mask.Rules) > 0 {
			mask = l.Mask.Rules
		}
		var entries []json.RawMessage
		if len(mask) > 0 {
			if err := json.Unmarshal(mask, &entries); err != nil {
				t.Fatalf("mask on %q: %v", l.Name, err)
			}
		}
		canon, _ := json.Marshal(entries)
		out[l.Name] = effectiveLane{Guardrails: names, Mask: string(canon), Analyzer: l.Analyzer}
	}
	return out
}

func importFixture() daemon.Config {
	gr := func(name string) policy.Rule {
		return policy.Rule{Name: name, Type: "deny_words_list", Words: []string{"x"}}
	}
	return daemon.Config{
		Guardrails: &daemon.GuardrailsConfig{Mode: "observe", Rules: []policy.Rule{gr("top-a"), gr("top-b")}},
		Mask:       &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"emails","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]`)},
		Listeners: []daemon.ListenerConfig{
			{Name: "appdb", Protocol: "postgres",
				Guardrails: &daemon.GuardrailsConfig{Rules: []policy.Rule{gr("lane-a")}},
				Analyzer: &daemon.LaneAnalyzerConfig{
					HighRisk: "require_review", ApprovalRule: "dba", ReviewMode: "return", MaxCalls: 40,
					Trigger: &policy.AITrigger{Tables: []string{"payments"}}, Prompt: "p",
				}},
			{Name: "optout", Protocol: "mysql",
				Guardrails: &daemon.GuardrailsConfig{Rules: []policy.Rule{}},
				Mask:       &daemon.MaskConfig{Rules: json.RawMessage(`[]`)}},
			{Name: "own-mask", Protocol: "postgres",
				Mask: &daemon.MaskConfig{Rules: json.RawMessage(`[{"columns":["ssn"],"strategy":"hash"}]`)}},
		},
	}
}

func TestSplitSidecarConfigurationServesTheSameDocument(t *testing.T) {
	cfg := importFixture()
	want := resolveForTest(t, cfg)

	stripped, items, err := SplitSidecarConfiguration("edge", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Bound the way the database returns them: by listener, then position.
	type placed struct {
		models.BoundRule
		kind     SidecarRuleKind
		position int
	}
	var all []placed
	for _, it := range items {
		for _, tg := range it.Targets {
			all = append(all, placed{models.BoundRule{RuleName: it.Name, ListenerName: tg.Listener, Spec: it.Spec}, it.Kind, tg.Position})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].ListenerName != all[j].ListenerName {
			return all[i].ListenerName < all[j].ListenerName
		}
		if all[i].position != all[j].position {
			return all[i].position < all[j].position
		}
		return all[i].RuleName < all[j].RuleName
	})
	var guardrails, masking, analyzers []models.BoundRule
	for _, p := range all {
		switch p.kind {
		case SidecarRuleGuardrail:
			guardrails = append(guardrails, p.BoundRule)
		case SidecarRuleMask:
			masking = append(masking, p.BoundRule)
		case SidecarRuleAnalyzer:
			analyzers = append(analyzers, p.BoundRule)
		}
	}
	// Nothing enforces from the stripped document alone.
	for lane, got := range resolveForTest(t, stripped) {
		if len(got.Guardrails) != 0 || (got.Mask != "null" && got.Mask != "[]") {
			t.Errorf("lane %q still carries file rules after the split: %+v", lane, got)
		}
	}

	folded, err := foldSidecarRules(stripped, guardrails, masking, analyzers)
	if err != nil {
		t.Fatal(err)
	}
	got := resolveForTest(t, folded)
	for lane, w := range want {
		g := got[lane]
		if !reflect.DeepEqual(g.Guardrails, w.Guardrails) {
			t.Errorf("lane %q guardrails: got %v, want %v", lane, g.Guardrails, w.Guardrails)
		}
		if g.Mask != w.Mask {
			t.Errorf("lane %q mask: got %s, want %s", lane, g.Mask, w.Mask)
		}
	}

	// The analyzer keeps its decision and the file's approval rule; the
	// import checks that rule against the database.
	a := got["appdb"].Analyzer
	if a == nil || a.HighRisk != "require_review" || a.MaxCalls != 40 || a.Prompt != "p" ||
		a.Trigger == nil || a.ApprovalRule != "dba" || a.ReviewMode != "return" {
		t.Errorf("appdb analyzer after the fold: %+v", a)
	}
	// review_mode travels with the decision: left in the base, the base
	// would name a mode on a lane that holds nothing.
	for _, l := range stripped.Listeners {
		if l.Analyzer != nil && l.Analyzer.ReviewMode != "" {
			t.Errorf("lane %q base kept review_mode %q", l.Name, l.Analyzer.ReviewMode)
		}
	}
	if stripped.Guardrails == nil || stripped.Guardrails.Mode != "observe" {
		t.Errorf("the top-level guardrails mode must stay in the document: %+v", stripped.Guardrails)
	}
}

func TestSplitSidecarConfigurationItems(t *testing.T) {
	_, items, err := SplitSidecarConfiguration("Edge 1", importFixture(), func(kind SidecarRuleKind, name string) (bool, error) {
		return kind == SidecarRuleGuardrail && name == "edge-1-top-a", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, it := range items {
		var lanes []string
		for _, tg := range it.Targets {
			lanes = append(lanes, tg.Listener)
		}
		got[string(it.Kind)+" "+it.Name] = lanes
	}
	want := map[string][]string{
		"guardrail edge-1-appdb-lane-a":       {"appdb"},
		"guardrail edge-1-top-a-2":            {"appdb", "own-mask"},
		"guardrail edge-1-top-b":              {"appdb", "own-mask"},
		"data masking edge-1-emails":          {"appdb"},
		"data masking edge-1-own-mask-mask-1": {"own-mask"},
		"analyzer edge-1-appdb-analyzer":      {"appdb"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("items:\n got %v\nwant %v", got, want)
	}
}

// A top-level rule every lane opts out of enforces nothing, so no item is made
// for it: bound nowhere, it would outlive the sidecar that carried it.
func TestSplitSkipsTopLevelRulesNoLaneInherits(t *testing.T) {
	cfg := daemon.Config{
		Guardrails: &daemon.GuardrailsConfig{Rules: []policy.Rule{{Name: "top", Type: "deny_words_list", Words: []string{"x"}}}},
		Mask:       &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"emails","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]`)},
		Listeners: []daemon.ListenerConfig{{Name: "only", Protocol: "postgres",
			Guardrails: &daemon.GuardrailsConfig{Rules: []policy.Rule{}},
			Mask:       &daemon.MaskConfig{Rules: json.RawMessage(`[]`)}}},
	}
	stripped, items, err := SplitSidecarConfiguration("edge", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Errorf("want no items for rules no lane inherits, got %+v", items)
	}
	if stripped.Guardrails != nil && len(stripped.Guardrails.Rules) != 0 {
		t.Errorf("the top-level rules must still leave the document: %+v", stripped.Guardrails)
	}
}

func TestSlugRuleName(t *testing.T) {
	for in, want := range map[string]string{
		"Edge 1-appdb-No DROP!": "edge-1-appdb-no-drop",
		"a":                     "a__",
		"x..y--z":               "x-y-z",
	} {
		if got := slugRuleName(in); got != want {
			t.Errorf("slugRuleName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every candidate taken (a failed read in an aborted transaction reads so)
// must end the split with an error, not loop.
func TestSplitStopsWhenEveryNameIsTaken(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, _, err := SplitSidecarConfiguration("edge", importFixture(),
			func(SidecarRuleKind, string) (bool, error) { return true, nil })
		done <- err
	}()
	select {
	case err := <-done:
		var check ErrImportedRuleNameCheck
		if !errors.As(err, &check) {
			t.Fatalf("want ErrImportedRuleNameCheck when every name is taken, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the split never returned")
	}
}

// A failed name check ends the split with that error, so the import's
// transaction rolls back instead of trying names in an aborted one.
func TestSplitReturnsAFailedNameCheck(t *testing.T) {
	boom := errors.New("boom")
	_, items, err := SplitSidecarConfiguration("edge", importFixture(),
		func(SidecarRuleKind, string) (bool, error) { return false, boom })
	var check ErrImportedRuleNameCheck
	if !errors.Is(err, boom) || !errors.As(err, &check) || items != nil {
		t.Fatalf("want the check's error as ErrImportedRuleNameCheck and no items, got %v, %d items", err, len(items))
	}
}

// A standalone file with a top-level column rule and an mcp lane loads: the
// sidecar skips the rule there. The import binds it to the other inheriting
// lanes only, so each binding passes the config-save check and the served
// document still loads.
func TestImportDoesNotBindAColumnMaskRuleToAnMCPLane(t *testing.T) {
	const columnRule = `{"name":"ssn-column","entities":["US_SSN"],"columns":["ssn"],"strategy":"redact"}`
	const entityRule = `{"name":"email","entities":["EMAIL_ADDRESS"],"strategy":"redact"}`
	const lanes = `"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},` +
		`{"name":"tools","protocol":"mcp","listen":"127.0.0.1:18901","upstream":"https://h/mcp"}]`
	for name, c := range map[string]struct {
		rules string
		want  map[string][]string // rule -> listeners
	}{
		"columns only": {`[` + columnRule + `]`, map[string][]string{"sc-ssn-column": {"appdb"}}},
		"columns and entities": {`[` + columnRule + `,` + entityRule + `]`,
			map[string][]string{"sc-ssn-column": {"appdb"}, "sc-email": {"appdb", "tools"}}},
	} {
		file := []byte(`{"mask":{"rules":` + c.rules + `},` + lanes + `}`)
		if err := daemon.CheckConfigBytes(file); err != nil {
			t.Fatalf("%s: the standalone file: %v", name, err)
		}
		cfg, err := ParseSidecarConfiguration(file)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		stripped, items, err := SplitSidecarConfiguration("sc", cfg, func(SidecarRuleKind, string) (bool, error) { return false, nil })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := map[string][]string{}
		var masking []models.BoundRule
		for _, it := range items {
			for _, tg := range it.Targets {
				got[it.Name] = append(got[it.Name], tg.Listener)
				masking = append(masking, models.BoundRule{RuleName: it.Name, ListenerName: tg.Listener, Spec: it.Spec})
				lane := stripped.Listeners[slices.IndexFunc(stripped.Listeners, func(l daemon.ListenerConfig) bool { return l.Name == tg.Listener })]
				if err := validateSpecForLane(it.Kind, it.Name, it.Spec, "sc", lane, false); err != nil {
					t.Errorf("%s: a later config save would refuse %q on %q: %v", name, it.Name, tg.Listener, err)
				}
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: bindings %v, want %v", name, got, c.want)
		}
		composed, err := foldSidecarRules(stripped, nil, masking, nil)
		if err != nil {
			t.Fatalf("%s: fold: %v", name, err)
		}
		served, err := json.Marshal(composed)
		if err != nil {
			t.Fatal(err)
		}
		if err := daemon.CheckConfigBytes(served); err != nil {
			t.Errorf("%s: the sidecar refuses the served document: %v", name, err)
		}
	}
}

// The sidecar refuses a column rule in an mcp lane's own block, and
// composition would drop it, so the import refuses it instead of storing it.
func TestImportRefusesAColumnMaskRuleInAnMCPLaneBlock(t *testing.T) {
	file := []byte(`{"listeners":[{"name":"tools","protocol":"mcp","listen":"127.0.0.1:18901","upstream":"https://h/mcp",` +
		`"mask":{"rules":[{"name":"ssn-column","entities":["US_SSN"],"columns":["ssn"],"strategy":"redact"}]}}]}`)
	cfg, err := ParseSidecarConfiguration(file)
	if err != nil {
		t.Fatal(err)
	}
	_, items, err := SplitSidecarConfiguration("sc", cfg, func(SidecarRuleKind, string) (bool, error) { return false, nil })
	if err == nil || !strings.Contains(err.Error(), "names columns") || items != nil {
		t.Fatalf("want a names-columns refusal and no items, got %v, %d items", err, len(items))
	}
}

// A lane block with no override keeps nothing once its decision moves to the
// rule item, and the sidecar refuses an analyzer block that names no action.
func TestSplitDropsALaneAnalyzerLeftEmpty(t *testing.T) {
	cfg, err := ParseSidecarConfiguration(json.RawMessage(`{
		"analyzer": {"provider": "gemini", "model": "m"},
		"listeners": [{
			"name": "appdb", "protocol": "postgres", "listen": "0.0.0.0:15432", "upstream": "db:5432",
			"analyzer": {
				"trigger": {"operations": ["update", "delete"]},
				"high": "block", "medium": "warn", "low": "allow", "message": "refused"
			}
		}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSidecarConfiguration(cfg); err != nil {
		t.Fatalf("the file itself was refused: %v", err)
	}

	stripped, items, err := SplitSidecarConfiguration("edge", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a := stripped.Listeners[0].Analyzer; a != nil {
		t.Errorf("the lane kept an empty analyzer block: %+v", a)
	}
	if err := CheckSidecarConfiguration(stripped); err != nil {
		t.Errorf("the stored document was refused: %v", err)
	}

	var bound []models.BoundRule
	for _, it := range items {
		if it.Kind == SidecarRuleAnalyzer {
			bound = append(bound, models.BoundRule{RuleName: it.Name, ListenerName: "appdb", Spec: it.Spec})
		}
	}
	folded, err := foldSidecarRules(stripped, nil, nil, bound)
	if err != nil {
		t.Fatal(err)
	}
	a := folded.Listeners[0].Analyzer
	if a == nil || a.HighRisk != "block" || a.MediumRisk != "warn" || a.Message != "refused" || a.Trigger == nil {
		t.Errorf("appdb analyzer after the fold: %+v", a)
	}
	if err := CheckSidecarConfiguration(folded); err != nil {
		t.Errorf("the served document was refused: %v", err)
	}
}

func TestFoldLeavesOutALaneAnalyzerBaseWithNoRule(t *testing.T) {
	base := func() *daemon.LaneAnalyzerConfig { return &daemon.LaneAnalyzerConfig{MaxCalls: 50} }
	cfg := daemon.Config{
		Analyzer: &daemon.AnalyzerConfig{Provider: "gemini", Model: "m"},
		Listeners: []daemon.ListenerConfig{
			{Name: "bound", Protocol: "postgres", Listen: "0.0.0.0:15432", Upstream: "db:5432", Analyzer: base()},
			{Name: "unbound", Protocol: "postgres", Listen: "0.0.0.0:15433", Upstream: "db:5432", Analyzer: base()},
			{Name: "own", Protocol: "postgres", Listen: "0.0.0.0:15434", Upstream: "db:5432",
				Analyzer: &daemon.LaneAnalyzerConfig{HighRisk: "warn"}},
		},
	}
	rule := models.BoundRule{RuleName: "r", ListenerName: "bound", Spec: json.RawMessage(`{"high":"block"}`)}

	folded, err := foldSidecarRules(cfg, nil, nil, []models.BoundRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	if a := folded.Listeners[0].Analyzer; a == nil || a.HighRisk != "block" || a.MaxCalls != 50 {
		t.Errorf("bound lane: %+v", a)
	}
	if a := folded.Listeners[1].Analyzer; a != nil {
		t.Errorf("unbound lane served a block with no action: %+v", a)
	}
	if a := folded.Listeners[2].Analyzer; a == nil || a.HighRisk != "warn" {
		t.Errorf("a lane's own block: %+v", a)
	}
	if cfg.Listeners[1].Analyzer == nil {
		t.Error("the fold wrote into the stored document")
	}
	if err := CheckSidecarConfiguration(folded); err != nil {
		t.Errorf("the served document was refused: %v", err)
	}
}

// Only an override-only block is left out. One that decides with no action
// stays, so the save check refuses it.
func TestFoldKeepsAnUnboundLaneAnalyzerThatDecides(t *testing.T) {
	cfg := daemon.Config{Listeners: []daemon.ListenerConfig{{Name: "appdb",
		Analyzer: &daemon.LaneAnalyzerConfig{Prompt: "p", MaxCalls: 50}}}}
	folded, err := foldSidecarRules(cfg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if folded.Listeners[0].Analyzer == nil {
		t.Error("a block that decides was left out")
	}
}
