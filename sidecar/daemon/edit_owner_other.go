//go:build !unix

package daemon

import "os"

// keepOwner has nothing to keep where a file has no uid and gid: the new
// file takes the folder's access rules.
func keepOwner(*os.File, os.FileInfo) error { return nil }
