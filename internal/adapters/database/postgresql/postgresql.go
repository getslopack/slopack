// Package postgresql is the PostgreSQL database adapter. It runs the server's
// own pg_dump, pg_restore, and psql inside the database service; see
// docs/compatibility.md.
package postgresql

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	ID = "db.postgresql"

	CodeInvalidArgument     domain.Code = "postgresql.invalid_argument"
	CodeDumpUnreadable      domain.Code = "postgresql.dump_unreadable"
	CodeTargetNotEmpty      domain.Code = "postgresql.target_not_empty"
	CodeIncompatible        domain.Code = "postgresql.incompatible"
	CodeUnsupportedRole     domain.Code = "postgresql.unsupported_role"
	CodePasswordMissing     domain.Code = "postgresql.password_missing"
	CodePasswordNotCaptured domain.Code = "postgresql.password_not_captured"
	CodeDatabaseExcluded    domain.Code = "postgresql.database_excluded"
	CodeDatabaseSkipped     domain.Code = "postgresql.database_skipped"

	FeatureLogicalDump domain.Feature = "logical_dump"
)

// v1DumpName is the one dump of payload version 1.
const v1DumpName = "database.dump"

// maintenance is the database slopack connects to unless configured.
const maintenance = "postgres"

var (
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	// identifier is an unquoted PostgreSQL name; other names are not supported yet.
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	encoding   = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	locale     = regexp.MustCompile(`^[A-Za-z0-9_.@-]{0,64}$`)
	version    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	libcName   = regexp.MustCompile(`^(musl|glibc) [0-9][0-9.]*$`)
)

// Options configure one database server. They come from the resource's
// adapter config.
type Options struct {
	Service string
	// Quiesce favors faster dumps while the project's writers are stopped.
	Quiesce bool
	// User is the role slopack connects as; empty means the service's
	// POSTGRES_USER, or postgres, as the image sets up.
	User string
	// Database is the one slopack connects to for the catalog; empty means postgres.
	Database string
	// Exclude are user databases the snapshot leaves out.
	Exclude []string
	// Passwords map a role to the variable of the service's environment
	// that holds its password.
	Passwords map[string]string
}

func (o Options) validate() error {
	switch {
	case !serviceName.MatchString(o.Service):
		return invalid("", "service %q is not a valid service name", o.Service)
	case o.User != "" && !identifier.MatchString(o.User) || o.Database != "" && !identifier.MatchString(o.Database):
		return invalid("", "database and user must be unquoted PostgreSQL names")
	case slices.ContainsFunc(o.Exclude, func(n string) bool { return !identifier.MatchString(n) }):
		return invalid("", "exclude must list unquoted PostgreSQL names")
	}
	for role, v := range o.Passwords {
		if !identifier.MatchString(role) || !envName.MatchString(v) {
			return invalid("", "passwords must map unquoted role names to variable names")
		}
	}
	return nil
}

func (o Options) db() string {
	if o.Database == "" {
		return maintenance
	}
	return o.Database
}

// PostgreSQL handles every db.postgresql resource, one server each.
type PostgreSQL struct {
	servers map[domain.ResourceID]Options
}

func New(servers map[domain.ResourceID]Options) (*PostgreSQL, error) {
	services := map[string]bool{}
	for _, o := range servers {
		if err := o.validate(); err != nil {
			return nil, err
		}
		if services[o.Service] {
			return nil, invalid("", "service %q is named by two resources", o.Service)
		}
		services[o.Service] = true
	}
	return &PostgreSQL{servers: servers}, nil
}

// ForRestore returns the adapter configured as it was at capture, from the
// adapter metadata of each resource.
func ForRestore(metadata map[domain.ResourceID]func(v any) error) (*PostgreSQL, error) {
	servers := map[domain.ResourceID]Options{}
	for id, decode := range metadata {
		meta, err := decodeMetadata(id, decode)
		if err != nil {
			return nil, err
		}
		servers[id] = Options{Service: meta.Service, User: meta.User, Database: meta.Database}
	}
	return New(servers)
}

func invalid(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf(format, args...)}
}

func (p *PostgreSQL) server(id domain.ResourceID) (Options, error) {
	o, ok := p.servers[id]
	if !ok {
		return Options{}, invalid(id, "the resource has no configuration")
	}
	return o, nil
}

