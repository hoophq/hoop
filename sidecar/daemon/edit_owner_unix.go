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
//
// The group is the exception: only root or a member can give a file a
// group, and a sidecar whose file is its own often runs in another group
// (docker run -u 1000). The new file keeps the process's group when the old
// group has the same rights as everyone else, as in 0644 or 0600: no one
// gains or loses access. Otherwise the save writes nothing.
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
	err = tmp.Chown(int(want.Uid), int(want.Gid))
	if err == nil {
		return nil
	}
	got, ok := cur.Sys().(*syscall.Stat_t)
	if !ok || got.Uid != want.Uid {
		return fmt.Errorf("the new file cannot keep its owner (uid %d, gid %d): %s", want.Uid, want.Gid, errCause(err))
	}
	if !groupDiffers(old.Mode().Perm()) {
		return nil
	}
	return fmt.Errorf("the new file cannot keep its group (gid %d), whose rights on it differ from others' (mode %04o): %s",
		want.Gid, old.Mode().Perm(), errCause(err))
}

// groupDiffers is whether perm gives the group other rights than everyone
// else: then a file that changes group changes who may read or write it.
func groupDiffers(perm os.FileMode) bool {
	return (perm>>3)&7 != perm&7
}
