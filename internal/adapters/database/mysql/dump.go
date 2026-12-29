package mysql

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

type schema struct {
	Name      string `yaml:"name"`
	Charset   string `yaml:"charset"`
	Collation string `yaml:"collation"`
}

type metadata struct {
	Service  string    `yaml:"service"`
	Engine   string    `yaml:"engine"`
	Server   server    `yaml:"server"`
	DataDir  string    `yaml:"data_dir"`
	Database string    `yaml:"database"`
	Locked   bool      `yaml:"lock_all_tables"`
	Schemas  []schema  `yaml:"schemas"`
	Accounts []account `yaml:"accounts,omitempty"`
	Catalog  string    `yaml:"catalog_sha256"`
	Dump     string    `yaml:"dump_sha256"`
}

// Bind the payload to the authenticated manifest even on dry runs and
// retention checks. The dump is read and checked again before starting SQL.
func RestoreOptions(id domain.ResourceID, engine string, decode func(any) error, sha string) (Options, error) {
	m, err := readMetadata(id, engine, decode)
	if err != nil {
		return Options{}, err
	}
	if m.Dump != sha {
		return Options{}, InvalidDump(id)
	}
	return Options{Service: m.Service, Database: m.Database, DataDir: m.DataDir}, nil
}

var charsetName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

func readMetadata(id domain.ResourceID, engine string, decode func(any) error) (metadata, error) {
	var m metadata
	if decode == nil || decode(&m) != nil || m.Engine != engine || versionPair.FindString(m.Server.Version) == "" ||
		!serviceName.MatchString(m.Service) || !path.IsAbs(m.DataDir) || path.Clean(m.DataDir) != m.DataDir || m.DataDir == "/" ||
		!digest.MatchString(m.Dump) || !digest.MatchString(m.Catalog) || len(m.Schemas) == 0 {
		return m, InvalidDump(id)
	}
	seen := map[string]bool{}
	for _, db := range m.Schemas {
		if !validSchema(db.Name) || seen[db.Name] || !charsetName.MatchString(db.Charset) || !charsetName.MatchString(db.Collation) {
			return m, InvalidDump(id)
		}
		seen[db.Name] = true
	}
	if !seen[m.Database] {
		return m, InvalidDump(id)
	}
	accounts := map[string]bool{}
	for _, u := range m.Accounts {
		if !u.valid(engine, seen) || accounts[u.key()] {
			return m, InvalidDump(id)
		}
		accounts[u.key()] = true
	}
	return m, nil
}

const systems = `('mysql','sys','information_schema','performance_schema')`
const schemasQuery = `SELECT SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME
 FROM information_schema.SCHEMATA WHERE BINARY SCHEMA_NAME NOT IN ` + systems + ` ORDER BY BINARY SCHEMA_NAME;`

// Hash object identities independently of the dump stream. HEX keeps
// arbitrary table, routine, event and trigger names out of delimiters.
const objectsQuery = `SELECT 'table', HEX(TABLE_SCHEMA), HEX(TABLE_NAME), TABLE_TYPE, COALESCE(ENGINE,'-')
 FROM information_schema.TABLES WHERE BINARY TABLE_SCHEMA NOT IN ` + systems + `;
SELECT 'trigger', HEX(TRIGGER_SCHEMA), HEX(TRIGGER_NAME) FROM information_schema.TRIGGERS WHERE BINARY TRIGGER_SCHEMA NOT IN ` + systems + `;
SELECT ROUTINE_TYPE, HEX(ROUTINE_SCHEMA), HEX(ROUTINE_NAME) FROM information_schema.ROUTINES WHERE BINARY ROUTINE_SCHEMA NOT IN ` + systems + `;
SELECT 'event', HEX(EVENT_SCHEMA), HEX(EVENT_NAME) FROM information_schema.EVENTS WHERE BINARY EVENT_SCHEMA NOT IN ` + systems + `;`

type catalog struct {
	schemas          []schema
	objects          int
	sum              string
	nonTransactional bool
}

