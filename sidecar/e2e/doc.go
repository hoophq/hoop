// Package e2e runs the shipped sidecar binary against real databases.
//
// Real TCP reads can combine the MySQL fast-auth reply with the next packet.
// Use MySQL 8, not MariaDB, to exercise caching_sha2_password. Run the binary
// so the masking plugin is linked, not a daemon with a nil Plugin. mongo:7 is
// driven through real SCRAM authentication with the official Go driver,
// including OP_QUERY hello, document sequences, native command errors and
// multi-batch cursors. Oracle is exercised with a thin Go driver and OCI
// SQLPlus in the database image, through the same shipped sidecar binary.
// SIDECAR_E2E_ORACLE_IMAGE and SIDECAR_E2E_ORACLE_SERVICE run the Oracle tests
// against another gvenzl image, and SIDECAR_E2E_ORACLE_CLIENT_IMAGE runs
// SQLPlus from a separate image; `make test-sidecar-e2e-oracle21` uses them for
// Oracle XE 21c with SQLPlus 21 and 23. SIDECAR_E2E_ORACLE_PLATFORM=linux/amd64
// runs the Oracle images as CI does on an arm64 host: OCI sends fields whose
// values depend on the platform.
//
// # Its own module
//
// testcontainers pulls in Docker's client library and most of its transitive
// tree. The sidecar root module has exactly one dependency and that is a
// product property, so this lives in a nested module like store/sqlite and
// pii/alcatraz do. It is reached by `make test-sidecar-e2e` and by its own CI
// job, never by `make test-oss`: a container boot does not belong in the unit
// run.
package e2e
