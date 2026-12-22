package models_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// ENG-1154: the configuration hash is written with the configuration, by
// every write path, and no read computes it again.
func TestTheConfigurationHashIsStoredWithEveryWrite(t *testing.T) {
	startTestDB(t)
	sc := &models.Sidecar{OrgID: testOrgID, Name: "hash", KeyHash: models.HashAPIKey("hsc_hash_test"), CreatedBy: "tests@hoop.dev"}
	require.NoError(t, models.CreateSidecar(models.DB, sc))

	// The hash a read returns, and the one the old read computed.
	assertStored := func(step string) {
		t.Helper()
		got, err := models.GetSidecarByNameOrID(models.DB, testOrgID, sc.ID)
		require.NoError(t, err, step)
		var want string
		require.NoError(t, models.DB.Raw(`SELECT md5(configuration::text) FROM private.sidecars WHERE id = ?`, sc.ID).Row().Scan(&want), step)
		assert.Equal(t, want, got.ConfigurationHash, step)
	}
	assertStored("create")

	lane := daemon.ListenerConfig{Name: "appdb", Protocol: "postgres", Listen: "127.0.0.1:15432", Upstream: "db:5432"}
	_, err := models.UpdateSidecarConfiguration(models.DB, testOrgID, sc.ID, models.SidecarConfiguration{Listeners: []daemon.ListenerConfig{lane}})
	require.NoError(t, err)
	assertStored("update")

	_, err = models.PatchSidecarConfiguration(models.DB, testOrgID, sc.ID, json.RawMessage(`{"audit":{"file":"-"}}`), false)
	require.NoError(t, err)
	assertStored("patch")

	require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
		_, err := models.ResetSidecarConfigurationTx(tx, testOrgID, sc.ID)
		return err
	}))
	assertStored("reset")

	// A statement no model function issues: the database keeps the hash,
	// not the callers.
	require.NoError(t, models.DB.Exec(`UPDATE private.sidecars SET configuration = '{"load_from_disk":true}'::jsonb WHERE id = ?`, sc.ID).Error)
	assertStored("raw update")
	byKey, err := models.GetSidecarByKeyHash(models.DB, models.HashAPIKey("hsc_hash_test"))
	require.NoError(t, err)
	after, err := models.GetSidecarByNameOrID(models.DB, testOrgID, sc.ID)
	require.NoError(t, err)
	assert.Equal(t, after.ConfigurationHash, byKey.ConfigurationHash)
}

func TestNoSidecarReadComputesTheConfigurationHash(t *testing.T) {
	startTestDB(t)
	sc := &models.Sidecar{OrgID: testOrgID, Name: "reads", KeyHash: models.HashAPIKey("hsc_reads_test"), CreatedBy: "tests@hoop.dev"}
	require.NoError(t, models.CreateSidecar(models.DB, sc))

	plans := explainEach(t, func() {
		_, err := models.ListSidecars(models.DB, testOrgID)
		require.NoError(t, err)
		_, err = models.ListSidecarRows(models.DB, testOrgID)
		require.NoError(t, err)
		_, err = models.GetSidecarByNameOrID(models.DB, testOrgID, sc.ID)
		require.NoError(t, err)
		_, err = models.GetSidecarByKeyHash(models.DB, models.HashAPIKey("hsc_reads_test"))
		require.NoError(t, err)
	})
	require.Len(t, plans, 4)
	// The only md5 is the fallback for a row the backfill has not reached;
	// COALESCE does not evaluate it for a row that holds the hash.
	const fallback = "COALESCE(configuration_hash, md5((configuration)::text))"
	for _, p := range plans {
		assert.NotContains(t, strings.ReplaceAll(p, fallback, ""), "md5(", "a read computes md5 for each row")
	}
}

// explainEach runs fn and returns the EXPLAIN VERBOSE plan of each statement
// it sent through models.DB.
func explainEach(t *testing.T, fn func()) []string {
	t.Helper()
	var statements []string
	capture := func(db *gorm.DB) {
		statements = append(statements, db.Dialector.Explain(db.Statement.SQL.String(), db.Statement.Vars...))
	}
	const name = "test:capture_statements"
	require.NoError(t, models.DB.Callback().Query().After("gorm:query").Register(name, capture))
	require.NoError(t, models.DB.Callback().Row().After("gorm:row").Register(name, capture))
	fn()
	require.NoError(t, models.DB.Callback().Query().Remove(name))
	require.NoError(t, models.DB.Callback().Row().Remove(name))

	plans := make([]string, 0, len(statements))
	for _, s := range statements {
		rows, err := models.DB.Raw("EXPLAIN (VERBOSE) " + s).Rows()
		require.NoError(t, err)
		var lines []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			lines = append(lines, line)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		plans = append(plans, strings.Join(lines, "\n"))
	}
	return plans
}
