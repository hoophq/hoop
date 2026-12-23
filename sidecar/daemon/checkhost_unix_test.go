//go:build unix

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A missing audit file in a folder this process cannot write is refused:
// the boot creates the file, and that open would fail.
func TestCheckHostRefusesAnAuditFolderThatTakesNoFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Audit: AuditConfig{File: filepath.Join(dir, "a.jsonl")}}
	err := CheckHost(cfg)
	if err == nil || !strings.Contains(err.Error(), "open audit file: open "+cfg.Audit.File+": permission denied") {
		t.Fatalf("CheckHost = %v, want the open the boot would fail", err)
	}
	if _, err := os.Stat(cfg.Audit.File); !os.IsNotExist(err) {
		t.Errorf("the check created %s", cfg.Audit.File)
	}
}
