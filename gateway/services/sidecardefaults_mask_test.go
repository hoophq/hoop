package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsUnchangedDefaultMask(t *testing.T) {
	for _, protocol := range []string{"postgres", "http"} {
		tpl, ok := masking.Default(protocol)
		require.True(t, ok, protocol)
		spec, err := json.Marshal(tpl.Sidecar)
		require.NoError(t, err)
		threshold := 0.5
		rule := func(name string, spec []byte) *models.DataMaskingRule {
			return &models.DataMaskingRule{Name: name, SidecarSpec: spec}
		}

		assert.True(t, IsUnchangedDefaultMask(rule(tpl.ID, spec)), "%s: as the plane created it", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule(tpl.ID, []byte(`{"rules":[{"entities":["EMAIL_ADDRESS"]}]}`))), "%s: sidecar half edited", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule(tpl.ID, nil)), "%s: no sidecar half", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule("my-rule", spec)), "%s: not a default's name", tpl.ID)

		withGateway := rule(tpl.ID, spec)
		withGateway.SupportedEntityTypes = models.SupportedEntityTypesList{{Name: "pii", EntityTypes: []string{"EMAIL_ADDRESS"}}}
		assert.False(t, IsUnchangedDefaultMask(withGateway), "%s: gateway half added", tpl.ID)

		withThreshold := rule(tpl.ID, spec)
		withThreshold.ScoreThreshold = &threshold
		assert.False(t, IsUnchangedDefaultMask(withThreshold), "%s: score threshold set", tpl.ID)
	}
}

func TestDetectorCovers(t *testing.T) {
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	spec, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)

	assert.True(t, detectorCovers(nil, spec), "no pii section runs every type")
	assert.True(t, detectorCovers([]byte(`{"threshold":0.5}`), spec), "no entities list runs every type")
	all, err := json.Marshal(map[string]any{"entities": tpl.Sidecar.Rules[0].Entities})
	require.NoError(t, err)
	assert.True(t, detectorCovers(all, spec), "a list that names every type")
	assert.False(t, detectorCovers([]byte(`{"entities":["EMAIL_ADDRESS"]}`), spec), "a list that leaves types out")
	assert.False(t, detectorCovers([]byte(`{"ignored":["PHONE_NUMBER"]}`), spec), "a type the section ignores")
	assert.False(t, detectorCovers([]byte(`not json`), spec), "a section this build cannot read")
}