func (s session) catalog(ctx context.Context) (catalog, error) {
	var c catalog
	rows, err := s.query(ctx, schemasQuery)
	if err != nil {
		return c, err
	}
	if rows != "" {
		for line := range strings.SplitSeq(rows, "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) != 3 || !validSchema(fields[0]) || !charsetName.MatchString(fields[1]) || !charsetName.MatchString(fields[2]) {
				return c, problem(s.id, CodeIncompatible, "unsupported database name, character set or collation")
			}
			c.schemas = append(c.schemas, schema{fields[0], fields[1], fields[2]})
		}
	}
	objects, err := s.query(ctx, objectsQuery)
	if err != nil {
		return c, err
	}
	list := strings.Split(objects, "\n")
	slices.Sort(list)
	for _, line := range list {
		if line == "" {
			continue
		}
		c.objects++
		fields := strings.Split(line, "\t")
		if fields[0] == "table" {
			if len(fields) != 5 {
				return c, problem(s.id, CodeIncompatible, "incomplete table catalog")
			}
			// A lock cannot make volatile or remote storage durable.
			switch {
			case fields[3] == "VIEW", fields[4] == "InnoDB" && fields[3] == "BASE TABLE":
			case fields[3] == "BASE TABLE" && (fields[4] == "MyISAM" || fields[4] == "Aria" && s.engine == MariaID):
				c.nonTransactional = true
			default:
				return c, problem(s.id, CodeIncompatible, "unsupported table type or storage engine")
			}
		}
	}
	sum := sha256.Sum256([]byte(rows + "\n" + strings.Join(list, "\n")))
	c.sum = hex.EncodeToString(sum[:])
	return c, nil
}

// The native clients end successful dumps with a dated comment. A clean
// EOF from compose exec is insufficient evidence of a complete stream.
var footer = regexp.MustCompile(`\n-- Dump completed on [0-9]{4}-[0-9]{2}-[0-9]{2} +[0-9]{1,2}:[0-9]{2}:[0-9]{2}\r?\n$`)

type streamCheck struct {
	sum     hash.Hash
	tail    []byte
	line    []byte
	missing map[string]bool
}

func checkStream(dbs []schema) *streamCheck {
	w := &streamCheck{sum: sha256.New(), missing: make(map[string]bool)}
	for _, d := range dbs {
		w.missing["USE "+quoteName(d.Name)+";"] = true
	}
	return w
}

// Require a section for every expected schema, even an empty one.
// Keep memory bounded for multi-megabyte INSERT statements.
func (w *streamCheck) sections(p []byte) {
	const limit = 128
	for len(p) > 0 && len(w.missing) > 0 {
		line, rest, end := bytes.Cut(p, []byte{'\n'})
		w.line = append(w.line, line[:min(len(line), limit-len(w.line))]...)
		if end {
			if len(w.line) < limit {
				delete(w.missing, string(bytes.TrimSuffix(w.line, []byte{'\r'})))
			}
			w.line = w.line[:0]
		}
		p = rest
	}
}

func (w *streamCheck) Write(p []byte) (int, error) {
	w.sections(p)
	const size = 128
	if len(p) >= size {
		w.tail = append(w.tail[:0], p[len(p)-size:]...)
	} else {
		if n := len(w.tail) + len(p) - size; n > 0 {
			w.tail = w.tail[:copy(w.tail, w.tail[n:])]
		}
		w.tail = append(w.tail, p...)
	}
	return w.sum.Write(p)
}

func (w *streamCheck) result() string {
	if len(w.missing) > 0 || !footer.Match(w.tail) {
		return ""
	}
	return hex.EncodeToString(w.sum.Sum(nil))
}

func (s session) dump(ctx context.Context, schemas []schema, out contracts.ArtifactWriter) (string, error) {
	args := append(s.tool(true), "--quick", "--routines", "--events", "--triggers", "--hex-blob", "--no-tablespaces", "--skip-add-drop-table", "--comments", "--dump-date")
	if s.engine == ID {
		args = append(args, "--set-gtid-purged=OFF")
	}
	if s.LockAllTables {
		args = append(args, "--lock-all-tables")
	} else {
		args = append(args, "--single-transaction", "--skip-lock-tables")
	}
	args = append(args, "--databases")
	for _, db := range schemas {
		args = append(args, db.Name)
	}
	w, err := out.Create(Artifact, true)
	if err != nil {
		return "", err
	}
	check := checkStream(schemas)
	err = s.run(ctx, args, nil, io.MultiWriter(w, check))
	if err = errors.Join(err, w.Close()); err != nil {
		return "", err
	}
	if sha := check.result(); sha != "" {
		return sha, nil
	}
	return "", InvalidDump(s.id)
}

