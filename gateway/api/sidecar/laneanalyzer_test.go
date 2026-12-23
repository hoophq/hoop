package apisidecar

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const laneAnalyzerFile = `{
	"analyzer": {"provider": "gemini", "model": "m"},
	"listeners": [{
		"name": "appdb", "protocol": "postgres", "listen": "0.0.0.0:15432", "upstream": "db:5432",
		"analyzer": {"trigger": {"operations": ["update"]}, "high": "block", "max_calls": 50}
	}]
}`

// A lane override stays on the lane as the base the bound rule merges over.
// The base names no action, and the write check reads it with the rule in.
func TestMovingAFileWithALaneAnalyzerOverrideAdoptsIt(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "lane-override")
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, laneAnalyzerFile)).Code)

	w, resp := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
	require.NotNil(t, resp.Configuration.Listeners[0].Analyzer)
	assert.Equal(t, 50, resp.Configuration.Listeners[0].Analyzer.MaxCalls)
	assert.ElementsMatch(t, []string{"lane-override-appdb-analyzer", pgDefault, maskDefault}, boundNames(t, sc.ID))

	w = reportHandshake(t, sc, reportBody(t, laneAnalyzerFile))
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
	var served struct {
		Listeners []struct {
			Analyzer map[string]any `json:"analyzer"`
		} `json:"listeners"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &served))
	assert.Equal(t, "block", served.Listeners[0].Analyzer["high"])
	assert.EqualValues(t, 50, served.Listeners[0].Analyzer["max_calls"])

	w, _ = callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"log_level": "debug"}`)
	assert.Equal(t, http.StatusOK, w.Code, "a later edit is refused: %s", w.Body)
}

// An import before ENG-1232 stored `analyzer: {}` on the lane. The row stays
// editable while its rule is bound.
func TestAnEmptyLaneAnalyzerWithABoundRuleIsEditable(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "empty-base")
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, laneAnalyzerFile)).Code)
	w, resp := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

	cfg := daemon.Config(resp.Configuration)
	cfg.Listeners[0].Analyzer = &daemon.LaneAnalyzerConfig{}
	_, err := models.UpdateSidecarConfiguration(models.DB, switchOrgID, sc.ID, models.SidecarConfiguration(cfg))
	require.NoError(t, err)

	w, _ = callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"log_level": "debug"}`)
	assert.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
}

// Unbinding the rule leaves the override on the lane. The sidecar refuses a
// block that names no action, so the lane is served with no analyzer.
func TestUnbindingTheRuleOfALaneOverrideServesNoAnalyzer(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "unbound-override")
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, laneAnalyzerFile)).Code)
	w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

	org := uuid.MustParse(switchOrgID)
	require.NoError(t, models.SetAnalyzerRuleListeners(models.DB, org, "unbound-override-appdb-analyzer", nil))

	assertNoLaneAnalyzerServed(t, sc)
	w, resp := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"log_level": "debug"}`)
	require.Equal(t, http.StatusOK, w.Code, "a later edit is refused: %s", w.Body)
	require.NotNil(t, resp.Configuration.Listeners[0].Analyzer)
	assert.Equal(t, 50, resp.Configuration.Listeners[0].Analyzer.MaxCalls)
}

// The sidecar's own push splits the file the same way, and the row stays editable.
func TestPushingAFileWithALaneAnalyzerOverrideImportsIt(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "pushed")
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/sidecars/configuration", strings.NewReader(laneAnalyzerFile))
	c.Set("sidecar-auth", sc)
	ImportConfiguration(c)
	require.Equal(t, http.StatusOK, w.Code, "import: %s", w.Body)
	assert.Contains(t, boundNames(t, sc.ID), "pushed-appdb-analyzer")

	w, resp := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"log_level": "debug"}`)
	require.Equal(t, http.StatusOK, w.Code, "a later edit is refused: %s", w.Body)
	require.NotNil(t, resp.Configuration.Listeners[0].Analyzer)
	assert.Equal(t, 50, resp.Configuration.Listeners[0].Analyzer.MaxCalls)
}

// With no rule bound, a lane block of overrides only does nothing.
func TestALaneAnalyzerWithNoActionAndNoRuleIsNotServed(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "no-action")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, laneAnalyzerDoc(`{"max_calls": 50}`))
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
	assertNoLaneAnalyzerServed(t, sc)
}

// A block not served is still checked on save: its overrides by their bounds,
// and a decision with no action as the sidecar would refuse it.
var unservedLaneAnalyzers = map[string]string{
	`{"max_calls": -5}`:                                       "max_calls is negative",
	`{"send": "everything"}`:                                  "unknown send mode",
	`{"spend_approval_on": "later"}`:                          "unknown spend_approval_on",
	`{"trigger": {"operations": ["update"]}, "message": "m"}`: "names no action",
	`{"prompt": "p"}`:                                         "names no action",
	`{"approval_rule": "nope"}`:                               "names no action",
}

func TestALaneAnalyzerWithNoRuleIsCheckedOnSave(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "checked")
	for block, want := range unservedLaneAnalyzers {
		w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, laneAnalyzerDoc(block))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s: %s", block, w.Body)
		assert.Contains(t, w.Body.String(), want, block)
	}
}

// Create accepts and refuses the same lane blocks as edit.
func TestCreatingASidecarChecksALaneAnalyzerAsAnEditDoes(t *testing.T) {
	startSwitchDB(t)
	for block, want := range unservedLaneAnalyzers {
		w, _ := postSidecar(t, "created", laneAnalyzerDoc(block))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s: %s", block, w.Body)
		assert.Contains(t, w.Body.String(), want, block)
	}
	w, created := postSidecar(t, "created", laneAnalyzerDoc(`{"max_calls": 50}`))
	require.Equal(t, http.StatusCreated, w.Code, "body: %s", w.Body)
	require.NotNil(t, created.Configuration.Listeners[0].Analyzer)
	assert.Equal(t, 50, created.Configuration.Listeners[0].Analyzer.MaxCalls)
}

func laneAnalyzerDoc(block string) string {
	return `{"analyzer": {"provider": "gemini", "model": "m"}, "listeners": [{"name": "appdb", ` +
		`"protocol": "postgres", "listen": "0.0.0.0:15432", "upstream": "db:5432", "analyzer": ` + block + `}]}`
}

func assertNoLaneAnalyzerServed(t *testing.T, sc *models.Sidecar) {
	t.Helper()
	w := reportHandshake(t, sc, reportBody(t, laneAnalyzerFile))
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
	var served struct {
		Listeners []map[string]json.RawMessage `json:"listeners"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &served))
	require.Len(t, served.Listeners, 1)
	assert.NotContains(t, served.Listeners[0], "analyzer")
}
