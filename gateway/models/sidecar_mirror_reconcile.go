package models

import (
	"fmt"

	"gorm.io/gorm"
)

// SidecarMirrorReconcileRequests are the IDs of the requests to run the
// sidecar mirror reconcile that wait, or none.
func SidecarMirrorReconcileRequests(db *gorm.DB) ([]int64, error) {
	var ids []int64
	err := db.Raw(`SELECT id FROM private.sidecar_mirror_reconcile_requests`).Scan(&ids).Error
	if err != nil {
		return nil, fmt.Errorf("failed reading the reconcile requests, reason=%v", err)
	}
	return ids, nil
}

// DeleteSidecarMirrorReconcileRequests deletes the requests ids, the ones a
// run that started after them served. It deletes by ID, not below the
// highest: a sequence gives IDs in the order taken, not in the order
// committed, so a request that commits during the run may have a lower ID. It
// stays for the next run.
func DeleteSidecarMirrorReconcileRequests(db *gorm.DB, ids []int64) error {
	err := db.Exec(`DELETE FROM private.sidecar_mirror_reconcile_requests WHERE id IN ?`, ids).Error
	if err != nil {
		return fmt.Errorf("failed deleting the reconcile requests, reason=%v", err)
	}
	return nil
}
