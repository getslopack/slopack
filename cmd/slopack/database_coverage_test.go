package main

import (
	"os"
	"strings"
	"testing"
)

func TestExternalDatabaseInSecrets(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("DATABASE_URL", "postgres://ambient/should_be_ignored")
	src := t.TempDir()
	putProjectFile(t, src, ".env", "DATABASE_URL=sqlite:///local.db\n")
	first := slopack(t, "checkpoint", "full", "--project-dir", src)
	if first.exit != 0 {
		t.Fatal(first.raw)
	}
	putProjectFile(t, src, ".env", "\ufeff# local\nexport DATABASE_URL = 'postgres://private_user:private_password@private_host/private_db?key=private_query'\n")
	if r := slopack(t, "inspect", "--project-dir", src); r.exit != 4 || !strings.Contains(r.raw, "DATABASE_URL") || strings.Contains(r.raw, "private_") {
		t.Fatal(r.raw)
	}
	checkPartialDatabase(t, src, t.TempDir(), first, "secrets.external_database", 2)
}

func checkPartialDatabase(t *testing.T, src, dst string, first result, code string, files int) string {
	t.Helper()
	assertPartial := func(r result) {
		t.Helper()
		if r.exit != 4 || len(r.report.ManualActions) != 1 || r.report.ManualActions[0].Code != code || strings.Contains(r.raw, "private_") {
			t.Fatal(r.raw)
		}
	}
	cp := slopack(t, "checkpoint", "partial", "--project-dir", src)
	assertPartial(cp)
	if len(cp.report.Checkpoints) != 1 || cp.report.Checkpoints[0].Status != "partial" {
		t.Fatal(cp.raw)
	}
	id := cp.report.Checkpoints[0].ID
	if r := slopack(t, "show", id, "--project-dir", src); r.exit != 4 || strings.Contains(r.raw, "private_") {
		t.Fatal(r.raw)
	}
	assertPartial(slopack(t, "verify", cp.report.Archive))
	if r := slopack(t, "prune", "--dry-run", "--project-dir", src); r.exit != 0 || len(r.report.Checkpoints) > 0 {
		t.Fatal(r.raw)
	}
	if r := slopack(t, "prune", "--delete", first.report.Checkpoints[0].ID, "--project-dir", src); r.exit != 3 {
		t.Fatal(r.raw)
	}
	args := []string{"restore", id, "--project-dir", src, "--to", dst}
	plan := slopack(t, append(args, "--dry-run")...)
	assertPartial(plan)
	r := slopack(t, append(args, "--approve", plan.report.PlanID)...)
	assertPartial(r)
	if len(r.report.FileChecks) != files {
		t.Fatal(r.raw)
	}
	return cp.report.Archive
}

// A successful raw copy of the Redis volume must not count as a verified
// database backup. Only the user's explicit cache declaration changes that.
func TestUnsupportedDatabaseRecovery(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("requires Docker with redis:7-alpine")
	}
	if os.Getenv("COMPOSE_PROJECT_NAME") != "" || os.Getenv("COMPOSE_FILE") != "" {
		t.Fatal("unset Compose overrides for isolated tests")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })
	src, dst := unique(t, "slopack-redis-"), unique(t, "slopack-redis-restored-")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	putProjectFile(t, src, "compose.yaml", `services:
  cache:
    image: redis:7-alpine
    volumes: [state:/data]
    env_file: [service.env]
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 1s
      retries: 20
volumes:
  state:
`)
	const config = "config_version: 2\nproject: redis-test\nruntime:\n  adapter: runtime.compose\n"
	putProjectFile(t, src, ".slopack.yaml", config+"  config:\n    rebuildable_caches: [cache]\n")
	putProjectFile(t, src, "service.env", "REDIS_URL=rediss://private_user:private_password@private_host.example/1?key=private_param\n")
	ext := slopack(t, "inspect", "--project-dir", src)
	if ext.exit != 4 || strings.Contains(ext.raw, "private_") || len(ext.report.ManualActions) != 1 || ext.report.ManualActions[0].Code != "compose.external_database" {
		t.Fatal(ext.raw)
	}
	putProjectFile(t, src, "service.env", "REDIS_URL=redis://cache:6379/0\n")
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait", "--pull", "never")
	dockerCompose(t, src, "", "exec", "-T", "cache", "redis-cli", "SET", "example", "persisted")
	dockerCompose(t, src, "", "exec", "-T", "cache", "redis-cli", "SAVE")
	first := slopack(t, "checkpoint", "cache", "--project-dir", src)
	if first.exit != 0 || !strings.Contains(first.raw, "compose.rebuildable_cache") || !strings.Contains(first.raw, "storage:state") {
		t.Fatal(first.raw)
	}
	putProjectFile(t, src, ".slopack.yaml", config)
	for _, mode := range []string{"live", "quiesced"} {
		r := slopack(t, "snapshot", "--dry-run", "--consistency", mode, "--project-dir", src)
		if r.exit != 4 || !strings.Contains(r.raw, "compose.unsupported_database") || !strings.Contains(r.raw, "storage:state") {
			t.Fatal(r.raw)
		}
	}
	down(t, dst)
	archive := checkPartialDatabase(t, src, dst, first, "compose.unsupported_database", 2)
	dockerCompose(t, src, "", "down", "--timeout", "3")
	verify := []string{"verify", archive, "--level", "boot"}
	dry := slopack(t, append(verify, "--dry-run")...)
	if dry.exit != 4 || dry.report.PlanID == "" {
		t.Fatal(dry.raw)
	}
	boot := slopack(t, append(verify, "--approve", dry.report.PlanID)...)
	if boot.exit != 4 || boot.report.AchievedLevel != "boot" || len(boot.report.ManualActions) != 1 || boot.report.ManualActions[0].Code != "compose.unsupported_database" {
		t.Fatal(boot.raw)
	}
	dockerCompose(t, dst, "", "up", "--detach", "--wait", "--pull", "never")
	if got := dockerCompose(t, dst, "", "exec", "-T", "cache", "redis-cli", "GET", "example"); got != "persisted" {
		t.Fatalf("restored Redis key: %q", got)
	}
}