func (p *PostgreSQL) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities(
		[]domain.Phase{domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck},
		[]domain.Feature{FeatureLogicalDump},
	)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 2, Capabilities: caps}
}

// Metadata is the adapter_metadata.
type Metadata struct {
	// Service, User and Database configure the adapter at restore.
	Service          string `yaml:"service"`
	User             string `yaml:"user"`
	Database         string `yaml:"database"`
	ServerVersionNum int    `yaml:"server_version_num"`
	// LibC is the C library of the service, such as "musl 1.2.6"; empty if unknown.
	LibC        string            `yaml:"libc,omitempty"`
	Databases   []Database        `yaml:"databases,omitempty"`
	Roles       []Role            `yaml:"roles,omitempty"`
	Memberships []Membership      `yaml:"memberships,omitempty"`
	Passwords   map[string]string `yaml:"passwords,omitempty"`

	// Payload version 1 captured one database, Database, with these settings.
	Encoding   string `yaml:"encoding,omitempty"`
	Collate    string `yaml:"collate,omitempty"`
	Ctype      string `yaml:"ctype,omitempty"`
	DumpFormat string `yaml:"dump_format,omitempty"`
}

type Database struct {
	Name       string      `yaml:"name" json:"name"`
	Owner      string      `yaml:"owner,omitempty" json:"owner"`
	Encoding   string      `yaml:"encoding" json:"encoding"`
	Provider   string      `yaml:"provider" json:"provider"`
	Collate    string      `yaml:"collate" json:"collate"`
	Ctype      string      `yaml:"ctype" json:"ctype"`
	Locale     string      `yaml:"locale,omitempty" json:"locale"`
	Extensions []Extension `yaml:"extensions,omitempty" json:"-"`
	Artifact   string      `yaml:"artifact" json:"-"`
}

type Extension struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
}

// Role is a role as the catalog describes it. Its password is never kept.
type Role struct {
	Name        string `yaml:"name" json:"name"`
	Super       bool   `yaml:"-" json:"super"`
	Login       bool   `yaml:"login,omitempty" json:"login"`
	CreateDB    bool   `yaml:"createdb,omitempty" json:"createdb"`
	CreateRole  bool   `yaml:"createrole,omitempty" json:"createrole"`
	Replication bool   `yaml:"replication,omitempty" json:"replication"`
	BypassRLS   bool   `yaml:"bypassrls,omitempty" json:"bypassrls"`
	NoInherit   bool   `yaml:"noinherit,omitempty" json:"noinherit"`
	ConnLimit   int    `yaml:"connection_limit" json:"connlimit"`
	Password    bool   `yaml:"password,omitempty" json:"password"`
}

// Membership grants Role to Member.
type Membership struct {
	Role   string `yaml:"role" json:"role"`
	Member string `yaml:"member" json:"member"`
	Admin  bool   `yaml:"admin,omitempty" json:"admin"`
	// Payload version 2 keeps INHERIT and SET of PostgreSQL 16 and later.
	NoInherit bool `yaml:"noinherit,omitempty" json:"noinherit"`
	NoSet     bool `yaml:"noset,omitempty" json:"noset"`
}

func dumpName(db string) string { return "databases/" + db + ".dump" }

