//go:build unix

package daemon

import (
	"fmt"
	"os"
	"syscall"
)

// keepOwner gives the new file the owner of the file it replaces, so a save
// does not hand the config file to the user the sidecar runs as. A process
// that cannot give it (not root, another owner) writes nothing.
func keepOwner(tmp *os.File, old os.FileInfo) error {
	want, ok := old.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("the owner of the file cannot be read")
	}
	cur, err := tmp.Stat()
	if err != nil {
		return err
	}
	if got, ok := cur.Sys().(*syscall.Stat_t); ok && got.Uid == want.Uid && got.Gid == want.Gid {
		return nil
	}
	if err := tmp.Chown(int(want.Uid), int(want.Gid)); err != nil {
		return fmt.Errorf("the new file cannot keep its owner (uid %d, gid %d): %s", want.Uid, want.Gid, errCause(err))
	}
	return nil
}
