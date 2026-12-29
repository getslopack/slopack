package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/cli"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
	"github.com/getslopack/slopack/internal/reporting"
)

const (
	fixture = "../../tests/fixtures/compose-postgres"
	noDB    = "../../tests/fixtures/compose-no-db"
)

type result struct {
	exit   int
	report struct {
		Status        string                 `json:"status"`
		Archive       string                 `json:"archive"`
		FileChecks    []domain.FileCheck     `json:"file_checks"`
		PlanID        string                 `json:"plan_id"`
		SnapshotID    string                 `json:"snapshot_id"`
		Checkpoints   []reporting.Checkpoint `json:"checkpoints"`
		AchievedLevel string                 `json:"achieved_level"`
		Checks        []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"checks"`
		Blockers []struct {
			Code string `json:"code"`
		} `json:"blockers"`
		Resources []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			Summary   string `json:"summary"`
			CaptureMS int64  `json:"capture_ms"`
		} `json:"resources"`
		ManualActions []struct {
			Code string `json:"code"`
		} `json:"manual_actions"`
		Warnings []struct {
			Code           string `json:"code"`
			Message        string `json:"message"`
			ConfigFragment string `json:"config_fragment"`
		} `json:"warnings"`
		FileSignature *struct {
			Status string `json:"status"`
		} `json:"file_signature"`
		Attestations []struct {
			Status string `json:"status"`
			Level  string `json:"level"`
			New    bool   `json:"new"`
		} `json:"attestations"`
	}
	raw string
}

// codesOf lists the codes of the warnings of r.
func codesOf(r result) []string {
	var out []string
	for _, w := range r.report.Warnings {
		out = append(out, w.Code)
	}
	return out
}

func slopack(t *testing.T, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	r := result{exit: run(context.Background(), append(args, "--json"), cli.IO{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
	})}
	r.raw = out.String()
	if err := json.Unmarshal(out.Bytes(), &r.report); err != nil {
		t.Fatalf("slopack %v printed %q: %v", args, r.raw, err)
	}
	return r
}

func unique(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return filepath.Join(t.TempDir(), prefix+hex.EncodeToString(b))
}

// copyFixture copies a fixture to dir and creates its .env, if it has one,
// as a user would.
func copyFixture(t *testing.T, fixture, dir string) {
	t.Helper()
	err := filepath.WalkDir(fixture, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fixture, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), info.Mode().Perm())
		}
		if rel == ".env" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".env.example"))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// dockerCompose runs docker compose in dir under its default project name, as a
// user would.
func dockerCompose(t *testing.T, dir string, stdin string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := platform.Command{Path: "docker", Args: append([]string{"compose", "--project-directory", dir}, args...), Stdout: &out}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err := (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(), cmd); err != nil {
		t.Fatalf("docker compose %v: %v", args, err)
	}
	return strings.TrimSpace(out.String())
}

func dockerOutput(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(), platform.Command{Path: "docker", Args: args, Stdout: &out}); err != nil {
		t.Fatalf("docker %v: %v", args, err)
	}
	return strings.TrimSpace(out.String())
}

func manifestOf(t *testing.T, path string, id age.Identity) *manifest.Manifest {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	x, err := archive.Extract(f, []age.Identity{id}, t.TempDir(), archive.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return x.Manifest
}

func down(t *testing.T, dir string) {
	t.Cleanup(func() {
		_ = (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(), platform.Command{
			Path: "docker", Args: []string{"compose", "--project-directory", dir, "down", "--volumes", "--timeout", "0"}})
	})
}

// TestInspectFixtures inspects the fixtures with the docker compose of the
// host. It needs no daemon, only SLOPACK_DOCKER_TESTS=1.
func TestInspectFixtures(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	src := unique(t, "slopack-inspect-")
	copyFixture(t, fixture, src)
	for dir, want := range map[string][]string{
		src: {"runtime:main planned Compose, compose.yaml; 2 services: app, db", "database:main planned PostgreSQL, service db",
			"secrets:main planned files: 1", "source:worktree planned "},
		noDB: {"runtime:main planned Compose, compose.yaml; 1 service: web", "source:worktree planned ", "storage:uploads planned mounted by web"},
	} {
		r := slopack(t, "inspect", "--project-dir", dir)
		var got []string
		for _, res := range r.report.Resources {
			got = append(got, res.ID+" "+res.Status+" "+res.Summary)
		}
		if r.exit != reporting.ExitOK || len(r.report.ManualActions) != 0 || strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: exit %d, resources\n%s\n%s", dir, r.exit, strings.Join(got, "\n"), r.raw)
		}
	}
	if _, err := os.Lstat(filepath.Join(noDB, ".slopack")); err == nil {
		t.Error("inspect created the state directory")
	}
}

// TestEndToEnd snapshots the Compose + PostgreSQL fixture, verifies the
// archive, restores it into a new directory, and starts the restored project
// by hand. It needs the postgres:17-alpine image and SLOPACK_DOCKER_TESTS=1.
func TestEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	src := unique(t, "slopack-e2e-")
	copyFixture(t, fixture, src)
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait", "db")
	seed, err := os.ReadFile(filepath.Join(src, "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dockerCompose(t, src, string(seed), "exec", "-T", "db", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-f", "-")
	dockerCompose(t, src, "", "up", "--detach", "--wait")

	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(id.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "app.slopack")

	snap := slopack(t, "snapshot", "--project-dir", src, "--output", archivePath, "--recipients-file", recipients)
	if snap.exit != reporting.ExitOK || snap.report.SnapshotID == "" {
		t.Fatalf("snapshot exit %d: %s", snap.exit, snap.raw)
	}
	if v := slopack(t, "verify", archivePath, "--identity", identity); v.exit != reporting.ExitOK || v.report.SnapshotID != snap.report.SnapshotID {
		t.Fatalf("verify exit %d: %s", v.exit, v.raw)
	}

	// A quiesced snapshot stops app and starts the same container again; db
	// keeps running for its dump.
	started := func(svc string) string {
		id := dockerCompose(t, src, "", "ps", "--quiet", svc)
		return dockerOutput(t, "inspect", "--format", "{{.Id}} {{.State.StartedAt}}", id)
	}
	app, db := started("app"), started("db")
	quiesced := filepath.Join(t.TempDir(), "quiesced.slopack")
	q := slopack(t, "snapshot", "--project-dir", src, "--output", quiesced, "--recipients-file", recipients, "--consistency", "quiesced")
	if q.exit != reporting.ExitOK {
		t.Fatalf("quiesced snapshot exit %d: %s", q.exit, q.raw)
	}
	appAfter := started("app")
	if strings.Fields(appAfter)[0] != strings.Fields(app)[0] || appAfter == app || started("db") != db {
		t.Errorf("app %s -> %s, db %s -> %s", app, appAfter, db, started("db"))
	}
	if running := dockerCompose(t, src, "", "ps", "--status", "running", "--services"); running != "app\ndb" && running != "db\napp" {
		t.Errorf("running after the snapshot: %q", running)
	}
	qm := manifestOf(t, quiesced, id)
	for _, r := range qm.Resources {
		switch {
		case r.ID == "database:main" && (r.Engine == nil || r.Engine.Name != "postgresql" || !strings.HasPrefix(r.Engine.Version, "17.")):
			t.Errorf("engine = %+v", r.Engine)
		case r.Kind == "runtime" && (r.Environment == nil || len(r.Environment.Images) != 2 || r.Environment.Dependencies != "lockfile"):
			t.Errorf("environment = %+v", r.Environment)
		}
	}
	cons := qm.Consistency
	if cons == nil || cons.Mode != "quiesced" || !cons.Resumed || len(cons.Runtimes) != 1 ||
		!slices.Equal(cons.Runtimes[0].Stopped, []string{"app"}) || !slices.Equal(cons.Runtimes[0].Running, []string{"db"}) {
		t.Errorf("consistency = %+v", cons)
	}

	dst := unique(t, "slopack-e2e-restored-")
	down(t, dst)
	if r := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity); r.exit != reporting.ExitBlocked {
		t.Fatalf("restore without approval exit %d: %s", r.exit, r.raw)
	}
	dry := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--dry-run")
	if dry.exit != reporting.ExitOK || dry.report.PlanID == "" {
		t.Fatalf("dry run exit %d: %s", dry.exit, dry.raw)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Fatal("the dry run created the target")
	}
	r := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID)
	if r.exit != reporting.ExitOK {
		t.Fatalf("restore exit %d: %s", r.exit, r.raw)
	}

	for name, mode := range map[string]fs.FileMode{".env": 0o600, "scripts/seed.sh": 0o755, "compose.yaml": 0o644, ".slopack.yaml": 0o644} {
		info, err := os.Stat(filepath.Join(dst, name))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v; want mode %v", name, info, err, mode)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, ".slopack", "operation.jsonl")); err == nil {
		t.Error("the journal was left behind")
	}
	if running := dockerCompose(t, dst, "", "ps", "--status", "running", "--quiet"); running != "" {
		t.Errorf("restore left services running: %s", running)
	}

	// Started by hand, the restored project sees the restored data.
	dockerCompose(t, dst, "", "up", "--detach", "--wait")
	names := dockerCompose(t, dst, "", "exec", "-T", "db", "psql", "-U", "app", "-d", "app", "-tAc", "select string_agg(name, ',' order by id) from items")
	if names != "tea,café,чай" {
		t.Errorf("restored rows = %q", names)
	}

	// With --start, the restore leaves the project running; app is healthy
	// only if it reads the restored rows.
	started2 := unique(t, "slopack-e2e-started-")
	down(t, started2)
	dry = slopack(t, "restore", archivePath, "--target", started2, "--identity", identity, "--start", "--dry-run")
	if s := slopack(t, "restore", archivePath, "--target", started2, "--identity", identity, "--start", "--approve", dry.report.PlanID); s.exit != reporting.ExitOK {
		t.Fatalf("restore --start exit %d: %s", s.exit, s.raw)
	}
	if running := dockerCompose(t, started2, "", "ps", "--status", "running", "--services"); running != "app\ndb" && running != "db\napp" {
		t.Errorf("running after restore --start: %q", running)
	}

	// verify --level boot starts the archive in a sandbox, where app is
	// healthy only if it reads the restored rows, and removes it all.
	sandboxed := func() []string {
		var out []string
		for _, ls := range [][]string{
			{"container", "ls", "--all", "--format", "{{.Names}}"},
			{"network", "ls", "--format", "{{.Name}}"},
			{"volume", "ls", "--format", "{{.Name}}"},
		} {
			for _, n := range strings.Fields(dockerOutput(t, ls...)) {
				if strings.HasPrefix(n, "slopack-verify-") {
					out = append(out, ls[0]+" "+n)
				}
			}
		}
		return out
	}
	dry = slopack(t, "verify", archivePath, "--identity", identity, "--level", "boot", "--dry-run")
	if dry.report.PlanID == "" {
		t.Fatalf("verify --level boot --dry-run: %s", dry.raw)
	}
	b := slopack(t, "verify", archivePath, "--identity", identity, "--level", "boot", "--approve", dry.report.PlanID)
	if b.exit != reporting.ExitOK || b.report.AchievedLevel != string(reporting.LevelBoot) {
		t.Fatalf("verify --level boot exit %d: %s", b.exit, b.raw)
	}
	if left := sandboxed(); len(left) > 0 {
		t.Errorf("verify left %v", left)
	}

	// At the application level, the checks of the fixture's config run in
	// the sandbox: an HTTP request from the helper image, a command in app,
	// and a query of the restored rows.
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })
	dry = slopack(t, "verify", archivePath, "--identity", identity, "--level", "application", "--dry-run")
	a := slopack(t, "verify", archivePath, "--identity", identity, "--level", "application", "--approve", dry.report.PlanID)
	if a.exit != reporting.ExitOK || a.report.AchievedLevel != string(reporting.LevelApplication) || len(a.report.Checks) != 7 {
		t.Fatalf("verify --level application exit %d: %s", a.exit, a.raw)
	}
	if left := sandboxed(); len(left) > 0 {
		t.Errorf("verify left %v", left)
	}

	// snapshot --verify checks the new archive in the sandbox and writes its
	// first attestation; a verify at another level adds a second.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SLOPACK_REQUIRE_SIGNATURE", "")
	key, signers := sshKey(t)
	attested := filepath.Join(t.TempDir(), "attested.slopack")
	sv := slopack(t, "snapshot", "--project-dir", src, "--output", attested, "--recipients-file", recipients,
		"--verify", "boot", "--identity", identity, "--sign-key", key+".pub", "--detached-signature")
	if sv.exit != reporting.ExitOK || sv.report.AchievedLevel != string(reporting.LevelBoot) ||
		len(sv.report.Attestations) != 1 || !sv.report.Attestations[0].New || sv.report.Attestations[0].Level != "boot" {
		t.Fatalf("snapshot --verify boot exit %d: %s", sv.exit, sv.raw)
	}
	dry = slopack(t, "verify", attested, "--identity", identity, "--level", "application", "--dry-run")
	a = slopack(t, "verify", attested, "--identity", identity, "--level", "application", "--approve", dry.report.PlanID,
		"--attest", "--sign-key", key, "--allowed-signers", signers, "--require-signature")
	if a.exit != reporting.ExitOK || len(a.report.Attestations) != 2 || a.report.FileSignature == nil || a.report.FileSignature.Status != "signed" {
		t.Fatalf("verify --attest exit %d: %s", a.exit, a.raw)
	}
	for i, level := range []string{"boot", "application"} {
		if at := a.report.Attestations[i]; at.Status != "signed" || at.Level != level || at.New != (i == 1) {
			t.Errorf("attestation %d: %+v", i, at)
		}
	}
	if left := sandboxed(); len(left) > 0 {
		t.Errorf("verify left %v", left)
	}

	// A target named like the source would share its Compose project.
	clash := filepath.Join(t.TempDir(), filepath.Base(src))
	dry = slopack(t, "restore", archivePath, "--target", clash, "--identity", identity, "--dry-run")
	c := slopack(t, "restore", archivePath, "--target", clash, "--identity", identity, "--approve", dry.report.PlanID)
	if c.exit != reporting.ExitBlocked || len(c.report.Blockers) != 1 || c.report.Blockers[0].Code != "compose.project_exists" {
		t.Fatalf("restore over the source project exit %d: %s", c.exit, c.raw)
	}
	if got := dockerCompose(t, src, "", "exec", "-T", "db", "psql", "-U", "app", "-d", "app", "-tAc", "select count(*) from items"); got != "3" {
		t.Errorf("the source database changed: %q rows", got)
	}
}

// TestPostgresEndToEnd snapshots two PostgreSQL servers, one keeping its data
// directory in a bind mount in the project, and restores them. Had the bind
// mount been captured as source, the restored server would start with data,
// and restoring into it would be blocked. It needs the postgres:17-alpine and
// postgres:18-alpine images and SLOPACK_DOCKER_TESTS=1; on Docker Desktop,
// TMPDIR must be a shared directory.
func TestPostgresEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	server := func(image, db, data string) string {
		return fmt.Sprintf(`    image: %s
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: example
      POSTGRES_DB: %s
      RO_PASSWORD: ${RO_PASSWORD}
    volumes: ["%s"]
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1", "-U", "app", "-d", "%s"]
      interval: 1s
      retries: 30
`, image, db, data, db)
	}
	// The server's files in the bind mount belong to its user, so only a
	// container can remove them.
	wipe := func(dir string) {
		// The cleanup container can recreate the project's default network
		// after the database has been stopped. Remove that network last.
		down(t, dir)
		t.Cleanup(func() {
			_ = (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(), platform.Command{Path: "docker", Args: []string{
				"compose", "--project-directory", dir, "run", "--rm", "--no-deps", "-T", "--entrypoint", "rm", "db", "-rf", "/var/lib/postgresql/data"}})
		})
	}
	src := unique(t, "slopack-pg-")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	putProjectFile(t, src, "notes", "original")
	first := slopack(t, "checkpoint", "full", "--project-dir", src)
	if first.exit != 0 {
		t.Fatal(first.raw)
	}
	for name, data := range map[string]string{
		"compose.yaml": "services:\n  db:\n" + server("postgres:17-alpine", "app", "./pgdata:/var/lib/postgresql/data") +
			"  analytics:\n" + server("postgres:18-alpine", "events", "events:/var/lib/postgresql") + "volumes:\n  events:\n",
		".slopack.yaml": `config_version: 1
project: pg
runtime:
  adapter: runtime.compose
resources:
  - {id: "database:main", kind: database, adapter: db.postgresql, required: true, config: {service: db, user: app, passwords: {ro: RO_PASSWORD}}}
  - {id: "database:analytics", kind: database, adapter: db.postgresql, required: true, config: {service: analytics, user: app}}
secrets:
  files: [.env]
`,
		".env": "RO_PASSWORD=s3cret\n",
	} {
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wipe(src)
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait")
	dockerCompose(t, src, `create role ro login password 's3cret';
create table items (id int primary key, name text); insert into items values (1, 'tea'), (2, 'чай');
grant select on items to ro;`, "exec", "-T", "db", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-f", "-")
	dockerCompose(t, src, `create database extra; \c events
create table hits (n int); insert into hits select generate_series(1, 100);`,
		"exec", "-T", "analytics", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "events", "-f", "-")

	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(id.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "pg.slopack")
	snap := slopack(t, "snapshot", "--project-dir", src, "--output", archivePath, "--recipients-file", recipients)
	// The PG18 parent volume can hold files beside PGDATA.
	if snap.exit != reporting.ExitPartial || !strings.Contains(snap.raw, `"compose.not_captured"`) || !strings.Contains(snap.raw, `"compose.database_bind_mount"`) {
		t.Fatalf("snapshot exit %d: %s", snap.exit, snap.raw)
	}

	partial := slopack(t, "checkpoint", "mixed volume", "--project-dir", src)
	if partial.exit != reporting.ExitPartial || !strings.Contains(partial.raw, "compose.not_captured") {
		t.Fatal(partial.raw)
	}
	if preview := slopack(t, "prune", "--dry-run", "--project-dir", src); preview.exit != 0 || len(preview.report.Checkpoints) != 0 {
		t.Fatal(preview.raw)
	}
	if del := slopack(t, "prune", "--delete", first.report.Checkpoints[0].ID, "--project-dir", src); del.exit != reporting.ExitBlocked {
		t.Fatal(del.raw)
	}
	dst := unique(t, "slopack-pg-restored-")
	wipe(dst)
	down(t, dst)
	dry := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--dry-run")
	r := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID)
	if r.exit != reporting.ExitPartial || !strings.Contains(r.raw, `"compose.not_captured"`) {
		t.Fatalf("restore exit %d: %s", r.exit, r.raw)
	}
	dockerCompose(t, dst, "", "up", "--detach", "--wait")
	if got := dockerCompose(t, dst, "", "exec", "-T", "db", "sh", "-c",
		`PGPASSWORD="$RO_PASSWORD" psql -X -h "$(hostname -i)" -U ro -d app -tAc "select string_agg(name, ',' order by id) from items"`); got != "tea,чай" {
		t.Errorf("rows read as ro = %q", got)
	}
	if got := dockerCompose(t, dst, "", "exec", "-T", "analytics", "psql", "-U", "app", "-d", "events", "-tAc",
		"select (select count(*) from hits), (select count(*) from pg_database where datname = 'extra')"); got != "100|1" {
		t.Errorf("analytics = %q", got)
	}
}

// loadHelper builds the helper image with tools/helperimage and loads its
// image for the daemon's architecture as slopack-helper:e2e. docker load
// reads an OCI layout only with a Docker manifest.json beside it.
func loadHelper(t *testing.T) string {
	t.Helper()
	layout := filepath.Join(t.TempDir(), "layout")
	if out, err := exec.Command("go", "run", "../../tools/helperimage", "-out", layout, "-check").CombinedOutput(); err != nil {
		t.Fatalf("helperimage: %v\n%s", err, out)
	}
	arch, err := exec.Command("docker", "version", "--format", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	type descriptor struct {
		Digest   string `json:"digest"`
		Platform struct {
			Architecture string `json:"architecture"`
		} `json:"platform"`
	}
	blob := func(d string, v any) {
		b, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(d, "sha256:")))
		if err == nil {
			err = json.Unmarshal(b, v)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var top, index struct{ Manifests []descriptor }
	b, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil || json.Unmarshal(b, &top) != nil {
		t.Fatalf("index.json: %v", err)
	}
	blob(top.Manifests[0].Digest, &index)
	i := slices.IndexFunc(index.Manifests, func(d descriptor) bool { return d.Platform.Architecture == strings.TrimSpace(string(arch)) })
	if i < 0 {
		t.Fatalf("no image for %s", arch)
	}
	var m struct {
		Config descriptor
		Layers []descriptor
	}
	blob(index.Manifests[i].Digest, &m)
	path := func(d descriptor) string { return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:") }
	const tag = "slopack-helper:e2e"
	manifest, _ := json.Marshal([]map[string]any{{"Config": path(m.Config), "RepoTags": []string{tag}, "Layers": []string{path(m.Layers[0])}}})

	archivePath := filepath.Join(t.TempDir(), "helper.tar")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	files := map[string][]byte{"manifest.json": manifest}
	for _, d := range []descriptor{m.Config, m.Layers[0]} {
		if files[path(d)], err = os.ReadFile(filepath.Join(layout, filepath.FromSlash(path(d)))); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("docker", "load", "-i", archivePath).CombinedOutput(); err != nil {
		t.Fatalf("docker load: %v\n%s", err, out)
	}
	return tag
}

// TestVolumeEndToEnd snapshots a project whose service keeps files in a
// named volume, restores it, and checks the restored volume through the
// restored project. It needs the busybox:1.37 image and SLOPACK_DOCKER_TESTS=1.
func TestVolumeEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	helperImage = loadHelper(t)
	t.Cleanup(func() { helperImage = "" })

	src := unique(t, "slopack-volume-")
	copyFixture(t, noDB, src)
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait")
	dockerCompose(t, src, "", "exec", "-T", "web", "sh", "-euc", `cd /uploads
mkdir d && printf hi > d/a.txt && chmod 640 d/a.txt && chown 1000:1001 d/a.txt
ln d/a.txt hard && ln -s d/a.txt link && printf x > 'чай.txt'
mkfifo fifo && printf y > tool && chmod 4755 tool && chmod 700 d`)

	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(id.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "app.slopack")
	snap := slopack(t, "snapshot", "--project-dir", src, "--output", archivePath, "--recipients-file", recipients)
	var warnings []string
	for _, w := range snap.report.Warnings {
		if w.Code != "snapshot.no_context" {
			warnings = append(warnings, w.Code)
		}
	}
	if snap.exit != reporting.ExitOK || !slices.Equal(warnings, []string{"volume.special_files", "volume.setid_removed"}) {
		t.Fatalf("snapshot exit %d: %s", snap.exit, snap.raw)
	}

	dst := unique(t, "slopack-volume-restored-")
	down(t, dst)
	dry := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--dry-run")
	if r := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID); r.exit != reporting.ExitOK {
		t.Fatalf("restore exit %d: %s", r.exit, r.raw)
	}
	dockerCompose(t, dst, "", "up", "--detach", "--wait")
	got := dockerCompose(t, dst, "", "exec", "-T", "web", "sh", "-euc",
		`cd /uploads && find . | sort | while read -r f; do stat -c '%n %F %a %u:%g %h' "$f"; done; readlink link; cat d/a.txt`)
	want := strings.Join([]string{
		". directory 755 0:0 3",
		"./d directory 700 0:0 2",
		"./d/a.txt regular file 640 1000:1001 2",
		"./hard regular file 640 1000:1001 2",
		"./link symbolic link 777 0:0 1",
		"./tool regular file 755 0:0 1",
		"./чай.txt regular file 644 0:0 1",
		"d/a.txt",
		"hi",
	}, "\n")
	if got != want {
		t.Errorf("restored volume\n%s\nwant\n%s", got, want)
	}
}

// TestImagesEndToEnd snapshots a project whose image was built on the
// machine, removes the image, and restores it: a snapshot without images is
// blocked before the target is written, and one with images loads the image
// under the restored project's name. It needs SLOPACK_DOCKER_TESTS=1.
// TestWithoutConfigEndToEnd takes the PostgreSQL fixture without its
// .slopack.yaml: the database of the compose file is captured all the same.
func TestWithoutConfigEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	src := unique(t, "slopack-noconfig-")
	copyFixture(t, fixture, src)
	if err := os.Remove(filepath.Join(src, ".slopack.yaml")); err != nil {
		t.Fatal(err)
	}
	down(t, src)
	dockerCompose(t, src, "", "up", "--detach", "--wait", "db")
	seed, err := os.ReadFile(filepath.Join(src, "seed.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dockerCompose(t, src, string(seed), "exec", "-T", "db", "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-f", "-")

	r := slopack(t, "inspect", "--project-dir", src)
	var got []string
	for _, res := range r.report.Resources {
		got = append(got, res.ID+" "+res.Summary)
	}
	if r.exit != reporting.ExitOK || len(r.report.ManualActions) != 0 || !slices.Contains(got, "database:db PostgreSQL, service db, from the compose file") {
		t.Fatalf("inspect exit %d: %s", r.exit, r.raw)
	}

	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(id.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "app.slopack")
	if s := slopack(t, "snapshot", "--project-dir", src, "--output", archivePath, "--recipients-file", recipients); s.exit != reporting.ExitOK || len(s.report.ManualActions) != 0 {
		t.Fatalf("snapshot exit %d: %s", s.exit, s.raw)
	}
	dst := unique(t, "slopack-noconfig-restored-")
	down(t, dst)
	dry := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--dry-run")
	if s := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID); s.exit != reporting.ExitOK {
		t.Fatalf("restore exit %d: %s", s.exit, s.raw)
	}
	dockerCompose(t, dst, "", "up", "--detach", "--wait", "db")
	if names := dockerCompose(t, dst, "", "exec", "-T", "db", "psql", "-U", "app", "-d", "app", "-tAc", "select string_agg(name, ',' order by id) from items"); names != "tea,café,чай" {
		t.Errorf("restored rows = %q", names)
	}
}

// TestComposeSelectionEndToEnd takes a project started with an override
// file, an env file, and a profile, without telling slopack any of them:
// the snapshot takes the running stack, and the restore says how to start it.
func TestComposeSelectionEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	src := unique(t, "slopack-select-")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"compose.yaml": "services:\n  web:\n    image: busybox:1.37\n    command: [sleep, \"600\"]\n" +
			"  dbg:\n    image: busybox:1.37\n    command: [sleep, \"600\"]\n    profiles: [debug]\n",
		"compose.prod.yaml": "services:\n  web:\n    environment:\n      MODE: ${MODE}\n",
		"compose.dev.yaml":  "services:\n  web:\n    environment:\n      MODE: dev\n",
		".env.prod":         "MODE=prod\n",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := filepath.Base(src)
	t.Cleanup(func() {
		_ = (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(), platform.Command{
			Path: "docker", Args: []string{"compose", "-p", name, "down", "--timeout", "0"}})
	})
	dockerCompose(t, src, "", "-p", name, "-f", filepath.Join(src, "compose.yaml"), "-f", filepath.Join(src, "compose.prod.yaml"),
		"--env-file", filepath.Join(src, ".env.prod"), "--profile", "debug", "up", "--detach", "--wait")

	r := slopack(t, "inspect", "--project-dir", src)
	summaries := map[string]string{}
	for _, res := range r.report.Resources {
		summaries[res.ID] = res.Summary
	}
	if r.exit != reporting.ExitOK ||
		summaries["runtime:main"] != "Compose, compose.yaml + compose.prod.yaml, env file .env.prod, profile debug, from the running stack; 2 services: dbg, web" ||
		summaries["secrets:main"] != "files: 1" {
		t.Fatalf("inspect exit %d: %v\n%s", r.exit, summaries, r.raw)
	}
	if r := slopack(t, "inspect", "--project-dir", src, "--compose-file", "compose.yaml", "--compose-file", "compose.dev.yaml"); !slices.Contains(codesOf(r), "compose.stack_mismatch") {
		t.Errorf("other files than the running stack: %s", r.raw)
	}

	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(id.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "app.slopack")
	if s := slopack(t, "snapshot", "--project-dir", src, "--output", archivePath, "--recipients-file", recipients); s.exit != reporting.ExitOK {
		t.Fatalf("snapshot exit %d: %s", s.exit, s.raw)
	}

	dst := unique(t, "slopack-select-restored-")
	down(t, dst)
	dry := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--dry-run")
	s := slopack(t, "restore", archivePath, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID)
	start := ""
	for _, w := range s.report.Warnings {
		if w.Code == "compose.start_command" {
			start = w.Message
		}
	}
	if s.exit != reporting.ExitOK || !strings.HasSuffix(start, "docker compose -f compose.yaml -f compose.prod.yaml --env-file .env.prod --profile debug up --detach") {
		t.Fatalf("restore exit %d: %s", s.exit, s.raw)
	}
	if info, err := os.Stat(filepath.Join(dst, ".env.prod")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("restored env file: %v, %v", info, err)
	}

	dry = slopack(t, "verify", archivePath, "--identity", identity, "--level", "boot", "--dry-run")
	if v := slopack(t, "verify", archivePath, "--identity", identity, "--level", "boot", "--approve", dry.report.PlanID); v.exit != reporting.ExitOK || v.report.AchievedLevel != "boot" {
		t.Errorf("verify exit %d: %s", v.exit, v.raw)
	}
}

func TestImagesEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	docker := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := (platform.Exec{Redactor: &policy.Redactor{}}).Run(context.Background(),
			platform.Command{Path: "docker", Args: args, Stdout: &out})
		return strings.TrimSpace(out.String()), err
	}
	src := unique(t, "slopack-images-")
	for name, data := range map[string]string{
		"compose.yaml": "services:\n  web:\n    build: .\n",
		"Dockerfile":   "FROM scratch\nCOPY hello /hello\n",
		"hello":        "hi\n",
	} {
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	built := filepath.Base(src) + "-web"
	t.Cleanup(func() { _, _ = docker("image", "rm", "--force", built) })
	dockerCompose(t, src, "", "build")
	id, err := docker("image", "inspect", "--format", "{{.Id}}", built)
	if err != nil {
		t.Fatal(err)
	}

	keys := t.TempDir()
	key, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipients := filepath.Join(keys, "key.txt"), filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(identity, []byte(key.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recipients, []byte(key.Recipient().String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	standard, withImages := filepath.Join(t.TempDir(), "standard.slopack"), filepath.Join(t.TempDir(), "images.slopack")
	s := slopack(t, "snapshot", "--project-dir", src, "--output", standard, "--recipients-file", recipients)
	if s.exit != reporting.ExitOK || len(s.report.Warnings) != 2 || s.report.Warnings[1].Code != "compose.image_unpinned" {
		t.Fatalf("snapshot without images exit %d: %s", s.exit, s.raw)
	}
	p := slopack(t, "snapshot", "--project-dir", src, "--output", withImages, "--recipients-file", recipients, "--offline")
	if p.exit != reporting.ExitOK || len(p.report.Warnings) != 1 || p.report.Warnings[0].Code != "snapshot.no_context" {
		t.Fatalf("snapshot with images exit %d: %s", p.exit, p.raw)
	}
	if _, err := docker("image", "rm", built); err != nil {
		t.Fatal(err)
	}

	dst := unique(t, "slopack-images-restored-")
	t.Cleanup(func() { _, _ = docker("image", "rm", filepath.Base(dst)+"-web") })
	r := slopack(t, "restore", standard, "--target", dst, "--identity", identity, "--dry-run")
	if r.exit != reporting.ExitBlocked || len(r.report.Blockers) != 1 || r.report.Blockers[0].Code != "compose.image_missing" {
		t.Fatalf("dry run of the snapshot without images exit %d: %s", r.exit, r.raw)
	}
	dry := slopack(t, "restore", withImages, "--target", dst, "--identity", identity, "--dry-run")
	if r := slopack(t, "restore", withImages, "--target", dst, "--identity", identity, "--approve", dry.report.PlanID); r.exit != reporting.ExitOK {
		t.Fatalf("restore exit %d: %s", r.exit, r.raw)
	}
	if got, err := docker("image", "inspect", "--format", "{{.Id}}", filepath.Base(dst)+"-web"); err != nil || got != id {
		t.Errorf("restored image %q, %v; want %s", got, err, id)
	}
}

// TestSignedEndToEnd signs a snapshot with an ssh-keygen key and checks it
// against an allowed signers file. It needs ssh-keygen, not Docker.
func TestSignedEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SLOPACK_REQUIRE_SIGNATURE", "")
	key, signers := sshKey(t)
	keys := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(keys, "key.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := unique(t, "slopack-signed-")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	signed, unsigned := filepath.Join(t.TempDir(), "signed.slopack"), filepath.Join(t.TempDir(), "unsigned.slopack")
	for path, extra := range map[string][]string{
		signed:   {"--sign-key", key + ".pub", "--detached-signature", "--verify", "integrity", "--identity", identity},
		unsigned: nil,
	} {
		snap := slopack(t, append([]string{"snapshot", "--project-dir", src, "--output", path, "--recipient", id.Recipient().String()}, extra...)...)
		if snap.exit != reporting.ExitOK {
			t.Fatalf("snapshot exit %d: %s", snap.exit, snap.raw)
		}
		if extra != nil && (snap.report.AchievedLevel != "integrity" || snap.report.FileSignature == nil || snap.report.FileSignature.Status != "unknown_signer") {
			t.Errorf("snapshot --verify: %s", snap.raw)
		}
	}
	if v := slopack(t, "verify", signed, "--identity", identity, "--allowed-signers", signers); v.report.FileSignature == nil || v.report.FileSignature.Status != "signed" {
		t.Errorf("file signature: %s", v.raw)
	}
	if v := slopack(t, "verify", signed, "--identity", identity, "--attest"); v.exit != reporting.ExitInput {
		t.Errorf("--attest at the integrity level exit %d: %s", v.exit, v.raw)
	}
	if !strings.Contains(manifestOfRaw(t, signed, id), "-----BEGIN SSH SIGNATURE-----") {
		t.Error("the archive holds no signature")
	}

	for _, tc := range []struct {
		name    string
		args    []string
		exit    int
		status  string
		warning string
		blocker string
	}{
		{"trusted", []string{signed, "--allowed-signers", signers, "--require-signature"}, reporting.ExitOK, "signed", "", ""},
		{"unknown", []string{signed}, reporting.ExitOK, "unknown_signer", "trust.unknown_signer", ""},
		{"unknown required", []string{signed, "--require-signature"}, reporting.ExitBlocked, "unknown_signer", "", "trust.signature_required"},
		{"unsigned", []string{unsigned, "--allowed-signers", signers}, reporting.ExitOK, "unsigned", "", ""},
		{"unsigned required", []string{unsigned, "--allowed-signers", signers, "--require-signature"}, reporting.ExitBlocked, "unsigned", "", "trust.signature_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := slopack(t, append([]string{"verify", "--identity", identity}, tc.args...)...)
			var sig struct {
				Signature struct {
					Status     string `json:"status"`
					Principals string `json:"principals"`
				} `json:"signature"`
			}
			_ = json.Unmarshal([]byte(v.raw), &sig)
			codes := func(issues []struct {
				Code string `json:"code"`
			}) string {
				var c []string
				for _, i := range issues {
					c = append(c, i.Code)
				}
				return strings.Join(c, ",")
			}
			if v.exit != tc.exit || sig.Signature.Status != tc.status || strings.Join(codesOf(v), ",") != tc.warning || codes(v.report.Blockers) != tc.blocker {
				t.Errorf("exit %d: %s", v.exit, v.raw)
			}
			if tc.status == "signed" && sig.Signature.Principals != "alice@example.com" {
				t.Errorf("principals %q", sig.Signature.Principals)
			}
		})
	}

	dst := unique(t, "slopack-signed-restored-")
	r := slopack(t, "restore", unsigned, "--target", dst, "--identity", identity, "--require-signature")
	if r.exit != reporting.ExitBlocked {
		t.Fatalf("restore exit %d: %s", r.exit, r.raw)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Error("a refused restore wrote the target")
	}
}

// manifestOfRaw returns the manifest and signature entries of an archive.
func manifestOfRaw(t *testing.T, path string, id age.Identity) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	x, err := archive.Extract(f, []age.Identity{id}, t.TempDir(), archive.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return string(x.ManifestData) + string(x.Signature)
}

// sshKey makes an SSH key, and an allowed signers file that trusts it as
// alice@example.com.
func sshKey(t *testing.T) (key, signers string) {
	t.Helper()
	keys := t.TempDir()
	key = filepath.Join(keys, "id_ed25519")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	signers = filepath.Join(keys, "allowed_signers")
	if err := os.WriteFile(signers, []byte("alice@example.com "+string(pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	return key, signers
}

// TestRecipeEndToEnd snapshots the stack fixtures, which run without
// Docker, and verifies them with their application checks, from the
// registries and with --offline from the archive alone: in the sandbox,
// built from tools/recipesandbox, if Docker is there, and with --offline
// on the host too, behind a proxy that answers nothing and with a home
// whose package caches are empty. It needs mise, sqlite3, Poetry through
// mise, and the network.
func TestRecipeEndToEnd(t *testing.T) {
	if os.Getenv("SLOPACK_RECIPE_TESTS") != "1" {
		t.Skip("set SLOPACK_RECIPE_TESTS=1 to run with mise and the network")
	}
	var sandbox string
	if exec.Command("docker", "version").Run() == nil {
		sandbox = "slopack-recipe-sandbox:e2e"
		if out, err := exec.Command("docker", "build", "--quiet", "--tag", sandbox, "../../tools/recipesandbox").CombinedOutput(); err != nil {
			t.Fatalf("docker build: %v\n%s", err, out)
		}
		recipeSandboxImage = sandbox
		t.Cleanup(func() { recipeSandboxImage = "" })
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SLOPACK_REQUIRE_SIGNATURE", "")
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(t.TempDir(), "key.txt")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	approved := func(args ...string) result {
		t.Helper()
		dry := slopack(t, append(args, "--dry-run")...)
		if dry.report.PlanID == "" {
			t.Fatalf("%v --dry-run exit %d: %s", args, dry.exit, dry.raw)
		}
		return slopack(t, append(args, "--approve", dry.report.PlanID)...)
	}
	// offline is a home with the tools mise installed, and nothing else.
	offline := func(t *testing.T) string {
		h := t.TempDir()
		// virtualenv leaves read-only files in its cache, which TempDir
		// cannot remove.
		t.Cleanup(func() {
			_ = filepath.WalkDir(h, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.Type()&fs.ModeSymlink == 0 {
					_ = os.Chmod(p, 0o700)
				}
				return nil
			})
		})
		for name, content := range map[string]string{
			".npmrc":             "registry=http://127.0.0.1:9/\n",
			".local/share/.keep": "",
		} {
			p := filepath.Join(h, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join(home, ".local", "share", "mise"), filepath.Join(h, ".local", "share", "mise")); err != nil {
			t.Fatal(err)
		}
		// mise looks in its cache, such as pyenv's build definitions for
		// Python, even for tools it has installed.
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(home, filepath.Join(cache, "mise"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(h, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, rel), filepath.Join(h, rel)); err != nil {
			t.Fatal(err)
		}
		return h
	}

	for _, name := range []string{"next-sqlite", "express-yarn-sqlite", "express-yarn1-sqlite", "fastapi-sqlite", "fastapi-poetry-sqlite"} {
		t.Run(name, func(t *testing.T) {
			src := unique(t, "slopack-"+name+"-")
			copyFixture(t, "../../tests/fixtures/"+name, src)
			seed, err := os.ReadFile(filepath.Join(src, "seed.sql"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sqlite3", filepath.Join(src, "data", "app.db"))
			cmd.Stdin = bytes.NewReader(seed)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("sqlite3: %v: %s", err, out)
			}

			archives := map[string]string{}
			for _, mode := range []string{"lockfile", "offline"} {
				archivePath := filepath.Join(t.TempDir(), mode+".slopack")
				archives[mode] = archivePath
				args := []string{"snapshot", "--project-dir", src, "--output", archivePath, "--recipient", id.Recipient().String()}
				if mode == "offline" {
					args = append(args, "--offline")
				}
				if snap := slopack(t, args...); snap.exit != reporting.ExitOK {
					t.Fatalf("%s snapshot exit %d: %s", mode, snap.exit, snap.raw)
				}
				m := manifestOf(t, archivePath, id)
				for _, r := range m.Resources {
					switch {
					case r.ID == "runtime:main" && (r.Environment == nil || string(r.Environment.Dependencies) != mode || len(r.Environment.Toolchains) == 0):
						t.Errorf("%s environment = %+v", mode, r.Environment)
					case r.ID == "database:main" && (r.Engine == nil || r.Engine.Name != "sqlite" || len(r.DependsOn) != 0):
						t.Errorf("database = %+v", r)
					}
				}

				// The sandbox installs an --offline archive without the
				// network, and refuses one fetched for macOS.
				if sandbox != "" && mode == "offline" && runtime.GOOS != "linux" {
					dry := slopack(t, "verify", archivePath, "--identity", identity, "--level", "application", "--dry-run")
					if len(dry.report.Blockers) != 1 || dry.report.Blockers[0].Code != "recipe.other_platform" {
						t.Fatalf("verify of an --offline archive from %s: %s", runtime.GOOS, dry.raw)
					}
				} else if sandbox != "" {
					v := approved("verify", archivePath, "--identity", identity, "--level", "application")
					if v.exit != reporting.ExitOK || v.report.AchievedLevel != "application" || slices.Contains(codesOf(v), "recipe.not_isolated") {
						t.Fatalf("%s verify exit %d: %s", mode, v.exit, v.raw)
					}
				}
				// On the host, which the lockfile verify leaves with the
				// tools the --offline one needs, Poetry reads no registry from the home, so a
				// proxy that answers nothing keeps every package manager off
				// the network.
				proxies := map[string]string{}
				if mode == "offline" {
					t.Setenv("HOME", offline(t))
					for _, p := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
						proxies[p] = os.Getenv(p)
						t.Setenv(p, "http://127.0.0.1:9")
					}
				}
				v := approved("verify", archivePath, "--identity", identity, "--level", "application", "--on-host")
				t.Setenv("HOME", home)
				for p, old := range proxies {
					t.Setenv(p, old)
				}
				if v.exit != reporting.ExitOK || v.report.AchievedLevel != "application" || !slices.Contains(codesOf(v), "recipe.not_isolated") {
					t.Fatalf("%s verify --on-host exit %d: %s", mode, v.exit, v.raw)
				}
			}

			// restore --start leaves the application running, and records
			// its process group.
			dst := unique(t, "slopack-"+name+"-restored-")
			if r := approved("restore", archives["lockfile"], "--target", dst, "--identity", identity, "--start"); r.exit != reporting.ExitOK {
				t.Fatalf("restore --start exit %d: %s", r.exit, r.raw)
			}
			b, err := os.ReadFile(filepath.Join(dst, ".slopack", "run", "runtime-main.pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil || !platform.Alive(pid) {
				t.Fatalf("the application is not running: %q, %v", b, err)
			}
			if err := platform.Terminate(pid, true); err != nil {
				t.Error(err)
			}
		})
	}
}
