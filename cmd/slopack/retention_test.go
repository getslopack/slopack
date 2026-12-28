package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/reporting"
)

func checkpointProject(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	return t.TempDir()
}

func putProjectFile(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestUnavailableGitProtectsHistory(t *testing.T) {
	src := checkpointProject(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(dir string, args ...string) string {
		t.Helper()
		b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, b, err)
		}
		return string(b)
	}
	git(src, "init", "-q")
	putProjectFile(t, src, "notes", "committed\n")
	git(src, "add", "notes")
	git(src, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "test")
	putProjectFile(t, src, "notes", "staged\n")
	git(src, "add", "notes")
	putProjectFile(t, src, "notes", "unstaged\n")
	first := slopack(t, "checkpoint", "full", "--project-dir", src)
	if first.exit != 0 {
		t.Fatal(first.raw)
	}
	t.Run("no git", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		assertPartialCheckpoint(t, src, first, "git.not_installed")
	})
	dst := t.TempDir()
	args := []string{"restore", first.report.Checkpoints[0].ID, "--project-dir", src, "--to", dst}
	plan := slopack(t, append(args, "--dry-run")...)
	got := slopack(t, append(args, "--approve", plan.report.PlanID)...)
	if got.exit != 0 || git(dst, "rev-parse", "HEAD") != git(src, "rev-parse", "HEAD") ||
		git(dst, "show", ":notes") != git(src, "show", ":notes") || git(dst, "diff", "--", "notes") != git(src, "diff", "--", "notes") {
		t.Fatal(got.raw)
	}
}

func TestOmissionsSurviveVerification(t *testing.T) {
	for name, code := range map[string]string{"nested": "source.nested_git", "optional": "registry.adapter_not_found"} {
		t.Run(name, func(t *testing.T) {
			src := checkpointProject(t)
			first := slopack(t, "checkpoint", "full", "--project-dir", src)
			if first.exit != 0 {
				t.Fatal(first.raw)
			}
			if name == "nested" {
				putProjectFile(t, src, "frontend/main.js", "run()")
				putProjectFile(t, src, "frontend/.git/HEAD", "ref: refs/heads/main\n")
			} else {
				putProjectFile(t, src, config.FileName, `config_version: 1
project: demo
resources:
  - {id: database:extra, kind: database, adapter: db.unavailable, required: false}
`)
			}
			assertPartialCheckpoint(t, src, first, code)
		})
	}
}

func TestResourceOwnerConflicts(t *testing.T) {
	const db = "resources:\n  - {id: database:one, kind: database, adapter: db.sqlite, required: true, config: {path: app.db}}\n"
	for name, body := range map[string]string{
		"two databases":       db + "  - {id: database:two, kind: database, adapter: db.sqlite, required: true, config: {path: app.db}}\n",
		"database and secret": db + "secrets: {files: [app.db]}\n",
		"database journal":    db + "secrets: {files: [app.db-wal]}\n",
		"journal directory":   "secrets: {files: [.slopack/config.key]}\n",
		"git directory":       "secrets: {files: [.git/config.key]}\n",
		"duplicate secrets":   "secrets: {files: [app.db, app.db]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			src := checkpointProject(t)
			putProjectFile(t, src, config.FileName, "config_version: 1\nproject: demo\n"+body)
			for _, p := range []string{"app.db", "app.db-wal", ".slopack/config.key", ".git/config.key"} {
				putProjectFile(t, src, p, "synthetic")
			}
			for _, args := range [][]string{{"inspect"}, {"checkpoint", "conflict"}} {
				r := slopack(t, append(args, "--project-dir", src)...)
				if r.exit != 2 || !strings.Contains(r.raw, "config.invalid") || len(r.report.Checkpoints) > 0 {
					t.Fatal(r.raw)
				}
			}
		})
	}
}

