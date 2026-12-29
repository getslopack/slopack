package mysql

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const testID domain.ResourceID = "database:test"
const complete = "-- test dump\nCREATE DATABASE blog;\nUSE `blog`;\n-- Dump completed on 2026-12-29  6:29:53\n"
const table = "table\t626C6F67\t6974656D73\tBASE TABLE\tInnoDB"
const privateValue = "never-in-report'\\abc"

type store struct{ bytes.Buffer }

func (s *store) Create(name string, sensitive bool) (io.WriteCloser, error) {
	if name != Artifact || !sensitive {
		return nil, errors.New("unexpected or non-sensitive artifact")
	}
	return s, nil
}
func (s *store) Close() error { return nil }
func (s *store) Open(name string) (io.ReadCloser, error) {
	if name != Artifact || s.Len() == 0 {
		return nil, errors.New("missing")
	}
	return io.NopCloser(bytes.NewReader(s.Bytes())), nil
}

type serverFake struct {
	app                                          string
	version, dir, objects, dump, account, grant  string
	existing, login                              string
	driftGrants                                  bool
	calls                                        [][]string
	queries                                      []string
	started, restored, fail, drift, wrongCatalog bool
	reads                                        int
}

func (f *serverFake) StartServices(_ context.Context, services ...string) error {
	if !slices.Equal(services, []string{"db"}) {
		return fmt.Errorf("wrong service")
	}
	f.started = true
	return nil
}
func (f *serverFake) StopServices(context.Context, ...string) error { return nil }

func (f *serverFake) Exec(_ context.Context, c contracts.ServiceCommand) error {
	f.calls = append(f.calls, c.Args)
	if c.Service != "db" {
		return errors.New("wrong service")
	}
	var out string
	if c.Stdin == nil {
		switch c.Args[len(c.Args)-1] {
		case "MYSQL_USER", "MARIADB_USER":
			out = f.app
		case "MYSQL_PASSWORD", "MARIADB_PASSWORD", "READER_PASSWORD":
			out = privateValue
		default:
			if f.fail {
				return errors.New("INSERT: " + privateValue)
			}
			out = f.dump
		}
	} else {
		b, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		q := strings.TrimSuffix(string(b), "\n")
		f.queries = append(f.queries, q)
		switch {
		case q == "SELECT CURRENT_USER();":
			out = f.login
		case q == "SELECT User, Host FROM mysql.user;":
			out = f.existing
		case q == serverQuery:
			out = f.version + "\t0\t" + f.dir + "\t0"
		case q == schemasQuery:
			out = "blog\tutf8mb4\tutf8mb4_general_ci"
		case q == objectsQuery:
			f.reads++
			out = f.objects
			if f.drift && f.reads > 1 {
				out += "\nevent\tchanged"
			}
			if f.restored && !f.wrongCatalog {
				out = table
			}
		case strings.HasPrefix(q, "SELECT User, Host, plugin"):
			out = "root\tlocalhost\tmysql_native_password\t\t0\t0\t0\t0\tN\tN"
			if f.account != "" {
				out += "\n" + f.account
			}
		case strings.HasPrefix(q, "SHOW GRANTS"):
			out = f.grant
			if f.driftGrants && f.reads > 1 {
				out = strings.ReplaceAll(out, "SELECT", "UPDATE")
			}
		case strings.HasPrefix(q, "-- test dump"):
			f.restored = true
		case q == "SELECT 7;":
			out = "7"
		}
	}
	if out != "" {
		_, err := io.WriteString(c.Stdout, out)
		return err
	}
	return nil
}

func fixture(t *testing.T, engine string) (*Adapter, *serverFake) {
	t.Helper()
	a, err := New(engine, map[domain.ResourceID]Options{testID: {Service: "db", DataDir: "/var/lib/mysql", Database: "blog"}})
	if err != nil {
		t.Fatal(err)
	}
	f := &serverFake{version: "8.4.13", dir: "/var/lib/mysql/", objects: table, dump: complete, login: "reader@%", existing: "root\tlocalhost"}
	if engine == MariaID {
		f.version = "10.11.20-MariaDB"
	}
	return a, f
}

