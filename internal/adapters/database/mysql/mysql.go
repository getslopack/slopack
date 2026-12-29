// Package mysql captures a Compose MySQL or MariaDB server with its own
// client tools. The two engines have distinct adapter IDs and payloads.
package mysql

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	ID                               = "db.mysql"
	MariaID                          = "db.mariadb"
	Artifact                         = "server.sql"
	CodeInvalid          domain.Code = "mysql.invalid_argument"
	CodeCommand          domain.Code = "mysql.command_failed"
	CodeDump             domain.Code = "mysql.invalid_dump"
	CodeIncompatible     domain.Code = "mysql.incompatible"
	CodeNonTransactional domain.Code = "mysql.non_transactional"
	CodeNotEmpty         domain.Code = "mysql.target_not_empty"
	CodeAccounts         domain.Code = "mysql.account_skipped"
	CodeCredential       domain.Code = "mysql.password_missing"
	CodeChanged          domain.Code = "mysql.catalog_changed"
)

var (
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	identifier  = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_$-]{0,63}$`)
	variable    = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	versionPair = regexp.MustCompile(`^[0-9]+\.[0-9]+`)
	digest      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type Options struct {
	Service         string            `yaml:"service"`
	Database        string            `yaml:"database"` // default schema for SQL checks
	Passwords       map[string]string `yaml:"passwords"`
	LockAllTables   bool              `yaml:"lock_all_tables"`
	DataDir         string            `yaml:"-"` // discovered from Compose
	RequiredSchemas []string          `yaml:"-"` // databases named by WordPress services
}

type Adapter struct {
	engine  string
	servers map[domain.ResourceID]Options
}

func problem(id domain.ResourceID, code domain.Code, msg string, args ...any) error {
	return &domain.Error{Code: code, Resource: id, Message: fmt.Sprintf(msg, args...)}
}

func InvalidDump(id domain.ResourceID) error {
	return problem(id, CodeDump, "missing, incomplete or inconsistent SQL dump or metadata")
}

func New(engine string, servers map[domain.ResourceID]Options) (*Adapter, error) {
	if engine != ID && engine != MariaID {
		return nil, problem("", CodeInvalid, "unknown database engine")
	}
	for id, o := range servers {
		if !serviceName.MatchString(o.Service) || !path.IsAbs(o.DataDir) || path.Clean(o.DataDir) != o.DataDir || o.DataDir == "/" {
			return nil, problem(id, CodeInvalid, "service must identify a recognized Compose database server with an absolute data directory")
		}
		if o.Database != "" && !validSchema(o.Database) {
			return nil, problem(id, CodeInvalid, "invalid database for SQL checks")
		}
		for user, v := range o.Passwords {
			if !userName.MatchString(user) || !variable.MatchString(v) {
				return nil, problem(id, CodeInvalid, "passwords must map account names to environment variable names")
			}
		}
	}
	return &Adapter{engine: engine, servers: servers}, nil
}

func (a *Adapter) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck}, []domain.Feature{"logical_dump"})
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: a.engine, Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 1, Capabilities: caps}
}

type session struct {
	Options
	id     domain.ResourceID
	engine string
	exec   contracts.CommandExecutor
}

func (a *Adapter) connect(id domain.ResourceID, exec contracts.CommandExecutor) (session, error) {
	o, ok := a.servers[id]
	if !ok || exec == nil {
		return session{}, problem(id, CodeInvalid, "the configured database needs its Compose runtime")
	}
	return session{o, id, a.engine, exec}, nil
}

// Read credentials only in the database container. No interpolation of
// service names, SQL or values in shell code. Never report client stderr:
// it may contain a failed INSERT or a statement setting a password.
const authScript = `
password=''
file=''
if [ "$1" = mariadb ]; then
 password=$MARIADB_ROOT_PASSWORD
 file=$MARIADB_ROOT_PASSWORD_FILE
fi
shift
if [ -z "$password$file" ]; then
 password=$MYSQL_ROOT_PASSWORD
 file=$MYSQL_ROOT_PASSWORD_FILE
