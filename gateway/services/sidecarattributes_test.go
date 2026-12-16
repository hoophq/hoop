package services

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
)

// currentBuild is a sidecar of this release.
var currentBuild = daemon.Handshake{Version: "1.300.0", Capabilities: daemon.SidecarCapabilities()}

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
		row("guardrail", "appdb", "redis-block-flush", ""),     // another protocol before agent only
		row("guardrail", "appdb", "custom-agent-rule", ""),     // agent only
		row("access_request", "appdb", "Hoop-JIT_2_hours", ""), // never a sidecar's
		row("guardrail", "api", "sql-block-phi-columns", `{"rules":[{"name":"no-phi","type":"pattern_match","pattern_regex":"ssn","message":"x"}]}`),
		row("guardrail", "box", "custom-table-rule", tableRuleSpec), // an ssh lane reads no tables
	}
	merged, out := ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{}, rows, lic, currentBuild)

	if len(merged.Guardrails) != 1 || merged.Guardrails[0].RuleName != "custom-unsafe-write" || merged.Guardrails[0].ListenerName != "appdb" {
		t.Fatalf("merged guardrails = %+v, want custom-unsafe-write on appdb", merged.Guardrails)
	}
	for rule, want := range map[string]string{
		"redis-block-flush":     AttributeRuleNotForProtocol,
		"custom-agent-rule":     AttributeRuleAgentOnly,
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
	merged, out := ResolveSidecarAttributeRules(sc, hand, rows, nil, currentBuild)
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
		[]models.SidecarAttributeRuleRow{row("guardrail", "appdb", "custom-unsafe-write", unsafeWriteSpec)}, lic, currentBuild)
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

// A served mask block replaces the listener's own, so a pack mask rule must
// not land on a listener that masks by its config or inherits the default.
// A mask an admin bound by hand already replaced it; the pack rule joins it.
func TestAPackMaskRuleKeepsTheConfigMasking(t *testing.T) {
	lic := json.RawMessage(licensetest.Document(t, licensetest.Enterprise()))
	const packMask = `{"rules":[{"name":"e","entities":["EMAIL_ADDRESS"],"strategy":"mask"}]}`
	own := pg("own")
	own.Mask = &daemon.MaskConfig{Rules: json.RawMessage(`[{"columns":["ssn"],"strategy":"hash"}]`)}
	sc := attrSidecar(false, own, pg("plain"), pg("bound"))
	hand := models.SidecarBoundRules{Masking: []models.BoundRule{
		{RuleName: "ssn", ListenerName: "bound", Spec: json.RawMessage(`{"rules":[{"columns":["ssn"],"strategy":"hash"}]}`)},
	}}
	rows := []models.SidecarAttributeRuleRow{
		row("datamasking", "own", "pack-mask", packMask),
		row("datamasking", "plain", "pack-mask", packMask),
		row("datamasking", "bound", "pack-mask", packMask),
	}
	merged, out := ResolveSidecarAttributeRules(sc, hand, rows, lic, currentBuild)
	if got := skipReasons(out, "pack-mask"); len(got) != 1 || got[0] != AttributeRuleMaskInConfig {
		t.Errorf("skipped = %v, want [%s] on own", got, AttributeRuleMaskInConfig)
	}
	if len(merged.Masking) != 3 {
		t.Errorf("merged masking = %+v, want ssn on bound and pack-mask on plain and bound", merged.Masking)
	}

	// A top-level mask is inherited by every listener that sets none.
	cfg := daemon.Config(sc.Configuration)
	cfg.Mask = &daemon.MaskConfig{Rules: json.RawMessage(`[{"columns":["ssn"],"strategy":"hash"}]`)}
	sc.Configuration = models.SidecarConfiguration(cfg)
	_, out = ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{}, rows[1:2], lic, currentBuild)
	if got := skipReasons(out, "pack-mask"); len(got) != 1 || got[0] != AttributeRuleMaskInConfig {
		t.Errorf("inherited: skipped = %v, want [%s]", got, AttributeRuleMaskInConfig)
	}
}

