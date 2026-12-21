package services

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	commonlicense "github.com/hoophq/hoop/common/license"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMain(m *testing.M) { os.Exit(pglitetest.Main(m)) }

// startSeatsDB connects models.DB to an embedded database and adds an
// organization without a license: the free tier. The tests that need
// concurrent sessions are in gateway/integration.
func startSeatsDB(t *testing.T) (orgID string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping database test in -short mode")
	}
	inst := pglitetest.StartMigrated(t)
	// The embedded backend serves one session at a time.
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	sqlDB, err := models.DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, sqlDB.Close()) })
	orgID = uuid.NewString()
	require.NoError(t, models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, ?)`,
		orgID, "seats-"+orgID).Error)
	return orgID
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
	cfg, err := ParseSidecarConfiguration(listenersJSON(t, listeners...))
	require.NoError(t, err)
	return &models.Sidecar{OrgID: orgID, Name: name, KeyHash: models.HashAPIKey(uuid.NewString()),
		Configuration: models.SidecarConfiguration(cfg), CreatedBy: "seats-test"}
}

// listenersJSON is a configuration document with one postgres listener per
// name.
func listenersJSON(t *testing.T, listeners ...string) json.RawMessage {
	t.Helper()
	lanes := []map[string]string{}
	for i, l := range listeners {
		lanes = append(lanes, map[string]string{"name": l, "protocol": "postgres",
			"listen": fmt.Sprintf(":%d", 15432+i), "upstream": "db:5432"})
	}
	raw, err := json.Marshal(map[string]any{"listeners": lanes})
	require.NoError(t, err)
	return raw
}

func createWithinSeats(sc *models.Sidecar) error {
	return models.DB.Transaction(func(tx *gorm.DB) error { return CreateSidecarWithinSeats(tx, sc) })
}

// postSidecarTx runs in tx what POST /sidecars runs: the creation, then the
// defaults of its listeners.
func postSidecarTx(t *testing.T, tx *gorm.DB, sc *models.Sidecar) error {
	t.Helper()
	licenseData, err := models.GetOrgLicenseData(tx, sc.OrgID)
	require.NoError(t, err)
	if err := CreateSidecarWithinSeats(tx, sc); err != nil {
		return err
	}
	return BindDefaultGuardrailsTx(tx, sc, nil, licenseData)
}

// updateSidecarTx runs in tx what PUT, or PATCH when patch is set,
// /sidecars/:nameOrID runs on the rows: the locked read, the write of the
// listeners, the mirrors, then the defaults of the new ones.
func updateSidecarTx(t *testing.T, tx *gorm.DB, orgID, id string, patch bool, listeners ...string) error {
	t.Helper()
	licenseData, err := models.GetOrgLicenseData(tx, orgID)
	require.NoError(t, err)
	current, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, id)
	if err != nil {
		return err
	}
	raw := listenersJSON(t, listeners...)
	var sc *models.Sidecar
	if patch {
		merge, removeLoadFromDisk, perr := ParseSidecarConfigurationPatch(raw)
		require.NoError(t, perr)
		sc, err = models.PatchSidecarConfiguration(tx, orgID, id, merge, removeLoadFromDisk)
	} else {
		cfg, perr := ParseSidecarConfiguration(raw)
		require.NoError(t, perr)
		sc, err = models.UpdateSidecarConfiguration(tx, orgID, id, models.SidecarConfiguration(cfg))
	}
	if err != nil {
		return err
	}
	// The mirrors, then the defaults: the lock order (maskLockTx).
	if err := SyncSidecarListenerConnectionsTx(tx, sc); err != nil {
		return err
	}
	return BindDefaultGuardrailsTx(tx, sc, ListenerProtocols(current.Configuration), licenseData)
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

// defaultTargets lists the listeners the postgres default is bound to, as
// sidecar ID/listener.
func defaultTargets(t *testing.T, orgID string) []string {
	t.Helper()
	tpl, ok := guardrails.Default("postgres")
	require.True(t, ok)
	targets, err := models.ListGuardrailRuleTargets(models.DB, uuid.MustParse(orgID), tpl.ID)
	require.NoError(t, err)
	var out []string
	for _, tg := range targets {
		out = append(out, tg.SidecarID+"/"+tg.ListenerName)
	}
	return out
}

func TestEnterpriseSidecarCreationTakesNoOrgLock(t *testing.T) {
	orgID := startSeatsDB(t)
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

// What POST /sidecars runs takes the lock of a default only to create the
// default's rule. Once the org has it, an Enterprise creation takes no
// advisory lock, and a free one only the lock of its seat count.
func TestPostSidecarLocksADefaultOnlyToCreateIt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enterprise bool
		cold, warm int64
	}{
		{name: "enterprise", enterprise: true, cold: 1, warm: 0},
		{name: "free", cold: 2, warm: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orgID := startSeatsDB(t)
			if tc.enterprise {
				makeEnterprise(t, orgID)
			}
			post := func(sc *models.Sidecar, wantLocks int64) {
				t.Helper()
				require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
					require.NoError(t, postSidecarTx(t, tx, sc))
					assert.Equal(t, wantLocks, advisoryLocksHeld(t, tx))
					return nil
				}))
			}
			first := seatsSidecar(t, orgID, "edge-1", "appdb")
			post(first, tc.cold)
			if !tc.enterprise {
				// The seat is taken: delete it to measure the next creation.
				require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
					_, err := models.DeleteSidecarByNameOrID(tx, orgID, first.ID)
					return err
				}))
			}
			second := seatsSidecar(t, orgID, "edge-2", "appdb")
			post(second, tc.warm)

			want := []string{second.ID + "/appdb"}
			if tc.enterprise {
				want = append(want, first.ID+"/appdb")
			}
			assert.ElementsMatch(t, want, defaultTargets(t, orgID), "each new listener gets the default")
		})
	}
}

// What PUT and PATCH /sidecars/:nameOrID run take the lock of a default only
// to create the default's rule, as a creation does. In an org that has every
// default rule, a listener they add gets its default with no advisory lock.
// The rule caps read the test license as the free tier, one guardrail rule
// per sidecar, so one listener at a time has the default.
func TestUpdateSidecarLocksADefaultOnlyToCreateIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch bool
	}{
		{name: "put"},
		{name: "patch", patch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orgID := startSeatsDB(t)
			makeEnterprise(t, orgID)
			sc := seatsSidecar(t, orgID, "edge-1")
			require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error { return postSidecarTx(t, tx, sc) }))
			// The org has every default rule.
			require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
				for _, tpl := range guardrails.Defaults() {
					_, exists, err := defaultRulesTx(tx, orgID, tpl)
					if err != nil {
						return err
					}
					if exists {
						continue
					}
					if err := createDefaultRuleTx(tx, orgID, tpl); err != nil {
						return err
					}
				}
				return nil
			}))
			update := func(wantLocks int64, listeners ...string) {
				t.Helper()
				require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
					require.NoError(t, updateSidecarTx(t, tx, orgID, sc.ID, tc.patch, listeners...))
					assert.Equal(t, wantLocks, advisoryLocksHeld(t, tx))
					return nil
				}))
			}

			update(0, "appdb")
			assert.ElementsMatch(t, []string{sc.ID + "/appdb"}, defaultTargets(t, orgID),
				"the new listener gets the default")

			// Without the rule, the next new listener creates it under its lock.
			tpl, _ := guardrails.Default("postgres")
			require.NoError(t, models.DB.Exec(`DELETE FROM private.guardrail_rules WHERE org_id = ? AND name = ?`,
				orgID, tpl.ID).Error)
			update(1, "appdb", "reports")
			assert.ElementsMatch(t, []string{sc.ID + "/reports"}, defaultTargets(t, orgID))
		})
	}
}

func TestFreeSidecarCreationCountsItsSeatUnderTheOrgLock(t *testing.T) {
	orgID := startSeatsDB(t)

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

// Under REPEATABLE READ the count reads a snapshot from before the lock, and
// misses a creation that committed while it waited: two could both fit.
func TestFreeSidecarCreationRefusesAnotherIsolation(t *testing.T) {
	orgID := startSeatsDB(t)

	sc := seatsSidecar(t, orgID, "edge-1", "appdb")
	err := models.DB.Transaction(func(tx *gorm.DB) error {
		return CreateSidecarWithinSeats(tx, sc)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	require.ErrorIs(t, err, models.ErrSidecarSeatIsolation)

	n, err := models.CountSidecars(models.DB, orgID)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// A mirror that cannot be written takes the sidecar with it.
func TestASidecarWhoseMirrorFailsIsNotCreated(t *testing.T) {
	orgID := startSeatsDB(t)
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
