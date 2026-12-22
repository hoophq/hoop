package models_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/hoophq/hoop/common/proto"
	migrationfiles "github.com/hoophq/hoop/gateway/migrations"
	"github.com/hoophq/hoop/gateway/models"
	modelsbootstrap "github.com/hoophq/hoop/gateway/models/bootstrap"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sessionsSidecarIndex              = "index_sessions_sidecar"
	sessionsDeniedIndex               = "index_sessions_denied"
	sessionsSidecarDeniedIndexVersion = 159
	planSidecarID                     = "00000000-0000-0000-0000-00000000f007"
)

// filterPlans returns the generic plans of the page query and the capped
// count, as the gateway runs them: prepared, so a bound value cannot prove a
// partial index predicate.
func filterPlans(t *testing.T, name string, opt models.SessionOption) (page, count string) {
	t.Helper()
	from, where := models.SessionListFilterSQL(true, opt)
	where = strings.NewReplacer("@org_id", "$1", "@sidecar_id", "$2", "@listener", "$3").Replace(where)
	params := `(uuid, text, text, int)`
	execSQL(t, `PREPARE `+name+`_page`+params+` AS SELECT s.id`+from+` WHERE`+where+
		` ORDER BY s.created_at DESC, s.id DESC LIMIT $4`)
	execSQL(t, `PREPARE `+name+`_count`+params+` AS SELECT COUNT(*) FROM (SELECT 1`+from+` WHERE`+where+` LIMIT $4) capped`)
	execSQL(t, `SET plan_cache_mode = force_generic_plan`)
	defer execSQL(t, `RESET plan_cache_mode`)
	explain := func(stmt string, limit int) string {
		defer execSQL(t, `DEALLOCATE `+stmt)
		rows, err := models.DB.Raw(fmt.Sprintf(`EXPLAIN EXECUTE %s('%s', '%s', '%s', %d)`,
			stmt, testOrgID, opt.SidecarID, opt.Listener, limit)).Rows()
		require.NoError(t, err)
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			lines = append(lines, line)
		}
		require.NoError(t, rows.Err())
		return strings.Join(lines, "\n")
	}
	return explain(name+"_page", 21), explain(name+"_count", models.SessionCountCapValue+1)
}

// The sidecar and denial filters read their partial index, or each page and
// each capped count walks every session the org ever had.
func TestSidecarAndDeniedFiltersUseTheirIndexes(t *testing.T) {
	startTestDB(t)
	execSQL(t, `INSERT INTO private.sessions (org_id, connection, connection_type, verb, status, created_at)
		SELECT ?, 'pg', 'database', 'connect', 'done', now() - make_interval(secs => g)
		FROM generate_series(1, 20000) g`, testOrgID)
	execSQL(t, `INSERT INTO private.sessions (org_id, connection, connection_type, verb, status, origin, metadata, created_at)
		SELECT ?, 'sc-appdb', 'database', 'connect', 'done', ?,
			jsonb_build_object('sidecar', jsonb_build_object(
				'id', CASE WHEN g % 50 = 0 THEN ? ELSE gen_random_uuid()::text END,
				'listener', CASE WHEN g % 2 = 0 THEN 'appdb' ELSE 'reports' END)),
			now() - make_interval(secs => g)
		FROM generate_series(1, 5000) g`, testOrgID, proto.SessionOriginSidecar, planSidecarID)
	execSQL(t, `UPDATE private.sessions SET guardrails_info = '[{"rule_name": "no-delete"}]'::jsonb
		WHERE id IN (SELECT id FROM private.sessions WHERE org_id = ? ORDER BY created_at DESC LIMIT 5)`, testOrgID)
	execSQL(t, `ANALYZE private.sessions`)

	cases := []struct {
		name  string
		opt   func(*models.SessionOption)
		index string
	}{
		{"sidecar", func(o *models.SessionOption) { o.SidecarID = planSidecarID }, sessionsSidecarIndex},
		{"sidecar_listener", func(o *models.SessionOption) { o.SidecarID, o.Listener = planSidecarID, "appdb" }, sessionsSidecarIndex},
		{"denied", func(o *models.SessionOption) { o.Denied = true }, sessionsDeniedIndex},
		{"denied_listener", func(o *models.SessionOption) { o.Denied, o.Listener = true, "appdb" }, sessionsDeniedIndex},
	}
	plans := func(t *testing.T, suffix string) map[string][2]string {
		out := map[string][2]string{}
		for _, tc := range cases {
			opt := models.NewSessionOption()
			tc.opt(&opt)
			page, count := filterPlans(t, tc.name+suffix, opt)
			out[tc.name] = [2]string{page, count}
		}
		return out
	}

	after := plans(t, "")
	for _, tc := range cases {
		got := after[tc.name]
		t.Logf("%s, with the index:\n%s\n%s", tc.name, got[0], got[1])
		assert.Contains(t, got[0], tc.index, "%s page", tc.name)
		assert.Contains(t, got[1], tc.index, "%s count", tc.name)
	}

	t.Run("without the indexes", func(t *testing.T) {
		execSQL(t, `DROP INDEX private.`+sessionsSidecarIndex)
		execSQL(t, `DROP INDEX private.`+sessionsDeniedIndex)
		before := plans(t, "_before")
		for _, tc := range cases {
			got := before[tc.name]
			t.Logf("%s, without the index:\n%s\n%s", tc.name, got[0], got[1])
			assert.NotContains(t, got[0], tc.index)
			assert.NotContains(t, got[1], tc.index)
		}
	})
}

// Migration 000159 rolls both ways, and a gateway built before it still starts
// on a database that has it.
func TestSessionsSidecarDeniedIndexMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	inst := pglitetest.StartMigrated(t)

	indexes := func(phase string) int {
		t.Helper()
		var n int
		withDB(t, inst, func() {
			require.NoError(t, models.DB.Raw(`SELECT count(*) FROM pg_indexes
				WHERE schemaname = 'private' AND indexname IN (?, ?) -- `+phase,
				sessionsSidecarIndex, sessionsDeniedIndex).Scan(&n).Error)
		})
		return n
	}
	require.Equal(t, 2, indexes("migrated"))

	oldSource := t.TempDir()
	entries, err := fs.ReadDir(migrationfiles.FS, ".")
	require.NoError(t, err)
	for _, e := range entries {
		version, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if !strings.HasSuffix(e.Name(), ".sql") || err != nil || version >= sessionsSidecarDeniedIndexVersion {
			continue
		}
		data, err := fs.ReadFile(migrationfiles.FS, e.Name())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(oldSource, e.Name()), data, 0o600))
	}
	require.NoError(t, modelsbootstrap.MigrateDB(inst.MigrateDSN(), oldSource),
		"a gateway without 000159 must start on a database past it")
	require.Equal(t, 2, indexes("after old gateway"))

	// To the version before 000159, not one step: later migrations exist.
	migrateTo(t, inst, func(m *migrate.Migrate) error { return m.Migrate(sessionsSidecarDeniedIndexVersion - 1) })
	require.Equal(t, 0, indexes("down"))
	withDB(t, inst, func() {
		opt := models.NewSessionOption()
		opt.SidecarID, opt.Denied = planSidecarID, true
		_, err := models.ListSessions(testOrgID, "admin", true, opt)
		require.NoError(t, err, "without the indexes the filters are slower, not wrong")
	})

	migrateTo(t, inst, func(m *migrate.Migrate) error { return m.Migrate(sessionsSidecarDeniedIndexVersion) })
	require.Equal(t, 2, indexes("up"))
}
