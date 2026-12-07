package readbacktest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	apidatamasking "github.com/hoophq/hoop/gateway/api/datamasking"
	apiguardrails "github.com/hoophq/hoop/gateway/api/guardrails"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/gateway/storagev2/types"
	"github.com/stretchr/testify/require"
)

func put(handler gin.HandlerFunc, id, body string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))
	c.Request.Header.Set("content-type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", orgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", []string{types.GroupAdmin}))
	c.Params = gin.Params{{Key: "id", Value: id}}
	handler(c)
	return w
}

// With rulepacks off, a rulepack's rule is editable and must stay in its pack.
func TestAnHTTPEditKeepsTheRuleInItsRulepack(t *testing.T) {
	rules := seed(t)
	featureflag.Set(orgID, services.RulepackFlagName, false)
	t.Cleanup(func() { featureflag.Set(orgID, services.RulepackFlagName, true) })
	require.NoError(t, models.DB.Exec(`UPDATE private.sidecars SET configuration = ?::jsonb WHERE org_id = ?`,
		`{"listeners":[{"name":"appdb","protocol":"postgres","listen":":5432","upstream":"db:5432"}]}`, orgID).Error)
	require.NoError(t, models.DB.Exec(`DELETE FROM private.ai_session_analyzer_rules_listeners WHERE org_id = ?`, orgID).Error)
	packID := uuid.NewString()
	require.NoError(t, models.DB.Exec(`INSERT INTO private.rulepacks (id, org_id, display_name) VALUES (?, ?, 'pack')`,
		packID, orgID).Error)
	guardID, maskID := rules["guardrail"].key, rules["data masking"].key
	require.NoError(t, models.DB.Exec(`UPDATE private.guardrail_rules SET rulepack_id = ? WHERE id = ?`, packID, guardID).Error)
	require.NoError(t, models.DB.Exec(`UPDATE private.datamasking_rules SET rulepack_id = ? WHERE id = ?`, packID, maskID).Error)

	w := put(apiguardrails.Put, guardID, `{"name":"no-drop","description":"edited","input":{},"output":{}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = put(apidatamasking.Put, maskID, `{"name":"mask-pii","description":"edited","supported_entity_types":[],"custom_entity_types":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	guard, err := models.GetGuardRailRules(orgID, guardID)
	require.NoError(t, err)
	require.Equal(t, "edited", guard.Description)
	require.Equal(t, packID, guard.RulepackID.String)
	mask, err := models.GetDataMaskingRuleByID(orgID, maskID)
	require.NoError(t, err)
	require.Equal(t, "edited", mask.Description)
	require.Equal(t, packID, mask.RulepackID.String)
}
