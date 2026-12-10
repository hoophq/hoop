package apisidecar

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DES-267: a new listener gets its protocol's default guardrail from the
// catalog, once, and removing it sticks.

const pgDefault = "pg-block-destructive-ddl"

func guardrailTargets(t *testing.T, rule string) []string {
	t.Helper()
	targets, err := models.ListGuardrailRuleTargets(models.DB, uuid.MustParse(switchOrgID), rule)
	require.NoError(t, err)
	var out []string
	for _, tg := range targets {
		out = append(out, tg.ListenerName)
	}
	return out
}

func TestANewListenerGetsItsProtocolDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "defaults")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))

	// The admin removes it.
	require.NoError(t, models.SetGuardrailRuleListeners(models.DB, uuid.MustParse(switchOrgID), pgDefault, nil))

	// A later write that adds a grpc lane leaves appdb alone, and grpc has no
	// default.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault), "a removed default must not come back")
}

func TestTheFreeTierGetsOneDefaultPerSidecar(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "free")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"a","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"b","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"a"}, guardrailTargets(t, pgDefault), "one guardrail rule is the free cap")
}

func TestALaneThatOptsOutGetsNoDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "optout")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432","guardrails":{"rules":[]}}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))
}

func TestARuleOfTheSameNameWithoutASidecarHalfIsLeftAlone(t *testing.T) {
	startSwitchDB(t)
	// Made from the old web template: gateway rules only.
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(&models.GuardRailRules{
		OrgID: switchOrgID, ID: uuid.NewString(), Name: pgDefault,
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
	}, nil, true))
	sc := newSidecar(t, "legacy")

	w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))
}

func TestRemovingAListenerTakesItsDefaultWithIt(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "removal")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))

	// A rename is a new listener: it gets the default again.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"maindb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"maindb"}, guardrailTargets(t, pgDefault))
}

// The wizard's path: the sidecar runs its file, then the admin moves the
// configuration to Hoop. A file lane with no guardrail gets the default.
func TestMovingAFileToHoopBindsTheDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "wizard")
	file := `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, file)).Code)

	w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))
}

// Top-level rules reach every lane, so a new lane already has guardrails.
func TestALaneThatInheritsTopLevelRulesGetsNoDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "toplevel")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"guardrails":{"rules":[{"name":"own","type":"deny_words_list","words":["x"]}]},
		"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))
}
