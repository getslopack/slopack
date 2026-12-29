package platform

import (
	"errors"
	"os"
	"path/filepath"
)

// PhysicalPath resolves symlinks in the existing prefix of a path without
// creating missing directories. A dangling symlink is not a missing directory.
func PhysicalPath(path string) (string, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	prefix := full
	for {
		_, err := os.Lstat(prefix)
		if err == nil {
			break
		}
		parent := filepath.Dir(prefix)
		if !errors.Is(err, os.ErrNotExist) || parent == prefix {
			return "", err
		}
		prefix = parent
	}
	resolved, err := filepath.EvalSymlinks(prefix)
	if err != nil {
		return "", err
	}
	suffix, err := filepath.Rel(prefix, full)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, suffix), nil
}
