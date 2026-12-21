//go:build unix

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A save keeps the file's owner: a root sidecar that saves a file another
// user reads must not take it from them.
func TestWriteFileAtomicKeepsTheOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can give a file another owner")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	const uid, gid = 65534, 65534
	if err := os.Chown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	if sys.Uid != uid || sys.Gid != gid || st.Mode().Perm() != 0o640 {
		t.Errorf("owner %d:%d mode %o, want %d:%d 640", sys.Uid, sys.Gid, st.Mode().Perm(), uid, gid)
	}
	if got := readFile(t, path); got != "new\n" {
		t.Errorf("file = %q", got)
	}
}

// fakeInfo is a FileInfo whose owner is someone else.
type fakeInfo struct {
	os.FileInfo
	sys *syscall.Stat_t
}

func (f fakeInfo) Sys() any { return f.sys }

// A process that cannot give the new file the old one's owner writes
// nothing: a rename would hand the config file to the sidecar's user. Runs
// as any user but root, which can give any owner.
func TestKeepOwnerRefusesAnOwnerItCannotGive(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can give any owner")
	}
	tmp, err := os.CreateTemp(t.TempDir(), "new")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	st, err := tmp.Stat()
	if err != nil {
		t.Fatal(err)
	}
	other := fakeInfo{FileInfo: st, sys: &syscall.Stat_t{Uid: 4242424, Gid: 4242424}}
	if err := keepOwner(tmp, other); err == nil || !strings.Contains(err.Error(), "cannot keep its owner") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if err := keepOwner(tmp, st); err != nil {
		t.Fatalf("same owner: err = %v", err)
	}
}
