//go:build unix

package daemon

import (
	"io/fs"
	"syscall"
)

// The access(2) modes, the same on every unix.
const (
	accessWrite = 0x2
	accessExec  = 0x1
)

// dirTakesFile refuses a folder in which this process cannot create file,
// with the error the open that creates it would give. It creates nothing.
func dirTakesFile(dir, file string) error {
	if err := syscall.Access(dir, accessWrite|accessExec); err != nil {
		return &fs.PathError{Op: "open", Path: file, Err: err}
	}
	return nil
}