fi
if [ -n "$file" ]; then password=$(cat "$file"); fi
[ -n "$password" ] || exit 1
export MYSQL_PWD="$password"
exec "$@"
`

func (s session) run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := contracts.ServiceCommand{Service: s.Service, Args: args, Stdin: in, Stdout: out}
	if err := s.exec.Exec(ctx, cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return problem(s.id, CodeCommand, "database command failed in service %q. Check that the server is ready, the client tools are installed and the root password is available", s.Service)
	}
	return nil
}

func (s session) tool(dump bool) []string {
	name := strings.TrimPrefix(s.engine, "db.")
	tool := name
	if dump {
		tool = "mysqldump"
		if s.engine == MariaID {
			tool = "mariadb-dump"
		}
	}
	return []string{"sh", "-ec", authScript, "slopack", name, tool, "--no-defaults", "--protocol=socket", "--user=root", "--default-character-set=utf8mb4"}
}

func (s session) client(ctx context.Context, db string, in io.Reader, out io.Writer) error {
	args := append(s.tool(false), "--batch", "--skip-column-names", "--raw", "--binary-mode", "--local-infile=0")
	if db != "" {
		args = append(args, "--database="+db)
	}
	return s.run(ctx, args, in, out)
}

func (s session) query(ctx context.Context, sql string) (string, error) {
	var out bytes.Buffer
	err := s.client(ctx, "", strings.NewReader(sql+"\n"), &out)
	return strings.TrimSuffix(out.String(), "\n"), err
}

const serverQuery = "SELECT VERSION(), @@lower_case_table_names, @@datadir, @@skip_networking;"

type server struct {
	Version string `yaml:"version"`
	Case    string `yaml:"lower_case_table_names"`
}

func (s session) inspect(ctx context.Context, wait bool) (server, error) {
	// Both official images briefly run a bootstrap server on the Unix
	// socket. Wait for the final instance before accepting an empty target.
	deadline := time.Now().Add(75 * time.Second)
	for {
		row, err := s.query(ctx, serverQuery)
		fields := strings.Split(row, "\t")
		if err == nil && len(fields) == 4 && fields[3] == "0" {
			v := fields[0]
			if versionPair.FindString(v) == "" || strings.Contains(strings.ToLower(v), "mariadb") != (s.engine == MariaID) || path.Clean(fields[2]) != s.DataDir {
				return server{}, problem(s.id, CodeIncompatible, "server engine or @@datadir differs from the Compose configuration")
			}
			return server{v, fields[1]}, nil
		}
		if !wait || time.Now().After(deadline) {
			if err != nil {
				return server{}, err
			}
			return server{}, problem(s.id, CodeIncompatible, "the database did not finish initialization or has skip_networking enabled")
		}
		select {
		case <-ctx.Done():
			return server{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (a *Adapter) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	s, err := a.connect(in.Resource.ID, in.Exec)
	if err != nil {
		return contracts.CheckResult{}, err
	}
	if _, err := s.inspect(ctx, false); err != nil {
		return contracts.CheckResult{}, err
	}
	var res contracts.CheckResult
	for _, ch := range in.Checks {
		res.Checks = append(res.Checks, s.check(ctx, ch))
	}
	return res, nil
}

func (s session) check(ctx context.Context, ch domain.Check) error {
	if ch.Type != domain.CheckSQL {
		return fmt.Errorf("expected an SQL check")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var b bytes.Buffer
	if err := s.client(ctx, s.Database, strings.NewReader(ch.Query+"\n"), &b); err != nil {
		return err
	}
	if want := strings.TrimSpace(ch.Expected); want != "" && strings.TrimSpace(b.String()) != want {
		return fmt.Errorf("SQL check returned an unexpected result")
	}
	return nil
}

func validSchema(name string) bool {
	return identifier.MatchString(name) && !slices.Contains([]string{"mysql", "information_schema", "performance_schema", "sys"}, strings.ToLower(name))
}