func take(t *testing.T, a *Adapter, f *serverFake) (metadata, *store, []error, error) {
	t.Helper()
	st := &store{}
	res, err := a.Capture(t.Context(), contracts.CaptureInput{Exec: f, Resource: domain.Resource{ID: testID}}, st)
	if err != nil {
		return metadata{}, st, nil, err
	}
	return res.Metadata.(metadata), st, res.Warnings, nil
}

func decode(m metadata) func(any) error {
	return func(v any) error { *v.(*metadata) = m; return nil }
}
func apply(t *testing.T, a *Adapter, f *serverFake, m metadata, st *store) error {
	t.Helper()
	_, err := a.Restore(t.Context(), contracts.RestoreInput{Resource: domain.Resource{ID: testID}, Runtime: f, DecodeMetadata: decode(m)}, st)
	return err
}
func wantCode(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func (f *serverFake) dumpArgs() []string {
	for _, args := range f.calls {
		if slices.Contains(args, "--databases") {
			return args
		}
	}
	return nil
}

func TestLogicalDump(t *testing.T) {
	for _, engine := range []string{ID, MariaID} {
		t.Run(engine, func(t *testing.T) {
			a, f := fixture(t, engine)
			m, st, warnings, err := take(t, a, f)
			if err != nil || len(warnings) != 0 || m.Dump != fmt.Sprintf("%x", sha256.Sum256(st.Bytes())) {
				t.Fatal(m, warnings, err)
			}
			tool := "mysqldump"
			if engine == MariaID {
				tool = "mariadb-dump"
			}
			args := f.dumpArgs()
			for _, opt := range []string{tool, "--databases", "blog", "--triggers", "--events", "--routines", "--hex-blob", "--single-transaction", "--quick"} {
				if !slices.Contains(args, opt) {
					t.Errorf("missing %s in %q", opt, args)
				}
			}
			if slices.Contains(args, "--set-gtid-purged=OFF") != (engine == ID) {
				t.Fatal(args)
			}
			if _, err := RestoreOptions(testID, engine, decode(m), m.Dump); err != nil {
				t.Fatal(err)
			}
			f.objects = ""
			if err := apply(t, a, f, m, st); err != nil || !f.restored {
				t.Fatal(err)
			}
			res, err := a.Verify(t.Context(), contracts.VerifyInput{Resource: domain.Resource{ID: testID}, Exec: f, Checks: []domain.Check{
				{Type: domain.CheckSQL, Query: "SELECT 7;", Expected: "7"}, {Type: domain.CheckSQL, Query: "SELECT 7;", Expected: "8"}}})
			if err != nil || len(res.Checks) != 2 || res.Checks[0] != nil || res.Checks[1] == nil {
				t.Fatal(res, err)
			}
		})
	}
}

func TestUnsafeCapture(t *testing.T) {
	for name, run := range map[string]struct {
		change func(*serverFake)
		want   domain.Code
	}{
		"missing schema":   {func(f *serverFake) { f.dump = strings.ReplaceAll(complete, "blog", "other") }, CodeDump},
		"truncated":        {func(f *serverFake) { f.dump = "-- no end\n" }, CodeDump},
		"wrong datadir":    {func(f *serverFake) { f.dir = "/srv/custom" }, CodeIncompatible},
		"different engine": {func(f *serverFake) { f.version = "10.11.2-MariaDB" }, CodeIncompatible},
		"schema change":    {func(f *serverFake) { f.drift = true }, CodeChanged},
		"client stderr":    {func(f *serverFake) { f.fail = true }, CodeCommand},
		"nontransactional": {func(f *serverFake) { f.objects = strings.ReplaceAll(table, "InnoDB", "MyISAM") }, CodeNonTransactional},
	} {
		t.Run(name, func(t *testing.T) {
			a, f := fixture(t, ID)
			run.change(f)
			_, _, _, err := take(t, a, f)
			wantCode(t, err, run.want)
			if strings.Contains(err.Error(), privateValue) {
				t.Fatal("server error leaked")
			}
		})
	}
	a, f := fixture(t, MariaID)
	o := a.servers[testID]
	o.LockAllTables = true
	a.servers[testID] = o
	f.objects = strings.ReplaceAll(table, "InnoDB", "MEMORY")
	_, _, _, err := take(t, a, f)
	wantCode(t, err, CodeIncompatible)
	f.objects = strings.ReplaceAll(table, "InnoDB", "MyISAM")
	_, _, _, err = take(t, a, f)
	if err != nil {
		t.Fatal(err)
	}
	args := f.dumpArgs()
	if !slices.Contains(args, "--lock-all-tables") || slices.Contains(args, "--single-transaction") {
		t.Fatal(args)
	}
}

func TestFailClosedRestore(t *testing.T) {
	a, src := fixture(t, ID)
	m, st, _, err := take(t, a, src)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"missing", "truncated", "replaced", "metadata", "engine", "version", "nonempty", "missing objects"} {
		t.Run(test, func(t *testing.T) {
			_, f := fixture(t, ID)
			f.objects = ""
			meta := m
			data := &store{}
			data.Write(st.Bytes())
			code := CodeDump
			switch test {
			case "missing":
				data.Reset()
			case "truncated":
				data.Truncate(data.Len() - 2)
			case "replaced":
				data.Bytes()[4] = 'x'
			case "metadata":
				meta.Accounts = []account{{User: "reader", Host: "%", Password: "P", Grants: []grant{{Database: "blog", Table: "*", Privileges: "DROP; SELECT"}}}}
			case "engine":
				meta.Engine = MariaID
			case "version":
				f.version = "8.0.40"
				code = CodeIncompatible
			case "nonempty":
				f.objects = table
				code = CodeNotEmpty
			case "missing objects":
				f.wrongCatalog = true
				code = CodeChanged
			}
			wantCode(t, apply(t, a, f, meta, data), code)
			if code == CodeDump && f.started || code != CodeChanged && f.restored {
				t.Fatal("target modified before validation")
			}
		})
	}
	_, err = RestoreOptions(testID, ID, decode(m), strings.Repeat("a", 64))
	wantCode(t, err, CodeDump)
}