func TestValidateComposedMasks(t *testing.T) {
	lane := func(name, rules string) daemon.ListenerConfig {
		return daemon.ListenerConfig{Name: name, Mask: &daemon.MaskConfig{Rules: json.RawMessage(rules)}}
	}
	ok := daemon.Config{Listeners: []daemon.ListenerConfig{
		lane("appdb", `[{"name":"a","entities":["EMAIL_ADDRESS"]},{"name":"b","entities":["BR_CPF"]}]`),
	}}
	assert.NoError(t, validateComposedMasks(ok))

	dup := daemon.Config{Listeners: []daemon.ListenerConfig{
		lane("appdb", `[{"name":"a","entities":["EMAIL_ADDRESS"]},{"name":"b","entities":["EMAIL_ADDRESS"]}]`),
	}}
	assert.ErrorContains(t, validateComposedMasks(dup), `entity "EMAIL_ADDRESS" is masked by both "a" and "b"`)

	narrowed := ok
	narrowed.PII = json.RawMessage(`{"entities":["EMAIL_ADDRESS"]}`)
	assert.ErrorContains(t, validateComposedMasks(narrowed), `mask rule "b" names an entity type the pii section does not detect`)

	// A lane with no block of its own runs the top-level one.
	inherited := daemon.Config{
		Mask:      &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"a","entities":["JWT","JWT"]}]`)},
		Listeners: []daemon.ListenerConfig{{Name: "api"}},
	}
	assert.Error(t, validateComposedMasks(inherited))
}

func TestTheAdminsRuleDisplacesTheDefault(t *testing.T) {
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	catalog, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)
	def := models.BoundRule{RuleName: tpl.ID, ListenerName: "appdb", Spec: catalog}
	own := models.BoundRule{RuleName: "own", ListenerName: "appdb"}
	assert.Equal(t, []models.BoundRule{def}, withoutDisplacedDefaults([]models.BoundRule{def}))
	assert.Equal(t, []models.BoundRule{own}, withoutDisplacedDefaults([]models.BoundRule{def, own}))
	assert.Equal(t, []models.BoundRule{own}, withoutDisplacedDefaults([]models.BoundRule{own}))
}

func TestValidateComposedMasksReadsRulesAsTheMaskerDoes(t *testing.T) {
	cfg := func(top, lane string) daemon.Config {
		c := daemon.Config{PII: json.RawMessage(`{"entities":["EMAIL_ADDRESS"]}`)}
		if top != "" {
			c.Mask = &daemon.MaskConfig{Rules: json.RawMessage(top)}
		}
		l := daemon.ListenerConfig{Name: "appdb"}
		if lane != "" {
			l.Mask = &daemon.MaskConfig{}
			require.NoError(t, json.Unmarshal([]byte(lane), l.Mask))
		}
		c.Listeners = []daemon.ListenerConfig{l}
		return c
	}
	bad := `[{"name":"a","entities":["BR_CPF"]}]`
	assert.Error(t, validateComposedMasks(cfg(bad, `{}`)), "mask: {} inherits the top-level rules")
	assert.NoError(t, validateComposedMasks(cfg(bad, `{"rules":[]}`)), "rules: [] opts out")
	assert.NoError(t, validateComposedMasks(cfg(bad, `{"enabled":false}`)), "enabled: false opts out")
	assert.Error(t, validateComposedMasks(cfg("", `{"rules":[{"name":"a","entity":"BR_CPF"}]}`)), "the legacy spelling counts")
	assert.Error(t, validateComposedMasks(cfg("", `{"rules":[{"name":"a","entity":"EMAIL_ADDRESS"},{"name":"b","entities":["EMAIL_ADDRESS"]}]}`)))
	assert.NoError(t, validateComposedMasks(cfg("", `{"rules":[{"name":"c","columns":["ssn"],"entities":["US_SSN"]},{"name":"d","entities":["EMAIL_ADDRESS"]},{"name":"e","columns":["mail"],"entities":["EMAIL_ADDRESS"]}]}`)),
		"a column rule's entity is a label")
}

func TestOnlyAnUnchangedDefaultIsDisplaced(t *testing.T) {
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	catalog, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)
	def := models.BoundRule{RuleName: tpl.ID, ListenerName: "appdb", Spec: catalog}
	edited := models.BoundRule{RuleName: tpl.ID, ListenerName: "appdb", Spec: json.RawMessage(`{"rules":[{"name":"x","entities":["JWT"]}]}`)}
	own := models.BoundRule{RuleName: "own", ListenerName: "appdb"}
	assert.Equal(t, []models.BoundRule{own}, withoutDisplacedDefaults([]models.BoundRule{def, own}))
	assert.Equal(t, []models.BoundRule{edited, own}, withoutDisplacedDefaults([]models.BoundRule{edited, own}))
}

func TestValidateComposedMasksChecksColumnRules(t *testing.T) {
	lane := func(rules string) daemon.Config {
		return daemon.Config{Listeners: []daemon.ListenerConfig{{Name: "appdb", Mask: &daemon.MaskConfig{Rules: json.RawMessage(rules)}}}}
	}
	assert.Error(t, validateComposedMasks(lane(`[{"name":"a","columns":["ssn"],"entities":["US_SSN","X"]}]`)), "two labels")
	assert.Error(t, validateComposedMasks(lane(`[{"name":"a","columns":["SSN"]},{"name":"b","columns":[" ssn "]}]`)), "one column, two rules")
	assert.Error(t, validateComposedMasks(lane(`[{"name":"a","columns":["  "]}]`)), "blank column")
	assert.NoError(t, validateComposedMasks(lane(`[{"name":"a","columns":["ssn"],"entity":"US_SSN"},{"name":"b","columns":["mail"]}]`)))
}

// G21: the bound rules a free-plan refusal names are the ones the served
// document runs and the plan counts: a displaced mask default, an empty block
// and an ai_analysis rule add none.
func TestBoundRuleNamesByLane(t *testing.T) {
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	catalog, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)
	spec := func(rules string) json.RawMessage { return json.RawMessage(`{"rules":` + rules + `}`) }
	got := boundRuleNamesByLane(
		[]models.BoundRule{
			{RuleName: "g1", ListenerName: "appdb", Spec: spec(`[{"name":"x","type":"operation","operations":["drop"]}]`)},
			{RuleName: "empty", ListenerName: "appdb", Spec: spec(`[]`)},
			{RuleName: "ai-only", ListenerName: "appdb", Spec: spec(`[{"name":"r","type":"ai_analysis","prompt":"risky?"}]`)},
		},
		[]models.BoundRule{
			{RuleName: tpl.ID, ListenerName: "appdb", Spec: catalog},
			{RuleName: "own", ListenerName: "appdb", Spec: spec(`[{"name":"m","entities":["BR_CPF"],"strategy":"redact"}]`)},
			{RuleName: tpl.ID, ListenerName: "orders", Spec: catalog},
		})
	assert.Equal(t, map[string][]string{"appdb": {"g1", "own"}, "orders": {tpl.ID}}, got)
}

func TestQuotedNames(t *testing.T) {
	assert.Equal(t, `"a"`, quotedNames([]string{"a"}))
	assert.Equal(t, `"a" and "b"`, quotedNames([]string{"a", "b"}))
	assert.Equal(t, `"a", "b" and "c"`, quotedNames([]string{"a", "b", "c"}))
}

// The editor's mask refusals, on a document and its bound rules alone.
func TestUnreachedTopMask(t *testing.T) {
	boundTo := func(lanes ...string) []models.BoundRule {
		var out []models.BoundRule
		for _, l := range lanes {
			out = append(out, models.BoundRule{RuleName: "pii", ListenerName: l,
				Spec: json.RawMessage(`{"rules":[{"name":"p","entities":["BR_CPF"],"strategy":"redact"}]}`)})
		}
		return out
	}
	own := &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"o","entities":["US_SSN"],"strategy":"redact"}]`)}
	top := &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"t","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]`)}
	off := false
	for name, tc := range map[string]struct {
		cfg   daemon.Config
		bound []models.BoundRule
		want  string
	}{
		"two listeners, both bound": {
			daemon.Config{Mask: top, Listeners: []daemon.ListenerConfig{{Name: "appdb"}, {Name: "orders"}}},
			boundTo("appdb", "orders"),
			"`mask` at the top level applies to no listener: Hoop serves the rules bound to listeners \"appdb\" " +
				"and \"orders\" in place of it; remove the top-level block or unbind those rules",
		},
		"one bound, the other with its own block": {
			daemon.Config{Mask: top, Listeners: []daemon.ListenerConfig{{Name: "appdb"}, {Name: "orders", Mask: own}}},
			boundTo("appdb"),
			"`mask` at the top level applies to no listener: Hoop serves the rules bound to listener \"appdb\" " +
				"in place of it, and the other listeners have their own mask blocks; remove the top-level block or " +
				"unbind those rules",
		},
		"enabled false at the top level": {
			daemon.Config{Mask: &daemon.MaskConfig{Enabled: &off}, Listeners: []daemon.ListenerConfig{{Name: "appdb"}}},
			boundTo("appdb"),
			"`mask` at the top level applies to no listener: Hoop serves the rules bound to listener \"appdb\" " +
				"in place of it; remove the top-level block or unbind those rules",
		},
		"it reaches a listener with no bound rule": {
			daemon.Config{Mask: top, Listeners: []daemon.ListenerConfig{{Name: "appdb"}, {Name: "orders"}}},
			boundTo("appdb"), "",
		},
		"every listener has its own block, none bound": {
			daemon.Config{Mask: top, Listeners: []daemon.ListenerConfig{{Name: "appdb", Mask: own}}},
			nil, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, unreachedTopMask(tc.cfg, tc.bound))
		})
	}
}