// decodeMetadata reads and checks metadata from the archive, turning payload
// version 1 into the shape of version 2.
func decodeMetadata(id domain.ResourceID, decode func(v any) error) (Metadata, error) {
	var meta Metadata
	if err := decode(&meta); err != nil {
		return Metadata{}, invalid(id, "adapter metadata: %v", err)
	}
	if meta.Encoding != "" && len(meta.Databases) == 0 {
		meta.Databases = []Database{{Name: meta.Database, Encoding: meta.Encoding, Provider: "libc",
			Collate: meta.Collate, Ctype: meta.Ctype, Artifact: v1DumpName}}
		meta.Database, meta.Encoding, meta.Collate, meta.Ctype, meta.DumpFormat = maintenance, "", "", "", ""
	}
	bad := func(what string) (Metadata, error) {
		return Metadata{}, invalid(id, "adapter metadata holds an invalid %s", what)
	}
	if err := (Options{Service: meta.Service, User: meta.User, Database: meta.Database}).validate(); err != nil || meta.User == "" {
		return bad("service, user, or database")
	}
	if meta.LibC != "" && !libcName.MatchString(meta.LibC) {
		return bad("C library")
	}
	roles := map[string]bool{}
	for _, r := range meta.Roles {
		if !identifier.MatchString(r.Name) {
			return bad("role")
		}
		roles[r.Name] = true
	}
	for _, m := range meta.Memberships {
		if !identifier.MatchString(m.Role) || !roles[m.Member] {
			return bad("membership")
		}
	}
	for role, v := range meta.Passwords {
		if !roles[role] || !envName.MatchString(v) {
			return bad("password variable")
		}
	}
	for _, d := range meta.Databases {
		ok := identifier.MatchString(d.Name) && (d.Owner == "" || identifier.MatchString(d.Owner)) &&
			encoding.MatchString(d.Encoding) && slices.Contains([]string{"libc", "icu", "builtin"}, d.Provider) &&
			locale.MatchString(d.Collate) && locale.MatchString(d.Ctype) && locale.MatchString(d.Locale) &&
			(d.Artifact == dumpName(d.Name) || d.Artifact == v1DumpName && len(meta.Databases) == 1)
		for _, e := range d.Extensions {
			ok = ok && identifier.MatchString(e.Name) && version.MatchString(e.Version)
		}
		if !ok {
			return bad("database")
		}
	}
	return meta, nil
}

func (p *PostgreSQL) exec(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, cmd contracts.ServiceCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if exec == nil {
		return invalid(id, "the database needs a runtime to run in")
	}
	cmd.Service = o.Service
	return exec.Exec(ctx, cmd)
}

// query runs SQL through psql's stdin, so variables are quoted by psql
// (:'name') instead of being pasted into the statement.
func (p *PostgreSQL) query(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, db, sql string, vars ...string) (string, error) {
	args := []string{"psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1", "-U", o.User, "-d", db}
	for _, v := range vars {
		args = append(args, "-v", v)
	}
	args = append(args, "-f", "-")
	var out bytes.Buffer
	err := p.exec(ctx, exec, id, o, contracts.ServiceCommand{Args: args, Stdin: strings.NewReader(sql), Stdout: &out})
	return strings.TrimSpace(out.String()), err
}

func (p *PostgreSQL) queryJSON(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, db, sql string, v any) error {
	out, err := p.query(ctx, exec, id, o, db, sql)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf("unexpected server answer: %v", err)}
	}
	return nil
}

// serverFields describes the server. datlocale is datlocprovider's locale
// since PostgreSQL 17, so both are read through to_jsonb.
const serverFields = `
  'version', current_setting('server_version_num')::int,
  'databases', (select coalesce(json_agg(json_build_object(
      'name', datname, 'owner', pg_get_userbyid(datdba), 'encoding', pg_encoding_to_char(encoding),
      'provider', case coalesce(to_jsonb(d)->>'datlocprovider', 'c') when 'i' then 'icu' when 'b' then 'builtin' else 'libc' end,
      'collate', datcollate, 'ctype', datctype, 'locale', coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale', ''))
    order by datname), '[]')
    from pg_database d where datallowconn and not datistemplate)`

const restoreSQL = `select json_build_object(` + serverFields + `,
  'roles', (select coalesce(json_agg(rolname), '[]') from pg_roles),
  'extensions', (select coalesce(json_agg(name), '[]') from pg_available_extensions));`

// captureSQL lists the roles other than predefined ones and the bootstrap
// superuser, which every server has. pg_authid needs a superuser.
const captureSQL = `select json_build_object(` + serverFields + `,
  'captured_roles', (select coalesce(json_agg(json_build_object(
      'name', rolname, 'super', rolsuper, 'login', rolcanlogin, 'createdb', rolcreatedb, 'createrole', rolcreaterole,
      'replication', rolreplication, 'bypassrls', rolbypassrls, 'noinherit', not rolinherit,
      'connlimit', rolconnlimit, 'password', rolpassword is not null) order by rolname), '[]')
    from pg_authid where rolname !~ '^pg_' and oid <> 10),
  'memberships', (select coalesce(json_agg(json_build_object(
      'role', r.rolname, 'member', m.rolname, 'admin', a.admin_option,
      'noinherit', not coalesce((to_jsonb(a)->>'inherit_option')::bool, true),
      'noset', not coalesce((to_jsonb(a)->>'set_option')::bool, true)) order by r.rolname, m.rolname), '[]')
    from pg_auth_members a join pg_roles r on r.oid = a.roleid join pg_roles m on m.oid = a.member
    where m.rolname !~ '^pg_' and m.oid <> 10));`

