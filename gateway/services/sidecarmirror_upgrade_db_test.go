package services

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	migrationfiles "github.com/hoophq/hoop/gateway/migrations"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	// mirrorColumnsVersion adds the mirror columns; the rows a gateway
	// before mirrors left are seeded on it.
	mirrorColumnsVersion = 128
	// reconcileRequestsVersion adds the reconcile requests and the first one.
	reconcileRequestsVersion = 161
)

// migrateEmbedded steps the embedded migrations and releases the session: the
// embedded backend serves one at a time.
func migrateEmbedded(t *testing.T, inst *pglite.Instance, step func(m *migrate.Migrate) error) {
	t.Helper()
	src, err := iofs.New(migrationfiles.FS, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", src, inst.MigrateDSN())
	require.NoError(t, err)
	require.NoError(t, step(m))
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

// withEmbeddedDB points models.DB at inst for fn, then releases the session
// so a migration can take it.
func withEmbeddedDB(t *testing.T, inst *pglite.Instance, fn func()) {
	t.Helper()
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	sqlDB, err := models.DB.DB()
	require.NoError(t, err)
	fn()
	// The embedded backend keeps its session, and the statements this pool
	// prepared in it; the next pool cannot prepare them again.
	require.NoError(t, models.DB.Exec(`DEALLOCATE ALL`).Error)
	require.NoError(t, sqlDB.Close())
}

// upgradeMirrors is every mirror of orgID, as "<sidecar>/<listener>" to
// "<name> <type>/<subtype> res=<type>/<subtype>".
func upgradeMirrors(t *testing.T, orgID string) map[string]string {
	t.Helper()
	var rows []struct{ Key, Val string }
	require.NoError(t, models.DB.Raw(`
		SELECT s.name || '/' || c.sidecar_listener AS key,
		       c.name || ' ' || c.type || '/' || c.subtype || ' res=' || r.type || '/' || r.subtype AS val
		FROM private.connections c
		JOIN private.sidecars s ON s.id = c.sidecar_id
		JOIN private.resources r ON r.org_id = c.org_id AND r.name = c.resource_name
		WHERE c.org_id = ? AND c.managed_by = 'sidecar'`, orgID).Scan(&rows).Error)
	got := make(map[string]string, len(rows))
	for _, r := range rows {
		got[r.Key] = r.Val
	}
	return got
}

// upgradeRowVersions is the xmin of every mirror of orgID and of its resource:
// an UPDATE changes it even when no value changes.
func upgradeRowVersions(t *testing.T, orgID string) []string {
	t.Helper()
	var versions []string
	require.NoError(t, models.DB.Raw(`SELECT c.name || '=' || c.xmin::text || '/' || r.xmin::text
		FROM private.connections c JOIN private.resources r ON r.org_id = c.org_id AND r.name = c.name
		WHERE c.org_id = ? AND c.managed_by = 'sidecar' ORDER BY c.name`, orgID).Scan(&versions).Error)
	return versions
}

func reconcileRequests(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, models.DB.Raw(`SELECT count(*) FROM private.sidecar_mirror_reconcile_requests`).Scan(&n).Error)
	return n
}

// sqlRecorder keeps every statement a session runs.
type sqlRecorder struct {
	mu    sync.Mutex
	stmts []string
}

func (r *sqlRecorder) LogMode(logger.LogLevel) logger.Interface { return r }
func (r *sqlRecorder) Info(context.Context, string, ...any)     {}
func (r *sqlRecorder) Warn(context.Context, string, ...any)     {}
func (r *sqlRecorder) Error(context.Context, string, ...any)    {}
func (r *sqlRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	stmt, _ := fc()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stmts = append(r.stmts, stmt)
}

// An upgrade from a gateway before mirrors: 000129 leaves some listeners out,
// and the run 000161 asks for mirrors them as the reconcile does. After it, a
// startup reads no sidecar until a request is added again.
func TestAnUpgradeFromBeforeMirrorsMirrorsTheListenersTheBackfillLeftOut(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	ctx := context.Background()
	inst, err := pglite.Start(ctx, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = inst.Close(ctx) })

	migrateEmbedded(t, inst, func(m *migrate.Migrate) error { return m.Migrate(mirrorColumnsVersion) })

	orgID, plainOrgID := uuid.NewString(), uuid.NewString()
	ids := map[string]string{}
	longListener := strings.Repeat("l", 300)
	withEmbeddedDB(t, inst, func() {
		exec := func(q string, args ...any) { require.NoError(t, models.DB.Exec(q, args...).Error) }
		exec(`INSERT INTO private.orgs (id, name) VALUES (?, 'upgrade-test')`, orgID)
		exec(`INSERT INTO private.org_feature_flags (org_id, name, enabled) VALUES (?, 'beta.sidecar_listeners', true)`, orgID)
		sidecarIn := func(org, name, cfg string) {
			var id string
			require.NoError(t, models.DB.Raw(`INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration, created_at)
				VALUES (?, ?, ?, 'tests@hoop.dev', ?::jsonb, clock_timestamp()) RETURNING id`,
				org, name, "h-"+name, cfg).Scan(&id).Error)
			ids[name] = id
		}
		sidecar := func(name, cfg string) { sidecarIn(orgID, name, cfg) }
		sidecar("pay", `{"listeners":[{"name":"appdb","protocol":"postgres"}]}`)
		// Composes the name of an admin's connection.
		sidecar("conf", `{"listeners":[{"name":"appdb","protocol":"postgres"}]}`)
		exec(`INSERT INTO private.resources (org_id, name, type, subtype) VALUES (?, 'conf-appdb', 'database', 'postgres')`, orgID)
		exec(`INSERT INTO private.connections (org_id, name, type, subtype, resource_name) VALUES (?, 'conf-appdb', 'database', 'postgres', 'conf-appdb')`, orgID)
		// The name rule refuses it.
		sidecar("weird", `{"listeners":[{"name":"app db","protocol":"postgres"}]}`)
		// "long-" plus 124 is 129, one over resources.name.
		sidecar("long", `{"listeners":[{"name":"`+strings.Repeat("a", 124)+`","protocol":"postgres"}]}`)
		// Over 255 characters, as 1.214.0 stored it (hoop#1941).
		sidecar("huge", `{"listeners":[{"name":"`+longListener+`","protocol":"postgres"}]}`)
		// A protocol 000129 does not map.
		sidecar("ora", `{"listeners":[{"name":"x","protocol":"oracle"}]}`)
		// The name of an agent's resource.
		agentID := uuid.NewString()
		exec(`INSERT INTO private.agents (id, org_id, name, mode, key_hash, status) VALUES (?, ?, 'q-agent', 'standard', 'x', 'DISCONNECTED')`, agentID, orgID)
		sidecar("agentres", `{"listeners":[{"name":"q","protocol":"postgres"}]}`)
		exec(`INSERT INTO private.resources (org_id, name, type, subtype, agent_id) VALUES (?, 'agentres-q', 'custom', 'redis', ?)`, orgID, agentID)
		// An org without beta.sidecar_listeners: 000129 mirrors none of it,
		// and since 1.227.0 the write path mirrors every org.
		exec(`INSERT INTO private.orgs (id, name) VALUES (?, 'upgrade-test-plain')`, plainOrgID)
		sidecarIn(plainOrgID, "plain", `{"listeners":[{"name":"appdb","protocol":"postgres"}]}`)
	})

	migrateEmbedded(t, inst, func(m *migrate.Migrate) error { return m.Up() })

	fallback := func(sidecar, listener string) string {
		return models.SidecarMirrorFallbackName(sidecar+"-"+listener, ids[sidecar], listener)
	}
	withEmbeddedDB(t, inst, func() {
		require.EqualValues(t, 1, reconcileRequests(t), "000161 asks for one run")
		assert.Equal(t, map[string]string{"pay/appdb": "pay-appdb database/postgres res=database/postgres"},
			upgradeMirrors(t, orgID), "000129 mirrors only the listener it can name")
		assert.Empty(t, upgradeMirrors(t, plainOrgID), "000129 mirrors only orgs with the flag")

		ReconcileRequestedSidecarListenerConnections(models.DB)
		pg := " database/postgres res=database/postgres"
		assert.Equal(t, map[string]string{
			"pay/appdb":                        "pay-appdb" + pg,
			"conf/appdb":                       fallback("conf", "appdb") + pg,
			"weird/app db":                     fallback("weird", "app db") + pg,
			"long/" + strings.Repeat("a", 124): fallback("long", strings.Repeat("a", 124)) + pg,
			"huge/" + longListener:             fallback("huge", longListener) + pg,
			"ora/x":                            "ora-x database/oracledb res=database/oracledb",
			"agentres/q":                       fallback("agentres", "q") + pg,
		}, upgradeMirrors(t, orgID))
		assert.Equal(t, map[string]string{"plain/appdb": "plain-appdb" + pg}, upgradeMirrors(t, plainOrgID))
		assert.Zero(t, reconcileRequests(t), "the run deletes the request it ran for")

		// The full reconcile finds nothing to write: the run left the
		// mirrors it would.
		before := upgradeRowVersions(t, orgID)
		require.NoError(t, ReconcileAllSidecarListenerConnections(models.DB))
		assert.Equal(t, before, upgradeRowVersions(t, orgID))

		// With no request, a startup reads the request table only: no
		// sidecar, and it does not repair what fell behind.
		require.NoError(t, models.DB.Exec(`DELETE FROM private.connections WHERE org_id = ? AND name = 'pay-appdb'`, orgID).Error)
		rec := &sqlRecorder{}
		ReconcileRequestedSidecarListenerConnections(models.DB.Session(&gorm.Session{Logger: rec}))
		require.Len(t, rec.stmts, 1, "a startup with no request runs one statement")
		assert.Contains(t, rec.stmts[0], "sidecar_mirror_reconcile_requests")
		assert.NotContains(t, upgradeMirrors(t, orgID), "pay/appdb")

		// An operator's request runs it once.
		require.NoError(t, models.DB.Exec(`INSERT INTO private.sidecar_mirror_reconcile_requests (reason) VALUES ('manual')`).Error)
		ReconcileRequestedSidecarListenerConnections(models.DB)
		assert.Equal(t, "pay-appdb"+pg, upgradeMirrors(t, orgID)["pay/appdb"])
		assert.Zero(t, reconcileRequests(t))
	})

	// Down drops the requests; up asks for a run again. The version before
	// 000161 comes from the files: the sequence has gaps.
	src, err := iofs.New(migrationfiles.FS, ".")
	require.NoError(t, err)
	before, err := src.Prev(reconcileRequestsVersion)
	require.NoError(t, err)
	migrateEmbedded(t, inst, func(m *migrate.Migrate) error { return m.Migrate(before) })
	withEmbeddedDB(t, inst, func() {
		var exists bool
		require.NoError(t, models.DB.Raw(`SELECT to_regclass('private.sidecar_mirror_reconcile_requests') IS NOT NULL`).Scan(&exists).Error)
		assert.False(t, exists, "down must drop the requests")
	})
	migrateEmbedded(t, inst, func(m *migrate.Migrate) error { return m.Migrate(reconcileRequestsVersion) })
	withEmbeddedDB(t, inst, func() {
		assert.EqualValues(t, 1, reconcileRequests(t))
	})
}