func TestDisplacedLaneMaskNamesEachRule(t *testing.T) {
	cfg := daemon.Config{Listeners: []daemon.ListenerConfig{{Name: "appdb", Mask: &daemon.MaskConfig{Rules: json.RawMessage(
		`[{"name":"dup","entities":["US_SSN"]},{"name":"dup","entities":["IBAN_CODE"]},{"entities":["JWT"]}]`)}}}}
	bound := []models.BoundRule{{RuleName: "pii", ListenerName: "appdb",
		Spec: json.RawMessage(`{"rules":[{"name":"p","entities":["BR_CPF"],"strategy":"redact"}]}`)}}
	assert.Equal(t, `listener "appdb": mask rules "dup", "dup" and "#3 (no name)" would never run, because Hoop `+
		`serves the bound rule "pii" in place of this listener's own mask rules; remove them here or unbind "pii"`,
		displacedLaneMask(cfg, 0, bound, map[int]bool{}))
	assert.Equal(t, `listener "appdb": mask rule "dup" would never run, because Hoop serves the bound rule "pii" `+
		`in place of this listener's own mask rules; remove it here or unbind "pii"`,
		displacedLaneMask(cfg, 0, bound, map[int]bool{0: true, 2: true}), "a rule refused for an entity is named once")
}
