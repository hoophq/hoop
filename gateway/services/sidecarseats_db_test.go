package services

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	commonlicense "github.com/hoophq/hoop/common/license"
	"github.com/hoophq/hoop/gateway/models"
	modelsbootstrap "github.com/hoophq/hoop/gateway/models/bootstrap"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMain(m *testing.M) { os.Exit(pglitetest.Main(m)) }

// seatsPGEnv names a Postgres database for the tests that need concurrent
// sessions, which the embedded database cannot serve. They skip without it:
//
//	HOOP_SIDECAR_SEATS_PG=postgres://postgres@127.0.0.1:5432/hoop_seats?sslmode=disable \
//	  go test ./gateway/services/ -run SidecarCreation -count=1 -v
const seatsPGEnv = "HOOP_SIDECAR_SEATS_PG"

// startSeatsDB connects models.DB to the database of seatsPGEnv, or to an
// embedded one, and adds an organization without a license: the free tier.
func startSeatsDB(t *testing.T) (orgID string, concurrent bool) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping database test in -short mode")
	}
	if dsn := os.Getenv(seatsPGEnv); dsn != "" {
		require.NoError(t, modelsbootstrap.MigrateDB(dsn, ""))
		require.NoError(t, models.InitDatabaseConnection(dsn, 50))
		concurrent = true
	} else {
		inst := pglitetest.StartMigrated(t)
		require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	}
	orgID = uuid.NewString()
	require.NoError(t, models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, ?)`,
		orgID, "seats-"+orgID).Error)
	return orgID, concurrent
}

// makeEnterprise gives orgID a license OrgHasEnterpriseSidecars accepts. The
// signing key is not in the repository, so the verdict for the document is
// stored in the cache the check reads first.
func makeEnterprise(t *testing.T, orgID string) {
	t.Helper()
	doc := fmt.Sprintf(`{"payload":{"type":"enterprise","description":%q}}`, orgID)
	key := sha256.Sum256([]byte(doc))
	now := time.Now().Unix()
	seatLicenses.Store(key, seatLicense{verified: true, license: &commonlicense.License{
		Payload: commonlicense.Payload{Type: commonlicense.EnterpriseType, IssuedAt: now - 3600, ExpireAt: now + 3600},
	}})
	t.Cleanup(func() { seatLicenses.Delete(key) })
	require.NoError(t, models.DB.Exec(`UPDATE private.orgs SET license_data = ?::json WHERE id = ?`, doc, orgID).Error)
	stored, err := models.GetOrgLicenseData(models.DB, orgID)
	require.NoError(t, err)
	require.True(t, OrgHasEnterpriseSidecars(stored), "the stored license does not read as Enterprise")
}

// seatsSidecar is a token sidecar of orgID with one postgres listener per name.
func seatsSidecar(t *testing.T, orgID, name string, listeners ...string) *models.Sidecar {
	t.Helper()
	var lanes []map[string]string
	for i, l := range listeners {
		lanes = append(lanes, map[string]string{"name": l, "protocol": "postgres",
			"listen": fmt.Sprintf(":%d", 15432+i), "upstream": "db:5432"})
	}
	raw, err := json.Marshal(map[string]any{"listeners": lanes})
	require.NoError(t, err)
	cfg, err := ParseSidecarConfiguration(raw)
	require.NoError(t, err)
	return &models.Sidecar{OrgID: orgID, Name: name, KeyHash: models.HashAPIKey(uuid.NewString()),
		Configuration: models.SidecarConfiguration(cfg), CreatedBy: "seats-test"}
}

func createWithinSeats(sc *models.Sidecar) error {
	return models.DB.Transaction(func(tx *gorm.DB) error { return CreateSidecarWithinSeats(tx, sc) })
}

// advisoryLocksHeld counts the advisory locks the session of tx holds. The
// embedded database runs one session, whose locks carry no pid and whose
// pg_backend_pid() is 0.
func advisoryLocksHeld(t *testing.T, tx *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, tx.Raw(`SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND coalesce(pid, 0) = pg_backend_pid()`).Scan(&n).Error)
	return n
}

// mirrorsOf maps the mirror connections of the org to their listener, by
// sidecar ID.
func mirrorsOf(t *testing.T, orgID string) map[string]map[string]string {
	t.Helper()
	var rows []struct {
		SidecarID string `gorm:"column:sidecar_id"`
		Name      string `gorm:"column:name"`
		Listener  string `gorm:"column:sidecar_listener"`
	}
	require.NoError(t, models.DB.Raw(`SELECT sidecar_id, name, sidecar_listener FROM private.connections
		WHERE org_id = ? AND managed_by = 'sidecar'`, orgID).Scan(&rows).Error)
	out := map[string]map[string]string{}
	for _, r := range rows {
		if out[r.SidecarID] == nil {
			out[r.SidecarID] = map[string]string{}
		}
		out[r.SidecarID][r.Name] = r.Listener
	}
	return out
}

func TestEnterpriseSidecarCreationTakesNoOrgLock(t *testing.T) {
	orgID, _ := startSeatsDB(t)
	makeEnterprise(t, orgID)

	first := seatsSidecar(t, orgID, "edge-1", "appdb", "reports")
	require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, CreateSidecarWithinSeats(tx, first))
		assert.Zero(t, advisoryLocksHeld(t, tx), "an Enterprise creation took an advisory lock")
		return nil
	}))
	second := seatsSidecar(t, orgID, "edge-2", "appdb")
	require.NoError(t, createWithinSeats(second), "an Enterprise organization has no seat limit")

	assert.Equal(t, map[string]map[string]string{
		first.ID:  {"edge-1-appdb": "appdb", "edge-1-reports": "reports"},
		second.ID: {"edge-2-appdb": "appdb"},
	}, mirrorsOf(t, orgID))
}

func TestFreeSidecarCreationCountsItsSeatUnderTheOrgLock(t *testing.T) {
	orgID, _ := startSeatsDB(t)

	first := seatsSidecar(t, orgID, "edge-1", "appdb")
	require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, CreateSidecarWithinSeats(tx, first))
		assert.Equal(t, int64(1), advisoryLocksHeld(t, tx), "a free creation counted its seat without the lock")
		return nil
	}))

	second := seatsSidecar(t, orgID, "edge-2", "appdb")
	require.ErrorIs(t, createWithinSeats(second), ErrSidecarSeatLimit)

	n, err := models.CountSidecars(models.DB, orgID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	assert.Equal(t, map[string]map[string]string{first.ID: {"edge-1-appdb": "appdb"}}, mirrorsOf(t, orgID),
		"the refused sidecar left mirrors behind")
}

// A mirror that cannot be written takes the sidecar with it.
func TestASidecarWhoseMirrorFailsIsNotCreated(t *testing.T) {
	orgID, _ := startSeatsDB(t)
	makeEnterprise(t, orgID)

	sc := seatsSidecar(t, orgID, "edge-1", "appdb")
	// Writes refuse a repeated listener name before they get here; the
	// mirror projection refuses it again.
	sc.Configuration.Listeners = append(sc.Configuration.Listeners, sc.Configuration.Listeners[0])
	var invalid ErrSidecarListenerInvalid
	require.ErrorAs(t, createWithinSeats(sc), &invalid)

	n, err := models.CountSidecars(models.DB, orgID)
	require.NoError(t, err)
	assert.Zero(t, n, "the sidecar was stored without its mirrors")
	assert.Empty(t, mirrorsOf(t, orgID))
}

// holdOrgSidecarsLock takes the lock LockOrgSidecars takes, in a session of
// its own, until the returned func runs.
func holdOrgSidecarsLock(t *testing.T, orgID string) (release func()) {
	t.Helper()
	sqlDB, err := models.DB.DB()
	require.NoError(t, err)
	conn, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	_, err = conn.ExecContext(context.Background(),
		`SELECT pg_advisory_lock(hashtext('private.sidecars:' || $1))`, orgID)
	require.NoError(t, err)
	var once sync.Once
	release = func() {
		once.Do(func() {
			_, err := conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock_all()`)
			assert.NoError(t, err)
			assert.NoError(t, conn.Close())
		})
	}
	t.Cleanup(release)
	return release
}

