package apisidecar

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The YAML editor's routes.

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

// The text the editor loads saves through the PUT's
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

// A save against a document another write replaced is refused, with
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

// The check runs the save's checks and stores nothing, the default
// bindings included.
func TestTheYAMLCheckStoresNothing(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-check")

	assert.Empty(t, checkProblems(t, sc.ID, yamlLane))
	assert.Empty(t, storedListeners(t, sc.ID))
	assert.Empty(t, guardrailTargets(t, pgDefault))
	assert.Empty(t, maskTargets(t, maskDefault))
}

// Each problem comes back in words the editor can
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

	// The composition check refuses an entity two rules mask.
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

// The text sets a mask rule for an entity a rule bound to the
// listener masks. Composition serves the bound rules in place of the
// listener's own, so the save is refused rather than the rule dropped.
func TestAMaskRuleOverABoundRuleIsRefused(t *testing.T) {
	startSwitchDB(t)
	licenseSwitchOrg(t)
	sc := newSidecar(t, "yaml-overlap")
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	mine := yamlLane + `    mask:
      rules:
        - name: mine
          entities: [BR_CPF, EMAIL_ADDRESS]
          strategy: redact
`
	problems := checkProblems(t, sc.ID, mine)
	require.Len(t, problems, 1)
	assert.True(t, strings.HasPrefix(problems[0], `listener "appdb": mask rule "mine" masks EMAIL_ADDRESS, which the bound rule "hoop-default"`), problems[0])

	loaded := getYAML(t, sc.ID)
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: mine, Revision: loaded.Revision})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, loaded, getYAML(t, sc.ID), "nothing is stored")

	// A rule for entities the bound rule does not mask would never run
	// either: the bound rule replaces the listener's own block.
	other := strings.Replace(mine, "[BR_CPF, EMAIL_ADDRESS]", "[BR_CPF]", 1)
	problems = checkProblems(t, sc.ID, other)
	require.Len(t, problems, 1, problems)
	assert.Equal(t, `listener "appdb": mask rule "mine" would never run, because Hoop serves the bound rule "hoop-default" `+
		`in place of this listener's own mask rules; remove it here or unbind "hoop-default"`, problems[0])

	// A rule named "#1" beside an unnamed rule is its own problem.
	hashOne := yamlLane + `    mask:
      rules:
        - entities: [EMAIL_ADDRESS]
          strategy: redact
        - name: "#1"
          entities: [US_SSN]
          strategy: redact
`
	problems = checkProblems(t, sc.ID, hashOne)
	require.Len(t, problems, 2, problems)
	assert.Contains(t, problems[0], `mask rule "#1 (no name)" masks EMAIL_ADDRESS`)
	assert.Contains(t, problems[1], `mask rule "#1" would never run`)

	// The forms keep their answer: the check is the editor's.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres",
		"listen":"127.0.0.1:15432","upstream":"db:5432","mask":{"rules":[{"name":"mine","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}}]}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// The text the editor loads saves back to the same document.
func TestAnUnchangedYAMLSaveStoresTheSameDocument(t *testing.T) {
	startSwitchDB(t)
	licenseSwitchOrg(t)
	sc := newSidecar(t, "yaml-roundtrip")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"log_level":"debug",
		"guardrails":{"rules":[{"name":"no-drop","type":"deny_words_list",
			"words":["drop","true","123","yes","~","null","a: b","# not a comment","'quoted'"]}]},
		"listeners":[
			{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432","max_conns":10,
			 "mask":{"rules":[{"name":"ids","entities":["BR_CPF"],"strategy":"redact"}]}},
			{"name":"api","protocol":"grpc","listen":"127.0.0.1:18443","upstream":"api:50051"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	before, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)

	loaded := getYAML(t, sc.ID)
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: loaded.YAML, Revision: loaded.Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	after, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	want, err := json.Marshal(before.Configuration)
	require.NoError(t, err)
	got, err := json.Marshal(after.Configuration)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
	assert.Equal(t, loaded, getYAML(t, sc.ID), "the revision names the document, so it does not move")
}

// A row stored before the license moved to the organization can carry one.
// The editor does not show it, so the admin's unchanged text saves.
func TestTheYAMLEditorLeavesAStoredLicenseOut(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-legacy")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, models.DB.Exec(`UPDATE private.sidecars SET configuration = jsonb_set(configuration, '{license}', '"SIGNED"') WHERE id = ?`, sc.ID).Error)

	loaded := getYAML(t, sc.ID)
	assert.NotContains(t, loaded.YAML, "license")
	assert.NotContains(t, loaded.YAML, "SIGNED")
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: loaded.YAML, Revision: loaded.Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	assert.Empty(t, row.Configuration.License)
}

// The mask check reads the mask a listener runs: the top-level block it inherits,
// and the deprecated `entity` spelling.
func TestAnInheritedOrSingularMaskRuleOverABoundRuleIsRefused(t *testing.T) {
	startSwitchDB(t)
	licenseSwitchOrg(t)
	sc := newSidecar(t, "yaml-overlap-forms")
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))

	inherited := `mask:
  rules:
    - name: top
      entities: [EMAIL_ADDRESS]
      strategy: redact
` + yamlLane
	problems := checkProblems(t, sc.ID, inherited)
	require.Len(t, problems, 1, problems)
	assert.Equal(t, "`mask` at the top level applies to no listener: Hoop serves the rules bound to listener \"appdb\" "+
		"in place of it; remove the top-level block or unbind those rules", problems[0])
	problems = checkProblems(t, sc.ID, "mask:\n  rules: []\n"+yamlLane)
	require.Len(t, problems, 1, problems)
	assert.True(t, strings.HasPrefix(problems[0], "`mask` at the top level applies to no listener"), problems[0])

	// With a listener the top-level block reaches, the overlap on appdb is
	// named on its line.
	orders := `  - name: orders
    protocol: postgres
    listen: 127.0.0.1:15433
    upstream: orders:5432
`
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane + orders, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, models.SetDataMaskingRuleListeners(models.DB, uuid.MustParse(switchOrgID), maskDefault,
		[]models.SidecarRuleTarget{{SidecarID: sc.ID, ListenerName: "appdb"}}))
	problems = checkProblems(t, sc.ID, inherited+orders)
	require.Len(t, problems, 1, problems)
	assert.Contains(t, problems[0], `listener "appdb": mask rule "top" masks EMAIL_ADDRESS`)
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	singular := yamlLane + `    mask:
      rules:
        - name: one
          entity: PHONE_NUMBER
          strategy: redact
`
	problems = checkProblems(t, sc.ID, singular)
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0], `listener "appdb": mask rule "one" masks PHONE_NUMBER`)

	column := yamlLane + `    mask:
      rules:
        - name: col
          entity: EMAIL_ADDRESS
          columns: [email]
          strategy: redact
`
	problems = checkProblems(t, sc.ID, column)
	require.Len(t, problems, 1, problems)
	assert.Contains(t, problems[0], `listener "appdb": mask rule "col" would never run`,
		"a column rule's entity is a label, and the bound rule replaces it")
}

