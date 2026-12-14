//go:build unix

package platform

import (
	"io/fs"
	"os"
)

// MakePrivate limits path to the current user. On Unix the permission bits
// already do this: callers create private files 0600 and directories 0700.
func MakePrivate(string) error { return nil }

// IsPrivate reports whether only the current user can access path.
func IsPrivate(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return info.Mode().Perm()&0o077 == 0, nil
}

// captureMode is the permission bits WriteTree records for a file.
func captureMode(_ string, info fs.FileInfo, _ bool) (fs.FileMode, error) {
	return info.Mode().Perm(), nil
}