// The sidecar refuses two mask rules for one entity, so a pack mask drops
// what a bound mask already claims and masks the rest; with nothing left it
// is skipped.
func TestAPackMaskLeavesAnEntityAnotherMaskOwns(t *testing.T) {
	lic := json.RawMessage(licensetest.Document(t, licensetest.Enterprise()))
	sc := attrSidecar(false, pg("appdb"), pg("other"), pg("emailonly"), pg("fresh"))
	hand := models.SidecarBoundRules{Masking: []models.BoundRule{
		{RuleName: "emails", ListenerName: "appdb", Spec: json.RawMessage(`{"rules":[{"name":"x","entities":["EMAIL_ADDRESS"],"strategy":"redact"},{"name":"c","columns":["SSN"],"strategy":"hash"}]}`)},
		{RuleName: "emails", ListenerName: "emailonly", Spec: json.RawMessage(`{"rules":[{"name":"x","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}`)},
	}}
	pack := `{"rules":[{"name":"p","entities":["PHONE_NUMBER","EMAIL_ADDRESS"],"strategy":"mask"},{"name":"k","columns":["ssn","dob"],"strategy":"mask"}]}`
	packEmail := `{"rules":[{"name":"p","entities":["EMAIL_ADDRESS"],"columns":[],"strategy":"mask"}]}`
	rows := []models.SidecarAttributeRuleRow{
		row("datamasking", "appdb", "pack-mask", pack),
		row("datamasking", "other", "pack-mask", pack),
		row("datamasking", "emailonly", "pack-email", packEmail),
		row("datamasking", "fresh", "pack-email", packEmail), // columns: [] masks entities
	}
	merged, out := ResolveSidecarAttributeRules(sc, hand, rows, lic, currentBuild)
	if got := skipReasons(out, "pack-mask"); len(got) != 0 {
		t.Errorf("pack-mask skipped = %v, want it on appdb and other", got)
	}
	if got := skipReasons(out, "pack-email"); len(got) != 1 || got[0] != AttributeRuleMaskOverlap {
		t.Errorf("pack-email skipped = %v, want [%s]", got, AttributeRuleMaskOverlap)
	}
	for _, o := range out {
		if o.RuleName == "pack-email" && !slices.Equal(o.Listeners, []string{"fresh"}) {
			t.Errorf("pack-email runs on %v, want [fresh]", o.Listeners)
		}
	}
	specs := map[string]string{}
	for _, b := range merged.Masking {
		if b.RuleName == "pack-mask" {
			specs[b.ListenerName] = string(b.Spec)
		}
	}
	want := `{"rules":[{"entities":["PHONE_NUMBER"],"name":"p","strategy":"mask"},{"columns":["dob"],"name":"k","strategy":"mask"}]}`
	if specs["appdb"] != want {
		t.Errorf("appdb pack-mask = %s, want %s", specs["appdb"], want)
	}
	if specs["other"] != pack {
		t.Errorf("other pack-mask = %s, want it whole", specs["other"])
	}
	if _, err := foldSidecarRules(daemon.Config(sc.Configuration), nil, merged.Masking, nil); err != nil {
		t.Fatal(err)
	}
}

// A rule an older build cannot read is skipped on that build, so the
// sidecar still gets the rest of its document.
func TestAnOlderSidecarSkipsWhatItCannotRead(t *testing.T) {
	lic := json.RawMessage(licensetest.Document(t, licensetest.Enterprise()))
	var old []string
	for _, c := range daemon.SidecarCapabilities() {
		if c != "rule:table" {
			old = append(old, c)
		}
	}
	older := daemon.Handshake{Version: "1.300.0", Capabilities: old}
	sc := attrSidecar(false, pg("appdb"))
	rows := []models.SidecarAttributeRuleRow{
		row("guardrail", "appdb", "custom-table-rule", tableRuleSpec),
		row("guardrail", "appdb", "custom-unsafe-write", unsafeWriteSpec),
	}
	merged, out := ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{}, rows, lic, older)
	if got := skipReasons(out, "custom-table-rule"); len(got) != 1 || got[0] != AttributeRuleNeedsUpgrade {
		t.Errorf("skipped = %v, want [%s]", got, AttributeRuleNeedsUpgrade)
	}
	if len(merged.Guardrails) != 1 || merged.Guardrails[0].RuleName != "custom-unsafe-write" {
		t.Errorf("merged = %+v, want custom-unsafe-write only", merged.Guardrails)
	}
	if _, out = ResolveSidecarAttributeRules(sc, models.SidecarBoundRules{}, rows, lic, currentBuild); len(skipReasons(out, "custom-table-rule")) != 0 {
		t.Errorf("a current build skips the table rule: %v", skipReasons(out, "custom-table-rule"))
	}
}
