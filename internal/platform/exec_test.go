package platform

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

func run(t *testing.T, ctx context.Context, c Command) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c.Stdout = &out
	err := Exec{Redactor: &policy.Redactor{}}.Run(ctx, c)
	return out.String(), err
}

func code(t *testing.T, err error, want domain.Code) string {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
	return de.Message
}

func TestEnvReachesChildButNotArgs(t *testing.T) {
	t.Setenv("SLOPACK_PASSPHRASE", "inherited-secret")
	out, err := run(t, context.Background(), Command{
		Path: "sh", Args: []string{"-c", `printf '%s|%s' "$DB_PASSWORD" "$SLOPACK_PASSPHRASE"`},
		Env: map[string]string{"DB_PASSWORD": "s3cret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "s3cret|" {
		t.Fatalf("child saw %q; want the explicit variable and nothing inherited", out)
	}
}

func TestSettingsAreNotSecret(t *testing.T) {
	out, err := run(t, context.Background(), Command{
		Path: "sh", Args: []string{"-c", `printf '%s' "$GIT_CONFIG_NOSYSTEM"`, "1"},
		Settings: map[string]string{"GIT_CONFIG_NOSYSTEM": "1"},
	})
	if err != nil || out != "1" {
		t.Fatalf("child saw %q, %v", out, err)
	}
}

func TestSecretInArgsIsRefused(t *testing.T) {
	_, err := run(t, context.Background(), Command{
		Path: "echo", Args: []string{"--password=s3cret"}, Env: map[string]string{"DB_PASSWORD": "s3cret"},
	})
	code(t, err, policy.CodeSecretInArgs)
}

func TestFailureIsRedactedAndBounded(t *testing.T) {
	_, err := run(t, context.Background(), Command{
		Path: "sh",
		Args: []string{"-c", `head -c 100000 /dev/zero | tr '\0' x >&2; echo "auth failed for $DB_PASSWORD" >&2; exit 3`},
		Env:  map[string]string{"DB_PASSWORD": "s3cret"},
	})
	msg := code(t, err, CodeCommandFailed)
	if strings.Contains(msg, "s3cret") || !strings.Contains(msg, "auth failed for [redacted]") {
		t.Errorf("message = %q", msg[len(msg)-60:])
	}
	if !strings.Contains(msg, "exited with 3") || len(msg) > stderrTail+200 {
		t.Errorf("message is %d bytes", len(msg))
	}
}

func TestMissingCommand(t *testing.T) {
	_, err := run(t, context.Background(), Command{Path: "slopack-no-such-command"})
	code(t, err, CodeCommandNotFound)
}

func TestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run(t, ctx, Command{Path: "sleep", Args: []string{"5"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}
