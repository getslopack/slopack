package sqlite

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
	"go.yaml.in/yaml/v4"
)

type memory map[string]*bytes.Buffer

func (m memory) Create(name string, _ bool) (io.WriteCloser, error) {
	b := &bytes.Buffer{}
	m[name] = b
	return nopCloser{b}, nil
}

func (m memory) Open(name string) (io.ReadCloser, error) {
	b, ok := m[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func sqlite3(t *testing.T, db, sql string) string {
	t.Helper()
	out, err := exec.Command("sqlite3", db, sql).CombinedOutput()
	if err != nil {
		t.Fatalf("sqlite3 %s: %v: %s", sql, err, out)
	}
	return strings.TrimSpace(string(out))
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestPaths(t *testing.T) {
	if got := strings.Join(Paths([]string{"data/app.db"}), ","); got != "data/app.db,data/app.db-wal,data/app.db-shm,data/app.db-journal" {
		t.Errorf("Paths = %s", got)
	}
	if _, err := New(Options{Databases: map[domain.ResourceID]string{"database:main": "../app.db"}}); err == nil {
		t.Error("a path outside the project was accepted")
	}
}

func TestEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	ctx := context.Background()
	runner := platform.Exec{Redactor: &policy.Redactor{}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "data", "app.db")
	sqlite3(t, db, "PRAGMA journal_mode=WAL; CREATE TABLE notes (body TEXT); INSERT INTO notes VALUES ('tea'), ('café');")
	// A database nobody declares is reported, with the fragment that declares it.
	if err := os.WriteFile(filepath.Join(dir, "data", "cache.sqlite"), []byte("SQLite format 3\x00rest"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node_modules", "x.db"), []byte("SQLite format 3\x00"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := New(Options{ProjectDir: dir, Runner: runner, Databases: map[domain.ResourceID]string{"database:main": "data/app.db"}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := s.Discover(ctx, contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(found.Warnings) != 1 {
		t.Fatalf("Discover = %+v, %v", found, err)
	}
	var de *domain.Error
	if !errors.As(found.Warnings[0], &de) || de.Code != CodeUndeclared || !strings.Contains(de.ConfigFragment, `path: "data/cache.sqlite"`) ||
		!strings.Contains(de.ConfigFragment, "id: database:cache") {
		t.Errorf("warning = %+v", found.Warnings[0])
	}

	out := memory{}
	res, err := s.Capture(ctx, contracts.CaptureInput{Resource: domain.Resource{ID: "database:main"}}, out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine == nil || res.Engine.Name != "sqlite" || !strings.HasPrefix(res.Engine.Version, "3.") {
		t.Errorf("engine = %+v", res.Engine)
	}
	meta, err := yaml.Marshal(res.Metadata)
	if err != nil {
		t.Fatal(err)
	}

	target := t.TempDir()
	r := ForRestore(target, runner, map[domain.ResourceID]func(any) error{"database:main": func(v any) error { return yaml.Unmarshal(meta, v) }})
	in := contracts.RestoreInput{Resource: domain.Resource{ID: "database:main"}}
	if _, err := r.Restore(ctx, in, out); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(target, "data", "app.db")
	if got := sqlite3(t, restored, "SELECT group_concat(body) FROM notes"); got != "tea,café" {
		t.Errorf("restored rows = %q", got)
	}
	_, err = r.Restore(ctx, in, out)
	code(t, err, platform.CodeFileExists)

	checks := []domain.Check{
		{Type: domain.CheckSQL, Resource: "database:main", Query: "SELECT count(*) FROM notes", Expected: "2"},
		{Type: domain.CheckSQL, Resource: "database:main", Query: "SELECT count(*) FROM notes", Expected: "3"},
		{Type: domain.CheckSQL, Resource: "database:main", Query: "DELETE FROM notes"},
	}
	v, err := r.Verify(ctx, contracts.VerifyInput{Resource: in.Resource, Checks: checks})
	if err != nil || len(v.Checks) != 3 || v.Checks[0] != nil || v.Checks[1] == nil || v.Checks[2] == nil {
		t.Errorf("Verify = %v, %v", v.Checks, err)
	}
	if got := sqlite3(t, restored, "SELECT count(*) FROM notes"); got != "2" {
		t.Errorf("a check wrote to the database: %s rows", got)
	}

	if err := os.WriteFile(db, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Capture(ctx, contracts.CaptureInput{Resource: domain.Resource{ID: "database:main"}}, memory{})
	code(t, err, CodeMissing)
}
