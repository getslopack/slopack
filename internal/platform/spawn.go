package platform

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

// Spawner starts long-running processes, such as an application a restore
// leaves running.
type Spawner interface {
	// Spawn starts c in the background, in a process group of its own so
	// that it outlives slopack, with its output appended to the file log.
	// It returns the process ID. Stdin and Stdout of c are ignored.
	Spawn(c Command, log string) (int, error)
}

func (e Exec) Spawn(c Command, log string) (int, error) {
	for _, v := range c.Env {
		e.Redactor.Add(v)
	}
	if err := e.Redactor.CheckArgs(c.Args); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Close() }()
	cmd := exec.Command(c.Path, c.Args...)
	extra := maps.Clone(c.Settings)
	if extra == nil {
		extra = map[string]string{}
	}
	maps.Copy(extra, c.Env)
	cmd.Env = policy.ChildEnv(os.Environ(), extra)
	cmd.Dir = c.Dir
	cmd.Stdout = out
	cmd.Stderr = out
	detach(cmd)
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return 0, &domain.Error{Code: CodeCommandNotFound, Message: fmt.Sprintf("%s is not installed or not in PATH", c.Path)}
		}
		return 0, err
	}
	pid := cmd.Process.Pid
	// Reap it if it exits while slopack runs; slopack does not wait for it.
	go func() { _ = cmd.Wait() }()
	return pid, nil
}
