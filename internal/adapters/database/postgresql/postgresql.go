// Package postgresql is the PostgreSQL database adapter. It runs the server's
// own pg_dump, pg_restore, and psql inside the database service; see
// docs/compatibility.md.
package postgresql

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	ID = "db.postgresql"

	CodeInvalidArgument domain.Code = "postgresql.invalid_argument"
	CodeDumpUnreadable  domain.Code = "postgresql.dump_unreadable"
	CodeTargetNotEmpty  domain.Code = "postgresql.target_not_empty"

	FeatureLogicalDump domain.Feature = "logical_dump"
)

const dumpName = "database.dump"

var (
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	// identifier is an unquoted PostgreSQL name; other names are not supported yet.
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	encoding   = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	locale     = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)
)

// Options name the database. They come from the resource's adapter config.
type Options struct {
	Service  string
	Database string
	User     string
}

type PostgreSQL struct {
	opt Options
}

func New(opt Options) (*PostgreSQL, error) {
	if !serviceName.MatchString(opt.Service) {
		return nil, invalid("", "service %q is not a valid service name", opt.Service)
	}
	if !identifier.MatchString(opt.Database) || !identifier.MatchString(opt.User) {
		return nil, invalid("", "database and user must be unquoted PostgreSQL names")
	}
	return &PostgreSQL{opt: opt}, nil
}

// ForRestore returns the adapter configured as it was at capture, from the
// resource's adapter metadata.
func ForRestore(decodeMetadata func(v any) error) (*PostgreSQL, error) {
	var meta Metadata
	if err := decodeMetadata(&meta); err != nil {
		return nil, invalid("", "adapter metadata: %v", err)
	}
	return New(Options{Service: meta.Service, Database: meta.Database, User: meta.User})
}

func invalid(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf(format, args...)}
}

func (p *PostgreSQL) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities(
		[]domain.Phase{domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck},
		[]domain.Feature{FeatureLogicalDump},
	)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 1, Capabilities: caps}
}

// Metadata is the adapter_metadata of payload version 1.
type Metadata struct {
	// Service, Database and User configure the adapter at restore.
	Service          string `yaml:"service"`
	Database         string `yaml:"database"`
	User             string `yaml:"user"`
	ServerVersionNum int    `yaml:"server_version_num"`
	Encoding         string `yaml:"encoding"`
	Collate          string `yaml:"collate"`
	Ctype            string `yaml:"ctype"`
	DumpFormat       string `yaml:"dump_format"`
}

func (p *PostgreSQL) exec(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, cmd contracts.ServiceCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if exec == nil {
		return invalid(id, "the database needs a runtime to run in")
	}
	cmd.Service = p.opt.Service
	return exec.Exec(ctx, cmd)
}

// query runs SQL through psql's stdin, so variables are quoted by psql
// (:'name') instead of being pasted into the statement.
func (p *PostgreSQL) query(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, db, sql string, vars ...string) (string, error) {
	args := []string{"psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1", "-U", p.opt.User, "-d", db}
	for _, v := range vars {
		args = append(args, "-v", v)
	}
	args = append(args, "-f", "-")
	var out bytes.Buffer
	err := p.exec(ctx, exec, id, contracts.ServiceCommand{Args: args, Stdin: strings.NewReader(sql), Stdout: &out})
	return strings.TrimSpace(out.String()), err
}

const metadataSQL = `select current_setting('server_version_num'), pg_encoding_to_char(encoding), datcollate, datctype
from pg_database where datname = current_database();`

func (p *PostgreSQL) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	id := in.Resource.ID
	row, err := p.query(ctx, in.Exec, id, p.opt.Database, metadataSQL)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	meta, err := parseMetadata(row)
	if err != nil {
		return contracts.CaptureResult{}, &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: err.Error()}
	}
	meta.Service, meta.Database, meta.User, meta.DumpFormat = p.opt.Service, p.opt.Database, p.opt.User, "custom"

	w, err := out.Create(dumpName, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := p.dump(ctx, in.Exec, id, w); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{Metadata: meta}, w.Close()
}

