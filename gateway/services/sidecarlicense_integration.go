//go:build integration

package services

import (
	"crypto/sha256"
	"time"

	commonlicense "github.com/hoophq/hoop/common/license"
)

// TrustEnterpriseLicenseForTest makes OrgHasEnterpriseSidecars read doc as an
// Enterprise license in its term until undo runs. Only builds with the
// integration tag have it: the signing key is not in the repository.
func TrustEnterpriseLicenseForTest(doc []byte) (undo func()) {
	key := sha256.Sum256(doc)
	now := time.Now().Unix()
	seatLicenses.Store(key, seatLicense{verified: true, license: &commonlicense.License{
		Payload: commonlicense.Payload{Type: commonlicense.EnterpriseType, IssuedAt: now - 3600, ExpireAt: now + 3600},
	}})
	return func() { seatLicenses.Delete(key) }
}
