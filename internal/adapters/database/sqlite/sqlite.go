// Package sqlite captures SQLite databases, files of the project, through
// SQLite's online backup, so that a database being written is copied
// consistently.
package sqlite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const ID = "db.sqlite"

const (
	CodeInvalidArgument domain.Code = "sqlite.invalid_argument"
	CodeMissing         domain.Code = "sqlite.missing"
	CodeCorrupt         domain.Code = "sqlite.corrupt"
	CodeUndeclared      domain.Code = "sqlite.undeclared"
)

const artifact = "database.sqlite"

// header starts every SQLite database file.
var header = []byte("SQLite format 3\x00")

// extensions are the names a scan looks at; reading every file would be slow.
var extensions = []string{".db", ".sqlite", ".sqlite3", ".db3"}

// skipped are directories a scan does not enter: dependencies and caches.
var skipped = []string{".git", ".slopack", "node_modules", ".venv", "venv", "__pycache__", "vendor", ".next", "target"}

type Options struct {
	ProjectDir string
	Runner     platform.Runner
	// Databases are the declared databases: each a file of the project,
	// slash-separated.
	Databases map[domain.ResourceID]string
	// Worktree returns the capture filter for a top-down walk of the project.
	Worktree func(context.Context) (func(string) bool, error)
}

type SQLite struct {
	opt Options
	// decode holds the metadata of each database at restore.
	decode map[domain.ResourceID]func(any) error
}

func New(opt Options) (*SQLite, error) {
	for id, p := range opt.Databases {
		if !platform.LocalPath(p) {
			return nil, invalid(id, "path %q must be a file inside the project", p)
		}
	}
	return &SQLite{opt: opt}, nil
}

// ForRestore returns the adapter that restores databases into dir.
func ForRestore(dir string, runner platform.Runner, metadata map[domain.ResourceID]func(any) error) *SQLite {
	return &SQLite{opt: Options{ProjectDir: dir, Runner: runner}, decode: metadata}
}

func invalid(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf(format, args...)}
}

func (s *SQLite) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck,
	}, []domain.Feature{contracts.FeatureEmbedded})
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 1, Capabilities: caps}
}

// Paths are the files of the declared databases, with the journals SQLite
// keeps next to them, which the source must not copy.
func Paths(databases []string) []string {
	var out []string
	for _, p := range databases {
		out = append(out, p, p+"-wal", p+"-shm", p+"-journal")
	}
	return out
}

type metadata struct {
	Path string `yaml:"path"`
}

// Discover warns about SQLite databases the config does not declare: the
// source copies them as files, which may be inconsistent while they are
// written.
func (s *SQLite) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	declared := map[string]bool{}
	for _, p := range s.opt.Databases {
		declared[p] = true
	}
	var res contracts.DiscoveryResult
	var included func(string) bool
	if s.opt.Worktree != nil {
		var err error
		included, err = s.opt.Worktree(ctx)
		if err != nil {
			return res, err
		}
	}
	err := filepath.WalkDir(in.ProjectDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == in.ProjectDir {
			return nil
		}
		rel, err := filepath.Rel(in.ProjectDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if included != nil && !included(rel) || included == nil && slices.Contains(skipped, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !slices.Contains(extensions, strings.ToLower(filepath.Ext(p))) {
			return nil
		}
		if declared[rel] || included != nil && !included(rel) || !isDatabase(p) {
			return nil
		}
		name := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeUndeclared, Message: fmt.Sprintf(
			"%s is an SQLite database, and the source copies it as a file, which is inconsistent if it is written meanwhile; "+
				"declare it to copy it with SQLite's backup", rel),
			ConfigFragment: fmt.Sprintf("resources:\n  - id: database:%s\n    kind: database\n    adapter: %s\n    required: true\n    config:\n      path: %q\n",
				resourceName(name), ID, rel)})
		return nil
	})
	return res, err
}

func resourceName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, s)
	if s == "" {
		return "main"
	}
	return s
}

func isDatabase(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	b := make([]byte, len(header))
	_, err = io.ReadFull(f, b)
	return err == nil && bytes.Equal(b, header)
}

func (s *SQLite) sqlite3(ctx context.Context, stdout io.Writer, args ...string) error {
	return s.opt.Runner.Run(ctx, platform.Command{Path: "sqlite3", Args: append([]string{"-batch", "-bail"}, args...),
		Dir: s.opt.ProjectDir, Stdout: stdout})
}

