//go:build integration

package services

import (
	"crypto/sha256"
	"testing"
	"time"

	commonlicense "github.com/hoophq/hoop/common/license"
)

// TrustEnterpriseLicenseForTest makes OrgHasEnterpriseSidecars read doc as an
// Enterprise license in its term until undo runs. Only builds with the
// integration tag have it, and it panics outside a test binary: the signing
// key is not in the repository. The rule caps still read doc as the free
// tier: sidecar/license makes a verified Status only from a signed document.
func TrustEnterpriseLicenseForTest(doc []byte) (undo func()) {
	if !testing.Testing() {
		panic("TrustEnterpriseLicenseForTest runs only in tests")
	}
	key := sha256.Sum256(doc)
	now := time.Now().Unix()
	seatLicenses.Store(key, seatLicense{verified: true, license: &commonlicense.License{
		Payload: commonlicense.Payload{Type: commonlicense.EnterpriseType, IssuedAt: now - 3600, ExpireAt: now + 3600},
	}})
	return func() { seatLicenses.Delete(key) }
}