func TestDefaultSecretUsesOnDiskCase(t *testing.T) {
	src := checkpointProject(t)
	putProjectFile(t, src, ".ENV", "TOKEN=synthetic")
	if _, err := os.Stat(filepath.Join(src, ".env")); os.IsNotExist(err) {
		t.Skip("case-sensitive filesystem")
	}
	cp := slopack(t, "checkpoint", "secret", "--project-dir", src)
	if cp.exit != 0 {
		t.Fatal(cp.raw)
	}
	for _, name := range []string{".env", ".ENV"} {
		dst := t.TempDir()
		r := slopack(t, "extract", cp.report.Archive, "--target", dst, "--path", name)
		if r.exit != 0 || !strings.Contains(r.raw, "extract.not_found") {
			t.Fatal(r.raw)
		}
		if _, err := os.Stat(filepath.Join(dst, name)); !os.IsNotExist(err) {
			t.Fatal("secret exported")
		}
	}
	dst := t.TempDir()
	args := []string{"restore", cp.report.Archive, "--to", dst}
	plan := slopack(t, append(args, "--dry-run")...)
	r := slopack(t, append(args, "--approve", plan.report.PlanID)...)
	data, err := os.ReadFile(filepath.Join(dst, ".ENV"))
	if r.exit != 0 || len(r.report.FileChecks) != 2 || err != nil || string(data) != "TOKEN=synthetic" {
		t.Fatal(r.raw, err)
	}
}

func TestSnapshotRefusesUnrestorablePaths(t *testing.T) {
	for _, name := range []string{"hard link", "backslash"} {
		t.Run(name, func(t *testing.T) {
			dir := checkpointProject(t)
			if name == "hard link" {
				putProjectFile(t, dir, ".env", "synthetic")
				if err := os.Link(filepath.Join(dir, ".env"), filepath.Join(dir, "ordinary")); err != nil {
					t.Skip(err)
				}
			} else {
				if runtime.GOOS == "windows" {
					t.Skip("path separator")
				}
				putProjectFile(t, dir, `a\b`, "content")
			}
			archive := filepath.Join(t.TempDir(), "bad.slopack")
			r := slopack(t, "snapshot", "--project-dir", dir, "--output", archive)
			if _, err := os.Stat(archive); r.exit == 0 || r.exit == 4 || !os.IsNotExist(err) {
				t.Fatal(r.raw, err)
			}
			cp := slopack(t, "checkpoint", "bad", "--project-dir", dir)
			if cp.exit == 0 || len(cp.report.Checkpoints) != 0 {
				t.Fatal(cp.raw)
			}
		})
	}
}

func TestSQLiteWarningMatchesSource(t *testing.T) {
	src := checkpointProject(t)
	putProjectFile(t, src, "cache/cache.db", "SQLite format 3\x00test")
	putProjectFile(t, src, config.FileName, "config_version: 1\nproject: demo\nsource: {exclude: [cache]}\n")
	if cp := slopack(t, "checkpoint", "filtered", "--project-dir", src); cp.exit != 0 || slices.Contains(codesOf(cp), "sqlite.undeclared") {
		t.Fatal(cp.raw)
	}
	dir := t.TempDir()
	putProjectFile(t, dir, "PROJECT.md", "demo")
	putProjectFile(t, dir, "blog #1.db", "SQLite format 3\x00test")
	r := slopack(t, "inspect", "--project-dir", dir)
	var fragments []string
	for _, w := range r.report.Warnings {
		if w.Code == "sqlite.undeclared" {
			fragments = append(fragments, w.ConfigFragment)
		}
	}
	if r.exit != reporting.ExitPartial || len(fragments) != 1 {
		t.Fatalf("inspect exit %d: %s", r.exit, r.raw)
	}
	cfg, err := config.Parse([]byte(fragments[0]))
	if err != nil || len(cfg.Resources) != 1 || !*cfg.Resources[0].Required {
		t.Fatal(r.raw, err)
	}
	var opt struct {
		Path string `yaml:"path"`
	}
	if err := cfg.Resources[0].Config.Decode(&opt); err != nil || opt.Path != "blog #1.db" {
		t.Fatal(opt, err)
	}
}
