package holdttltest

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	apiai "github.com/hoophq/hoop/gateway/api/ai"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func attrRule(name, connections, extra string) string {
	return `{"name":"` + name + `","connection_names":` + connections + `,` +
		`"risk_evaluation":{"low_risk_action":"allow_execution","medium_risk_action":"allow_execution","high_risk_action":"block_execution"}` + extra + `}`
}

func TestTheAnalyzerRoutesCarryTheAttributes(t *testing.T) {
	startDB(t)
	get := func(name string) any {
		t.Helper()
		rec, out := callRule(t, apiai.GetSessionAnalyzerRule, http.MethodGet, name, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return out["attributes"]
	}

	rec, out := callRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "",
		attrRule("by-attr", "[]", `,"attributes":["prod","pii"]`))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, []any{"pii", "prod"}, out["attributes"])
	assert.Equal(t, []any{"pii", "prod"}, get("by-attr"))

	rec, out = callRule(t, apiai.UpdateSessionAnalyzerRule, http.MethodPut, "by-attr", attrRule("by-attr", "[]", ""))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []any{"pii", "prod"}, out["attributes"], "an edit without the attributes keeps them")

	rec, _ = callRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "",
		attrRule("other", "[]", `,"attributes":["dev","prod"]`))
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "by-attr")
	assert.Contains(t, rec.Body.String(), "prod")

	for _, name := range []string{"", " ", " prod", `a\u0000b`, strings.Repeat("a", 256)} {
		rec, _ = callRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "",
			attrRule("other", "[]", `,"attributes":["`+name+`"]`))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "%q: %s", name, rec.Body.String())
	}

	rec, _ = callRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "", attrRule("other", "[]", ""))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, []any{}, get("other"), "a rule with none answers an empty list")

	// Two rules can share an attribute written in the database.
	require.NoError(t, models.UpsertAISessionAnalyzerRuleAttributes(models.DB, uuid.MustParse(orgID), "other", []string{"prod"}))
	rec, _ = callRule(t, apiai.UpdateSessionAnalyzerRule, http.MethodPut, "other",
		attrRule("other", "[]", `,"attributes":["prod"]`))
	assert.Equal(t, http.StatusOK, rec.Code, "a stored attribute does not block the edit: %s", rec.Body.String())
	rec, _ = callRule(t, apiai.UpdateSessionAnalyzerRule, http.MethodPut, "other",
		attrRule("other", "[]", `,"attributes":["prod","pii"]`))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "an added one does: %s", rec.Body.String())

	rec, out = callRule(t, apiai.ListSessionAnalyzerRules, http.MethodGet, "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rows := out["data"].([]any)
	require.Len(t, rows, 2)
	assert.Equal(t, []any{"pii", "prod"}, rows[0].(map[string]any)["attributes"])

	rec, out = callRule(t, apiai.UpdateSessionAnalyzerRule, http.MethodPut, "by-attr",
		attrRule("by-attr", "[]", `,"attributes":[]`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []any{}, out["attributes"], "an empty list removes them")
	assert.Equal(t, []any{}, get("by-attr"))
}

func TestARuleThatNamesTheConnectionWinsOverAnAttribute(t *testing.T) {
	startDB(t)
	org := uuid.MustParse(orgID)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.agents (id, org_id, name, mode, key_hash, status)
		VALUES (?, ?, 'agent', 'standard', 'hash', 'DISCONNECTED')`, orgID, orgID).Error)
	for _, name := range []string{"pg-prod", "pg-dev"} {
		require.NoError(t, models.DB.Exec(`INSERT INTO private.resources (org_id, name, subtype, type)
			VALUES (?, ?, 'postgres', 'database')`, orgID, name).Error)
		require.NoError(t, models.DB.Exec(`INSERT INTO private.connections (id, org_id, agent_id, name, resource_name, command, type, status)
			VALUES (?, ?, ?, ?, ?, '{}', 'database', 'offline')`, uuid.New(), orgID, orgID, name, name).Error)
	}
	require.NoError(t, models.UpsertConnectionAttributes(models.DB, org, "pg-prod", []string{"prod"}))

	for _, body := range []string{
		attrRule("by-attr", `["pg-a","pg-b","pg-c"]`, `,"attributes":["prod"]`),
		attrRule("by-name", `["pg-prod"]`, ""),
	} {
		rec, _ := callRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "", body)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}
	rule, err := models.GetAISessionAnalyzerRuleByConnection(models.DB, org, "pg-prod")
	require.NoError(t, err)
	assert.Equal(t, "by-name", rule.Name)

	rec, _ := callRule(t, apiai.DeleteSessionAnalyzerRule, http.MethodDelete, "by-name", "")
	require.Less(t, rec.Code, 300, rec.Body.String())
	rule, err = models.GetAISessionAnalyzerRuleByConnection(models.DB, org, "pg-prod")
	require.NoError(t, err)
	assert.Equal(t, "by-attr", rule.Name)

	_, err = models.GetAISessionAnalyzerRuleByConnection(models.DB, org, "pg-dev")
	assert.Error(t, err, "a role without the attribute has no rule")
}
