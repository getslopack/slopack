//go:build unix

package journal

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/getslopack/slopack/internal/domain"
)

const CodeLocked domain.Code = "operation.locked"

// Lock is an exclusive lock on a project's state directory. The kernel
// releases it when the process exits, including on SIGKILL.
type Lock struct {
	f *os.File
}

// Acquire takes the lock without waiting. If another process holds it, the
// error has code operation.locked.
func Acquire(dir string) (*Lock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &domain.Error{Code: CodeLocked, Message: "another slopack operation is running on this project"}
		}
		return nil, err
	}
	return &Lock{f: f}, nil
}

// Release drops the lock. The lock file stays so that concurrent openers
// always lock the same file.
func (l *Lock) Release() error {
	return l.f.Close()
}
