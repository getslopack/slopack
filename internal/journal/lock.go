package journal

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const CodeLocked domain.Code = "operation.locked"

var errLocked = errors.New("locked")

// Lock is an exclusive lock on a project's state directory. The operating
// system releases it when the process exits, including when it is killed.
type Lock struct {
	f *os.File
}

// Acquire takes the lock without waiting. If another process holds it, the
// error has code operation.locked.
func Acquire(dir string) (*Lock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := platform.MakePrivate(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errLocked) {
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