// A text over the limit is refused before the audit middleware
// reads it, whatever the body's framing; a text within it passes unchanged.
func TestLimitYAMLBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var read []byte
	engine := gin.New()
	engine.POST("/check", LimitYAMLBody, func(c *gin.Context) {
		read, _ = io.ReadAll(c.Request.Body)
		c.Status(http.StatusOK)
	})
	post := func(body []byte, chunked bool) int {
		read = nil
		var r io.Reader = bytes.NewReader(body)
		if chunked {
			r = io.MultiReader(r)
		}
		req := httptest.NewRequest(http.MethodPost, "/check", r)
		if chunked {
			req.ContentLength = -1
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w.Code
	}
	text := func(n int) []byte {
		body, err := json.Marshal(openapi.SidecarYAMLCheckRequest{YAML: "# " + strings.Repeat("x", n-2)})
		require.NoError(t, err)
		return body
	}

	for _, chunked := range []bool{false, true} {
		assert.Equal(t, http.StatusRequestEntityTooLarge, post(text(maxYAMLText+1), chunked), "a text over 1 MiB")
		assert.Nil(t, read, "nothing after it reads the body")
		assert.Equal(t, http.StatusRequestEntityTooLarge, post(bytes.Repeat([]byte("x"), maxYAMLBody+1), chunked), "a body over the limit")
		assert.Nil(t, read)

		within := text(maxYAMLText)
		assert.Equal(t, http.StatusOK, post(within, chunked))
		assert.Equal(t, within, read, "the body is handed on unchanged")

		// The audit middleware keeps a body it cannot decode as it came.
		assert.Equal(t, http.StatusBadRequest, post([]byte(`{"yaml":"license: SIGNED`), chunked), "a truncated body")
		assert.Nil(t, read, "nothing after it reads the body")
		assert.Equal(t, http.StatusBadRequest, post([]byte(`["license: SIGNED"]`), chunked), "a body that is not the request")
		assert.Nil(t, read)
		for _, body := range []string{
			`{"yaml":"license: SIGNED","x":1e400}`,
			`{"yaml":"license: SIGNED","revision":1e400}`,
			`{"yaml":"license: SIGNED","note":"a\u0000b"}`,
		} {
			assert.Equal(t, http.StatusBadRequest, post([]byte(body), chunked), "a body the audit cannot decode: "+body)
			assert.Nil(t, read)
		}
		assert.Equal(t, http.StatusOK, post(nil, chunked), "an empty body is the handler's to refuse")

		// The audit replaces a text that does not parse, and the handler
		// answers it as a problem.
		nulText := []byte(`{"yaml":"listeners:\n  - name: app\u0000db\n"}`)
		assert.Equal(t, http.StatusOK, post(nulText, chunked), "a NUL in the text is the handler's to answer")
		assert.Equal(t, nulText, read)
		upper := []byte(`{"YAML":"listeners:\n  - name: app\u0000db\n"}`)
		assert.Equal(t, http.StatusOK, post(upper, chunked), "the handler reads the key in any case")
		assert.Equal(t, upper, read)
	}
}