func TestAccountSafety(t *testing.T) {
	a, f := fixture(t, MariaID)
	f.account = "reader\t%\tmysql_native_password\t\t0\t0\t0\t0\tN\tN"
	f.grant = "GRANT USAGE ON *.* TO `reader`@`%` IDENTIFIED BY PASSWORD '*SENSITIVE'\nGRANT SELECT ON `blog`.* TO `reader`@`%`"
	_, _, warnings, err := take(t, a, f)
	if err != nil || len(warnings) != 1 {
		t.Fatal(err, warnings)
	}
	wantCode(t, warnings[0], CodeAccounts)
	o := a.servers[testID]
	o.Passwords = map[string]string{"reader": "READER_PASSWORD"}
	a.servers[testID] = o
	m, st, warnings, err := take(t, a, f)
	if err != nil || len(warnings) != 0 || len(m.Accounts) != 1 {
		t.Fatal(err, warnings)
	}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "SENSITIVE") || strings.Contains(string(b), "never-in-report") {
		t.Fatal("credentials in metadata")
	}
	f.objects = ""
	if err := apply(t, a, f, m, st); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(f.calls), "never-in-report") {
		t.Fatal("password in argv")
	}
	if !strings.Contains(strings.Join(f.queries, "\n"), "never-in-report''\\abc") {
		t.Fatal("quoted credential missing")
	}
	f.grant = "GRANT ALL PRIVILEGES ON *.* TO `reader`@`%`"
	_, _, warnings, err = take(t, a, f)
	if err != nil || len(warnings) != 1 {
		t.Fatal("unsupported grants silently omitted", warnings, err)
	}
	o.Passwords["reader"] = "WRONG_VAR"
	f.grant = "GRANT SELECT ON `blog`.* TO `reader`@`%`"
	_, _, _, err = take(t, a, f)
	wantCode(t, err, CodeCredential)
}

