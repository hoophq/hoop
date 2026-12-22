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