func TestHoldsNUL(t *testing.T) {
	for name, body := range map[string]string{
		"a string":            `{"a":"x\u0000"}`,
		"a key":               `{"a\u0000":1}`,
		"an array item":       `{"a":[1,"\u0000"]}`,
		"a nested object key": `{"a":[{"b":{"c\u0000":true}}]}`,
	} {
		var v any
		require.NoError(t, json.Unmarshal([]byte(body), &v))
		assert.True(t, holdsNUL(v), name)
	}
	var v any
	require.NoError(t, json.Unmarshal([]byte(`{"a":["\\0",{"b":"0"}],"c":null,"d":1}`), &v))
	assert.False(t, holdsNUL(v), "no NUL")
}

// A second YAML document would be dropped by the save: the check and the
// save refuse it. An empty document after a final "---" drops nothing.
func TestAYAMLTextWithASecondDocumentIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-documents")
	for name, text := range map[string]string{
		"a second document":           yamlLane + "---\nlisteners: []\n",
		"a later document that fails": yamlLane + "---\nlisteners: [\n",
	} {
		problems := checkProblems(t, sc.ID, text)
		require.Len(t, problems, 1, name)
		w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: text, Revision: "r"})
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, name+": "+w.Body.String())
	}
	assert.Contains(t, checkProblems(t, sc.ID, yamlLane+"---\nlisteners: []\n")[0], "more than one YAML document")
	lines := strings.Count(yamlLane, "\n")
	assert.Contains(t, checkProblems(t, sc.ID, yamlLane+"---\nlisteners: [\n")[0], fmt.Sprintf("line %d:", lines+2),
		"a later document's error names its line in the whole text, so the editor marks that line")
	assert.Empty(t, checkProblems(t, sc.ID, yamlLane+"---\n"), "an empty document at the end")

	nul := strings.Replace(yamlLane, "name: appdb", `name: "app\0db"`, 1)
	assert.Equal(t, []string{errNULCharacter.Error()}, checkProblems(t, sc.ID, nul), "PostgreSQL stores no NUL in JSON")
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: nul, Revision: "r"})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())

	nulByte := strings.Replace(yamlLane, "name: appdb", "name: app\x00db", 1)
	problems := checkProblems(t, sc.ID, nulByte)
	require.Len(t, problems, 1, "a NUL byte in the text does not parse")
	assert.Contains(t, problems[0], "control characters")
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: nulByte, Revision: "r"})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Empty(t, checkProblems(t, sc.ID, "---\n"+yamlLane), "a \"---\" that starts the only document")
}

