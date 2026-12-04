package aianalyzer

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	sidecaranalyzer "github.com/hoophq/hoop/sidecar/analyzer"
)

func TestMain(m *testing.M) { os.Exit(pglitetest.Main(m)) }

// An org that saved no provider uses the model Hoop hosts; a saved one wins.
func TestOrgProviderDefaultsToHoop(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	orgID := uuid.MustParse("00000000-0000-0000-0000-0000000009a2")
	inst := pglitetest.StartMigrated(t)
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	require.NoError(t, models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, 'org-provider-test')`, orgID).Error)

	p, err := OrgProvider(models.DB, orgID)
	require.NoError(t, err)
	require.Equal(t, models.AIProviderHoop, p.Provider)
	require.Equal(t, sidecaranalyzer.HostedModel, p.Model)
	require.Nil(t, p.ApiUrl)
	require.Nil(t, p.ApiKey)

	key := "sk-test"
	_, err = models.UpsertAIProvider(orgID, models.AISessionAnalyzerFeature, "openai", nil, &key, "gpt-4o")
	require.NoError(t, err)
	p, err = OrgProvider(models.DB, orgID)
	require.NoError(t, err)
	require.Equal(t, "openai", p.Provider)
}
