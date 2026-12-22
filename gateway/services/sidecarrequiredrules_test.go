package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func heldSidecar(required ...models.SidecarRequiredRule) *models.Sidecar {
	return &models.Sidecar{
		Configuration: models.SidecarConfiguration(daemon.Config{Listeners: []daemon.ListenerConfig{
			{Name: "api", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432"},
			{Name: "appdb", Protocol: "postgres", Listen: ":5433", Upstream: "db2:5432"},
		}}),
		RequiredRules: required,
	}
}

func servedNames(cfg daemon.Config) []string {
	var out []string
	for _, l := range cfg.Listeners {
		out = append(out, l.Name)
	}
	return out
}

var guardSpec = json.RawMessage(`{"rules":[{"name":"g","type":"deny_words_list","words":["drop"]}]}`)

// A binding releases a listener only when its kind, rule and listener all
// match: a guardrail of the same name, or the rule on another listener, does
// not stand in for the rule the listener waits for.
func TestAListenerIsServedOnlyWithEveryRequiredRuleBound(t *testing.T) {
	sc := heldSidecar(
		models.SidecarRequiredRule{Kind: "datamasking", RuleName: "own", ListenerName: "appdb"},
		models.SidecarRequiredRule{Kind: "guardrail", RuleName: "no-drop", ListenerName: "appdb"},
	)
	wrong := models.SidecarBoundRules{Guardrails: []models.BoundRule{
		{RuleName: "own", ListenerName: "appdb", Spec: guardSpec},
		{RuleName: "no-drop", ListenerName: "api", Spec: guardSpec},
	}}
	cfg, err := ComposeSidecarConfigurationFrom(sc, wrong)
	require.NoError(t, err)
	assert.Equal(t, []string{"api"}, servedNames(cfg))
	assert.Len(t, sc.Configuration.Listeners, 2, "the stored document keeps the listener")

	half := models.SidecarBoundRules{Guardrails: []models.BoundRule{{RuleName: "no-drop", ListenerName: "appdb", Spec: guardSpec}}}
	cfg, err = ComposeSidecarConfigurationFrom(sc, half)
	require.NoError(t, err)
	assert.Equal(t, []string{"api"}, servedNames(cfg), "one of two rules bound still holds it")

	all := half
	all.Masking = []models.BoundRule{{RuleName: "own", ListenerName: "appdb",
		Spec: json.RawMessage(`{"rules":[{"name":"own","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}`)}}
	cfg, err = ComposeSidecarConfigurationFrom(sc, all)
	require.NoError(t, err)
	assert.Equal(t, []string{"api", "appdb"}, servedNames(cfg))
}

func TestASidecarWithNoRequiredRulesServesEveryListener(t *testing.T) {
	cfg, err := ComposeSidecarConfigurationFrom(heldSidecar(), models.SidecarBoundRules{})
	require.NoError(t, err)
	assert.Equal(t, []string{"api", "appdb"}, servedNames(cfg))
}

func TestEveryListenerHeldIsAnErrorNotAnEmptyDocument(t *testing.T) {
	sc := heldSidecar(
		models.SidecarRequiredRule{Kind: "guardrail", RuleName: "a", ListenerName: "api"},
		models.SidecarRequiredRule{Kind: "analyzer", RuleName: "b", ListenerName: "appdb"},
	)
	_, err := ComposeSidecarConfigurationFrom(sc, models.SidecarBoundRules{})
	var held ErrSidecarListenersHeld
	require.ErrorAs(t, err, &held)
	assert.Equal(t, `every listener waits for its required rules: listener "api" waits for guardrail "a"; `+
		`listener "appdb" waits for analyzer "b"`, held.Error())
}

func TestARequiredRuleOnAFileSidecarIsRefused(t *testing.T) {
	fromFile := true
	cfg := daemon.Config{LoadFromDisk: &fromFile, Listeners: []daemon.ListenerConfig{{Name: "appdb"}}}
	err := ValidateSidecarRequiredRules(cfg, models.SidecarRequiredRules{{Kind: "guardrail", RuleName: "r", ListenerName: "appdb"}})
	assert.ErrorContains(t, err, "config file")
	assert.NoError(t, ValidateSidecarRequiredRules(cfg, nil))
}

// Decision (a): the hold is for a listener the sidecar was not served yet. A
// served listener whose rule is unbound, as Terraform replaces a rule, stays.
func TestAServedListenerStaysServedWhileItsRequiredRuleIsUnbound(t *testing.T) {
	sc := heldSidecar(
		models.SidecarRequiredRule{Kind: "guardrail", RuleName: "no-drop", ListenerName: "api"},
		models.SidecarRequiredRule{Kind: "guardrail", RuleName: "no-drop", ListenerName: "appdb"},
	)
	sc.ServedListeners = []string{"appdb"}
	cfg, err := ComposeSidecarConfigurationFrom(sc, models.SidecarBoundRules{})
	require.NoError(t, err, "a served listener is kept, so not every listener is held")
	assert.Equal(t, []string{"appdb"}, servedNames(cfg), "api was never served, so it waits")
}