// A text over 1 MiB is refused before anything reads it.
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

// With the flag off the routes refuse, and store nothing.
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

// by_creator tells the admin who created the sidecar.
func TestYAMLSavedProps(t *testing.T) {
	item := &models.Sidecar{ID: "sc-1", CreatedBy: "admin@hoop.dev"}
	creator := storagev2.NewContext("user-1", switchOrgID).WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil)
	other := storagev2.NewContext("user-2", switchOrgID).WithUserInfo("Sec", "sec@hoop.dev", "active", "", nil)

	assert.Equal(t, map[string]any{"org-id": switchOrgID, "sidecar-id": "sc-1", "by_creator": true}, yamlSavedProps(creator, item))
	assert.Equal(t, false, yamlSavedProps(other, item)["by_creator"])
	assert.Equal(t, false, yamlSavedProps(other, &models.Sidecar{ID: "sc-1"})["by_creator"],
		"a sidecar an identity created has no creator email")
}

// A refusal counts once per served document.
func TestRefusedRevision(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name    string
		before  models.SidecarCheckInBefore
		outcome string
		want    string
	}{
		{"applied", models.SidecarCheckInBefore{ServedRevision: str("r2"), LastOutcome: str("applied")}, "applied", ""},
		{"the first refusal of a document", models.SidecarCheckInBefore{ServedRevision: str("r2"),
			LastOutcome: str("applied"), ServedAtLastCheckIn: true}, "refused", "r2"},
		{"the first refusal, served before the last check-in", models.SidecarCheckInBefore{ServedRevision: str("r2"),
			LastOutcome: str("unchanged")}, "refused", "r2"},
		{"the same refusal repeated", models.SidecarCheckInBefore{ServedRevision: str("r2"),
			LastOutcome: str("refused")}, "refused", ""},
		{"a new document refused after a refusal", models.SidecarCheckInBefore{ServedRevision: str("r3"),
			LastOutcome: str("refused"), ServedAtLastCheckIn: true}, "refused", "r3"},
		{"after the plane refused to serve", models.SidecarCheckInBefore{ServedRevision: str("r2"),
			LastOutcome: str(models.SidecarOutcomeNotServed)}, "refused", "r2"},
		{"nothing served yet", models.SidecarCheckInBefore{LastOutcome: str("applied")}, "refused", ""},
		{"a build too old to report", models.SidecarCheckInBefore{ServedRevision: str("r2")}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, refusedRevision(tc.before, tc.outcome))
		})
	}
}

