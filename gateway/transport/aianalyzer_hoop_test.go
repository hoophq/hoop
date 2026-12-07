package transport

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/aianalyzer"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	plugintypes "github.com/hoophq/hoop/gateway/transport/plugins/types"
)

// No released agent can sign requests to the model Hoop hosts. An org on the
// hoop provider, saved or by default, sends the agent no analyzer params;
// another provider still reaches it.
func TestAISessionAnalyzerParamsSkipHoopProvider(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	orgID := uuid.MustParse("00000000-0000-0000-0000-0000000009a1")
	inst := pglitetest.StartMigrated(t)
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	require.NoError(t, models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, 'hoop-provider-test')`, orgID).Error)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.ai_session_analyzer_rules (org_id, name, connection_names, risk_evaluation)
		VALUES (?, 'rule', '{pg}', '{}')`, orgID).Error)
	featureflag.Set(orgID.String(), "experimental.http_session_analyzer", true)
	t.Cleanup(func() { featureflag.Set(orgID.String(), "experimental.http_session_analyzer", false) })
	pctx := &plugintypes.Context{OrgID: orgID.String(), SID: "sid", ConnectionName: "pg",
		ConnectionType: "application", ConnectionSubType: "httpproxy"}
	require.True(t, agentEnforcesAIAnalysis(pctx.ProtoConnectionType()))

	// No provider saved: the org uses the model Hoop hosts.
	p, err := aianalyzer.OrgProvider(models.DB, orgID)
	require.NoError(t, err)
	require.Equal(t, models.AIProviderHoop, p.Provider)
	require.Equal(t, "qwen3-4b", p.Model)
	require.Nil(t, p.ApiUrl)
	require.Nil(t, p.ApiKey)
	params, err := getAISessionAnalyzerParams(pctx)
	require.NoError(t, err)
	require.Nil(t, params)

	_, err = models.UpsertAIProvider(orgID, models.AISessionAnalyzerFeature, models.AIProviderHoop, nil, nil, "qwen3-4b")
	require.NoError(t, err)
	params, err = getAISessionAnalyzerParams(pctx)
	require.NoError(t, err)
	require.Nil(t, params)

	key := "sk-test"
	_, err = models.UpsertAIProvider(orgID, models.AISessionAnalyzerFeature, "openai", nil, &key, "gpt-4o")
	require.NoError(t, err)
	params, err = getAISessionAnalyzerParams(pctx)
	require.NoError(t, err)
	require.NotNil(t, params)
	require.Equal(t, "openai", params.Provider)
	p, err = aianalyzer.OrgProvider(models.DB, orgID)
	require.NoError(t, err)
	require.Equal(t, "openai", p.Provider)
}
