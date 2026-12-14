package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

const (
	CodeCommandNotFound domain.Code = "platform.command_not_found"
	CodeCommandFailed   domain.Code = "platform.command_failed"

	// stderrTail bounds how much of a failed command's stderr reaches a message.
	stderrTail = 4 << 10
)

// Command is a process to run. Arguments are passed as they are, never
// through a shell.
type Command struct {
	Path string
	Args []string
	// Env adds variables to the child's environment, which otherwise holds
	// only the variables policy.ChildEnv allows. Values may be secrets.
	Env map[string]string
	// Settings adds variables that are not secret, such as GIT_CONFIG_NOSYSTEM=1,
	// so their values may also appear in arguments. Env wins on conflict.
	Settings map[string]string
	Dir      string
	Stdin    io.Reader
	Stdout   io.Writer
}

type Runner interface {
	Run(ctx context.Context, c Command) error
}

// Exec runs commands on the host.
type Exec struct {
	Redactor *policy.Redactor
}

func (e Exec) Run(ctx context.Context, c Command) error {
	for _, v := range c.Env {
		e.Redactor.Add(v)
	}
	if err := e.Redactor.CheckArgs(c.Args); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	extra := maps.Clone(c.Settings)
	if extra == nil {
		extra = map[string]string{}
	}
	maps.Copy(extra, c.Env)
	cmd.Env = policy.ChildEnv(os.Environ(), extra)
	cmd.Dir = c.Dir
	cmd.Stdin = c.Stdin
	cmd.Stdout = c.Stdout
	stderr := &tail{}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, exec.ErrNotFound) {
		return &domain.Error{Code: CodeCommandNotFound, Message: fmt.Sprintf("%s is not installed or not in PATH", c.Path)}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		msg := fmt.Sprintf("%s %s exited with %d", c.Path, strings.Join(c.Args, " "), exit.ExitCode())
		if s := strings.TrimSpace(stderr.String()); s != "" {
			msg += ": " + s
		}
		return &domain.Error{Code: CodeCommandFailed, Message: e.Redactor.Redact(msg)}
	}
	return err
}

// tail keeps the last stderrTail bytes written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > stderrTail {
		t.b = t.b[len(t.b)-stderrTail:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.b) }
