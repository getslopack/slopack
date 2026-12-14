package postgresql

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

// server stands in for the PostgreSQL tools inside a service. A dump is
// "PGDMP" + data + "END", so a cut dump is detectable like a real one.
type server struct {
	mu   sync.Mutex
	dbs  map[string][]byte // nil value: exists and is empty
	cmds []string
	// dumpCut truncates what pg_dump writes.
	dumpCut int
}

func newServer(dbs map[string][]byte) *server { return &server{dbs: dbs} }

func arg(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func failed(format string, a ...any) error {
	return &domain.Error{Code: platform.CodeCommandFailed, Message: fmt.Sprintf(format, a...)}
}

func (s *server) StartServices(ctx context.Context, services ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmds = append(s.cmds, "start "+strings.Join(services, " "))
	return ctx.Err()
}

func (s *server) StopServices(ctx context.Context, _ ...string) error { return ctx.Err() }

func (s *server) Exec(ctx context.Context, cmd contracts.ServiceCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var in []byte
	if cmd.Stdin != nil {
		in, _ = io.ReadAll(cmd.Stdin)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cmds = append(s.cmds, cmd.Service+": "+strings.Join(cmd.Args, " "))
	db := arg(cmd.Args, "-d")
	switch cmd.Args[0] {
	case "psql":
		sql, out := string(in), "1"
		switch {
		case strings.Contains(sql, "server_version_num"):
			out = "170012|UTF8|en_US.utf8|en_US.utf8"
		case strings.Contains(sql, "from pg_database"):
			name := strings.TrimPrefix(cmd.Args[slices.Index(cmd.Args, "-f")-1], "name=")
			if _, ok := s.dbs[name]; !ok {
				out = "0"
			}
		case strings.Contains(sql, "pg_class"):
			if len(s.dbs[db]) == 0 {
				out = "0"
			}
		default:
			if _, ok := s.dbs[db]; !ok {
				return failed("database %q does not exist", db)
			}
		}
		_, err := io.WriteString(cmd.Stdout, out+"\n")
		return err
	case "pg_dump":
		data, ok := s.dbs[db]
		if !ok {
			return failed("database %q does not exist", db)
		}
		out := append([]byte("PGDMP"), append(data, "END"...)...)
		if s.dumpCut > 0 {
			out = out[:s.dumpCut]
		}
		if _, err := cmd.Stdout.Write(out); err != nil {
			return err
		}
	case "pg_restore":
		if !bytes.HasPrefix(in, []byte("PGDMP")) || !bytes.HasSuffix(in, []byte("END")) {
			return failed("could not read from input file: end of file")
		}
		if db != "" {
			s.dbs[db] = in[5 : len(in)-3]
		}
	case "createdb":
		s.dbs[cmd.Args[len(cmd.Args)-1]] = nil
	default:
		return failed("unknown command %s", cmd.Args[0])
	}
	return nil
}

func adapter(t *testing.T) *PostgreSQL {
	t.Helper()
	p, err := New(Options{Service: "db", Database: "app", User: "app"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var resource = domain.Resource{ID: "database:main", Kind: domain.KindDatabase, AdapterID: ID, Required: true}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestContract(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows")})
	dst := newServer(map[string][]byte{})
	contracttest.Run(t, contracttest.Case{
		New:      func(t *testing.T) contracts.Adapter { return adapter(t) },
		Resource: resource,
		Exec:     src,
		Target:   dst,
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			if string(dst.dbs["app"]) != "rows" {
				t.Errorf("target holds %q", dst.dbs["app"])
			}
		},
	})
	want := "db: createdb --no-password -U app -T template0 -E UTF8 --lc-collate=en_US.utf8 --lc-ctype=en_US.utf8 -- app"
	if !slices.Contains(dst.cmds, want) || dst.cmds[0] != "start db" {
		t.Errorf("target commands = %q\nwant %q after start db", dst.cmds, want)
	}
}

func TestForRestoreUsesCapturedOptions(t *testing.T) {
	src, err := New(Options{Service: "postgres", Database: "shop", User: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	_, meta, err := capture(t, src, newServer(map[string][]byte{"shop": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ForRestore(meta.Decode)
	if err != nil || p.opt != src.opt {
		t.Fatalf("options = %+v, %v; want %+v", p, err, src.opt)
	}
	var bad manifest.Metadata
	if err := bad.Set(Metadata{Service: "-p", Database: "shop", User: "owner"}); err != nil {
		t.Fatal(err)
	}
	_, err = ForRestore(bad.Decode)
	code(t, err, CodeInvalidArgument)
}

// memory holds artifacts for one capture and restore.
type memory struct{ files map[string]*bytes.Buffer }

func (m *memory) Create(name string, _ bool) (io.WriteCloser, error) {
	if m.files == nil {
		m.files = map[string]*bytes.Buffer{}
	}
	m.files[name] = &bytes.Buffer{}
	return nopCloser{m.files[name]}, nil
}

func (m *memory) Open(name string) (io.ReadCloser, error) {
	b, ok := m.files[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func capture(t *testing.T, p *PostgreSQL, exec contracts.CommandExecutor) (*memory, manifest.Metadata, error) {
	t.Helper()
	store := &memory{}
	res, err := p.Capture(context.Background(), contracts.CaptureInput{Resource: resource, Exec: exec}, store)
	var meta manifest.Metadata
	if err == nil {
		if err := meta.Set(res.Metadata); err != nil {
			t.Fatal(err)
		}
	}
	return store, meta, err
}

func restore(p *PostgreSQL, exec contracts.RuntimeController, store *memory, meta manifest.Metadata) error {
	_, err := p.Restore(context.Background(), contracts.RestoreInput{Resource: resource, Runtime: exec, DecodeMetadata: meta.Decode}, store)
	return err
}

func TestCaptureRejectsUnreadableDump(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows")})
	src.dumpCut = 6
	_, _, err := capture(t, adapter(t), src)
	code(t, err, CodeDumpUnreadable)
}

func TestCaptureReportsDumpFailure(t *testing.T) {
	_, _, err := capture(t, adapter(t), newServer(map[string][]byte{}))
	code(t, err, platform.CodeCommandFailed)
}

func TestRestoreIntoExistingDatabase(t *testing.T) {
	p := adapter(t)
	store, meta, err := capture(t, p, newServer(map[string][]byte{"app": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	// The official image creates POSTGRES_DB empty on first start.
	empty := newServer(map[string][]byte{"app": nil})
	if err := restore(p, empty, store, meta); err != nil {
		t.Fatal(err)
	}
	if string(empty.dbs["app"]) != "rows" || slices.ContainsFunc(empty.cmds, func(c string) bool { return strings.Contains(c, "createdb") }) {
		t.Errorf("dbs %q, commands %q", empty.dbs, empty.cmds)
	}
	code(t, restore(p, empty, store, meta), CodeTargetNotEmpty)
}

func TestRestoreRejectsUnsafeMetadata(t *testing.T) {
	p := adapter(t)
	store, _, err := capture(t, p, newServer(map[string][]byte{"app": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	var meta manifest.Metadata
	if err := meta.Set(Metadata{Database: "app", Encoding: "UTF8", Collate: "--template=app", Ctype: "C"}); err != nil {
		t.Fatal(err)
	}
	dst := newServer(map[string][]byte{})
	code(t, restore(p, dst, store, meta), CodeInvalidArgument)
	if len(dst.dbs) != 0 {
		t.Error("a database was created")
	}
}

func TestNew(t *testing.T) {
	for _, opt := range []Options{
		{Service: "-p", Database: "app", User: "app"},
		{Service: "db", Database: "-c", User: "app"},
		{Service: "db", Database: "app", User: "x;y"},
		{Service: "db", Database: "app"},
	} {
		_, err := New(opt)
		code(t, err, CodeInvalidArgument)
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeDumpUnreadable, CodeTargetNotEmpty} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

// TestDocker dumps a database from one Compose project and restores it into
// another. It needs the postgres:17-alpine image and SLOPACK_DOCKER_TESTS=1.
func TestDocker(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	ctx := context.Background()
	src := stack(t, "app")
	// The target's image creates another database, so restore creates "app".
	dst := stack(t, "other")

	seed := `create table items (id int primary key, name text not null);
insert into items select g, 'item ' || g from generate_series(1, 50000) g;
create index on items (name);`
	if err := src.Exec(ctx, contracts.ServiceCommand{Service: "db", Args: []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-f", "-"}, Stdin: strings.NewReader(seed)}); err != nil {
		t.Fatal(err)
	}
	p := adapter(t)
	store, meta, err := capture(t, p, src)
	if err != nil {
		t.Fatal(err)
	}
	var m Metadata
	if err := meta.Decode(&m); err != nil || m.ServerVersionNum/10000 != 17 || m.Encoding != "UTF8" {
		t.Fatalf("metadata = %+v, %v", m, err)
	}
	if err := restore(p, dst, store, meta); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Verify(ctx, contracts.VerifyInput{Resource: resource, Exec: dst}); err != nil {
		t.Fatal(err)
	}
	sum := "select count(*), md5(string_agg(id || name, ',' order by id)) from items;"
	want, err := p.query(ctx, src, resource.ID, "app", sum)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.query(ctx, dst, resource.ID, "app", sum)
	if err != nil || got != want || !strings.HasPrefix(got, "50000|") {
		t.Fatalf("target %q, source %q, %v", got, want, err)
	}
	code(t, restore(p, dst, store, meta), CodeTargetNotEmpty)

	// A dump cut short is refused before anything is changed.
	cut := &memory{files: map[string]*bytes.Buffer{dumpName: bytes.NewBuffer(store.files[dumpName].Bytes()[:4096])}}
	other := stack(t, "other")
	code(t, restore(p, other, cut, meta), platform.CodeCommandFailed)
	if n, err := p.query(ctx, other, resource.ID, "app", relationsSQL); err != nil || n != "0" {
		t.Fatalf("a failed restore left %q relations, %v", n, err)
	}
}

func stack(t *testing.T, database string) *compose.Compose {
	t.Helper()
	dir := t.TempDir()
	file := fmt.Sprintf(`services:
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: example
      POSTGRES_DB: %s
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1", "-U", "app", "-d", "%s"]
      interval: 1s
      retries: 30
`, database, database)
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	runner := platform.Exec{Redactor: &policy.Redactor{}}
	name := "slopack-test-" + hex.EncodeToString(suffix)
	c, err := compose.New(compose.Options{ProjectDir: dir, ProjectName: name, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = runner.Run(context.Background(), platform.Command{Path: "docker", Args: []string{
			"compose", "--project-directory", dir, "-p", name, "down", "--volumes", "--timeout", "0"}})
	})
	if err := c.StartServices(context.Background(), "db"); err != nil {
		t.Fatal(err)
	}
	return c
}
