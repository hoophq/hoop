//go:build unix

package sidecartui

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ownedBy is a file's facts with another owner and group.
type ownedBy struct {
	fs.FileInfo
	st syscall.Stat_t
}

func (o ownedBy) Sys() any { return &o.st }

// A save keeps the owner and group of the file it replaces, or does not
// replace it: as root the new file gets them, and anyone else cannot give
// them, so the replacement fails and the file stays.
func TestASaveKeepsTheFilesOwner(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sidecar.yaml")
	writeFile(t, path, "log_level: info\n")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	other := ownedBy{FileInfo: fi, st: syscall.Stat_t{Uid: 4242, Gid: 4243}}
	err = replaceFileWith(path, []byte("log_level: debug\n"), 0o640, keepOwner(other), nil)
	if os.Geteuid() != 0 {
		if err == nil || !strings.Contains(err.Error(), "cannot keep its owner, user 4242 and group 4243") {
			t.Fatalf("err = %v", err)
		}
		if got, _ := os.ReadFile(path); string(got) != "log_level: info\n" {
			t.Errorf("the file changed: %q", got)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st := after.Sys().(*syscall.Stat_t); st.Uid != 4242 || st.Gid != 4243 || after.Mode().Perm() != 0o640 {
		t.Errorf("owner %d:%d mode %v, want 4242:4243 -rw-r-----", st.Uid, st.Gid, after.Mode().Perm())
	}
}
