package services

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"github.com/hoophq/hoop/gateway/models"
	"gorm.io/gorm"
)

// FreeTierSidecarSeats is how many sidecars an organization without an
// Enterprise license may hold. Its rules are capped separately, per process,
// by the sidecar's own free tier (sidecar/daemon/limits.go).
const FreeTierSidecarSeats = 1

// ErrSidecarSeatLimit is a free organization creating a sidecar past its seats,
// or a sidecar past them handshaking.
var ErrSidecarSeatLimit = errors.New("the free plan allows 1 sidecar per organization; " +
	"remove the existing one, or add an enterprise license in Settings -> License " +
	"(contact our support at https://help.hoop.dev)")

// OrgHasEnterpriseSidecars is the same predicate apiroutes.EnterpriseLicenseOnly
// and /serverinfo use, so the seat cap, the API gate and the UI agree on who is
// free.
func OrgHasEnterpriseSidecars(licenseData json.RawMessage) bool {
	if len(bytes.TrimSpace(licenseData)) == 0 {
		return false
	}
	return isEnterpriseLicense(licenseData)
}

// CreateSidecarWithinSeats creates a token sidecar and its listener mirrors
// inside tx, and refuses it when a free organization would hold more than its
// seats. The seats are counted LAST, after the mirrors validate the document,
// so a bad document reads as the bad document and not as a full plan.
//
// The mirrors are written in tx with the sidecar: a mirror that fails rolls
// the sidecar back, so no sidecar exists without its mirrors. That write needs
// no organization lock: a mirror name another writer takes moves to the next
// candidate (insertSidecarConnection).
//
// Only a free organization takes the organization's sidecar lock, and only
// for its seat count: an Enterprise organization has no seat to count, so its
// creations do not wait on each other (ENG-1398).
func CreateSidecarWithinSeats(tx *gorm.DB, sidecar *models.Sidecar) error {
	if err := models.CreateSidecar(tx, sidecar); err != nil {
		return err
	}
	if err := SyncSidecarListenerConnectionsTx(tx, sidecar); err != nil {
		return err
	}
	licenseData, err := models.GetOrgLicenseData(tx, sidecar.OrgID)
	if err != nil {
		return err
	}
	if OrgHasEnterpriseSidecars(licenseData) {
		return nil
	}
	return checkNewSidecarSeat(tx, sidecar.OrgID)
}

// checkNewSidecarSeat refuses the sidecar tx just inserted when the free
// organization then holds more than its seats.
//
// The lock is taken after the insert and held to the end of tx, so the
// creations that count serialize: each one counts after every earlier one
// committed or rolled back, and its own row is in the count. Two concurrent
// creations therefore cannot both fit. The count must read what committed
// before it, so LockOrgSidecars refuses a tx that is not READ COMMITTED.
// For the same reason the license is read again under the lock: a license
// that became Enterprise while the creation waited has no seat to count.
func checkNewSidecarSeat(tx *gorm.DB, orgID string) error {
	if err := models.LockOrgSidecars(tx, orgID); err != nil {
		return err
	}
	licenseData, err := models.GetOrgLicenseData(tx, orgID)
	if err != nil {
		return err
	}
	if OrgHasEnterpriseSidecars(licenseData) {
		return nil
	}
	n, err := models.CountSidecars(tx, orgID)
	if err != nil {
		return err
	}
	if n > FreeTierSidecarSeats {
		return ErrSidecarSeatLimit
	}
	return nil
}

// CheckSidecarSeat refuses a sidecar of a free organization that is not one of
// its oldest FreeTierSidecarSeats. An organization only gets there by losing
// an Enterprise license with more sidecars than that; the oldest keep serving
// and the rest stop at their next handshake, rather than every one of them
// running free.
func CheckSidecarSeat(db *gorm.DB, orgID, sidecarID string, licenseData json.RawMessage) error {
	if OrgHasEnterpriseSidecars(licenseData) {
		return nil
	}
	ids, err := models.OldestSidecarIDs(db, orgID, FreeTierSidecarSeats)
	if err != nil {
		return err
	}
	if !slices.Contains(ids, sidecarID) {
		return ErrSidecarSeatLimit
	}
	return nil
}