// readOnly is the URI that opens a database without writing to it.
func readOnly(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/app.db
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro"}
	return u.String()
}

// Capture copies the database through SQLite's online backup, which sees
// one consistent state even while the application writes, and checks the
// copy before it enters the archive.
func (s *SQLite) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	rel, ok := s.opt.Databases[in.Resource.ID]
	if !ok {
		return contracts.CaptureResult{}, invalid(in.Resource.ID, "no database %s is declared", in.Resource.ID)
	}
	src := filepath.Join(s.opt.ProjectDir, filepath.FromSlash(rel))
	if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() || !isDatabase(src) {
		return contracts.CaptureResult{}, &domain.Error{Code: CodeMissing, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"%s is not an SQLite database file", rel)}
	}
	tmp, err := os.MkdirTemp("", "slopack-sqlite-")
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	backup := filepath.Join(tmp, "backup.db")
	if err := s.sqlite3(ctx, io.Discard, readOnly(src), ".backup '"+backup+"'"); err != nil {
		return contracts.CaptureResult{}, err
	}
	var check bytes.Buffer
	if err := s.sqlite3(ctx, &check, backup, "PRAGMA integrity_check;"); err != nil {
		return contracts.CaptureResult{}, err
	}
	if got := strings.TrimSpace(check.String()); got != "ok" {
		return contracts.CaptureResult{}, &domain.Error{Code: CodeCorrupt, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"the copy of %s fails SQLite's integrity check: %s", rel, firstLine(got))}
	}
	var version bytes.Buffer
	if err := s.sqlite3(ctx, &version, "--version"); err != nil {
		return contracts.CaptureResult{}, err
	}
	f, err := os.Open(backup)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	defer func() { _ = f.Close() }()
	w, err := out.Create(artifact, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if _, err := io.Copy(w, f); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	if err := w.Close(); err != nil {
		return contracts.CaptureResult{}, err
	}
	v, _, _ := strings.Cut(strings.TrimSpace(version.String()), " ")
	return contracts.CaptureResult{Metadata: metadata{Path: rel}, Engine: &domain.Engine{Name: "sqlite", Version: v}}, nil
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

func (s *SQLite) path(id domain.ResourceID) (string, error) {
	decode, ok := s.decode[id]
	if !ok {
		return "", invalid(id, "no database %s in the archive", id)
	}
	var m metadata
	if err := decode(&m); err != nil {
		return "", invalid(id, "metadata: %v", err)
	}
	if !platform.LocalPath(m.Path) {
		return "", invalid(id, "metadata: path %q is not a file of the project", m.Path)
	}
	return m.Path, nil
}

// Restore writes the database file. It needs no SQLite on this machine.
func (s *SQLite) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	rel, err := s.path(in.Resource.ID)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	r, err := artifacts.Open(artifact)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	defer func() { _ = r.Close() }()
	root, err := os.OpenRoot(s.opt.ProjectDir)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	defer func() { _ = root.Close() }()
	native := filepath.FromSlash(rel)
	if dir := filepath.Dir(native); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	f, err := root.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return contracts.RestoreResult{}, &domain.Error{Code: platform.CodeFileExists, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"%s already exists in the target", rel)}
	}
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return contracts.RestoreResult{}, err
}

// Verify runs the sql checks of the database with the sqlite3 shell.
func (s *SQLite) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	var res contracts.CheckResult
	if len(in.Checks) == 0 {
		return res, nil
	}
	rel, err := s.path(in.Resource.ID)
	if err != nil {
		return res, err
	}
	db := readOnly(filepath.Join(s.opt.ProjectDir, filepath.FromSlash(rel)))
	for _, ch := range in.Checks {
		if ch.Type != domain.CheckSQL {
			res.Checks = append(res.Checks, fmt.Errorf("%s runs only sql checks", ID))
			continue
		}
		var out bytes.Buffer
		err := s.sqlite3(ctx, &out, db, ch.Query)
		if err == nil && ch.Expected != "" && strings.TrimSpace(out.String()) != ch.Expected {
			err = fmt.Errorf("the query returned %q, not %q", firstLine(strings.TrimSpace(out.String())), ch.Expected)
		}
		res.Checks = append(res.Checks, err)
	}
	return res, nil
}
