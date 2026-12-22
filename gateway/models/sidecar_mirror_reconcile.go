package models

import (
	"fmt"

	"gorm.io/gorm"
)

// LastSidecarMirrorReconcileRequest is the ID of the newest request to run the
// sidecar mirror reconcile, or 0 when no request waits.
func LastSidecarMirrorReconcileRequest(db *gorm.DB) (int64, error) {
	var last int64
	err := db.Raw(`SELECT COALESCE(MAX(id), 0) FROM private.sidecar_mirror_reconcile_requests`).Scan(&last).Error
	if err != nil {
		return 0, fmt.Errorf("failed reading the reconcile requests, reason=%v", err)
	}
	return last, nil
}

// DeleteSidecarMirrorReconcileRequests deletes the requests up to last, the
// ones a run that started after them served. A request added during the run
// stays for the next run.
func DeleteSidecarMirrorReconcileRequests(db *gorm.DB, last int64) error {
	err := db.Exec(`DELETE FROM private.sidecar_mirror_reconcile_requests WHERE id <= ?`, last).Error
	if err != nil {
		return fmt.Errorf("failed deleting the reconcile requests, reason=%v", err)
	}
	return nil
}