const extensionsSQL = `select coalesce(json_agg(json_build_object('name', extname, 'version', extversion) order by extname), '[]')
from pg_extension where extname <> 'plpgsql';`

const relationsSQL = `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%';`

type serverInfo struct {
	CapturedRoles []Role       `json:"captured_roles"`
	Memberships   []Membership `json:"memberships"`
	Version       int          `json:"version"`
	Roles         []string     `json:"roles"`
	Extensions    []string     `json:"extensions"`
	Databases     []Database   `json:"databases"`
	LibC          string       `json:"-"`
}

func (p *PostgreSQL) describe(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, sql string) (serverInfo, error) {
	var s serverInfo
	var wg sync.WaitGroup
	var catalogErr error
	wg.Go(func() {
		catalogErr = p.queryJSON(ctx, exec, id, o, o.db(), sql, &s)
	})
	var out bytes.Buffer
	// musl reports no collation version, so the C library is read from ldd,
	// which writes to stderr and, on musl, exits with 1.
	err := p.exec(ctx, exec, id, o, contracts.ServiceCommand{Args: []string{"sh", "-c", "ldd --version 2>&1 | head -n 2"}, Stdout: &out})
	wg.Wait()
	if catalogErr != nil {
		return s, catalogErr
	}
	if errors.Is(err, context.Canceled) {
		return s, err
	}
	if err == nil {
		s.LibC = parseLibC(out.String())
	}
	return s, nil
}

// superuser is the role the image created the server with: POSTGRES_USER
// of the service's environment, which may come from an env_file, or postgres.
func (p *PostgreSQL) superuser(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options) (string, error) {
	var out bytes.Buffer
	if err := p.exec(ctx, exec, id, o, contracts.ServiceCommand{
		Args: []string{"sh", "-c", `printf %s "${POSTGRES_USER:-postgres}"`}, Stdout: &out}); err != nil {
		return "", err
	}
	if !identifier.MatchString(out.String()) {
		return "", invalid(id, "POSTGRES_USER of service %q is not an unquoted PostgreSQL name; name the user in .slopack.yaml", o.Service)
	}
	return out.String(), nil
}

func parseLibC(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var lib, ver string
	switch {
	case strings.HasPrefix(lines[0], "musl libc") && len(lines) > 1:
		lib, ver = "musl", strings.TrimPrefix(strings.TrimSpace(lines[1]), "Version ")
	case strings.Contains(lines[0], "GLIBC") || strings.Contains(lines[0], "GNU libc"):
		f := strings.Fields(lines[0])
		lib, ver = "glibc", f[len(f)-1]
	}
	if s := lib + " " + ver; libcName.MatchString(s) {
		return s
	}
	return ""
}

