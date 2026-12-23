package models_test

import (
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sidecarListColumnsVersion adds the list columns. The test steps to it by
// number: Steps(-1) from the newest would roll back another migration.
const sidecarListColumnsVersion = 163

// ENG-1154: migration 000163 changes only the catalog. A rewrite of
// private.sidecars holds an ACCESS EXCLUSIVE lock that stops sidecar login
// and token auth for the whole deploy. Rows written before it read the same
// before and after the backfill fills them.
func TestSidecarListColumnsMigrationDoesNotRewriteTheTable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	inst := pglitetest.StartMigrated(t)
	migrateTo(t, inst, func(m *migrate.Migrate) error {
		if err := m.Migrate(sidecarListColumnsVersion); err != migrate.ErrNoChange {
			return err
		}
		return nil
	})
	migrateTo(t, inst, func(m *migrate.Migrate) error { return m.Steps(-1) })

	relfilenode := func() int64 {
		t.Helper()
		var n int64
		require.NoError(t, models.DB.Raw(`SELECT relfilenode FROM pg_class WHERE oid = 'private.sidecars'::regclass`).Scan(&n).Error)
		require.NotZero(t, n)
		return n
	}
	const (
		planeConfig  = `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`
		diskConfig   = `{"load_from_disk":true}`
		diskReported = `{"listeners":[{"name":"files","protocol":"mysql","listen":"127.0.0.1:13306","upstream":"db:3306"}]}`
		newReported  = `{"listeners":[{"name":"other","protocol":"mysql","listen":"127.0.0.1:13306","upstream":"db:3306"}]}`
	)
	var before int64
	withDB(t, inst, func() {
		execSQL(t, `INSERT INTO private.orgs (id, name) VALUES (?, 'list-columns-test')`, testOrgID)
		execSQL(t, `INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration)
			VALUES (?, 'plane', ?, 'tests@hoop.dev', ?::jsonb)`, testOrgID, models.HashAPIKey("hsc_plane"), planeConfig)
		execSQL(t, `INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration, reported_configuration)
			VALUES (?, 'disk', ?, 'tests@hoop.dev', ?::jsonb, ?::jsonb)`, testOrgID, models.HashAPIKey("hsc_disk"), diskConfig, diskReported)
		execSQL(t, `INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration)
			VALUES (?, 'touched', ?, 'tests@hoop.dev', ?::jsonb)`, testOrgID, models.HashAPIKey("hsc_touched"), diskConfig)
		before = relfilenode()
	})

	migrateTo(t, inst, func(m *migrate.Migrate) error { return m.Migrate(sidecarListColumnsVersion) })

	withDB(t, inst, func() {
		require.Equal(t, before, relfilenode(), "the migration rewrote private.sidecars")

		column := func(expr, name string) string {
			t.Helper()
			return queryString(t, `SELECT COALESCE(`+expr+`, '') FROM private.sidecars WHERE name = ?`, name)
		}
		// The hash the reads computed before the migration.
		wantHash := map[string]string{
			"plane": column("md5(configuration::text)", "plane"),
			"disk":  column("md5(configuration::text)", "disk"),
		}
		assertReads := func(step string) {
			t.Helper()
			for name, hash := range wantHash {
				byKey, err := models.GetSidecarByKeyHash(models.DB, models.HashAPIKey("hsc_"+name))
				require.NoError(t, err, step)
				assert.Equal(t, hash, byKey.ConfigurationHash, "%s: %s by key", step, name)
				byName, err := models.GetSidecarByNameOrID(models.DB, testOrgID, name)
				require.NoError(t, err, step)
				assert.Equal(t, hash, byName.ConfigurationHash, "%s: %s by name", step, name)
			}
			listed, err := models.ListSidecars(models.DB, testOrgID)
			require.NoError(t, err, step)
			for _, sc := range listed {
				if hash, ok := wantHash[sc.Name]; ok {
					assert.Equal(t, hash, sc.ConfigurationHash, "%s: %s listed", step, sc.Name)
				}
			}
			rows, err := models.ListSidecarRows(models.DB, testOrgID)
			require.NoError(t, err, step)
			byName := map[string]models.SidecarListRow{}
			for _, r := range rows {
				byName[r.Name] = r
			}
			assert.JSONEq(t, `{"listeners":[{"name":"appdb","protocol":"postgres"}]}`, byName["plane"].ConfigurationSummary, step)
			assert.Nil(t, byName["plane"].ReportedSummary, step)
			assert.JSONEq(t, diskConfig, byName["disk"].ConfigurationSummary, step)
			if assert.NotNil(t, byName["disk"].ReportedSummary, step) {
				assert.JSONEq(t, `{"listeners":[{"name":"files","protocol":"mysql"}]}`, *byName["disk"].ReportedSummary, step)
			}
			fromFile := byName["disk"].Configuration.LoadFromDisk
			assert.True(t, fromFile != nil && *fromFile, step)
		}
		unfilled := func() string {
			t.Helper()
			return queryString(t, `SELECT COALESCE(string_agg(name, ',' ORDER BY name), '')
				FROM private.sidecars WHERE configuration_hash IS NULL`)
		}

		require.Equal(t, "disk,plane,touched", unfilled(), "rows written before the migration")
		assertReads("before the backfill")

		// A write of either document fills every column of its row.
		touchedID := column("id::text", "touched")
		require.NoError(t, models.RecordSidecarReportedConfiguration(models.DB, touchedID, []byte(newReported)))
		require.Equal(t, "disk,plane", unfilled())
		assert.Equal(t, column("md5(configuration::text)", "touched"), column("configuration_hash", "touched"))
		assert.JSONEq(t, diskConfig, column("configuration_summary::text", "touched"))
		assert.JSONEq(t, `{"listeners":[{"name":"other","protocol":"mysql"}]}`, column("reported_configuration_summary::text", "touched"))

		filled, err := models.BackfillSidecarListColumns(models.DB)
		require.NoError(t, err)
		assert.EqualValues(t, 2, filled)
		require.Empty(t, unfilled())
		assertReads("after the backfill")

		filled, err = models.BackfillSidecarListColumns(models.DB)
		require.NoError(t, err)
		assert.Zero(t, filled, "a second run finds nothing to fill")
	})
}
