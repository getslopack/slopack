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
	"golang.org/x/term"
)

// version is set at release build time.
var version = "0.0.0-dev"

// helperImage overrides the pinned helper image; tests set it.
var helperImage string

// recipeSandboxImage overrides the pinned image of the recipe sandbox;
// tests set it.
var recipeSandboxImage string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	io := cli.IO{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Interactive: terminal(os.Stdin) && terminal(os.Stderr),
	}
	if io.Interactive {
		io.ReadPassword = readPassword
	}
	code := run(ctx, os.Args[1:], io)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, io cli.IO) int {
	red := &policy.Redactor{}
	io.Redactor = red
	return cli.Run(ctx, args, io, wiring{runner: platform.Exec{Redactor: red}, helper: helperImage, recipeSandbox: recipeSandboxImage}, version)
}

func readPassword(prompt string) (string, error) {
	_, _ = os.Stderr.WriteString(prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	_, _ = os.Stderr.WriteString("\n")
	return string(b), err
}

func terminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
