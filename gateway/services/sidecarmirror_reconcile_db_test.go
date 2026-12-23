package services

import (
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reconcileRequestReasons(t *testing.T) []string {
	t.Helper()
	var reasons []string
	require.NoError(t, models.DB.Raw(`SELECT reason FROM private.sidecar_mirror_reconcile_requests ORDER BY id`).Scan(&reasons).Error)
	return reasons
}

// A request ID comes from a sequence: the order taken, not the order
// committed. A request that commits during a run, below an ID the run read,
// stays for the next run.
func TestAReconcileRequestCommittedDuringARunStays(t *testing.T) {
	startSeatsDB(t)
	var late int64
	require.NoError(t, models.DB.Raw(`SELECT nextval(pg_get_serial_sequence('private.sidecar_mirror_reconcile_requests', 'id'))`).Scan(&late).Error)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.sidecar_mirror_reconcile_requests (reason) VALUES ('read')`).Error)

	read, err := models.SidecarMirrorReconcileRequests(models.DB)
	require.NoError(t, err)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.sidecar_mirror_reconcile_requests (id, reason) VALUES (?, 'late')`, late).Error)
	require.NoError(t, models.DeleteSidecarMirrorReconcileRequests(models.DB, read))

	assert.Equal(t, []string{"late"}, reconcileRequestReasons(t))
}

// A sidecar the run could not write for a reason that is not the admin's to
// fix, as a deadlock or a dropped connection, keeps the request: the next
// startup runs it again.
func TestAReconcileRunThatCouldNotWriteASidecarKeepsTheRequest(t *testing.T) {
	orgID := startSeatsDB(t)
	sc := seatsSidecar(t, orgID, "flaky", "appdb")
	require.NoError(t, models.CreateSidecar(models.DB, sc))
	require.NotEmpty(t, reconcileRequestReasons(t), "the migrations ask for a run")
	exec := func(q string, args ...any) { require.NoError(t, models.DB.Exec(q, args...).Error) }
	exec(`CREATE FUNCTION private.fail_mirror_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected write failure'; END $$`)
	exec(`CREATE TRIGGER fail_mirror_write BEFORE INSERT ON private.connections FOR EACH ROW
		WHEN (NEW.sidecar_id IS NOT NULL) EXECUTE FUNCTION private.fail_mirror_write()`)

	require.Error(t, ReconcileAllSidecarListenerConnections(models.DB))
	ReconcileRequestedSidecarListenerConnections(models.DB)
	assert.NotEmpty(t, reconcileRequestReasons(t), "a run that could not write a sidecar keeps the request")
	assert.Empty(t, upgradeMirrors(t, orgID))

	exec(`DROP TRIGGER fail_mirror_write ON private.connections`)
	ReconcileRequestedSidecarListenerConnections(models.DB)
	assert.Empty(t, reconcileRequestReasons(t))
	assert.Equal(t, map[string]string{"flaky/appdb": "flaky-appdb database/postgres res=database/postgres"}, upgradeMirrors(t, orgID))
}
