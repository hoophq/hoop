package apisidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	apidatamasking "github.com/hoophq/hoop/gateway/api/datamasking"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ENG-1249: a listener added with required rules is not served until each of
// them is bound to it, so the rules arrive with the listener.

const twoLanes = `{"listeners":[
	{"name":"api","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
	{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db2:5432"}]}`

// putSidecarBody runs PUT /sidecars/:nameOrID with a whole request body.
func putSidecarBody(t *testing.T, nameOrID, body string) (*httptest.ResponseRecorder, openapi.SidecarResponse) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/sidecars/"+nameOrID, bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", switchOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil))
	c.Params = gin.Params{{Key: "nameOrID", Value: nameOrID}}
	Put(c)
	var resp openapi.SidecarResponse
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	}
	return w, resp
}

// servedListeners runs the handshake as the token middleware loads the row,
// and returns the names of the listeners it serves.
func servedListeners(t *testing.T, sc *models.Sidecar) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	row, err := models.GetSidecarByKeyHash(models.DB, sc.KeyHash)
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/sidecars/handshake", bytes.NewReader([]byte(`{"version":"1.191.0"}`)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("sidecar-auth", row)
	Handshake(c)
	if w.Code != http.StatusOK {
		return w, nil
	}
	var doc struct {
		Listeners []struct {
			Name string `json:"name"`
		} `json:"listeners"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	var names []string
	for _, l := range doc.Listeners {
		names = append(names, l.Name)
	}
	return w, names
}

func TestAListenerIsServedOnlyOnceItsRequiredRulesAreBound(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "held")

	w, resp := putSidecarBody(t, sc.ID, `{"configuration":`+twoLanes+`,
		"required_rules":[{"kind":"datamasking","rule_name":"own","listener_name":"appdb"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []openapi.SidecarRuleBinding{{Kind: "datamasking", RuleName: "own", ListenerName: "appdb"}},
		resp.RequiredRules)

	w, served := servedListeners(t, sc)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"api"}, served, "appdb waits for its rule")

	own := `{"name":"own","sidecar_spec":{"rules":[{"name":"own","entities":["BR_CPF"],"strategy":"redact"}]},
		"sidecar_targets":[{"sidecar_id":"` + sc.ID + `","listener_name":"appdb"}]}`
	w = callDataMasking(t, apidatamasking.Post, http.MethodPost, "", own)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w, served = servedListeners(t, sc)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"api", "appdb"}, served, "the rule is bound, so appdb is served with it")
	assert.Contains(t, w.Body.String(), "BR_CPF")

	// The UI writes the document alone: that keeps the stored list.
	w, resp = callAdmin(t, Put, http.MethodPut, sc.ID, twoLanes)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Len(t, resp.RequiredRules, 1)

	// An empty list clears it.
	w, resp = putSidecarBody(t, sc.ID, `{"configuration":`+twoLanes+`,"required_rules":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, resp.RequiredRules)
}

func TestEveryListenerHeldAnswers503AndARemovedListenerDropsItsRequiredRules(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "allheld")

	w, _ := putSidecarBody(t, sc.ID, `{"configuration":{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]},
		"required_rules":[{"kind":"guardrail","rule_name":"not-yet","listener_name":"appdb"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w, _ = servedListeners(t, sc)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `listener \"appdb\" waits for guardrail \"not-yet\"`)

	w, resp := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"other","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, resp.RequiredRules, "appdb is gone, and its entries with it")

	w, served := servedListeners(t, sc)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"other"}, served)
}

func TestARequiredRuleMustNameOneListenerAndAKnownKind(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "heldrefused")

	for name, rules := range map[string]string{
		"no such listener": `[{"kind":"guardrail","rule_name":"r","listener_name":"nope"}]`,
		"unknown kind":     `[{"kind":"policy","rule_name":"r","listener_name":"appdb"}]`,
		"no rule name":     `[{"kind":"guardrail","rule_name":"","listener_name":"appdb"}]`,
		"listed twice": `[{"kind":"guardrail","rule_name":"r","listener_name":"appdb"},
			{"kind":"guardrail","rule_name":"r","listener_name":"appdb"}]`,
	} {
		w, _ := putSidecarBody(t, sc.ID, `{"configuration":{"listeners":[
			{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]},
			"required_rules":`+rules+`}`)
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s: %s", name, w.Body.String())
	}
}
