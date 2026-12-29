package compose

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

// recorder stands in for docker: it records commands, prints config or a
// config naming the project name, and lists the objects in existing, keyed
// by the first argument.
type recorder struct {
	cmds     []platform.Command
	name     string
	config   string
	resolved string
	existing map[string]string
}

func (r *recorder) Run(ctx context.Context, c platform.Command) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.cmds = append(r.cmds, c)
	if c.Stdout == nil {
		return nil
	}
	if slices.Contains(c.Args, "config") && r.resolved != "" && !slices.Contains(c.Args, "--no-env-resolution") {
		_, _ = io.WriteString(c.Stdout, r.resolved)
	} else if slices.Contains(c.Args, "config") && r.config != "" {
		_, _ = io.WriteString(c.Stdout, r.config)
	} else if slices.Contains(c.Args, "config") {
		name := r.name
		if name == "" {
			name = "restored"
		}
		_, _ = fmt.Fprintf(c.Stdout, `{"name":%q,"services":{"db":{}}}`, name)
	} else {
		_, _ = io.WriteString(c.Stdout, r.existing[c.Args[0]])
	}
	return nil
}

func project(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("services: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func newCompose(t *testing.T, opt Options) (*Compose, *recorder) {
	t.Helper()
	rec := &recorder{}
	opt.Runner = rec
	c, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	return c, rec
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestContract(t *testing.T) {
	dir := project(t, "compose.yaml")
	contracttest.Run(t, contracttest.Case{
		New: func(t *testing.T) contracts.Adapter {
			c, _ := newCompose(t, Options{ProjectDir: dir})
			return c
		},
		Project: func(t *testing.T, d string) {
			if err := os.WriteFile(filepath.Join(d, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	})
}

func TestDiscover(t *testing.T) {
	discover := func(dir string, files ...string) ([]domain.Resource, error) {
		c, _ := newCompose(t, Options{ProjectDir: dir, Files: files})
		res, err := c.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
		return res.Resources, err
	}
	if rs, err := discover(project(t)); err != nil || len(rs) != 0 {
		t.Errorf("no compose file: %v, %v", rs, err)
	}
	if rs, err := discover(project(t, "docker-compose.yml")); err != nil || len(rs) != 1 || rs[0].ID != "runtime:main" {
		t.Errorf("one compose file: %v, %v", rs, err)
	}
	_, err := discover(project(t, "compose.yaml", "docker-compose.yml"))
	code(t, err, CodeAmbiguousFiles)
	var de *domain.Error
	errors.As(err, &de)
	if cfg, perr := config.Parse([]byte("config_version: 1\nproject: p\n" + de.ConfigFragment)); perr != nil || cfg.Runtime == nil {
		t.Errorf("fragment %q: %v", de.ConfigFragment, perr)
	}
	if rs, err := discover(project(t, "compose.yaml", "docker-compose.yml"), "compose.yaml"); err != nil || len(rs) != 1 {
		t.Errorf("explicit file resolves ambiguity: %v, %v", rs, err)
	}
	_, err = discover(project(t), "missing.yaml")
	code(t, err, CodeInvalidArgument)
}

func TestCommands(t *testing.T) {
	dir := project(t, "compose.yaml", "compose.override.yaml")
	c, rec := newCompose(t, Options{ProjectDir: dir, Files: []string{"compose.yaml", "compose.override.yaml"}, ProjectName: "slopack-r1"})
	ctx := context.Background()
	var out bytes.Buffer
	if err := c.Exec(ctx, contracts.ServiceCommand{
		Service: "db", Args: []string{"pg_dump", "-Fc", "app"}, Env: map[string]string{"PGPASSWORD": "s3cret"}, Stdout: &out,
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.StartServices(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	if err := c.StopServices(ctx); err != nil {
		t.Fatal(err)
	}

	base := "compose --project-directory " + dir + " -f " + filepath.Join(dir, "compose.yaml") +
		" -f " + filepath.Join(dir, "compose.override.yaml") + " -p slopack-r1 "
	want := []string{
		base + "exec -T -e PGPASSWORD db pg_dump -Fc app",
		base + "up --detach --wait --no-build --pull never db",
		base + "stop",
	}
	for i, cmd := range rec.cmds {
		if got := strings.Join(cmd.Args, " "); cmd.Path != "docker" || got != want[i] {
			t.Errorf("command %d = %s %s\nwant docker %s", i, cmd.Path, got, want[i])
		}
	}
	if rec.cmds[0].Env["PGPASSWORD"] != "s3cret" || rec.cmds[0].Stdout != &out {
		t.Error("exec did not pass the secret through the environment and stdout through")
	}
}

func TestPrepareRuntime(t *testing.T) {
	ctx := context.Background()
	dir := project(t, "compose.yaml")
	c, rec := newCompose(t, Options{ProjectDir: dir})
	if err := c.PrepareRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, cmd := range rec.cmds[1:] {
		got = append(got, strings.Join(cmd.Args, " "))
	}
	label := " --quiet --filter label=com.docker.compose.project=restored"
	want := []string{"ps --all" + label, "volume ls" + label, "network ls" + label}
	if !slices.Equal(got, want) {
		t.Errorf("checks = %q\nwant %q", got, want)
	}

	for _, kind := range []string{"ps", "volume", "network"} {
		c, rec := newCompose(t, Options{ProjectDir: dir})
		rec.existing = map[string]string{kind: "abc123\n"}
		code(t, c.PrepareRuntime(ctx), CodeProjectExists)
		n := len(rec.cmds)
		if err := c.Cleanup(ctx, contracts.CleanupInput{}); err != nil || len(rec.cmds) != n {
			t.Errorf("cleanup of another project's name ran %q, %v", rec.cmds[n:], err)
		}
	}
	c, rec = newCompose(t, Options{ProjectDir: dir})
	rec.name = "x --filter y"
	code(t, c.PrepareRuntime(ctx), CodeInvalidArgument)

	c, rec = newCompose(t, Options{ProjectDir: dir})
	if err := c.PrepareRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	n := len(rec.cmds)
	if err := c.Cleanup(ctx, contracts.CleanupInput{KeepRunning: true}); err != nil || len(rec.cmds) != n {
		t.Errorf("cleanup of a started application ran %q, %v", rec.cmds[n:], err)
	}
}

func TestRestoreUsesCapturedFiles(t *testing.T) {
	ctx := context.Background()
	src := project(t, "compose.yaml", "compose.prod.yaml")
	c, _ := newCompose(t, Options{ProjectDir: src, Files: []string{"compose.yaml", "compose.prod.yaml"}, ProjectName: "orig"})
	res, err := c.Capture(ctx, contracts.CaptureInput{}, &memory{})
	if err != nil {
		t.Fatal(err)
	}
	var meta manifest.Metadata
	if err := meta.Set(res.Metadata); err != nil {
		t.Fatal(err)
	}
	dst := project(t, "compose.yaml", "compose.prod.yaml")
	rec := &recorder{}
	r, err := ForRestore(dst, rec, meta.Decode)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.PrepareRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Cleanup(ctx, contracts.CleanupInput{}); err != nil {
		t.Fatal(err)
	}
	want := "compose --project-directory " + dst + " -f " + filepath.Join(dst, "compose.yaml") +
		" -f " + filepath.Join(dst, "compose.prod.yaml") + " stop"
	if got := strings.Join(rec.cmds[len(rec.cmds)-1].Args, " "); got != want {
		t.Errorf("cleanup ran %s\nwant %s", got, want)
	}
}

func TestRejectsUnsafeInput(t *testing.T) {
	dir := project(t, "compose.yaml")
	c, rec := newCompose(t, Options{ProjectDir: dir})
	ctx := context.Background()
	for _, name := range []string{"DOCKER_HOST", "COMPOSE_FILE", "PATH", "HOME", "1BAD", "A=B"} {
		code(t, c.Exec(ctx, contracts.ServiceCommand{Service: "db", Env: map[string]string{name: "x"}}), CodeInvalidArgument)
	}
	for _, svc := range []string{"", "-p", "--help", "a b"} {
		code(t, c.Exec(ctx, contracts.ServiceCommand{Service: svc}), CodeInvalidArgument)
		code(t, c.StartServices(ctx, svc), CodeInvalidArgument)
	}
	if len(rec.cmds) != 0 {
		t.Errorf("ran %d commands for invalid input", len(rec.cmds))
	}
	_, err := New(Options{ProjectDir: dir, ProjectName: "Has Space"})
	code(t, err, CodeInvalidArgument)
	_, err = New(Options{ProjectDir: dir, Files: []string{"../other/compose.yaml"}})
	code(t, err, CodeInvalidArgument)
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeAmbiguousFiles, CodeDataBindMount, CodeDatabaseVolume, CodeImageConflict, CodeImageDiffers, CodeImageMissing, CodeImagePlatform, CodeImageUnpinned, CodeInvalidArgument, CodeNotCaptured, CodeProjectExists, CodeResourceConflict, CodeUndeclaredDatabase, CodeUnsafe, CodeUnsupportedKey, CodeExternalDatabase, CodeUnsupportedDatabase, CodeRebuildableCache} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

// TestDocker runs against the docker compose of the host. It needs the
// postgres:17-alpine image and SLOPACK_DOCKER_TESTS=1.
func TestDocker(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	dir := t.TempDir()
	const file = `services:
  db:
    image: postgres:17-alpine
    volumes: ["data:/var/lib/postgresql/data"]
    environment:
      POSTGRES_PASSWORD: example
    healthcheck:
      test: ["CMD", "pg_isready", "-U", "postgres"]
      interval: 1s
      retries: 30
volumes:
  data:
`
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "slopack-test-" + hex.EncodeToString(suffix)
	runner := platform.Exec{Redactor: &policy.Redactor{}}
	c, err := New(Options{ProjectDir: dir, ProjectName: name, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t.Cleanup(func() {
		_ = c.run(context.Background(), platform.Command{}, "down", "--volumes", "--timeout", "0")
	})

	if err := c.StartServices(ctx, "db"); err != nil {
		t.Fatal(err)
	}
	// A different project name does not isolate explicit Docker names.
	for _, config := range []string{
		"    container_name: " + name + "-db-1",
		"    volumes: [data:/data]\nvolumes:\n  data:\n    name: " + name + "_data",
		"networks:\n  default:\n    name: " + name + "_default",
	} {
		target := t.TempDir()
		if err := os.WriteFile(filepath.Join(target, "compose.yaml"), []byte("services:\n  app:\n    image: postgres:17-alpine\n"+config+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		other, err := New(Options{ProjectDir: target, ProjectName: name + "-copy", Runner: runner})
		if err != nil {
			t.Fatal(err)
		}
		code(t, other.PrepareRuntime(ctx), CodeResourceConflict)
	}
	var out bytes.Buffer
	err = c.Exec(ctx, contracts.ServiceCommand{
		Service: "db",
		Args:    []string{"sh", "-c", `psql -U postgres -At -c "select current_setting('server_version_num')::int / 10000, '$SLOPACK_PROBE'"`},
		Env:     map[string]string{"SLOPACK_PROBE": "probe-value"},
		Stdout:  &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "17|probe-value" {
		t.Fatalf("psql printed %q", got)
	}
	out.Reset()
	if err := c.Exec(ctx, contracts.ServiceCommand{Service: "db", Args: []string{"cat"}, Stdin: strings.NewReader("via stdin"), Stdout: &out}); err != nil || out.String() != "via stdin" {
		t.Fatalf("stdin round trip = %q, %v", out.String(), err)
	}
	err = c.Exec(ctx, contracts.ServiceCommand{Service: "db", Args: []string{"psql", "-U", "postgres", "-d", "missing", "-c", "select 1"}})
	code(t, err, platform.CodeCommandFailed)

	store := &memory{}
	if _, err := c.Capture(ctx, contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Services map[string]json.RawMessage `json:"services"`
	}
	if err := json.Unmarshal(store.buf.Bytes(), &cfg); err != nil || cfg.Services["db"] == nil || !store.sensitive {
		t.Fatalf("config = %s, %v, sensitive %v", store.buf.String(), err, store.sensitive)
	}
	if err := c.StopServices(ctx); err != nil {
		t.Fatal(err)
	}
}

type memory struct {
	buf       bytes.Buffer
	sensitive bool
}

func (m *memory) Create(_ string, sensitive bool) (io.WriteCloser, error) {
	m.sensitive = sensitive
	return nopCloser{&m.buf}, nil
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
