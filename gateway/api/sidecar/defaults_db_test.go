package apisidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DES-267: a new listener gets its protocol's default guardrail from the
// catalog, once, and removing it sticks.

const pgDefault = "sql-block-destructive-ddl"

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

func TestAProtocolChangeSwapsTheDefault(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "swap")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"edge","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"edge"}, guardrailTargets(t, pgDefault))

	// Same name, another protocol: a new listener to the defaults.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"edge","protocol":"http","listen":"127.0.0.1:18080","upstream":"api:80"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault), "the SQL default leaves an HTTP listener")
	assert.Equal(t, []string{"edge"}, guardrailTargets(t, "http-block-destructive-verbs"))
}

func TestAnEmptiedDefaultIsNotBound(t *testing.T) {
	startSwitchDB(t)
	// The admin kept the name and removed every sidecar rule.
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(&models.GuardRailRules{
		OrgID: switchOrgID, ID: uuid.NewString(), Name: pgDefault,
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
		SidecarSpec: []byte(`{"rules":[]}`),
	}, nil, true))
	sc := newSidecar(t, "emptied")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault), "a rule that enforces nothing must not look like protection")
}

func TestCreateAnswersWithTheDefaultAndAnUntouchedConfiguration(t *testing.T) {
	startSwitchDB(t)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/sidecars", bytes.NewReader([]byte(
		`{"name":"fresh","configuration":{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}}`)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", switchOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil))
	Post(c)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var resp openapi.SidecarCreateResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.BoundRules, 2, "the answer names the defaults it bound")
	names := []string{resp.BoundRules[0].RuleName, resp.BoundRules[1].RuleName}
	assert.ElementsMatch(t, []string{pgDefault, maskDefault}, names)
	cfg, err := json.Marshal(resp.Configuration)
	require.NoError(t, err)
	assert.NotContains(t, string(cfg), "guardrails", "the cap probe must not write into the stored listener")
	assert.NotContains(t, string(cfg), "mask", "the cap probe must not write into the stored listener")
}

// A save that leaves a listener as it was keeps every binding on it, also a
// default an admin bound by hand to a lane of another protocol.
func TestAnUnchangedListenerKeepsAHandBinding(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "handbound")
	body := `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"api","protocol":"http","listen":"127.0.0.1:18080","upstream":"api:80"}]}`

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))
	require.NoError(t, models.SetGuardrailRuleListeners(models.DB, uuid.MustParse(switchOrgID), pgDefault,
		[]models.SidecarRuleTarget{{SidecarID: sc.ID, ListenerName: "appdb"}, {SidecarID: sc.ID, ListenerName: "api"}}))

	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.ElementsMatch(t, []string{"appdb", "api"}, guardrailTargets(t, pgDefault))
}

// A stored rule of the default's name that the sidecar refuses is not bound:
// the sidecar would refuse the whole document at its next load.
func TestAStoredDefaultTheSidecarRefusesIsNotBound(t *testing.T) {
	startSwitchDB(t)
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(&models.GuardRailRules{
		OrgID: switchOrgID, ID: uuid.NewString(), Name: pgDefault,
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
		SidecarSpec: []byte(`{"rules":[{"name":"x","type":"pattern_match","pattern_regex":"(?!DROP)"}]}`),
	}, nil, true))
	sc := newSidecar(t, "refused")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))
}

// A rule Hoop manages (a protection profile) keeps the targets its manager
// gave it, even when it has the default's name.
func TestAManagedRuleOfTheDefaultsNameIsNotBound(t *testing.T) {
	startSwitchDB(t)
	managed := "protection-profile"
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(&models.GuardRailRules{
		OrgID: switchOrgID, ID: uuid.NewString(), Name: pgDefault, ManagedBy: &managed,
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
		SidecarSpec: []byte(`{"rules":[{"name":"no-drops","type":"operation","operations":["drop"]}]}`),
	}, nil, true))
	sc := newSidecar(t, "managed")

	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, guardrailTargets(t, pgDefault))
}
