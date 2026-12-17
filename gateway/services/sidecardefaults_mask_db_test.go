package services

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// ENG-1398: a sidecar write takes the mask lock only to bind or unbind a
// mask default, shared unless it creates the default's rule.

// advisoryLockModes lists the modes of the advisory locks the session of tx
// holds.
func advisoryLockModes(t *testing.T, tx *gorm.DB) []string {
	t.Helper()
	var modes []string
	require.NoError(t, tx.Raw(`SELECT mode FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND coalesce(pid, 0) = pg_backend_pid()
		ORDER BY mode`).Scan(&modes).Error)
	return modes
}

// maskLock is what the mask lock holds in one mode: one lock per default.
func maskLock(mode string) []string {
	out := make([]string, len(masking.Defaults()))
	for i := range out {
		out[i] = mode
	}
	return out
}

// createGuardrailDefaults creates every default guardrail rule, so a write
// takes no guardrail lock and the advisory locks it holds are the mask lock.
func createGuardrailDefaults(t *testing.T, orgID string) {
	t.Helper()
	require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
		for _, tpl := range guardrails.Defaults() {
			if err := createDefaultRuleTx(tx, orgID, tpl); err != nil {
				return err
			}
		}
		return nil
	}))
}

// maskDefaultTargets lists the listeners the postgres mask default is bound
// to, as sidecar ID/listener.
func maskDefaultTargets(t *testing.T, orgID string) []string {
	t.Helper()
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	targets, err := models.ListDataMaskingRuleTargets(models.DB, uuid.MustParse(orgID), tpl.ID)
	require.NoError(t, err)
	var out []string
	for _, tg := range targets {
		out = append(out, tg.SidecarID+"/"+tg.ListenerName)
	}
	return out
}

// postWithDefaultsTx runs in tx what POST /sidecars runs on the rows.
func postWithDefaultsTx(t *testing.T, tx *gorm.DB, sc *models.Sidecar) error {
	t.Helper()
	licenseData, err := models.GetOrgLicenseData(tx, sc.OrgID)
	require.NoError(t, err)
	if err := CreateSidecarWithinSeats(tx, sc); err != nil {
		return err
	}
	return BindDefaultsTx(tx, sc, nil, licenseData)
}

// putWithDefaultsTx runs in tx what PUT /sidecars/:nameOrID runs on the rows:
// the locked read, the replace, the defaults, then the mirrors.
func putWithDefaultsTx(t *testing.T, tx *gorm.DB, orgID, id string, raw json.RawMessage) error {
	t.Helper()
	licenseData, err := models.GetOrgLicenseData(tx, orgID)
	require.NoError(t, err)
	current, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, id)
	if err != nil {
		return err
	}
	cfg, err := ParseSidecarConfiguration(raw)
	require.NoError(t, err)
	sc, err := models.UpdateSidecarConfiguration(tx, orgID, id, models.SidecarConfiguration(cfg))
	if err != nil {
		return err
	}
	if err := BindDefaultsTx(tx, sc, &current.Configuration, licenseData); err != nil {
		return err
	}
	return SyncSidecarListenerConnectionsTx(tx, sc)
}

// A creation that binds the mask default takes the mask lock once: exclusive
// to create the org's rule, shared after.
func TestPostSidecarTakesTheMaskLockOnceToBindItsDefault(t *testing.T) {
	orgID := startSeatsDB(t)
	makeEnterprise(t, orgID)
	createGuardrailDefaults(t, orgID)

	post := func(sc *models.Sidecar, want []string) {
		t.Helper()
		require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
			require.NoError(t, postWithDefaultsTx(t, tx, sc))
			assert.Equal(t, want, advisoryLockModes(t, tx))
			return nil
		}))
	}
	first := seatsSidecar(t, orgID, "edge-1", "appdb")
	post(first, maskLock("ExclusiveLock"))
	second := seatsSidecar(t, orgID, "edge-2", "appdb")
	post(second, maskLock("ShareLock"))

	assert.ElementsMatch(t, []string{first.ID + "/appdb", second.ID + "/appdb"}, maskDefaultTargets(t, orgID),
		"each new listener gets the mask default")
}

// An update takes the mask lock, shared, only to bind or unbind a mask
// default, or after it changed the sidecar's mask state. One that does none
// of these takes no advisory lock. The rule caps read the test license as
// the free tier, one mask rule per sidecar.
func TestUpdateSidecarLocksTheMaskOnlyToBindOrUnbindADefault(t *testing.T) {
	orgID := startSeatsDB(t)
	makeEnterprise(t, orgID)
	createGuardrailDefaults(t, orgID)
	sc := seatsSidecar(t, orgID, "edge-1", "appdb")
	require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error { return postWithDefaultsTx(t, tx, sc) }))

	put := func(want []string, doc string) {
		t.Helper()
		require.NoError(t, models.DB.Transaction(func(tx *gorm.DB) error {
			require.NoError(t, putWithDefaultsTx(t, tx, orgID, sc.ID, json.RawMessage(doc)))
			if want == nil {
				assert.Empty(t, advisoryLockModes(t, tx), "a write that binds no default took an advisory lock")
			} else {
				assert.Equal(t, want, advisoryLockModes(t, tx))
			}
			return nil
		}))
	}
	appdb := `{"name":"appdb","protocol":"postgres","listen":":15432","upstream":"db2:5432"}`
	reports := `{"name":"reports","protocol":"postgres","listen":":15433","upstream":"db:5432"}`
	grpc := `{"name":"api","protocol":"grpc","listen":":18443","upstream":"api:50051"}`

	// A new upstream and a listener with no mask default.
	put(nil, `{"listeners":[`+appdb+`,`+grpc+`]}`)
	assert.Equal(t, []string{sc.ID + "/appdb"}, maskDefaultTargets(t, orgID))

	// A new postgres listener takes the default the removed appdb frees.
	put(maskLock("ShareLock"), `{"listeners":[`+grpc+`,`+reports+`]}`)
	assert.Equal(t, []string{sc.ID + "/reports"}, maskDefaultTargets(t, orgID))

	// A mask block on a kept listener changes what a mask rule write checks.
	put(maskLock("ShareLock"), `{"listeners":[{"name":"api","protocol":"grpc","listen":":18443",
		"upstream":"api:50051","mask":{"enabled":false}},`+reports+`]}`)
	assert.Equal(t, []string{sc.ID + "/reports"}, maskDefaultTargets(t, orgID))
}
