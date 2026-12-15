// Package fixtures checks that the synthetic projects under tests/fixtures
// are valid and run.
package fixtures

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

const composePostgres = "compose-postgres"

func TestComposePostgresConfig(t *testing.T) {
	c, err := config.Load(composePostgres)
	if err != nil || c == nil {
		t.Fatalf("Load: %v, %v", c, err)
	}
	if len(c.Resources) != 1 || c.Resources[0].Adapter != "db.postgresql" {
		t.Fatalf("resources = %+v", c.Resources)
	}
	var db struct {
		Service, Database, User string
	}
	if err := c.Resources[0].Config.Decode(&db); err != nil || db.Service != "db" || db.Database != "app" || db.User != "app" {
		t.Errorf("database config = %+v, %v", db, err)
	}
	if strings.Join(c.Secrets.Files, ",") != ".env" {
		t.Errorf("secrets.files = %q", c.Secrets.Files)
	}
	info, err := os.Stat(filepath.Join(composePostgres, "scripts", "seed.sh"))
	if runtime.GOOS != "windows" && (err != nil || info.Mode().Perm()&0o100 == 0) {
		t.Errorf("seed.sh is not executable: %v, %v", info, err)
	}
}

// Copy copies a fixture into a new directory and creates .env from
// .env.example, as a user would.
func Copy(t *testing.T, name string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(name, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Mkdir(filepath.Join(dst, rel), info.Mode().Perm())
		}
		if rel == ".env" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dst, ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, ".env"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dst
}

// TestComposePostgres starts the fixture the way its README describes. It
// needs the postgres:17-alpine image and SLOPACK_DOCKER_TESTS=1.
func TestComposePostgres(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	ctx := context.Background()
	dir := Copy(t, composePostgres)
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "slopack-test-" + hex.EncodeToString(suffix)
	runner := platform.Exec{Redactor: &policy.Redactor{}}
	c, err := compose.New(compose.Options{ProjectDir: dir, ProjectName: name, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = runner.Run(context.Background(), platform.Command{Path: "docker", Args: []string{
			"compose", "--project-directory", dir, "-p", name, "down", "--volumes", "--timeout", "0"}})
	})

	if err := c.StartServices(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	// Without data the application never becomes healthy.
	if err := c.StartServices(ctx, "app"); err == nil {
		t.Fatal("app became healthy before the seed")
	}
	// app is unhealthy now and stays so until its next check passes, which
	// up --wait does not wait for; a restart begins a new health state.
	if err := c.StopServices(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	seed, err := os.Open(filepath.Join(dir, "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = seed.Close() }()
	if err := c.Exec(ctx, contracts.ServiceCommand{Service: "db", Stdin: seed,
		Args: []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-f", "-"}}); err != nil {
		t.Fatal(err)
	}
	if err := c.StartServices(ctx); err != nil {
		t.Fatal(err)
	}
}
