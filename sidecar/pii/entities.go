// Package pii names the detector entity types the sidecar module can rely on
// without linking a detector.
package pii

// NoModelEntities are the entity types every sidecar build detects with
// pattern and checksum recognizers alone. PERSON, LOCATION, ORGANIZATION and
// NRP are not here: they need the NER model, which a sidecar loads only with a
// pii.ner block, and a mask rule naming one stops a sidecar without it.
//
// A rule the control plane sends to every sidecar (a Compliance Pack's mask)
// names only these. sidecar/pii/alcatraz tests that each one resolves with no
// NER model.
var NoModelEntities = []string{
	"EMAIL_ADDRESS", "PHONE_NUMBER", "IP_ADDRESS", "URL", "DATE_TIME",
	"CREDIT_CARD", "IBAN_CODE", "CRYPTO", "US_BANK_NUMBER",
	"US_SSN", "US_PASSPORT", "US_DRIVER_LICENSE", "US_ITIN", "MEDICAL_LICENSE",
	"AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY",
}
