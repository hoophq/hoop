package apisidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ENG-1465: the YAML editor's routes.

const yamlLane = `listeners:
  - name: appdb
    protocol: postgres
    listen: 127.0.0.1:15432
    upstream: db:5432
`

func callYAML(t *testing.T, handler gin.HandlerFunc, method, nameOrID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/api/sidecars/"+nameOrID+"/configuration/yaml", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", switchOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil))
	c.Params = gin.Params{{Key: "nameOrID", Value: nameOrID}}
	handler(c)
	return w
}

func getYAML(t *testing.T, nameOrID string) openapi.SidecarYAMLResponse {
	t.Helper()
	w := callYAML(t, GetYAML, http.MethodGet, nameOrID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp openapi.SidecarYAMLResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func checkProblems(t *testing.T, nameOrID, text string) []string {
	t.Helper()
	w := callYAML(t, CheckYAML, http.MethodPost, nameOrID, openapi.SidecarYAMLCheckRequest{YAML: text})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp openapi.SidecarYAMLCheckResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.Problems, "an empty list, never null")
	return resp.Problems
}

func storedListeners(t *testing.T, id string) []string {
	t.Helper()
	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, id)
	require.NoError(t, err)
	var names []string
	for _, l := range row.Configuration.Listeners {
		names = append(names, l.Name)
	}
	return names
}

func licenseSwitchOrg(t *testing.T) {
	t.Helper()
	require.NoError(t, models.DB.Exec(`UPDATE private.orgs SET license_data = ?::json WHERE id = ?`,
		licensetest.Document(t, licensetest.Enterprise()), switchOrgID).Error)
}

// YED-01, YED-04, YED-06: the text the editor loads saves through the PUT's
// write, and a listener it adds gets its protocol's defaults.
func TestAYAMLSaveAddsAListenerWithItsDefaults(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-save")

	loaded := getYAML(t, sc.ID)
	require.NotEmpty(t, loaded.Revision)

	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: loaded.Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var saved openapi.SidecarYAMLResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saved))

	assert.Equal(t, []string{"appdb"}, storedListeners(t, sc.ID))
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))
	assert.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))
	assert.Contains(t, saved.YAML, "name: appdb", "the answer is the stored document, rendered")
	assert.Equal(t, saved, getYAML(t, sc.ID), "a GET after the save loads what the save answered")
	assert.NotEqual(t, loaded.Revision, saved.Revision)

	// The defaults are bound rules, not part of the text.
	assert.NotContains(t, saved.YAML, pgDefault)
	_, resp := callAdmin(t, Get, http.MethodGet, sc.ID, `{}`)
	require.NotNil(t, resp.BoundRules)
}

// YED-07: a save against a document another write replaced is refused, with
// the stored revision, and stores nothing.
func TestAYAMLSaveOnAStaleRevisionIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-stale")
	loaded := getYAML(t, sc.ID)

	// Another admin saves with the forms.
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"other","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: loaded.Revision})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var conflict openapi.SidecarYAMLConflict
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &conflict))
	assert.Equal(t, getYAML(t, sc.ID).Revision, conflict.Revision)
	assert.Equal(t, []string{"other"}, storedListeners(t, sc.ID))
}

// YED-02: the check runs the save's checks and stores nothing, the default
// bindings included.
func TestTheYAMLCheckStoresNothing(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-check")

	assert.Empty(t, checkProblems(t, sc.ID, yamlLane))
	assert.Empty(t, storedListeners(t, sc.ID))
	assert.Empty(t, guardrailTargets(t, pgDefault))
	assert.Empty(t, maskTargets(t, maskDefault))
}

// YED-02, YED-15, YED-17: each problem comes back in words the editor can
// place on a line, from the check and from a refused save alike.
func TestTheYAMLCheckListsEachProblem(t *testing.T) {
	startSwitchDB(t)
	licenseSwitchOrg(t)
	sc := newSidecar(t, "yaml-problems")

	syntax := checkProblems(t, sc.ID, "listeners:\n  - name: appdb\n   protocol: postgres\n")
	require.Len(t, syntax, 1)
	assert.Regexp(t, `yaml: line \d+:`, syntax[0])

	unknown := checkProblems(t, sc.ID, strings.Replace(yamlLane, "protocol:", "protocl:", 1))
	require.Len(t, unknown, 1)
	assert.Contains(t, unknown[0], `unknown field "protocl"`)

	// YED-16: the composition check refuses an entity two rules mask.
	twice := yamlLane + `    mask:
      rules:
        - name: a
          entities: [EMAIL_ADDRESS]
          strategy: redact
        - name: b
          entities: [EMAIL_ADDRESS, PHONE_NUMBER]
          strategy: redact
        - name: c
          entities: [PHONE_NUMBER]
          strategy: redact
`
	dup := checkProblems(t, sc.ID, twice)
	require.Len(t, dup, 2, "one problem per entity, each on its own")
	for _, p := range dup {
		assert.True(t, strings.HasPrefix(p, `listener "appdb":`), p)
	}

	loaded := getYAML(t, sc.ID)
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: twice, Revision: loaded.Revision})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var refused openapi.SidecarConfigError
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refused))
	assert.Equal(t, dup, refused.Problems, "the save answers the problems the check listed")
	assert.Empty(t, storedListeners(t, sc.ID))
}

