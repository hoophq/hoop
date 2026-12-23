//go:build !linux

package daemon

// keepXattrs copies extended attributes on Linux only, where a POSIX ACL is
// one. Elsewhere the new file takes the folder's defaults, as a file
// another editor writes in one rename does.
func keepXattrs(tmp, target string) error { return nil }