// tokenHandshake runs the handshake with the row SidecarAuthMiddleware loads
// for a token: the configuration columns only.
func tokenHandshake(t *testing.T, sc *models.Sidecar, body string) *httptest.ResponseRecorder {
	t.Helper()
	row, err := models.GetSidecarByKeyHash(models.DB, models.HashAPIKey("hsc_"+sc.Name))
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/sidecars/handshake", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("sidecar-auth", row)
	Handshake(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return w
}

// Through the handshake a token sidecar makes: one event per document it
// refuses, with the revision it was served.
func TestARefusedDocumentIsCountedOnce(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-refused")
	var sent []string
	orig := trackRefused
	trackRefused = func(got *models.Sidecar, revision string) {
		assert.Equal(t, sc.ID, got.ID)
		sent = append(sent, revision)
	}
	t.Cleanup(func() { trackRefused = orig })
	lanes := func(names ...string) string {
		var out []string
		for i, n := range names {
			out = append(out, `{"name":"`+n+`","protocol":"grpc","listen":"127.0.0.1:1`+string(rune('0'+i))+`443","upstream":"api:50051"}`)
		}
		return `{"listeners":[` + strings.Join(out, ",") + `]}`
	}
	put := func(cfg string) {
		w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, cfg)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	served := func(w *httptest.ResponseRecorder) string { return w.Header().Get(daemon.ConfigRevisionHeader) }

	put(lanes("a"))
	r1 := served(tokenHandshake(t, sc, `{"version":"1.300.0"}`))
	require.NotEmpty(t, r1)
	tokenHandshake(t, sc, `{"version":"1.300.0","applied_revision":"`+r1+`","last_outcome":"applied"}`)

	// A new document is served, and the sidecar refuses it.
	put(lanes("a", "b"))
	r2 := served(tokenHandshake(t, sc, `{"version":"1.300.0","applied_revision":"`+r1+`","last_outcome":"unchanged"}`))
	require.NotEqual(t, r1, r2)
	refused := `{"version":"1.300.0","applied_revision":"` + r1 + `","last_outcome":"refused","last_error":"x"}`
	tokenHandshake(t, sc, refused)
	assert.Equal(t, []string{r2}, sent, "the first report of a refusal counts")
	tokenHandshake(t, sc, refused)
	assert.Equal(t, []string{r2}, sent, "the same refusal repeated does not count again")

	// Another document, refused in its turn.
	put(lanes("a", "c"))
	r3 := served(tokenHandshake(t, sc, refused))
	require.NotEqual(t, r2, r3)
	assert.Equal(t, []string{r2}, sent, "a report made as r3 is served is about r2")
	tokenHandshake(t, sc, refused)
	assert.Equal(t, []string{r2, r3}, sent)
}

// On the free plan the default guardrail Hoop binds to a new listener
// takes the plan's one guardrail rule. A text that adds its own rule is
// refused on that listener's line, at the check and at the save, and
// nothing is stored: the handshake counts the bound rules, so a stored
// document over the cap is refused at every check-in and a sidecar that
// restarts opens no listener.
func TestARuleTheBoundRulesPutOverThePlanIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-free-cap")
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))

	mine := yamlLane + `    guardrails:
      rules:
        - name: no-truncate
          type: operation
          operations: [truncate]
`
	problems := checkProblems(t, sc.ID, mine)
	require.Len(t, problems, 1, problems)
	assert.True(t, strings.HasPrefix(problems[0], `listener "appdb": Hoop adds the guardrail rule "`+pgDefault+`"`), problems[0])
	assert.Contains(t, problems[0], `Unbind "`+pgDefault+`" from this listener`)

	loaded := getYAML(t, sc.ID)
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: mine, Revision: loaded.Revision})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var refused openapi.SidecarConfigError
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refused))
	assert.Equal(t, problems, refused.Problems, "the save answers what the check listed")
	assert.Equal(t, loaded, getYAML(t, sc.ID), "nothing is stored")
	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, handshake(t, row, "").Code, "the stored document still serves")

	// The listener's own mask rule, or its opt-out, on the listener the mask
	// default is bound to: the default replaces the block, so it would never
	// run.
	for text, want := range map[string]string{
		yamlLane + "    mask:\n      rules:\n        - name: mine\n          entities: [US_SSN]\n          strategy: redact\n": `listener "appdb": mask rule "mine" would never run`,
		yamlLane + "    mask:\n      rules: []\n":      `listener "appdb": its mask block turns masking off, but Hoop serves`,
		yamlLane + "    mask:\n      enabled: false\n": `listener "appdb": its mask block turns masking off, but Hoop serves`,
	} {
		problems = checkProblems(t, sc.ID, text)
		require.Len(t, problems, 1, problems)
		assert.True(t, strings.HasPrefix(problems[0], want), problems[0])
		assert.Contains(t, problems[0], `unbind "`+maskDefault+`"`)
		loaded = getYAML(t, sc.ID)
		w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: text, Revision: loaded.Revision})
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		assert.Equal(t, loaded, getYAML(t, sc.ID), "nothing is stored")
	}

	// A text with both problems lists both in one check. An unnamed
	// rule is named by its position, once.
	both := mine + `    mask:
      rules:
        - entities: [EMAIL_ADDRESS]
          strategy: redact
`
	problems = checkProblems(t, sc.ID, both)
	require.Len(t, problems, 2, problems)
	assert.True(t, strings.HasPrefix(problems[0], `listener "appdb": mask rule "#1 (no name)" masks EMAIL_ADDRESS`), problems[0])
	assert.True(t, strings.HasPrefix(problems[1], `listener "appdb": Hoop adds the guardrail rule`), problems[1])

	// A data masking rule on a second listener: the mask default on appdb
	// takes the plan's one mask rule.
	require.Equal(t, []string{"appdb"}, maskTargets(t, maskDefault))
	orders := yamlLane + `  - name: orders
    protocol: postgres
    listen: 127.0.0.1:15433
    upstream: orders:5432
    guardrails:
      rules: []
    mask:
      rules:
        - name: mine
          entities: [BR_CPF]
          strategy: redact
`
	problems = checkProblems(t, sc.ID, orders)
	require.Len(t, problems, 1, problems)
	assert.True(t, strings.HasPrefix(problems[0], `listener "appdb": Hoop adds the data masking rule "`+maskDefault+`"`), problems[0])

	// The same texts pass where the license lifts the caps.
	licenseSwitchOrg(t)
	assert.Empty(t, checkProblems(t, sc.ID, mine))
	assert.Empty(t, checkProblems(t, sc.ID, orders))

	// The forms keep their answer: the checks are the editor's.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres",
		"listen":"127.0.0.1:15432","upstream":"db:5432","mask":{"rules":[{"name":"mine","entities":["US_SSN"],"strategy":"redact"}]}}]}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// The text does not hold required_rules, so a save keeps the stored list,
