//go:build !unix

package sidecartui

import (
	"io/fs"
	"os"
)

// keepOwner has nothing to keep where files have no Unix owner and group.
func keepOwner(fs.FileInfo) func(*os.File) error { return nil }