func TestAccountConflicts(t *testing.T) {
	a, src := fixture(t, ID)
	src.account = "reader\t%\tcaching_sha2_password\t\t0\t0\t0\t0\tN\tN"
	src.grant = "GRANT SELECT ON `blog`.* TO `reader`@`%`"
	o := a.servers[testID]
	o.Passwords = map[string]string{"reader": "READER_PASSWORD"}
	a.servers[testID] = o
	m, st, w, err := take(t, a, src)
	if err != nil || len(w) > 0 {
		t.Fatal(w, err)
	}
	for _, tc := range []struct {
		name, existing, login, grant string
		want                         domain.Code
	}{
		{"unrelated user", "other\t%", "", src.grant, CodeNotEmpty},
		{"wrong host", "reader\t%", "reader@localhost", src.grant, CodeCredential},
		{"wider access", "reader\t%", "reader@%", strings.ReplaceAll(src.grant, "SELECT", "ALL PRIVILEGES"), CodeNotEmpty},
		{"missing grant after restore", "root\tlocalhost", "reader@%", "GRANT USAGE ON *.* TO `reader`@`%`", CodeChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, f := fixture(t, ID)
			f.objects = ""
			f.existing, f.login, f.grant = tc.existing, tc.login, tc.grant
			wantCode(t, apply(t, a, f, m, st), tc.want)
			if f.restored != (tc.want == CodeChanged) {
				t.Fatal("unexpected import")
			}
		})
	}
	src.login = ""
	_, _, _, err = take(t, a, src)
	wantCode(t, err, CodeCredential)
	src.login = "reader@%"
	src.reads = 0
	src.driftGrants = true
	_, _, _, err = take(t, a, src)
	wantCode(t, err, CodeChanged)
}

func TestDumpSectionsAcrossWrites(t *testing.T) {
	check := checkStream([]schema{{Name: "blog"}, {Name: "other"}})
	sql := "USE `blog`;\n" + strings.Repeat("x", 8192) + "\nUSE `other`;\n" + complete
	for i := range len(sql) {
		if _, err := check.Write([]byte{sql[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if got := check.result(); got != fmt.Sprintf("%x", sha256.Sum256([]byte(sql))) {
		t.Fatal(got)
	}
}

func TestMissingWordPressSchema(t *testing.T) {
	a, f := fixture(t, ID)
	o := a.servers[testID]
	o.RequiredSchemas = []string{"blog", "another_blog"}
	a.servers[testID] = o
	_, _, _, err := take(t, a, f)
	wantCode(t, err, CodeIncompatible)
	if f.dumpArgs() != nil {
		t.Fatal("dumped the wrong schema")
	}
}

func TestBootstrapAccountMissing(t *testing.T) {
	for _, engine := range []string{ID, MariaID} {
		a, f := fixture(t, engine)
		f.app = "missing"
		_, _, _, err := take(t, a, f)
		wantCode(t, err, CodeCredential)
	}
	a, f := fixture(t, ID)
	f.account = "healthcheck\tlocalhost\tcaching_sha2_password\t\t0\t0\t0\t0\tN\tN"
	_, _, warnings, err := take(t, a, f)
	if err != nil || len(warnings) != 1 {
		t.Fatal(err, warnings)
	}
	wantCode(t, warnings[0], CodeAccounts)
}
