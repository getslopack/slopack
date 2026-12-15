package policy

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

func TestRedact(t *testing.T) {
	var r Redactor
	r.Add("hunter2", "hunter2-long", "")
	tests := map[string]string{
		"password hunter2 here":              "password [redacted] here",
		"hunter2-long":                       "[redacted]",
		"postgres://app:pw@db:5432/app":      "postgres://[redacted]@db:5432/app",
		"https://ghp_token@github.com/x/y":   "https://[redacted]@github.com/x/y",
		"https://github.com/x/y":             "https://github.com/x/y",
		"no secrets, email user@example.com": "no secrets, email user@example.com",
	}
	for in, want := range tests {
		if got := r.Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckArgs(t *testing.T) {
	var r Redactor
	r.Add("s3cret")
	if err := r.CheckArgs([]string{"compose", "exec", "db", "pg_dump"}); err != nil {
		t.Fatal(err)
	}
	err := r.CheckArgs([]string{"exec", "--password=s3cret"})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeSecretInArgs {
		t.Fatalf("error = %v, want %s", err, CodeSecretInArgs)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error leaks the secret: %v", err)
	}
}

func TestChildEnvDropsEverythingNotAllowed(t *testing.T) {
	parent := []string{
		"PATH=/usr/bin", "HOME=/home/u", "DOCKER_HOST=unix:///run/docker.sock", "https_proxy=http://proxy:3128",
		"SLOPACK_PASSPHRASE=x", "AGE_IDENTITY=AGE-SECRET-KEY-1", "AWS_SECRET_ACCESS_KEY=y", "COMPOSE_FILE=other.yaml",
	}
	got := ChildEnv(parent, map[string]string{"PGPASSWORD": "pw", "PATH": "/opt/bin"})
	want := []string{"DOCKER_HOST=unix:///run/docker.sock", "HOME=/home/u", "PATH=/opt/bin", "PGPASSWORD=pw", "https_proxy=http://proxy:3128"}
	if !slices.Equal(got, want) {
		t.Fatalf("env = %v, want %v", got, want)
	}
}

func TestLogHandler(t *testing.T) {
	var r Redactor
	r.Add("s3cret")
	var buf bytes.Buffer
	log := slog.New(NewLogHandler(slog.NewTextHandler(&buf, nil), DefaultLogFields, &r))

	log.With("operation_id", "op-1", "env", "A=s3cret").Info("dump with s3cret",
		"resource", "database:main",
		"duration_ms", 42,
		"error", errors.New("pg_dump: password s3cret rejected"),
		"stderr", "raw output",
		slog.Group("compose", "config", "resolved"),
	)
	out := buf.String()
	for _, leak := range []string{"s3cret", "raw output", "resolved"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q: %s", leak, out)
		}
	}
	for _, keep := range []string{"operation_id=op-1", "resource=database:main", "duration_ms=42", "env=[redacted]", "stderr=[redacted]", "compose=[redacted]"} {
		if !strings.Contains(out, keep) {
			t.Errorf("log lacks %q: %s", keep, out)
		}
	}
}
