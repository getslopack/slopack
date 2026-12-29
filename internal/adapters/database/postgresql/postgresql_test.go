package postgresql

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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

type fakeDB struct {
	Database
	data []byte // nil: empty
}

// server stands in for a PostgreSQL service. A dump is "PGDMP" + data +
// "END", so a cut dump is detectable like a real one.
type server struct {
	mu          sync.Mutex
	version     int
	ldd         string
	dbs         map[string]*fakeDB
	roles       []Role
	memberships []Membership
	extensions  map[string][]Extension // installed, by database
	available   []string
	env         map[string]string
	cmds        []string
	scripts     []string
	// dumpCut truncates what pg_dump writes.
	dumpCut int
}

func newServer(dbs map[string][]byte) *server {
	s := &server{version: 170012, ldd: "musl libc (aarch64)\nVersion 1.2.6\n", dbs: map[string]*fakeDB{},
		extensions: map[string][]Extension{}, available: []string{"citext", "pgcrypto", "plpgsql"}, env: map[string]string{}}
	for name, data := range dbs {
		s.add(name, data)
	}
	return s
}

func (s *server) add(name string, data []byte) {
	s.dbs[name] = &fakeDB{Database: Database{Name: name, Owner: "app", Encoding: "UTF8", Provider: "libc",
		Collate: "en_US.utf8", Ctype: "en_US.utf8"}, data: data}
}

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

func (s *server) roleNames() []string {
	names := []string{"app"}
	for _, r := range s.roles {
		names = append(names, r.Name)
	}
	return names
}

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
	write := func(v any) error {
		b, _ := json.Marshal(v)
		_, err := cmd.Stdout.Write(append(b, '\n'))
		return err
	}
	switch cmd.Args[0] {
	case "psql":
		if _, ok := s.dbs[db]; !ok && db != "postgres" {
			return failed("database %q does not exist", db)
		}
		sql := string(in)
		switch {
		case strings.Contains(sql, "from pg_database"):
			var dbs []Database
			for _, name := range slices.Sorted(maps.Keys(s.dbs)) {
				dbs = append(dbs, s.dbs[name].Database)
			}
			if !strings.Contains(sql, "from pg_authid") {
				return write(map[string]any{"version": s.version, "roles": s.roleNames(), "extensions": s.available, "databases": dbs})
			}
			roles := slices.Clone(s.roles)
			if roles == nil {
				roles = []Role{}
			}
			ms := slices.Clone(s.memberships)
			if ms == nil {
				ms = []Membership{}
			}
			return write(map[string]any{"version": s.version, "databases": dbs, "captured_roles": roles, "memberships": ms})
		case strings.Contains(sql, "from pg_extension"):
			exts := s.extensions[db]
			if exts == nil {
				exts = []Extension{}
			}
			return write(exts)
		case strings.Contains(sql, "pg_class"):
			n := "0"
			if d := s.dbs[db]; d != nil && len(d.data) > 0 {
				n = "1"
			}
			_, err := io.WriteString(cmd.Stdout, n+"\n")
			return err
		case sql == "select 1;":
			_, err := io.WriteString(cmd.Stdout, "1\n")
			return err
		default:
			s.scripts = append(s.scripts, sql)
			for _, l := range strings.Split(sql, "\n") {
				if name, ok := strings.CutPrefix(l, `\set r`); ok {
					_, name, _ = strings.Cut(name, " ")
					s.roles = append(s.roles, Role{Name: strings.Trim(name, "'")})
				}
			}
		}
	case "sh":
		out := s.ldd
		if strings.Contains(cmd.Args[2], "POSTGRES_USER") {
			out = cmp.Or(s.env["POSTGRES_USER"], "postgres")
		}
		_, err := io.WriteString(cmd.Stdout, out)
		return err
	case "printenv":
		v, ok := s.env[cmd.Args[1]]
		if !ok {
			return failed("printenv exited with 1")
		}
		_, err := io.WriteString(cmd.Stdout, v+"\n")
		return err
	case "pg_dump":
		d, ok := s.dbs[db]
		if !ok {
			return failed("database %q does not exist", db)
		}
		out := append([]byte("PGDMP"), append(d.data, "END"...)...)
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
			s.dbs[db].data = in[5 : len(in)-3]
		}
	case "createdb":
		name := cmd.Args[len(cmd.Args)-1]
		s.add(name, nil)
		if owner := arg(cmd.Args, "-O"); owner != "" {
			s.dbs[name].Owner = owner
		}
	default:
		return failed("unknown command %s", cmd.Args[0])
	}
	return nil
}

