//go:build linux

package daemon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A save keeps the file's ACL and its other extended attributes: a rename
// would give the config the new file's, and drop the read another user had.
func TestWriteFileAtomicKeepsTheACLAndXattrs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setxattr(path, "user.hoop-test", []byte("kept"), 0); err != nil {
		if errors.Is(err, syscall.ENOTSUP) {
			t.Skip("no user xattrs on this file system")
		}
		t.Fatal(err)
	}
	// user::rw- user:65534:r-- group::r-- mask::r-- other::---
	acl := new(bytes.Buffer)
	_ = binary.Write(acl, binary.LittleEndian, uint32(2))
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, 6, 0xffffffff}, {0x02, 4, 65534}, {0x04, 4, 0xffffffff}, {0x10, 4, 0xffffffff}, {0x20, 0, 0xffffffff}} {
		_ = binary.Write(acl, binary.LittleEndian, e)
	}
	if err := syscall.Setxattr(path, "system.posix_acl_access", acl.Bytes(), 0); err != nil {
		t.Skipf("no POSIX ACL here: %v", err)
	}
	wantACL, err := xattrValue(path, "system.posix_acl_access")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)

	if err := writeFileAtomic(path, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := xattrValue(path, "user.hoop-test"); err != nil || string(got) != "kept" {
		t.Errorf("user.hoop-test = %q, %v; want kept", got, err)
	}
	if got, err := xattrValue(path, "system.posix_acl_access"); err != nil || !bytes.Equal(got, wantACL) {
		t.Errorf("the ACL is %x, %v; want %x", got, err, wantACL)
	}
	after, _ := os.Stat(path)
	if after.Mode() != before.Mode() {
		t.Errorf("mode %v, want %v", after.Mode(), before.Mode())
	}
	if b, _ := os.ReadFile(path); string(b) != "new\n" {
		t.Errorf("file holds %q", b)
	}
}
