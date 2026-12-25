//go:build linux

package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"syscall"
)

// keepXattrs gives the new file the extended attributes of the file it
// replaces: a POSIX ACL (system.posix_acl_access), a SELinux label, user.*.
// A rename keeps the new file's own, so a save would drop an ACL that lets
// another user read the config. An attribute it cannot give, the save
// refuses. security.ima and security.evm describe the old bytes, and the
// kernel writes the new file's.
func keepXattrs(tmp, target string) error {
	names, err := xattrNames(target)
	if errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the extended attributes of the file cannot be read: %s", errCause(err))
	}
	for _, name := range names {
		if name == "security.ima" || name == "security.evm" {
			continue
		}
		want, err := xattrValue(target, name)
		if err != nil {
			return fmt.Errorf("the extended attribute %s of the file cannot be read: %s", name, errCause(err))
		}
		if got, err := xattrValue(tmp, name); err == nil && bytes.Equal(got, want) {
			continue
		}
		if err := syscall.Setxattr(tmp, name, want, 0); err != nil {
			return fmt.Errorf("the new file cannot keep the extended attribute %s: %s", name, errCause(err))
		}
	}
	return nil
}

func xattrNames(path string) ([]string, error) {
	buf, err := xattrRead(func(b []byte) (int, error) { return syscall.Listxattr(path, b) })
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range strings.Split(string(buf), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

func xattrValue(path, name string) ([]byte, error) {
	return xattrRead(func(b []byte) (int, error) { return syscall.Getxattr(path, name, b) })
}

// xattrRead asks for the size, then reads; a value that grew in between is
// asked for again.
func xattrRead(read func([]byte) (int, error)) ([]byte, error) {
	for {
		n, err := read(nil)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, nil
		}
		buf := make([]byte, n)
		n, err = read(buf)
		if errors.Is(err, syscall.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
}
