//go:build unix

package platform

import (
	"errors"
	"os/exec"
	"syscall"
)

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// Alive reports whether the process group a Spawn started still runs.
func Alive(pid int) bool {
	return pid > 0 && syscall.Kill(-pid, 0) == nil
}

// Terminate stops the process group a Spawn started: SIGTERM, which the
// process may handle, or SIGKILL if kill is set.
func Terminate(pid int, kill bool) error {
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
