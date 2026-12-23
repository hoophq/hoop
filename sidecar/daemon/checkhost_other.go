//go:build !unix

package daemon

// dirTakesFile has no access(2) to ask where a folder's rules are an ACL:
// the boot's open reports a folder that takes no file.
func dirTakesFile(dir, file string) error { return nil }