func (a *Adapter) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	var res contracts.CaptureResult
	s, err := a.connect(in.Resource.ID, in.Exec)
	if err != nil {
		return res, err
	}
	info, err := s.inspect(ctx, false)
	if err != nil {
		return res, err
	}
	c, err := s.catalog(ctx)
	if err != nil {
		return res, err
	}
	if len(c.schemas) == 0 {
		return res, problem(s.id, CodeIncompatible, "no application databases found in service %q", s.Service)
	}
	if c.nonTransactional && !s.LockAllTables {
		return res, problem(s.id, CodeNonTransactional, "non-InnoDB tables require a global read lock. Set lock_all_tables: true to allow it")
	}
	for _, name := range s.RequiredSchemas {
		if !slices.ContainsFunc(c.schemas, func(d schema) bool { return d.Name == name }) {
			return res, problem(s.id, CodeIncompatible, "the database named by WORDPRESS_DB_NAME is missing on service %q", s.Service)
		}
	}
	db := s.Database
	if db == "" {
		db = c.schemas[0].Name
	}
	if !slices.ContainsFunc(c.schemas, func(d schema) bool { return d.Name == db }) {
		return res, problem(s.id, CodeIncompatible, "database for SQL checks does not exist")
	}
	accounts, warnings, err := s.accounts(ctx, c.schemas)
	if err != nil {
		return res, err
	}
	sha, err := s.dump(ctx, c.schemas, out)
	if err != nil {
		return res, err
	}
	after, err := s.catalog(ctx)
	if err != nil {
		return res, err
	}
	usersAfter, warningsAfter, err := s.accounts(ctx, after.schemas)
	if err != nil {
		return res, err
	}
	if after.sum != c.sum || len(warningsAfter) != len(warnings) || !slices.EqualFunc(accounts, usersAfter, func(a, b account) bool {
		return a.key() == b.key() && a.Password == b.Password && slices.Equal(a.Grants, b.Grants)
	}) {
		return res, problem(s.id, CodeChanged, "the database catalog changed during capture. Stop schema and account changes and retry")
	}
	res.Metadata = metadata{Service: s.Service, Engine: s.engine, Server: info, DataDir: s.DataDir, Database: db, Locked: s.LockAllTables,
		Schemas: c.schemas, Accounts: accounts, Catalog: c.sum, Dump: sha}
	res.Warnings = warnings
	res.Engine = &domain.Engine{Name: strings.TrimPrefix(s.engine, "db."), Version: info.Version}
	return res, nil
}

func (a *Adapter) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	var res contracts.RestoreResult
	id := in.Resource.ID
	m, err := readMetadata(id, a.engine, in.DecodeMetadata)
	if err != nil {
		return res, err
	}
	s, err := a.connect(id, in.Runtime)
	if err != nil {
		return res, err
	}
	if s.Service != m.Service || s.DataDir != m.DataDir {
		return res, InvalidDump(id)
	}
	r, err := artifacts.Open(Artifact)
	if err != nil {
		return res, InvalidDump(id)
	}
	check := checkStream(m.Schemas)
	_, err = io.Copy(check, r)
	if errors.Join(err, r.Close()) != nil || check.result() != m.Dump {
		return res, InvalidDump(id)
	}
	r, err = artifacts.Open(Artifact)
	if err != nil {
		return res, err
	}
	defer func() { _ = r.Close() }()
	if err := in.Runtime.StartServices(ctx, s.Service); err != nil {
		return res, err
	}
	info, err := s.inspect(ctx, true)
	if err != nil {
		return res, err
	}
	if versionPair.FindString(m.Server.Version) != versionPair.FindString(info.Version) || info.Case != m.Server.Case {
		return res, problem(id, CodeIncompatible, "restore requires the same database release series and lower_case_table_names")
	}
	before, err := s.catalog(ctx)
	if err != nil {
		return res, err
	}
	if before.objects > 0 {
		return res, problem(id, CodeNotEmpty, "the target already contains database objects")
	}
	for _, db := range before.schemas {
		if !slices.ContainsFunc(m.Schemas, func(d schema) bool { return d.Name == db.Name }) {
			return res, problem(id, CodeNotEmpty, "unexpected database on target")
		}
	}
	users, grants, err := s.accountScripts(ctx, m.Accounts)
	if err != nil {
		return res, err
	}
	if in.OnImportReady != nil {
		in.OnImportReady()
	}
	// The image may have precreated an empty application database with a
	// different default collation. Set its defaults before creating tables.
	for _, db := range m.Schemas {
		if slices.ContainsFunc(before.schemas, func(d schema) bool { return d.Name == db.Name }) {
			sql := fmt.Sprintf("ALTER DATABASE %s CHARACTER SET %s COLLATE %s;", quoteName(db.Name), db.Charset, db.Collation)
			if _, err := s.query(ctx, sql); err != nil {
				return res, err
			}
		}
	}
	if users != "" {
		if _, err := s.query(ctx, users); err != nil {
			return res, err
		}
	}
	if err := s.client(ctx, "", r, io.Discard); err != nil {
		return res, err
	}
	if grants != "" {
		if _, err := s.query(ctx, grants); err != nil {
			return res, err
		}
	}
	if err := s.verifyAccounts(ctx, m.Accounts, m.Schemas); err != nil {
		return res, err
	}
	restored, err := s.catalog(ctx)
	if err != nil {
		return res, err
	}
	if restored.sum != m.Catalog {
		return res, problem(id, CodeChanged, "restored database objects differ from the captured catalog")
	}
	return res, nil
}

func quoteName(name string) string { return "`" + name + "`" }