// Creations of an Enterprise organization run while another session holds
// the organization's sidecar lock: none of them waits on it.
func TestEnterpriseSidecarCreationsDoNotWaitOnTheOrgLock(t *testing.T) {
	orgID, concurrent := startSeatsDB(t)
	if !concurrent {
		t.Skipf("needs concurrent sessions: set %s", seatsPGEnv)
	}
	makeEnterprise(t, orgID)
	holdOrgSidecarsLock(t, orgID)

	const creations = 20
	errs := make(chan error, creations)
	for i := range creations {
		sc := seatsSidecar(t, orgID, fmt.Sprintf("edge-%02d", i), "appdb")
		go func() { errs <- createWithinSeats(sc) }()
	}
	for range creations {
		select {
		case err := <-errs:
			require.NoError(t, err)
		case <-time.After(30 * time.Second):
			t.Fatal("an Enterprise creation waits on the organization's sidecar lock")
		}
	}
	n, err := models.CountSidecars(models.DB, orgID)
	require.NoError(t, err)
	assert.Equal(t, int64(creations), n)
	assert.Len(t, mirrorsOf(t, orgID), creations)
}

// The control for the test above: the same held lock stops a free creation
// until it is released.
func TestFreeSidecarCreationWaitsOnTheOrgLock(t *testing.T) {
	orgID, concurrent := startSeatsDB(t)
	if !concurrent {
		t.Skipf("needs concurrent sessions: set %s", seatsPGEnv)
	}
	release := holdOrgSidecarsLock(t, orgID)

	sc := seatsSidecar(t, orgID, "edge-1", "appdb")
	done := make(chan error, 1)
	go func() { done <- createWithinSeats(sc) }()
	select {
	case err := <-done:
		t.Fatalf("a free creation counted its seat without the lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the free creation did not finish after the lock was released")
	}
}
