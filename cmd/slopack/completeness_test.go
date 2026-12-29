package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpointThroughProjectSymlink(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	src, link := t.TempDir(), filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(src, link); err != nil {
		t.Skip(err)
	}
	files := map[string]string{
		".gitignore": "assets/\n.slopack/\n", "src/java/Hello.java": "class Hello {}",
		"draft.md": "untracked", "assets/test.svg": "ignored", ".env": "SYNTHETIC=demo\n",
	}
	for name, data := range files {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", ".gitignore", "src"}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "test"}} {
		if out, err := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if r := slopack(t, "inspect", "--project-dir", link); r.exit != 0 || !strings.Contains(r.raw, "source:worktree") {
		t.Fatal(r.raw)
	}
	archive := filepath.Join(t.TempDir(), "alias.slopack")
	if r := slopack(t, "snapshot", "--project-dir", link, "--output", archive); r.exit != 0 {
		t.Fatal(r.raw)
	}
	first := slopack(t, "checkpoint", "physical", "--project-dir", src)
	second := slopack(t, "checkpoint", "link", "--project-dir", link)
	if first.exit != 0 || second.exit != 0 || len(second.report.Checkpoints) != 1 {
		t.Fatal(first.raw, second.raw)
	}
	for _, input := range []string{archive, first.report.Checkpoints[0].ID, second.report.Checkpoints[0].ID} {
		dst := filepath.Join(t.TempDir(), "out")
		args := []string{"restore", input, "--project-dir", src, "--to", dst}
		plan := slopack(t, append(args, "--dry-run")...)
		got := slopack(t, append(args, "--approve", plan.report.PlanID)...)
		if got.exit != 0 || len(got.report.FileChecks) != 2 || strings.Contains(got.raw, "SYNTHETIC") {
			t.Fatal(got.raw)
		}
		for name, data := range files {
			if b, err := os.ReadFile(filepath.Join(dst, name)); err != nil || !bytes.Equal(b, []byte(data)) {
				t.Errorf("wrong or missing %s: %v", name, err)
			}
		}
		gitStatus := func(dir string) string {
			b, err := exec.Command("git", "-C", dir, "status", "--porcelain").CombinedOutput()
			if err != nil {
				t.Fatal(err, string(b))
			}
			return string(b)
		}
		if want, have := gitStatus(src), gitStatus(dst); want != have {
			t.Fatalf("status differs: %q, want %q", have, want)
		}
	}
}

func TestRequiredWorktreePaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	src := t.TempDir()
	take := func() result { return slopack(t, "checkpoint", "required", "--project-dir", src) }
	if err := os.WriteFile(filepath.Join(src, ".slopack.yaml"), []byte("config_version: 2\nproject: demo\nsource:\n  required: [assets/logo.svg]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"inspect", "snapshot"} {
		args := []string{cmd, "--project-dir", src}
		if cmd == "snapshot" {
			args = append(args, "--output", filepath.Join(t.TempDir(), "required.slopack"))
		}
		r := slopack(t, args...)
		if r.exit != 3 || !strings.Contains(r.raw, "source.required_missing") {
			t.Fatal(r.raw)
		}
	}
	if err := os.Mkdir(filepath.Join(src, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	logo := filepath.Join(src, "assets", "logo.svg")
	if err := os.WriteFile(logo, []byte("logo"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := take(); r.exit != 0 {
		t.Fatal(r.raw)
	}
	if err := os.Remove(logo); err != nil {
		t.Fatal(err)
	}
	if r := take(); r.exit != 3 || len(r.report.Checkpoints) != 0 {
		t.Fatal(r.raw)
	}
	if r := slopack(t, "prune", "--dry-run", "--project-dir", src); r.exit != 0 || len(r.report.Checkpoints) != 0 {
		t.Fatal(r.raw)
	}
}

// A partial checkpoint stays available for recovery, but cannot supersede a
// full one. Even a fresh integrity check must report the original omission.
func TestPartialCaptureProtectsPreviousCheckpoint(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	src := t.TempDir()
	first := slopack(t, "checkpoint", "full", "--project-dir", src)
	if first.exit != 0 {
		t.Fatal(first.raw)
	}
	if err := os.WriteFile(filepath.Join(src, "data.db"), []byte("SQLite format 3\x00test"), 0600); err != nil {
		t.Fatal(err)
	}
	assertPartialCheckpoint(t, src, first, "sqlite.undeclared")
}

func assertPartialCheckpoint(t *testing.T, src string, first result, code string) {
	t.Helper()
	second := slopack(t, "checkpoint", "partial", "--project-dir", src)
	if second.exit != 4 || len(second.report.Checkpoints) != 1 || second.report.Checkpoints[0].Status != "partial" || !strings.Contains(second.raw, code) {
		t.Fatal(second.raw)
	}
	id := second.report.Checkpoints[0].ID
	if r := slopack(t, "show", id, "--project-dir", src); r.exit != 4 {
		t.Fatal(r.raw)
	}
	if verify := slopack(t, "verify", second.report.Archive); verify.exit != 4 || len(verify.report.ManualActions) != 1 {
		t.Fatal(verify.raw)
	}
	dst := t.TempDir()
	plan := slopack(t, "restore", id, "--project-dir", src, "--to", dst, "--dry-run")
	if plan.exit != 4 || len(plan.report.ManualActions) != 1 || plan.report.ManualActions[0].Code != code {
		t.Fatal(plan.raw)
	}
	if apply := slopack(t, "restore", id, "--project-dir", src, "--to", dst, "--approve", plan.report.PlanID); apply.exit != 4 || len(apply.report.FileChecks) != 1 || len(apply.report.ManualActions) != 1 {
		t.Fatal(apply.raw)
	}
	if preview := slopack(t, "prune", "--dry-run", "--project-dir", src); preview.exit != 0 || len(preview.report.Checkpoints) > 0 {
		t.Fatal(preview.raw)
	}
	if r := slopack(t, "prune", "--delete", first.report.Checkpoints[0].ID, "--project-dir", src); r.exit != 3 {
		t.Fatal(r.raw)
	}
}

func TestPostgresDefaultDatabaseAndExtraVolume(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("requires Docker")
	}
	if os.Getenv("COMPOSE_PROJECT_NAME") != "" || os.Getenv("COMPOSE_FILE") != "" {
		t.Fatal("unset COMPOSE_PROJECT_NAME and COMPOSE_FILE for isolated fixture")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })
	src, dst := unique(t, "slopack-extra-"), unique(t, "slopack-extra-restore-")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	const config = `services:
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_PASSWORD: local_fixture_only
    volumes:
      - pgdata:/var/lib/postgresql/data
      - imports:/imports
      - parent:/var/lib/postgresql
      - ./assets:/var/lib
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "postgres"]
      interval: 1s
      retries: 30
volumes:
  pgdata:
  imports:
  parent:
`
	if err := os.WriteFile(filepath.Join(src, "compose.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	const checks = `config_version: 1
project: import-check
checks:
  - type: exec
    service: db
    command:
      - sh
      - -ec
      - |
        value=$(psql -XAt -U postgres -d postgres -c "select value from review_notes")
        test "$value" = sample
        test "$(cat /imports/link)" = "$value"
        test "$(cat /var/lib/postgresql/imports.txt)" = "$value"
        test "$(cat /var/lib/cover.txt)" = "$value"
`
	if err := os.WriteFile(filepath.Join(src, ".slopack.yaml"), []byte(checks), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(src, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "assets", "cover.txt"), []byte("sample"), 0644); err != nil {
		t.Fatal(err)
	}
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait")
	sql := func(dir, query string) string {
		return dockerCompose(t, dir, "", "exec", "-T", "db", "psql", "-XAt", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-c", query)
	}
	sql(src, "create table review_notes as select 'sample' as value")
	dockerCompose(t, src, "", "exec", "-T", "db", "sh", "-ec", "echo sample > /var/lib/postgresql/imports.txt && cd /imports && echo sample > notes.txt && ln notes.txt hard && ln -s notes.txt link")
	cp := slopack(t, "checkpoint", "postgres", "--project-dir", src)
	if cp.exit != 0 || len(cp.report.Checkpoints) != 1 || strings.Contains(cp.raw, "storage:pgdata") || !strings.Contains(cp.raw, "storage:parent") || !strings.Contains(cp.raw, "storage:imports") {
		t.Fatal(cp.raw)
	}
	// Simulate a project that is no longer running. Keep its volumes.
	dockerCompose(t, src, "", "down", "--timeout", "1")
	// Run the cross-resource check in a clean sandbox before recovery.
	verify := []string{"verify", cp.report.Archive, "--level", "application"}
	dry := slopack(t, append(verify, "--dry-run")...)
	// A plan reaches integrity only, so the requested level is partial.
	if dry.exit != 4 || dry.report.AchievedLevel != "integrity" || dry.report.PlanID == "" || len(dry.report.FileChecks) != 0 {
		t.Fatal(dry.raw)
	}
	verified := slopack(t, append(verify, "--approve", dry.report.PlanID)...)
	if verified.exit != 0 || verified.report.AchievedLevel != "application" || len(verified.report.FileChecks) != 3 {
		t.Fatal(verified.raw)
	}
	down(t, dst)
	args := []string{"restore", cp.report.Checkpoints[0].ID, "--project-dir", src, "--to", dst, "--start"}
	plan := slopack(t, append(args, "--dry-run")...)
	if plan.exit != 0 {
		t.Fatal(plan.raw)
	}
	r := slopack(t, append(args, "--approve", plan.report.PlanID)...)
	if r.exit != 0 || len(r.report.FileChecks) != 3 {
		t.Fatal(r.raw)
	}
	if got := sql(dst, "select value from review_notes"); got != "sample" {
		t.Fatal(got)
	}
	dockerCompose(t, dst, "", "exec", "-T", "db", "sh", "-ec", `test "$(cat /var/lib/cover.txt)" = sample && test "$(cat /var/lib/postgresql/imports.txt)" = sample && cd /imports && test "$(cat link)" = sample && test notes.txt -ef hard`)
}
