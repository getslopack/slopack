package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMigrationRecovery keeps the broken project running throughout restore.
func TestMigrationRecovery(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	for _, name := range []string{"COMPOSE_PROJECT_NAME", "COMPOSE_FILE", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"} {
		if os.Getenv(name) != "" {
			t.Fatalf("unset %s to run the isolated fixture", name)
		}
	}
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })
	src := unique(t, "slopack-migration-")
	dst := unique(t, "slopack-recovered-")
	copyFixture(t, "../../tests/fixtures/compose-recovery", src)
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	write(filepath.Join(src, ".gitignore"), ".env\n.slopack/\n")
	git(src, "init", "-q")
	git(src, "add", ".")
	git(src, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "baseline")
	write(filepath.Join(src, "notes.md"), "staged\n")
	git(src, "add", "notes.md")
	write(filepath.Join(src, "notes.md"), "unstaged\n")
	write(filepath.Join(src, "draft.md"), "untracked\n")
	status := git(src, "status", "--porcelain")
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait")
	sql := func(dir, query string) string {
		t.Helper()
		return dockerCompose(t, dir, "", "exec", "-T", "db", "psql", "-XAt", "-U", "app", "-v", "ON_ERROR_STOP=1", "-c", query)
	}
	sql(src, `create table users(id int primary key, name text, avatar text);
		insert into users values (1, 'Ada', 'ada.svg')`)
	const avatar = `<svg xmlns="http://www.w3.org/2000/svg"><circle r="5"/></svg>`
	dockerCompose(t, src, avatar, "exec", "-T", "app", "sh", "-c", "cat > /uploads/ada.svg")
	want := fmt.Sprintf("200 Ada:ada.svg:%x", sha256.Sum256([]byte(avatar)))
	const digest = `select count(*), md5(string_agg(md5(payload), '' order by id)) from events`
	var eventsDigest string
	if profile := os.Getenv("SLOPACK_RECOVERY_MEDIUM"); profile != "" {
		payload := "gen_random_bytes(1024)"
		switch profile {
		case "1":
		case "repeated":
			payload = "convert_to(repeat(md5(id::text), 32), 'UTF8')"
		default:
			t.Fatal("SLOPACK_RECOVERY_MEDIUM must be 1 or repeated")
		}
		sql(src, `create extension pgcrypto;
			create table events as select id, `+payload+` as payload from generate_series(1,65536) id;
			update users set avatar = 'avatar.bin'`)
		eventsDigest = sql(src, digest)
		hash := dockerCompose(t, src, "", "exec", "-T", "app", "sh", "-ec",
			"dd if=/dev/urandom of=/uploads/avatar.bin bs=1048576 count=64 2>/dev/null; sha256sum /uploads/avatar.bin")
		want = "200 Ada:avatar.bin:" + strings.Fields(hash)[0]
		t.Logf("medium: PostgreSQL events table %s bytes, extra upload 67108864 bytes", sql(src, "select pg_total_relation_size('events')"))
	}
	check := func(dir, expected string) {
		t.Helper()
		got := dockerCompose(t, dir, "", "exec", "-T", "app", "node", "-e",
			`fetch("http://127.0.0.1:8080/users/1").then(async r => console.log(r.status, await r.text()))`)
		if got != expected {
			t.Fatalf("API in %s: %q, want %q", dir, got, expected)
		}
	}
	check(src, want)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	app := dockerCompose(t, src, "", "ps", "-q", "app")
	start := time.Now()
	snap := slopack(t, "checkpoint", "before migration", "--project-dir", src, "--consistency", "quiesced")
	if snap.exit != 0 || len(snap.report.Checkpoints) != 1 || snap.report.AchievedLevel != "integrity" {
		t.Fatal(snap.raw)
	}
	cp := snap.report.Checkpoints[0]
	t.Logf("quiesced checkpoint: %s, %d bytes", time.Since(start), cp.SizeBytes)
	for _, res := range snap.report.Resources {
		t.Logf("capture %s: %d ms", res.ID, res.CaptureMS)
	}
	check(src, want)
	// Docker's event history is bounded. Missing timings are not a test failure.
	events := dockerOutput(t, "events", "--since", "2m", "--until", time.Now().UTC().Format(time.RFC3339Nano), "--filter", "container="+app,
		"--filter", "event=die", "--filter", "event=start", "--format", "{{.Action}} {{.TimeNano}}")
	var initial, stopped, resumed int64
	if _, err := fmt.Sscanf(events, "start %d\ndie %d\nstart %d", &initial, &stopped, &resumed); err == nil {
		t.Logf("app container downtime (die to start): %s", time.Duration(resumed-stopped))
	}

	server := filepath.Join(src, "src/server.js")
	original := read(server)
	write(server, "// migration in progress\n")
	sql(src, "alter table users drop column avatar; update users set name = 'broken'")
	if eventsDigest != "" {
		sql(src, "drop table events")
		dockerCompose(t, src, "", "exec", "-T", "app", "rm", "/uploads/avatar.bin")
	}
	dockerCompose(t, src, "", "exec", "-T", "app", "rm", "/uploads/ada.svg")
	git(src, "restore", "--", "src/server.js")
	if read(server) != original {
		t.Fatal("Git did not restore the server")
	}
	dockerCompose(t, src, "", "restart", "--no-deps", "app")
	dockerCompose(t, src, "", "up", "--detach", "--no-deps", "--wait", "app")
	check(src, "503 42703") // PostgreSQL undefined_column
	t.Log("Git restored the server, but the API still returns 503 (missing column)")

	down(t, dst)
	args := []string{"restore", cp.ID, "--project-dir", src, "--to", dst, "--start"}
	start = time.Now()
	dry := slopack(t, append(args, "--dry-run")...)
	if dry.exit != 0 || dry.report.PlanID == "" {
		t.Fatal(dry.raw)
	}
	planned := time.Now()
	if r := slopack(t, append(args, "--approve", dry.report.PlanID)...); r.exit != 0 {
		t.Fatal(r.raw)
	}
	applied := time.Now()
	check(dst, want)
	t.Logf("restore plan: %s, apply including startup: %s, API: %s", planned.Sub(start), applied.Sub(planned), time.Since(applied))
	t.Logf("restore including plan, startup and API check: %s", time.Since(start))
	if eventsDigest != "" && sql(dst, digest) != eventsDigest {
		t.Error("restored events differ from the original rows")
	}
	if read(filepath.Join(dst, "src/server.js")) != original || read(filepath.Join(dst, ".env")) != read(filepath.Join(src, ".env")) ||
		git(dst, "status", "--porcelain") != status || git(dst, "show", ":notes.md") != "staged\n" ||
		read(filepath.Join(dst, "notes.md")) != "unstaged\n" || read(filepath.Join(dst, "draft.md")) != "untracked\n" {
		t.Error("restored files or Git state differ from the snapshot")
	}
	check(src, "503 42703")
	if sql(src, "select name from users where id = 1") != "broken" || git(src, "status", "--porcelain") != status {
		t.Error("restore changed the source project")
	}
	dockerCompose(t, src, "", "exec", "-T", "app", "test", "!", "-e", "/uploads/ada.svg")
}