var resource = domain.Resource{ID: "database:main", Kind: domain.KindDatabase, AdapterID: ID, Required: true}

func adapter(t *testing.T, opt Options) *PostgreSQL {
	t.Helper()
	if opt.Service == "" {
		opt.Service, opt.User = "db", "app"
	}
	p, err := New(map[domain.ResourceID]Options{resource.ID: opt})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestContract(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows"), "shop": []byte("orders")})
	src.dbs["shop"].Owner = "shop_owner"
	src.roles = []Role{{Name: "shop_owner", ConnLimit: -1}}
	dst := newServer(map[string][]byte{})
	contracttest.Run(t, contracttest.Case{
		New:      func(t *testing.T) contracts.Adapter { return adapter(t, Options{}) },
		Resource: resource,
		Exec:     src,
		Target:   dst,
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			if string(dst.dbs["app"].data) != "rows" || string(dst.dbs["shop"].data) != "orders" || dst.dbs["shop"].Owner != "shop_owner" {
				t.Errorf("target holds %+v %+v", dst.dbs["app"], dst.dbs["shop"])
			}
		},
	})
	want := "db: createdb --no-password -U app -T template0 -E UTF8 --locale-provider=libc --lc-collate=en_US.utf8 --lc-ctype=en_US.utf8 -O shop_owner -- shop"
	if !slices.Contains(dst.cmds, want) || dst.cmds[0] != "start db" {
		t.Errorf("target commands = %q\nwant %q after start db", dst.cmds, want)
	}
}

