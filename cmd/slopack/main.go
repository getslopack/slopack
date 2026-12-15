// Command slopack is the slopack command-line tool.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/getslopack/slopack/internal/cli"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

// version is set at release build time.
var version = "0.0.0-dev"

// helperImage overrides the pinned helper image; tests set it.
var helperImage string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], cli.IO{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Interactive: terminal(os.Stdin) && terminal(os.Stderr),
	})
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, io cli.IO) int {
	red := &policy.Redactor{}
	io.Redactor = red
	return cli.Run(ctx, args, io, wiring{runner: platform.Exec{Redactor: red}, helper: helperImage}, version)
}

func terminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
