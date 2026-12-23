//go:build unix

package sidecartui

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// keepOwner gives a replacement the owner and group of the file fi it
// replaces. A rename puts a new file in place, owned by this process: a
// service that reads the old one through its group would lose it. When the
// owner cannot be kept, the replacement fails and the file stays as it was.
func keepOwner(fi fs.FileInfo) func(*os.File) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	uid, gid := int(st.Uid), int(st.Gid)
	return func(f *os.File) error {
		tfi, err := f.Stat()
		if err != nil {
			return err
		}
		if t, ok := tfi.Sys().(*syscall.Stat_t); ok && int(t.Uid) == uid && int(t.Gid) == gid {
			return nil
		}
		if err := f.Chown(uid, gid); err != nil {
			return fmt.Errorf("a new file cannot keep its owner, user %d and group %d", uid, gid)
		}
		return nil
	}
}
