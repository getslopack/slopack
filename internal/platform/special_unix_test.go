//go:build unix

package platform

import (
	"path/filepath"
	"syscall"
	"testing"
)

// specialFiles creates files WriteTree must refuse besides links, and
// returns their names.
func specialFiles(t *testing.T, dir string) []string {
	t.Helper()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"fifo"}
}