func (p *PostgreSQL) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	id := in.Resource.ID
	o, err := p.server(id)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if o.User == "" {
		if o.User, err = p.superuser(ctx, in.Exec, id, o); err != nil {
			return contracts.CaptureResult{}, err
		}
	}
	s, err := p.describe(ctx, in.Exec, id, o, captureSQL)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	meta := Metadata{Service: o.Service, User: o.User, Database: o.db(), ServerVersionNum: s.Version, LibC: s.LibC}
	var warnings []error
	warn := func(code domain.Code, format string, args ...any) {
		warnings = append(warnings, &domain.Error{Code: code, Resource: id, Message: fmt.Sprintf(format, args...)})
	}

	names := map[string]bool{}
	for _, r := range s.CapturedRoles {
		switch {
		case r.Super:
			return contracts.CaptureResult{}, &domain.Error{Code: CodeUnsupportedRole, Resource: id, Message: fmt.Sprintf(
				"role %q is a superuser; only the server's bootstrap superuser is supported", r.Name)}
		case !identifier.MatchString(r.Name):
			return contracts.CaptureResult{}, &domain.Error{Code: CodeUnsupportedRole, Resource: id, Message: fmt.Sprintf(
				"role %q needs quoting, which is not supported yet", r.Name)}
		}
		names[r.Name] = true
	}
	meta.Roles = s.CapturedRoles
	for _, m := range s.Memberships {
		if identifier.MatchString(m.Role) && names[m.Member] {
			meta.Memberships = append(meta.Memberships, m)
		}
	}
	if meta.Passwords, err = p.checkPasswords(ctx, in.Exec, id, o, s.CapturedRoles, warn); err != nil {
		return contracts.CaptureResult{}, err
	}

	present := map[string]bool{}
	for _, d := range s.Databases {
		present[d.Name] = true
		switch {
		case slices.Contains(o.Exclude, d.Name):
			warn(CodeDatabaseExcluded, "database %s is excluded, so it is not in the snapshot", d.Name)
			continue
		case d.Name == maintenance:
			n, err := p.query(ctx, in.Exec, id, o, d.Name, relationsSQL)
			if err != nil {
				return contracts.CaptureResult{}, err
			}
			if n != "0" {
				warn(CodeDatabaseSkipped, "the system database postgres holds %s relations, which are not in the snapshot; "+
					"move them into a database of their own", n)
			}
			continue
		case !identifier.MatchString(d.Name) || !identifier.MatchString(d.Owner):
			return contracts.CaptureResult{}, invalid(id, "database %q or its owner needs quoting, which is not supported yet", d.Name)
		}
		if err := p.queryJSON(ctx, in.Exec, id, o, d.Name, extensionsSQL, &d.Extensions); err != nil {
			return contracts.CaptureResult{}, err
		}
		d.Artifact = dumpName(d.Name)
		meta.Databases = append(meta.Databases, d)
	}
	for _, n := range o.Exclude {
		if !present[n] {
			return contracts.CaptureResult{}, invalid(id, "exclude names database %s, which the server does not have", n)
		}
	}
	for _, d := range meta.Databases {
		w, err := out.Create(d.Artifact, true)
		if err != nil {
			return contracts.CaptureResult{}, err
		}
		if err := p.dump(ctx, in.Exec, id, o, d.Name, w); err != nil {
			_ = w.Close()
			return contracts.CaptureResult{}, err
		}
		if err := w.Close(); err != nil {
			return contracts.CaptureResult{}, err
		}
	}
	return contracts.CaptureResult{Metadata: meta, Warnings: warnings, Engine: &domain.Engine{
		Name: "postgresql", Version: fmt.Sprintf("%d.%d", meta.ServerVersionNum/10000, meta.ServerVersionNum%10000)}}, nil
}