// YED-08: a text over 1 MiB is refused before anything reads it.
func TestAYAMLTextOverOneMiBIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-large")
	text := "# " + strings.Repeat("x", maxYAMLText)

	w := callYAML(t, CheckYAML, http.MethodPost, sc.ID, openapi.SidecarYAMLCheckRequest{YAML: text})
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, w.Body.String())
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: text, Revision: "r"})
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code, w.Body.String())
}

// A sidecar that runs its own file has no document in Hoop to edit.
func TestAFileOwnedSidecarHasNoYAMLEditor(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-file")
	file := `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, file)).Code)

	w := callYAML(t, GetYAML, http.MethodGet, sc.ID, nil)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, []string{errSidecarFileOwned.Error()}, checkProblems(t, sc.ID, yamlLane))
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: "r"})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}

func TestTheYAMLRoutesAnswerNotFoundForAnUnknownSidecar(t *testing.T) {
	startSwitchDB(t)
	for _, call := range []struct {
		handler gin.HandlerFunc
		method  string
		body    any
	}{
		{GetYAML, http.MethodGet, nil},
		{CheckYAML, http.MethodPost, openapi.SidecarYAMLCheckRequest{YAML: yamlLane}},
		{PutYAML, http.MethodPut, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: "r"}},
	} {
		w := callYAML(t, call.handler, call.method, "no-such-sidecar", call.body)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s: %s", call.method, w.Body.String())
	}
}

// YED-11: with the flag off the routes refuse, and store nothing.
func TestTheYAMLRoutesAreOffWithTheFlag(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-off")
	featureflag.Set(switchOrgID, featureflag.FlagSidecarConfigEditor, false)
	t.Cleanup(func() { featureflag.Set(switchOrgID, featureflag.FlagSidecarConfigEditor, true) })

	assert.Equal(t, http.StatusPreconditionFailed, callYAML(t, GetYAML, http.MethodGet, sc.ID, nil).Code)
	assert.Equal(t, http.StatusPreconditionFailed,
		callYAML(t, CheckYAML, http.MethodPost, sc.ID, openapi.SidecarYAMLCheckRequest{YAML: yamlLane}).Code)
	assert.Equal(t, http.StatusPreconditionFailed,
		callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: "r"}).Code)
	assert.Empty(t, storedListeners(t, sc.ID))
}

// YED-05: by_creator tells the admin who created the sidecar.
func TestYAMLSavedProps(t *testing.T) {
	item := &models.Sidecar{ID: "sc-1", CreatedBy: "admin@hoop.dev"}
	creator := storagev2.NewContext("user-1", switchOrgID).WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil)
	other := storagev2.NewContext("user-2", switchOrgID).WithUserInfo("Sec", "sec@hoop.dev", "active", "", nil)

	assert.Equal(t, map[string]any{"org-id": switchOrgID, "sidecar-id": "sc-1", "by_creator": true}, yamlSavedProps(creator, item))
	assert.Equal(t, false, yamlSavedProps(other, item)["by_creator"])
	assert.Equal(t, false, yamlSavedProps(other, &models.Sidecar{ID: "sc-1"})["by_creator"],
		"a sidecar an identity created has no creator email")
}

// YED-13: a refusal counts once per served document.
func TestRefusedRevision(t *testing.T) {
	str := func(s string) *string { return &s }
	seen := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	earlier := seen.Add(-time.Minute)
	for _, tc := range []struct {
		name    string
		prev    models.Sidecar
		outcome string
		want    string
	}{
		{"applied", models.Sidecar{ServedRevision: str("r2"), LastOutcome: str("applied")}, "applied", ""},
		{"the first refusal of a document", models.Sidecar{ServedRevision: str("r2"), LastOutcome: str("applied"),
			LastSeenAt: &seen, ServedRevisionAt: &seen}, "refused", "r2"},
		{"the first refusal, served before the last check-in", models.Sidecar{ServedRevision: str("r2"),
			LastOutcome: str("unchanged"), LastSeenAt: &seen, ServedRevisionAt: &earlier}, "refused", "r2"},
		{"the same refusal repeated", models.Sidecar{ServedRevision: str("r2"), LastOutcome: str("refused"),
			LastSeenAt: &seen, ServedRevisionAt: &earlier}, "refused", ""},
		{"a new document refused after a refusal", models.Sidecar{ServedRevision: str("r3"), LastOutcome: str("refused"),
			LastSeenAt: &seen, ServedRevisionAt: &seen}, "refused", "r3"},
		{"after the plane refused to serve", models.Sidecar{ServedRevision: str("r2"),
			LastOutcome: str(models.SidecarOutcomeNotServed)}, "refused", "r2"},
		{"nothing served yet", models.Sidecar{LastOutcome: str("applied")}, "refused", ""},
		{"a build too old to report", models.Sidecar{ServedRevision: str("r2")}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, refusedRevision(&tc.prev, tc.outcome))
		})
	}
}
