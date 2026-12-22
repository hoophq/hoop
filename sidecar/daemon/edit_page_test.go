package daemon

import (
	"os"
	"os/exec"
	"testing"
)

// TestEditPageScript runs the edit page's script against a fake sidecar
// (edit_page_test.mjs): what the page says and does for each answer to a
// save, a check and a lost save. It needs Node 18 or later, as CI has.
func TestEditPageScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is not on PATH, and CI must run the edit page test")
		}
		t.Skip("node is not on PATH; install Node 18 or later to run the edit page test")
	}
	cmd := exec.Command(node, "--test", "edit_page_test.mjs")
	cmd.Env = append(os.Environ(), "EDIT_MARKER="+editMarker)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node --test edit_page_test.mjs: %v\n%s", err, out)
	}
}
