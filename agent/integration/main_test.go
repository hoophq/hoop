//go:build integration

package integration

import (
	"os"
	"testing"

	"github.com/hoophq/hoop/agent/integration/testutil"
)

// Per-test cleanup would restart the shared SQL Server for every test.
func TestMain(m *testing.M) {
	// Held in a variable because os.Exit would skip the teardown below.
	code := m.Run()
	testutil.ShutdownSharedContainers()
	os.Exit(code)
}