func parseMetadata(row string) (Metadata, error) {
	f := strings.Split(row, "|")
	if len(f) != 4 {
		return Metadata{}, fmt.Errorf("unexpected server answer %q", row)
	}
	num, err := strconv.Atoi(f[0])
	if err != nil {
		return Metadata{}, fmt.Errorf("unexpected server version %q", f[0])
	}
	return Metadata{ServerVersionNum: num, Encoding: f[1], Collate: f[2], Ctype: f[3]}, nil
}

// dump streams pg_dump into w and, at the same time, through pg_restore
// -f /dev/null, which reads the whole dump. pg_restore --list would miss a
// truncated dump.
func (p *PostgreSQL) dump(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, w io.Writer) error {
	pr, pw := io.Pipe()
	checked := make(chan error, 1)
	go func() {
		err := p.exec(ctx, exec, id, contracts.ServiceCommand{Args: []string{"pg_restore", "-f", "/dev/null"}, Stdin: pr})
		// Unblock pg_dump if pg_restore stopped reading.
		_ = pr.CloseWithError(errors.New("dump check stopped"))
		checked <- err
	}()
	dumpErr := p.exec(ctx, exec, id, contracts.ServiceCommand{
		Args:   []string{"pg_dump", "-Fc", "--no-password", "-U", p.opt.User, "-d", p.opt.Database},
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
		return &domain.Error{Code: CodeDumpUnreadable, Resource: id, Message: fmt.Sprintf("pg_restore cannot read the dump: %v", checkErr)}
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

const existsSQL = `select count(*) from pg_database where datname = :'name';`

const relationsSQL = `select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%';`

// Restore imports the dump into the database, creating it with the captured
// encoding and locale if it does not exist. An existing database must be
// empty: restoring never merges data.
func (p *PostgreSQL) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	id := in.Resource.ID
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	var meta Metadata
	if err := in.DecodeMetadata(&meta); err != nil {
		return contracts.RestoreResult{}, invalid(id, "adapter metadata: %v", err)
	}
	dump, err := artifacts.Open(dumpName)
	if err != nil {
		return contracts.RestoreResult{}, invalid(id, "the dump is missing: %v", err)
	}
	defer func() { _ = dump.Close() }()
	if in.Runtime == nil {
		return contracts.RestoreResult{}, invalid(id, "the database needs a runtime to run in")
	}
	if err := in.Runtime.StartServices(ctx, p.opt.Service); err != nil {
		return contracts.RestoreResult{}, err
	}

	exists, err := p.query(ctx, in.Runtime, id, "postgres", existsSQL, "name="+p.opt.Database)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if exists == "1" {
		n, err := p.query(ctx, in.Runtime, id, p.opt.Database, relationsSQL)
		if err != nil {
			return contracts.RestoreResult{}, err
		}
		if n != "0" {
			return contracts.RestoreResult{}, &domain.Error{Code: CodeTargetNotEmpty, Resource: id,
				Message: fmt.Sprintf("database %s already holds %s relations; restore needs an empty database", p.opt.Database, n)}
		}
	} else if err := p.create(ctx, in.Runtime, id, meta); err != nil {
		return contracts.RestoreResult{}, err
	}

	err = p.exec(ctx, in.Runtime, id, contracts.ServiceCommand{
		Args: []string{"pg_restore", "--exit-on-error", "--single-transaction", "--no-password",
			"-U", p.opt.User, "-d", p.opt.Database},
		Stdin: dump,
	})
	return contracts.RestoreResult{}, err
}

func (p *PostgreSQL) create(ctx context.Context, exec contracts.CommandExecutor, id domain.ResourceID, meta Metadata) error {
	// The metadata comes from the archive, so it is checked before use.
	if !encoding.MatchString(meta.Encoding) || !locale.MatchString(meta.Collate) || !locale.MatchString(meta.Ctype) {
		return invalid(id, "adapter metadata holds an invalid encoding or locale")
	}
	return p.exec(ctx, exec, id, contracts.ServiceCommand{Args: []string{
		"createdb", "--no-password", "-U", p.opt.User, "-T", "template0", "-E", meta.Encoding,
		"--lc-collate=" + meta.Collate, "--lc-ctype=" + meta.Ctype, "--", p.opt.Database,
	}})
}

func (p *PostgreSQL) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	_, err := p.query(ctx, in.Exec, in.Resource.ID, p.opt.Database, "select 1;")
	return contracts.CheckResult{}, err
}