func TestForRestoreUsesCapturedOptions(t *testing.T) {
	src := adapter(t, Options{Service: "postgres", Database: "shop", User: "owner"})
	_, meta, _, err := capture(t, src, newServer(map[string][]byte{"shop": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ForRestore(map[domain.ResourceID]func(any) error{resource.ID: meta.Decode})
	if o := p.servers[resource.ID]; err != nil || o.Service != "postgres" || o.Database != "shop" || o.User != "owner" {
		t.Fatalf("options = %+v, %v", p, err)
	}
	var bad manifest.Metadata
	if err := bad.Set(Metadata{Service: "-p", Database: "shop", User: "owner"}); err != nil {
		t.Fatal(err)
	}
	_, err = ForRestore(map[domain.ResourceID]func(any) error{resource.ID: bad.Decode})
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

func capture(t *testing.T, p *PostgreSQL, exec contracts.CommandExecutor) (*memory, manifest.Metadata, []error, error) {
	t.Helper()
	store := &memory{}
	res, err := p.Capture(context.Background(), contracts.CaptureInput{Resource: resource, Exec: exec}, store)
	var meta manifest.Metadata
	if err == nil {
		if err := meta.Set(res.Metadata); err != nil {
			t.Fatal(err)
		}
	}
	return store, meta, res.Warnings, err
}

func restore(p *PostgreSQL, exec contracts.RuntimeController, store *memory, meta manifest.Metadata) error {
	_, err := p.Restore(context.Background(), contracts.RestoreInput{Resource: resource, Runtime: exec, DecodeMetadata: meta.Decode}, store)
	return err
}

func codes(errs []error) []domain.Code {
	var out []domain.Code
	for _, err := range errs {
		var de *domain.Error
		if errors.As(err, &de) {
			out = append(out, de.Code)
		}
	}
	return out
}

func TestMaintenanceDatabaseWithUserData(t *testing.T) {
	p := adapter(t, Options{})
	src := newServer(map[string][]byte{"postgres": []byte("notes")})
	store, meta, warnings, err := capture(t, p, src)
	if err != nil || len(warnings) > 0 {
		t.Fatal(err, warnings)
	}
	dst := newServer(map[string][]byte{"postgres": nil})
	if err := restore(p, dst, store, meta); err != nil || string(dst.dbs["postgres"].data) != "notes" {
		t.Fatal("missing user data", err)
	}
	code(t, restore(p, dst, store, meta), CodeTargetNotEmpty)
}

func TestMaintenanceDatabaseWithoutRelations(t *testing.T) {
	src := newServer(map[string][]byte{"postgres": nil})
	store, _, warnings, err := capture(t, adapter(t, Options{}), src)
	if err != nil || len(warnings) > 0 || store.files["databases/postgres.dump"] == nil {
		t.Fatal("omitted default database", err, warnings)
	}
}

func TestDumpCompression(t *testing.T) {
	for _, quiesce := range []bool{false, true} {
		src := newServer(map[string][]byte{"app": []byte("rows")})
		_, _, _, err := capture(t, adapter(t, Options{Quiesce: quiesce}), src)
		if err != nil {
			t.Fatal(err)
		}
		cmds := strings.Join(src.cmds, "\n")
		if strings.Contains(cmds, "pg_dump -Fc -Z1 ") != quiesce ||
			!strings.Contains(cmds, "pg_dump -Fc ") || !strings.Contains(cmds, "pg_restore -f /dev/null") {
			t.Errorf("quiesce=%t: unexpected dump or missing stream check:\n%s", quiesce, cmds)
		}
	}
}

func TestCaptureInventory(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows"), "scratch": []byte("x"), "postgres": []byte("stray")})
	src.extensions["app"] = []Extension{{Name: "citext", Version: "1.6"}}
	src.roles = []Role{{Name: "ro", Login: true, Password: true}, {Name: "rw", Login: true, Password: true}, {Name: "grp"}}
	src.memberships = []Membership{{Role: "grp", Member: "ro", Admin: true}, {Role: "pg_read_all_data", Member: "ro"}}
	src.env["RO_PASSWORD"] = "s3cret"
	p := adapter(t, Options{Exclude: []string{"scratch"}, Passwords: map[string]string{"ro": "RO_PASSWORD"}})
	store, meta, warnings, err := capture(t, p, src)
	if err != nil {
		t.Fatal(err)
	}
	var m Metadata
	if err := meta.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if len(m.Databases) != 2 || m.Databases[1].Name != "postgres" || m.Databases[0].Name != "app" || fmt.Sprint(m.Databases[0].Extensions) != "[{citext 1.6}]" ||
		m.Databases[0].Artifact != "databases/app.dump" || m.LibC != "musl 1.2.6" || m.Database != "postgres" {
		t.Errorf("metadata = %+v", m)
	}
	if len(m.Roles) != 3 || len(m.Memberships) != 2 || !maps.Equal(m.Passwords, map[string]string{"ro": "RO_PASSWORD"}) {
		t.Errorf("roles %+v, memberships %+v, passwords %v", m.Roles, m.Memberships, m.Passwords)
	}
	if got := slices.Sorted(maps.Keys(store.files)); !slices.Equal(got, []string{"databases/app.dump", "databases/postgres.dump"}) {
		t.Errorf("artifacts = %v", got)
	}
	want := []domain.Code{CodePasswordNotCaptured, CodeDatabaseExcluded}
	if got := codes(warnings); !slices.Equal(got, want) {
		t.Errorf("warnings = %v, want %v", warnings, want)
	}
	if strings.Contains(fmt.Sprintf("%+v", m), "s3cret") {
		t.Error("the metadata holds a password")
	}

	for name, tc := range map[string]struct {
		mutate func(*server, *Options)
		want   domain.Code
	}{
		"superuser":        {func(s *server, _ *Options) { s.roles = append(s.roles, Role{Name: "admin", Super: true}) }, CodeUnsupportedRole},
		"quoted role":      {func(s *server, _ *Options) { s.roles = append(s.roles, Role{Name: "Has Space"}) }, CodeUnsupportedRole},
		"variable unset":   {func(s *server, _ *Options) { delete(s.env, "RO_PASSWORD") }, CodePasswordMissing},
		"not ASCII":        {func(s *server, _ *Options) { s.env["RO_PASSWORD"] = "пароль" }, CodeInvalidArgument},
		"unknown role":     {func(_ *server, o *Options) { o.Passwords["nobody"] = "X" }, CodeInvalidArgument},
		"unknown database": {func(_ *server, o *Options) { o.Exclude = append(o.Exclude, "ghost") }, CodeInvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(map[string][]byte{"app": []byte("rows"), "scratch": nil})
			s.roles = []Role{{Name: "ro", Login: true, Password: true}}
			s.env["RO_PASSWORD"] = "s3cret"
			o := Options{Service: "db", User: "app", Exclude: []string{"scratch"}, Passwords: map[string]string{"ro": "RO_PASSWORD"}}
			tc.mutate(s, &o)
			_, _, _, err := capture(t, adapter(t, o), s)
			code(t, err, tc.want)
		})
	}
}

// TestCaptureFindsTheUser checks that without a user the capture connects
// as the one the image was set up with, and records it for the restore.
func TestCaptureFindsTheUser(t *testing.T) {
	for env, want := range map[string]string{"": "postgres", "shop": "shop", "x;y": ""} {
		s := newServer(map[string][]byte{"app": []byte("rows")})
		if env != "" {
			s.env["POSTGRES_USER"] = env
		}
		_, meta, _, err := capture(t, adapter(t, Options{Service: "db"}), s)
		if want == "" {
			code(t, err, CodeInvalidArgument)
			continue
		}
		var m Metadata
		if err != nil || meta.Decode(&m) != nil || m.User != want || !strings.Contains(strings.Join(s.cmds, "\n"), "psql -X -A -t -q -v ON_ERROR_STOP=1 -U "+want+" ") {
			t.Errorf("POSTGRES_USER %q: user %q, %v\n%s", env, m.User, err, strings.Join(s.cmds, "\n"))
		}
	}
}

func TestCaptureRejectsUnreadableDump(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows")})
	src.dumpCut = 6
	_, _, _, err := capture(t, adapter(t, Options{}), src)
	code(t, err, CodeDumpUnreadable)
}

func TestRestoreChecksTheServerFirst(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows")})
	src.extensions["app"] = []Extension{{Name: "citext", Version: "1.6"}}
	store, meta, _, err := capture(t, adapter(t, Options{}), src)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mutate func(*server)
		want   string
	}{
		"major":     {func(s *server) { s.version = 180007 }, "PostgreSQL 17, and the service here runs 18"},
		"libc":      {func(s *server) { s.ldd = "ldd (Debian GLIBC 2.41-12) 2.41\n" }, "musl 1.2.6 at the snapshot, and the service here has glibc 2.41"},
		"extension": {func(s *server) { s.available = []string{"plpgsql"} }, "extension citext"},
		"locale": {func(s *server) {
			s.add("app", nil)
			s.dbs["app"].Collate = "C"
		}, "exists here"},
	} {
		t.Run(name, func(t *testing.T) {
			dst := newServer(nil)
			tc.mutate(dst)
			err := restore(adapter(t, Options{}), dst, store, meta)
			code(t, err, CodeIncompatible)
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v does not say %q", err, tc.want)
			}
			if slices.ContainsFunc(dst.cmds, func(c string) bool { return strings.Contains(c, "createdb") || strings.Contains(c, "pg_restore") }) {
				t.Errorf("commands after a failed check: %q", dst.cmds)
			}
		})
	}

	// Databases in the C locale sort the same with every C library.
	src = newServer(map[string][]byte{"app": []byte("rows")})
	src.dbs["app"].Collate, src.dbs["app"].Ctype = "C", "C.UTF-8"
	store, meta, _, err = capture(t, adapter(t, Options{}), src)
	if err != nil {
		t.Fatal(err)
	}
	dst := newServer(nil)
	dst.ldd = "ldd (Debian GLIBC 2.41-12) 2.41\n"
	if err := restore(adapter(t, Options{}), dst, store, meta); err != nil {
		t.Errorf("C locale under another C library: %v", err)
	}
}

func TestRestoreRoles(t *testing.T) {
	src := newServer(map[string][]byte{"app": []byte("rows")})
	src.roles = []Role{{Name: "ro", Login: true, Password: true, ConnLimit: 5}, {Name: "grp", NoInherit: true, ConnLimit: -1}}
	src.memberships = []Membership{{Role: "grp", Member: "ro", Admin: true, NoSet: true}}
	src.env["RO_PASSWORD"] = "s3cret"
	p := adapter(t, Options{Passwords: map[string]string{"ro": "RO_PASSWORD"}})
	store, meta, _, err := capture(t, p, src)
	if err != nil {
		t.Fatal(err)
	}
	dst := newServer(nil)
	code(t, restore(p, dst, store, meta), CodePasswordMissing)
	if len(dst.scripts) != 0 || len(dst.dbs) != 0 {
		t.Errorf("a missing password changed the server: %q", dst.scripts)
	}

	dst.env["RO_PASSWORD"] = "n3w"
	if err := restore(p, dst, store, meta); err != nil {
		t.Fatal(err)
	}
	script := strings.Join(dst.scripts, "\n")
	for _, want := range []string{
		`create role :"r0" with login nocreatedb nocreaterole noreplication nobypassrls inherit connection limit 5;`,
		`create role :"r1" with nologin nocreatedb nocreaterole noreplication nobypassrls noinherit connection limit -1;`,
		`grant :"g0" to :"m0" with admin true, inherit true, set false;`,
		`alter role :"p0" password :'v0';`,
		`\set v0 'SCRAM-SHA-256$4096:`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	for _, c := range append(dst.cmds, script) {
		if strings.Contains(c, "n3w") || strings.Contains(c, "s3cret") {
			t.Errorf("a password reached the server: %q", c)
		}
	}
}

func TestRestoreV1Archive(t *testing.T) {
	var meta manifest.Metadata
	if err := meta.Set(Metadata{Service: "db", Database: "app", User: "app", ServerVersionNum: 170012,
		Encoding: "UTF8", Collate: "en_US.utf8", Ctype: "en_US.utf8", DumpFormat: "custom"}); err != nil {
		t.Fatal(err)
	}
	store := &memory{files: map[string]*bytes.Buffer{v1DumpName: bytes.NewBufferString("PGDMProwsEND")}}
	dst := newServer(nil)
	if err := restore(adapter(t, Options{}), dst, store, meta); err != nil {
		t.Fatal(err)
	}
	if d := dst.dbs["app"]; d == nil || string(d.data) != "rows" {
		t.Errorf("target = %+v", dst.dbs)
	}
	dst.version = 180007
	dst.dbs = map[string]*fakeDB{}
	code(t, restore(adapter(t, Options{}), dst, store, meta), CodeIncompatible)
}

func TestRestoreIntoExistingDatabase(t *testing.T) {
	p := adapter(t, Options{})
	store, meta, _, err := capture(t, p, newServer(map[string][]byte{"app": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	// The official image creates POSTGRES_DB empty on first start.
	empty := newServer(map[string][]byte{"app": nil})
	if err := restore(p, empty, store, meta); err != nil {
		t.Fatal(err)
	}
	if string(empty.dbs["app"].data) != "rows" || slices.ContainsFunc(empty.cmds, func(c string) bool { return strings.Contains(c, "createdb") }) {
		t.Errorf("dbs %+v, commands %q", empty.dbs, empty.cmds)
	}
	code(t, restore(p, empty, store, meta), CodeTargetNotEmpty)
}

func TestRestoreRejectsUnsafeMetadata(t *testing.T) {
	p := adapter(t, Options{})
	store, _, _, err := capture(t, p, newServer(map[string][]byte{"app": []byte("rows")}))
	if err != nil {
		t.Fatal(err)
	}
	good := Database{Name: "app", Owner: "app", Encoding: "UTF8", Provider: "libc", Collate: "C", Ctype: "C", Artifact: "databases/app.dump"}
	for name, mutate := range map[string]func(*Metadata){
		"collate":    func(m *Metadata) { m.Databases[0].Collate = "--template=app" },
		"provider":   func(m *Metadata) { m.Databases[0].Provider = "-c" },
		"artifact":   func(m *Metadata) { m.Databases[0].Artifact = "../../x" },
		"owner":      func(m *Metadata) { m.Databases[0].Owner = "a;b" },
		"role":       func(m *Metadata) { m.Roles = []Role{{Name: "x'y"}} },
		"membership": func(m *Metadata) { m.Memberships = []Membership{{Role: "grp", Member: "ghost"}} },
		"password":   func(m *Metadata) { m.Passwords = map[string]string{"ghost": "X"} },
		"libc":       func(m *Metadata) { m.LibC = "$(id)" },
		"extension":  func(m *Metadata) { m.Databases[0].Extensions = []Extension{{Name: "x", Version: "1;drop"}} },
	} {
		m := Metadata{Service: "db", User: "app", Database: "postgres", ServerVersionNum: 170012, Databases: []Database{good}}
		mutate(&m)
		var meta manifest.Metadata
		if err := meta.Set(m); err != nil {
			t.Fatal(err)
		}
		dst := newServer(nil)
		if err := restore(p, dst, store, meta); err == nil || len(dst.cmds) != 0 {
			t.Errorf("%s: %v, commands %q", name, err, dst.cmds)
		}
	}
}

func TestNew(t *testing.T) {
	for _, opt := range []Options{
		{Service: "-p", User: "app"},
		{Service: "db", Database: "-c", User: "app"},
		{Service: "db", User: "x;y"},
		{Service: "db", User: "app", Exclude: []string{"a b"}},
		{Service: "db", User: "app", Passwords: map[string]string{"ro": "A-B"}},
	} {
		_, err := New(map[domain.ResourceID]Options{resource.ID: opt})
		code(t, err, CodeInvalidArgument)
	}
	_, err := New(map[domain.ResourceID]Options{
		"database:a": {Service: "db", User: "app"}, "database:b": {Service: "db", User: "app"}})
	code(t, err, CodeInvalidArgument)
}

func TestParseLibC(t *testing.T) {
	for out, want := range map[string]string{
		"musl libc (aarch64)\nVersion 1.2.6\n":                        "musl 1.2.6",
		"ldd (Debian GLIBC 2.41-12+deb13u5) 2.41\nCopyright (C) 2024": "glibc 2.41",
		"ldd (GNU libc) 2.39\n":                                       "glibc 2.39",
		"sh: ldd: not found\n":                                        "",
		"":                                                            "",
	} {
		if got := parseLibC(out); got != want {
			t.Errorf("parseLibC(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeDumpUnreadable, CodeTargetNotEmpty, CodeIncompatible, CodeUnsupportedRole,
		CodePasswordMissing, CodePasswordNotCaptured, CodeDatabaseExcluded, CodeDatabaseSkipped} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

func dockerQuery(t *testing.T, c *compose.Compose, user, db, sql string) string {
	t.Helper()
	var out bytes.Buffer
	if err := c.Exec(context.Background(), contracts.ServiceCommand{Service: "db", Stdout: &out, Stdin: strings.NewReader(sql),
		Args: []string{"psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", db, "-f", "-"}}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

// TestDocker captures a server with two databases, roles, and an extension
// from one Compose project and restores it into another, then checks that a
// server of another major version or C library is refused. It needs the
// postgres:17-alpine, postgres:18-alpine, and postgres:17 images and
// SLOPACK_DOCKER_TESTS=1.
func TestDocker(t *testing.T) {
	if os.Getenv("SLOPACK_DOCKER_TESTS") != "1" {
		t.Skip("set SLOPACK_DOCKER_TESTS=1 to run against Docker")
	}
	src := stack(t, "postgres:17-alpine", "app", "s3cret")
	dockerQuery(t, src, "app", "app", `create role shop_owner;
create role ro login password 'old' connection limit 3;
create role readers;
grant readers to ro with admin true;
create database shop owner shop_owner;
create extension citext;
create table items (id int primary key, name citext not null);
insert into items select g, 'item ' || g from generate_series(1, 50000) g;
create index on items (name);
grant select on items to readers;`)
	dockerQuery(t, src, "app", "shop", `set role shop_owner; create table orders (id int primary key); insert into orders values (1), (2);`)

	p := adapter(t, Options{Passwords: map[string]string{"ro": "RO_PASSWORD"}})
	store, meta, warnings, err := capture(t, p, src)
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}
	var m Metadata
	if err := meta.Decode(&m); err != nil || m.ServerVersionNum/10000 != 17 || !strings.HasPrefix(m.LibC, "musl ") || len(m.Databases) != 3 {
		t.Fatalf("metadata = %+v, %v", m, err)
	}

	// The target's image creates another database, so restore creates both.
	dst := stack(t, "postgres:17-alpine", "other", "n3w")
	if err := restore(p, dst, store, meta); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Verify(context.Background(), contracts.VerifyInput{Resource: resource, Exec: dst}); err != nil {
		t.Fatal(err)
	}
	sum := "select count(*), md5(string_agg(id || name, ',' order by id)) from items;"
	if got, want := dockerQuery(t, dst, "app", "app", sum), dockerQuery(t, src, "app", "app", sum); got != want || !strings.HasPrefix(got, "50000|") {
		t.Fatalf("target %q, source %q", got, want)
	}
	if got := dockerQuery(t, dst, "app", "shop", "select pg_get_userbyid(datdba), (select count(*) from orders) from pg_database where datname = 'shop';"); got != "shop_owner|2" {
		t.Errorf("shop = %q", got)
	}
	if got := dockerQuery(t, dst, "app", "app", "select rolconnlimit, pg_has_role('ro', 'readers', 'member'), has_table_privilege('ro', 'items', 'select') from pg_roles where rolname = 'ro';"); got != "3|t|t" {
		t.Errorf("role ro = %q", got)
	}
	// Over TCP the official image asks for a password: the one of the target's environment.
	var out bytes.Buffer
	login := `PGPASSWORD="$RO_PASSWORD" psql -X -A -t -h "$(hostname -i)" -U ro -d app -c 'select current_user'`
	if err := dst.Exec(context.Background(), contracts.ServiceCommand{Service: "db", Args: []string{"sh", "-c", login}, Stdout: &out}); err != nil || strings.TrimSpace(out.String()) != "ro" {
		t.Fatalf("login as ro: %q, %v", out.String(), err)
	}
	code(t, restore(p, dst, store, meta), CodeTargetNotEmpty)

	// A dump cut short is refused, and its database is left empty.
	cut := &memory{files: map[string]*bytes.Buffer{}}
	for name, b := range store.files {
		cut.files[name] = bytes.NewBuffer(b.Bytes()[:min(b.Len(), 4096)])
	}
	other := stack(t, "postgres:17-alpine", "other", "n3w")
	code(t, restore(p, other, cut, meta), platform.CodeCommandFailed)
	if n := dockerQuery(t, other, "app", "app", relationsSQL); n != "0" {
		t.Fatalf("a failed restore left %q relations", n)
	}

	for image, want := range map[string]string{
		"postgres:18-alpine": "the service here runs 18",
		"postgres:17":        "the service here has glibc",
	} {
		dst := stack(t, image, "other", "n3w")
		err := restore(p, dst, store, meta)
		code(t, err, CodeIncompatible)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", image, err)
		}
	}
}

func stack(t *testing.T, image, database, password string) *compose.Compose {
	t.Helper()
	dir := t.TempDir()
	file := fmt.Sprintf(`services:
  db:
    image: %s
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: example
      POSTGRES_DB: %s
      RO_PASSWORD: %s
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "127.0.0.1", "-U", "app", "-d", "%s"]
      interval: 1s
      retries: 30
`, image, database, password, database)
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

func TestCaptureRecordsEngine(t *testing.T) {
	res, err := adapter(t, Options{}).Capture(context.Background(), contracts.CaptureInput{Resource: resource, Exec: newServer(nil)}, &memory{})
	if err != nil || res.Engine == nil || *res.Engine != (domain.Engine{Name: "postgresql", Version: "17.12"}) {
		t.Fatalf("engine = %+v, %v", res.Engine, err)
	}
}