// checkPasswords returns the password variables of roles that need one, and
// warns about roles whose password the snapshot cannot restore.
func (p *PostgreSQL) checkPasswords(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options,
	roles []Role, warn func(domain.Code, string, ...any)) (map[string]string, error) {
	out := map[string]string{}
	for _, role := range slices.Sorted(maps.Keys(o.Passwords)) {
		if !slices.ContainsFunc(roles, func(r Role) bool { return r.Name == role }) {
			return nil, invalid(id, "passwords names role %s, which the server does not have, or which is its bootstrap superuser", role)
		}
	}
	for _, r := range roles {
		v, mapped := o.Passwords[r.Name]
		if !mapped {
			if r.Password {
				warn(CodePasswordNotCaptured, "role %s has a password, which the snapshot does not keep; "+
					"map it to a variable of service %s under passwords, or set it after restoring", r.Name, o.Service)
			}
			continue
		}
		if _, err := p.password(ctx, exec, id, o, r.Name, v); err != nil {
			return nil, err
		}
		out[r.Name] = v
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// password reads a role's password from the service's environment. Only
// ASCII passwords are supported: PostgreSQL normalizes others with
// SASLprep before hashing them.
func (p *PostgreSQL) password(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, role, variable string) (string, error) {
	var out bytes.Buffer
	err := p.exec(ctx, exec, id, o, contracts.ServiceCommand{Args: []string{"printenv", variable}, Stdout: &out})
	pw := strings.TrimSuffix(out.String(), "\n")
	switch {
	case errors.Is(err, context.Canceled):
		return "", err
	case err != nil || pw == "":
		return "", &domain.Error{Code: CodePasswordMissing, Resource: id, Message: fmt.Sprintf(
			"the password of role %s comes from %s, which service %s does not set", role, variable, o.Service)}
	case strings.ContainsFunc(pw, func(r rune) bool { return r < 0x20 || r > 0x7e }):
		return "", invalid(id, "the password of role %s in %s has characters other than printable ASCII, which slopack cannot hash yet", role, variable)
	}
	return pw, nil
}

// dump streams pg_dump into w and, at the same time, through pg_restore
// -f /dev/null, which reads the whole dump. pg_restore --list would miss a
// truncated dump.
func (p *PostgreSQL) dump(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, db string, w io.Writer) error {
	pr, pw := io.Pipe()
	checked := make(chan error, 1)
	go func() {
		err := p.exec(ctx, exec, id, o, contracts.ServiceCommand{Args: []string{"pg_restore", "-f", "/dev/null"}, Stdin: pr})
		// Unblock pg_dump if pg_restore stopped reading.
		_ = pr.CloseWithError(errors.New("dump check stopped"))
		checked <- err
	}()
	args := []string{"pg_dump", "-Fc"}
	if o.Quiesce {
		// Keep the stream small on both Docker pipes (dump and check)
		// without paying the default compression cost during downtime.
		args = append(args, "-Z1")
	}
	dumpErr := p.exec(ctx, exec, id, o, contracts.ServiceCommand{
		Args:   append(args, "--no-password", "-U", o.User, "-d", db),
		Stdout: io.MultiWriter(w, pw),
	})
	// A check that ended before pg_dump did is the cause; otherwise a failed
	// pg_dump also fails the check, and pg_dump's error is the one to report.
	var checkErr error
	checkFirst := false
	select {
	case checkErr = <-checked:
		checkFirst = true
	default:
	}
	_ = pw.CloseWithError(dumpErr)
	if !checkFirst {
		checkErr = <-checked
	}
	unreadable := func() error {
		return &domain.Error{Code: CodeDumpUnreadable, Resource: id, Message: fmt.Sprintf("pg_restore cannot read the dump of %s: %v", db, checkErr)}
	}
	switch {
	case errors.Is(dumpErr, context.Canceled) || errors.Is(checkErr, context.Canceled):
		return context.Canceled
	case checkFirst && checkErr != nil:
		return unreadable()
	case dumpErr != nil:
		return dumpErr
	case checkErr != nil:
		return unreadable()
	}
	return nil
}

// Restore checks the target server, then creates the roles and databases and
// imports the dumps. Nothing is changed until every check has passed. An
// existing database must be empty: restoring never merges data.
func (p *PostgreSQL) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	id := in.Resource.ID
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	meta, err := decodeMetadata(id, in.DecodeMetadata)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	dumps := map[string]io.ReadCloser{}
	defer func() {
		for _, d := range dumps {
			_ = d.Close()
		}
	}()
	for _, d := range meta.Databases {
		r, err := artifacts.Open(d.Artifact)
		if err != nil {
			return contracts.RestoreResult{}, invalid(id, "the dump of %s is missing: %v", d.Name, err)
		}
		dumps[d.Name] = r
	}
	if in.Runtime == nil {
		return contracts.RestoreResult{}, invalid(id, "the database needs a runtime to run in")
	}
	o := Options{Service: meta.Service, User: meta.User, Database: meta.Database}
	if err := in.Runtime.StartServices(ctx, o.Service); err != nil {
		return contracts.RestoreResult{}, err
	}
	s, err := p.describe(ctx, in.Runtime, id, o, restoreSQL)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if issues := incompatible(meta, s); len(issues) > 0 {
		return contracts.RestoreResult{}, &domain.Error{Code: CodeIncompatible, Resource: id, Message: strings.Join(issues, "; ")}
	}
	existing := map[string]Database{}
	for _, d := range s.Databases {
		existing[d.Name] = d
	}
	for _, d := range meta.Databases {
		if _, ok := existing[d.Name]; !ok {
			continue
		}
		n, err := p.query(ctx, in.Runtime, id, o, d.Name, relationsSQL)
		if err != nil {
			return contracts.RestoreResult{}, err
		}
		if n != "0" {
			return contracts.RestoreResult{}, &domain.Error{Code: CodeTargetNotEmpty, Resource: id,
				Message: fmt.Sprintf("database %s already holds %s relations; restore needs an empty database", d.Name, n)}
		}
	}
	script, err := p.rolesScript(ctx, in.Runtime, id, o, meta, s.Roles)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if script != "" {
		if _, err := p.query(ctx, in.Runtime, id, o, o.db(), script); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	if in.OnImportReady != nil {
		in.OnImportReady()
	}
	for _, d := range meta.Databases {
		if e, ok := existing[d.Name]; !ok {
			if err := p.exec(ctx, in.Runtime, id, o, contracts.ServiceCommand{Args: createdb(o, d)}); err != nil {
				return contracts.RestoreResult{}, err
			}
		} else if d.Owner != "" && e.Owner != d.Owner {
			if _, err := p.query(ctx, in.Runtime, id, o, o.db(), `alter database :"db" owner to :"owner";`,
				"db="+d.Name, "owner="+d.Owner); err != nil {
				return contracts.RestoreResult{}, err
			}
		}
		err := p.exec(ctx, in.Runtime, id, o, contracts.ServiceCommand{
			Args: []string{"pg_restore", "--exit-on-error", "--single-transaction", "--no-password",
				"-U", o.User, "-d", d.Name},
			Stdin: dumps[d.Name],
		})
		if err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	return contracts.RestoreResult{}, nil
}

func createdb(o Options, d Database) []string {
	args := []string{"createdb", "--no-password", "-U", o.User, "-T", "template0", "-E", d.Encoding,
		"--locale-provider=" + d.Provider, "--lc-collate=" + d.Collate, "--lc-ctype=" + d.Ctype}
	if d.Owner != "" {
		args = append(args, "-O", d.Owner)
	}
	switch {
	case d.Provider == "icu" && d.Locale != "":
		args = append(args, "--icu-locale="+d.Locale)
	case d.Provider == "builtin" && d.Locale != "":
		args = append(args, "--builtin-locale="+d.Locale)
	}
	return append(args, "--", d.Name)
}

// incompatible lists what stops the snapshot from being restored into the
// server as it is: a logical restore would succeed but change behavior, as
// sorting under another C library, or fail halfway.
func incompatible(meta Metadata, s serverInfo) []string {
	var issues []string
	if a, b := meta.ServerVersionNum/10000, s.Version/10000; a != b {
		issues = append(issues, fmt.Sprintf("the snapshot is of PostgreSQL %d, and the service here runs %d; slopack does not upgrade or downgrade", a, b))
	}
	var sorted []string
	for _, d := range meta.Databases {
		if d.Provider == "libc" && (!cLocale(d.Collate) || !cLocale(d.Ctype)) {
			sorted = append(sorted, d.Name)
		}
	}
	if len(sorted) > 0 && meta.LibC != "" && meta.LibC != s.LibC {
		here := s.LibC
		if here == "" {
			here = "a C library slopack cannot identify"
		}
		issues = append(issues, fmt.Sprintf("%s sort with the C library, which was %s at the snapshot, and the service here has %s; "+
			"run the image of the snapshot", strings.Join(sorted, ", "), meta.LibC, here))
	}
	existing := map[string]Database{}
	for _, d := range s.Databases {
		existing[d.Name] = d
	}
	roles := map[string]bool{}
	for _, r := range s.Roles {
		roles[r] = true
	}
	for _, r := range meta.Roles {
		roles[r.Name] = true
	}
	for _, d := range meta.Databases {
		if e, ok := existing[d.Name]; ok && (e.Encoding != d.Encoding || e.Provider != d.Provider ||
			e.Collate != d.Collate || e.Ctype != d.Ctype || e.Locale != d.Locale) {
			issues = append(issues, fmt.Sprintf("database %s exists here with encoding %s and locale %s/%s/%s, and the snapshot has %s and %s/%s/%s",
				d.Name, e.Encoding, e.Provider, e.Collate, e.Ctype, d.Encoding, d.Provider, d.Collate, d.Ctype))
		}
		if d.Owner != "" && !roles[d.Owner] {
			issues = append(issues, fmt.Sprintf("database %s is owned by %s, a role neither in the snapshot nor here", d.Name, d.Owner))
		}
		for _, e := range d.Extensions {
			if !slices.Contains(s.Extensions, e.Name) {
				issues = append(issues, fmt.Sprintf("database %s uses extension %s, which the service here does not have", d.Name, e.Name))
			}
		}
	}
	for _, m := range meta.Memberships {
		if !roles[m.Role] {
			issues = append(issues, fmt.Sprintf("role %s is a member of %s, a role neither in the snapshot nor here", m.Member, m.Role))
		}
	}
	return issues
}

func cLocale(l string) bool {
	return l == "C" || l == "POSIX" || strings.EqualFold(l, "C.UTF-8") || strings.EqualFold(l, "C.utf8")
}

// rolesScript creates the roles the server lacks, grants the memberships,
// and sets the passwords as SCRAM verifiers, so no password reaches the
// server or its logs. Names come from checked metadata and are quoted by
// psql; verifiers hold only base64, $ and :.
func (p *PostgreSQL) rolesScript(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, o Options, meta Metadata, existing []string) (string, error) {
	var b strings.Builder
	set := func(name, value string) { fmt.Fprintf(&b, "\\set %s '%s'\n", name, value) }
	flag := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	for i, r := range meta.Roles {
		if slices.Contains(existing, r.Name) {
			continue
		}
		set(fmt.Sprintf("r%d", i), r.Name)
		fmt.Fprintf(&b, "create role :\"r%d\" with %s %s %s %s %s %s connection limit %d;\n", i,
			flag(r.Login, "login", "nologin"), flag(r.CreateDB, "createdb", "nocreatedb"),
			flag(r.CreateRole, "createrole", "nocreaterole"), flag(r.Replication, "replication", "noreplication"),
			flag(r.BypassRLS, "bypassrls", "nobypassrls"), flag(r.NoInherit, "noinherit", "inherit"), r.ConnLimit)
	}
	for i, m := range meta.Memberships {
		set(fmt.Sprintf("g%d", i), m.Role)
		set(fmt.Sprintf("m%d", i), m.Member)
		fmt.Fprintf(&b, "grant :\"g%d\" to :\"m%d\" with admin %t, inherit %t, set %t;\n", i, i, m.Admin, !m.NoInherit, !m.NoSet)
	}
	for i, role := range slices.Sorted(maps.Keys(meta.Passwords)) {
		pw, err := p.password(ctx, exec, id, o, role, meta.Passwords[role])
		if err != nil {
			return "", err
		}
		v, err := scramVerifier(pw)
		if err != nil {
			return "", err
		}
		set(fmt.Sprintf("p%d", i), role)
		set(fmt.Sprintf("v%d", i), v)
		fmt.Fprintf(&b, "alter role :\"p%d\" password :'v%d';\n", i, i)
	}
	return b.String(), nil
}

func (p *PostgreSQL) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	o, err := p.server(in.Resource.ID)
	if err != nil {
		return contracts.CheckResult{}, err
	}
	if _, err = p.query(ctx, in.Exec, in.Resource.ID, o, o.db(), "select 1;"); err != nil {
		return contracts.CheckResult{}, err
	}
	var res contracts.CheckResult
	for _, ch := range in.Checks {
		res.Checks = append(res.Checks, p.check(ctx, in, o, ch))
	}
	return res, nil
}

// check runs the query of an sql check; with Expected set, its output, as
// psql prints it unaligned and without headers, must equal it.
func (p *PostgreSQL) check(ctx context.Context, in contracts.VerifyInput, o Options, ch domain.Check) error {
	if ch.Type != domain.CheckSQL {
		return fmt.Errorf("the database does not run %s checks", ch.Type)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	got, err := p.query(ctx, in.Exec, in.Resource.ID, o, o.db(), ch.Query)
	if err != nil {
		return err
	}
	if want := strings.TrimSpace(ch.Expected); want != "" && got != want {
		if r := []rune(got); len(r) > 100 {
			got = string(r[:100]) + "..."
		}
		return fmt.Errorf("the query returned %q, want %q", got, want)
	}
	return nil
}