// and a listener the text removes takes its required rules with it, as the
// forms' PUT does.
func TestAYAMLSaveKeepsTheRequiredRules(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-required")
	w, _ := putSidecarBody(t, sc.ID, `{"configuration":{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]},
		"required_rules":[{"kind":"datamasking","rule_name":"own","listener_name":"appdb"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	required := func() []openapi.SidecarRuleBinding {
		_, resp := callAdmin(t, Get, http.MethodGet, sc.ID, `{}`)
		return resp.RequiredRules
	}
	require.Len(t, required(), 1)
	loaded := getYAML(t, sc.ID)
	assert.NotContains(t, loaded.YAML, "required")

	changed := strings.Replace(loaded.YAML, "db:5432", "db:5433", 1)
	require.NotEqual(t, loaded.YAML, changed)
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: changed, Revision: loaded.Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []openapi.SidecarRuleBinding{{Kind: "datamasking", RuleName: "own", ListenerName: "appdb"}}, required())

	renamed := strings.Replace(changed, "name: appdb", "name: other", 1)
	assert.Empty(t, checkProblems(t, sc.ID, renamed))
	assert.Len(t, required(), 1, "the check stores nothing")
	w = callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: renamed, Revision: getYAML(t, sc.ID).Revision})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, required(), "the renamed listener takes its required rules with it")
}

// A key the sidecar's build cannot read is refused on the check and the
// save, as the handshake would refuse to serve it: an older build refuses the
// whole document.
func TestAYAMLKeyTheSidecarBuildCannotReadIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "yaml-capability")
	var older []string
	for _, c := range daemon.SidecarCapabilities() {
		if c != "telemetry_caller_context" {
			older = append(older, c)
		}
	}
	_, err := models.RecordSidecarHandshake(models.DB, sc.ID, "1.300.0", "", "", "", "", older)
	require.NoError(t, err)

	telemetry := "telemetry:\n  otlp:\n    endpoint: 127.0.0.1:4317\n    insecure: true\n"
	callerContext := telemetry + "  traces:\n    caller_context: true\n"
	loaded := getYAML(t, sc.ID)
	problems := checkProblems(t, sc.ID, yamlLane+callerContext)
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0], "telemetry_caller_context")
	w := callYAML(t, PutYAML, http.MethodPut, sc.ID, openapi.SidecarYAMLRequest{YAML: yamlLane + callerContext, Revision: loaded.Revision})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, loaded, getYAML(t, sc.ID), "nothing is stored")

	assert.Empty(t, checkProblems(t, sc.ID, yamlLane+telemetry), "the same build reads telemetry without the key")
}
