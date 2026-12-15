package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
)

const (
	unsafeWriteSpec = `{"rules":[{"name":"no-unfiltered-writes","type":"operation","operations":["update","delete"],"message":"x"}]}`
	tableRuleSpec   = `{"rules":[{"name":"no-users","type":"table","tables":["users"],"message":"x"}]}`
)

func attrSidecar(fileMode bool, lanes ...daemon.ListenerConfig) *models.Sidecar {
	cfg := daemon.Config{Listeners: lanes}
	if fileMode {
		on := true
		cfg.LoadFromDisk = &on
	}
	return &models.Sidecar{ID: "sc-1", OrgID: "org", Name: "edge", Configuration: models.SidecarConfiguration(cfg)}
}

func pg(name string) daemon.ListenerConfig {
	return daemon.ListenerConfig{Name: name, Protocol: "postgres", Listen: "127.0.0.1:15432", Upstream: "db:5432"}
}

func row(kind, listener, rule, spec string) models.SidecarAttributeRuleRow {
	r := models.SidecarAttributeRuleRow{Kind: kind, ListenerName: listener, AttributeName: "pack", RuleName: rule}
	if spec != "" {
		r.Spec = json.RawMessage(spec)
	}
	return r
}

func skipReasons(o []AttributeRuleOutcome, rule string) []string {
	var out []string
	for _, x := range o {
		if x.RuleName != rule {
			continue
		}
		for _, s := range x.Skipped {
			out = append(out, s.Reason)
		}
	}
	return out
}

// Each rule a Compliance Pack reaches either lands on a listener or says why
// it does not. None fails the sidecar's document.
func TestAttributeRulesLandOrSayWhy(t *testing.T) {
	lic := json.RawMessage(licensetest.Document(t, licensetest.Enterprise()))
	sc := attrSidecar(false, pg("appdb"),
		daemon.ListenerConfig{Name: "api", Protocol: "http", Listen: "127.0.0.1:18080", Upstream: "api:80"},
		daemon.ListenerConfig{Name: "box", Protocol: "ssh", Listen: "127.0.0.1:12222", Upstream: "box:22"})
	rows := []models.SidecarAttributeRuleRow{
		row("guardrail", "appdb", "custom-unsafe-write", unsafeWriteSpec),
		row("guardrail", "appdb", "redis-block-flush", ""),     // agent only
		row("access_request", "appdb", "Hoop-JIT_2_hours", ""), // never a sidecar's
		row("guardrail", "api", "sql-block-phi-columns", `{"rules":[{"name":"no-phi","type":"pattern_match","pattern_regex":"ssn","message":"x"}]}`),
		row("guardrail", "box", "custom-table-rule", tableRuleSpec), // an ssh lane reads no tables
	}
	merged, out := ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{}, rows, lic)

	if len(merged.Guardrails) != 1 || merged.Guardrails[0].RuleName != "custom-unsafe-write" || merged.Guardrails[0].ListenerName != "appdb" {
		t.Fatalf("merged guardrails = %+v, want custom-unsafe-write on appdb", merged.Guardrails)
	}
	for rule, want := range map[string]string{
		"redis-block-flush":     AttributeRuleAgentOnly,
		"Hoop-JIT_2_hours":      AttributeRuleAgentOnly,
		"sql-block-phi-columns": AttributeRuleNotForProtocol,
		"custom-table-rule":     AttributeRuleRefused,
	} {
		if got := skipReasons(out, rule); len(got) != 1 || got[0] != want {
			t.Errorf("%s: skipped = %v, want [%s]", rule, got, want)
		}
	}
	if _, err := foldSidecarRules(daemon.Config(sc.Configuration), merged.Guardrails, merged.Masking, merged.Analyzers); err != nil {
		t.Errorf("the merged rules must compose: %v", err)
	}
}

// The free tier runs one guardrail rule per sidecar. The rule bound by hand
// (a protocol default) keeps its place; the pack's is the one left out.
func TestARuleBoundByHandWinsTheCap(t *testing.T) {
	sc := attrSidecar(false, pg("appdb"))
	hand := models.SidecarBoundRules{Guardrails: []models.BoundRule{
		{RuleName: "sql-block-destructive-ddl", ListenerName: "appdb", Spec: json.RawMessage(tableRuleSpec)},
	}}
	rows := []models.SidecarAttributeRuleRow{
		row("guardrail", "appdb", "sql-block-destructive-ddl", tableRuleSpec),
		row("guardrail", "appdb", "custom-unsafe-write", unsafeWriteSpec),
	}
	merged, out := ResolveSidecarAttributeRules(sc, hand, rows, nil)
	if len(merged.Guardrails) != 1 {
		t.Fatalf("merged = %+v, want the hand binding only", merged.Guardrails)
	}
	if got := skipReasons(out, "custom-unsafe-write"); len(got) != 1 || got[0] != AttributeRuleOverPlanLimit {
		t.Errorf("custom-unsafe-write skipped = %v, want over_plan_limit", got)
	}
	// The rule the pack and the hand binding share counts as running there.
	for _, o := range out {
		if o.RuleName == "sql-block-destructive-ddl" && (len(o.Listeners) != 1 || len(o.Skipped) != 0) {
			t.Errorf("a rule already bound runs there: %+v", o)
		}
	}
}

// A sidecar on its own config file runs its file's rules only.
func TestASidecarOnItsFileGetsNoAttributeRule(t *testing.T) {
	lic := json.RawMessage(licensetest.Document(t, licensetest.Enterprise()))
	sc := attrSidecar(true, pg("appdb"))
	merged, out := ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{},
		[]models.SidecarAttributeRuleRow{row("guardrail", "appdb", "custom-unsafe-write", unsafeWriteSpec)}, lic)
	if len(merged.Guardrails) != 0 {
		t.Fatalf("merged = %+v, want none", merged.Guardrails)
	}
	if got := skipReasons(out, "custom-unsafe-write"); len(got) != 1 || got[0] != AttributeRuleConfigFile {
		t.Errorf("skipped = %v, want config_file", got)
	}
}

func TestSharedAttributes(t *testing.T) {
	got := models.SharedAttributes(map[string][]string{"a": {"pack", "team"}, "b": {"pack"}})
	if len(got) != 1 || got[0] != "pack" {
		t.Errorf("shared = %v, want [pack]", got)
	}
	if got := models.SharedAttributes(map[string][]string{"a": {}, "b": {"pack"}}); len(got) != 0 {
		t.Errorf("an opted-out listener keeps the set empty, got %v", got)
	}
}
