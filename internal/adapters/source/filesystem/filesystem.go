package filesystem

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	ID = "source.filesystem"

	CodeInvalidArgument   domain.Code = "source.invalid_argument"
	CodeExcludedByDefault domain.Code = "source.excluded_by_default"
	CodeChangedWhileRead  domain.Code = "source.changed_while_read"
	CodeNestedGit         domain.Code = "source.nested_git"
	CodeRequiredMissing   domain.Code = "source.required_missing"
	CodeRequiredExcluded  domain.Code = "source.required_excluded"
)

const resourceID domain.ResourceID = "source:worktree"

const treeName = "files.tar"

// fixedExclude is never captured: .git belongs to source.git, and archives,
// including one being written into the project, are not source.
var fixedExclude = []string{".git", "*.slopack", ".*.slopack.tmp-*"}

// DefaultExclude are dependencies and caches that a project installs or
// builds again. Options.Include brings them back.
var DefaultExclude = []string{
	".gradle", ".mypy_cache", ".next", ".nuxt", ".parcel-cache", ".pytest_cache", ".ruff_cache",
	".terraform", ".tox", ".turbo", ".venv", "__pycache__", "node_modules",
}

// maxListed bounds the entries a warning names.
const maxListed = 5

type Options struct {
	// ProjectDir is read at capture and written at restore.
	ProjectDir string
	// Exclude and Include are patterns: one without a slash matches a name
	// at any depth, one with a slash the path from the project root, in the
	// syntax of path.Match. Exclude drops entries; Include brings back
	// those DefaultExclude drops, unless Exclude drops them too. A directory
	// is brought back whole or not at all.
	Exclude []string
	Include []string
	// Required are paths, with forward slashes, that other resources need,
	// such as compose files; excluding one is a blocker.
	Required []string
	// Skip are exact paths, relative to ProjectDir with forward slashes,
	// that other resources capture, such as secret files.
	Skip []string
	// Executable, if set, lists the files, relative to ProjectDir with
	// forward slashes, recorded as executable on Windows, which keeps no
	// such bit.
	Executable func(context.Context) ([]string, error)
	// Captured, if set, lists paths like Skip that are known only when the
	// snapshot runs, such as the data directory of a database in a bind mount.
	Captured func(context.Context) ([]string, error)
}

type Filesystem struct {
	opt  Options
	root fs.FileInfo // identity of the directory inspected before capture
}

func New(opt Options) (*Filesystem, error) {
	for _, p := range slices.Concat(opt.Exclude, opt.Include) {
		if _, err := path.Match(p, ""); err != nil || p == "" || strings.HasPrefix(p, "/") {
			return nil, invalid("pattern %q is not valid", p)
		}
	}
	for _, p := range slices.Concat(opt.Skip, opt.Required) {
		if !platform.LocalPath(p) || p == "." {
			return nil, invalid("path %q must be a clean path inside the project", p)
		}
	}
	f := &Filesystem{opt: opt}
	for _, r := range opt.Required {
		for i := range len(r) + 1 {
			if i < len(r) && r[i] != '/' {
				continue
			}
			if drop, _ := f.excluded(r[:i]); drop {
				return nil, &domain.Error{Code: CodeRequiredExcluded, Resource: resourceID, Message: fmt.Sprintf(
					"%q is needed to run the project, but %q is excluded from the source", r, r[:i])}
			}
		}
	}
	return f, nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

func (f *Filesystem) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindSource, PayloadVersion: 2, Capabilities: caps}
}

// Discover finds the worktree, which every project has.
func (f *Filesystem) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	// Check before the journal creates .slopack. Creating the journal
	// under a missing project must never turn it into an empty snapshot.
	root, err := projectRootInfo(f.opt.ProjectDir)
	if err != nil {
		return contracts.DiscoveryResult{}, invalid("cannot inspect project root: %v", err)
	}
	if !root.IsDir() {
		return contracts.DiscoveryResult{}, invalid("project root must be a directory")
	}
	f.root = root
	if err := f.checkRequired(ctx); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindSource, AdapterID: ID, Required: true},
	}}, nil
}

func projectRootInfo(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || runtime.GOOS != "windows" {
		return info, err
	}
	// On Windows, Lstat can defer looking up the file ID until SameFile,
	// when the path may already name a replacement. Stat the open directory
	// to record its ID now, then close it so the project can still be moved.
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Stat()
}

func missing(p string) error {
	return &domain.Error{Code: CodeRequiredMissing, Resource: resourceID, Message: fmt.Sprintf("required worktree path %q is missing or not captured", p)}
}

func (f *Filesystem) withCaptured(ctx context.Context) (*Filesystem, error) {
	if f.opt.Captured == nil {
		return f, nil
	}
	captured, err := f.opt.Captured(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range captured {
		if !platform.LocalPath(p) || p == "." {
			return nil, invalid("path %q must be a clean path inside the project", p)
		}
	}
	g := *f
	g.opt.Skip = slices.Concat(f.opt.Skip, captured)
	return &g, nil
}

func (f *Filesystem) checkRequired(ctx context.Context) error {
	if len(f.opt.Required) == 0 {
		return nil
	}
	g, err := f.withCaptured(ctx)
	if err != nil {
		return err
	}
	paths, err := g.CapturedPaths(f.opt.Required)
	if err != nil {
		return err
	}
	for _, p := range f.opt.Required {
		if !slices.Contains(paths, p) {
			return missing(p)
		}
	}
	return nil
}

// excluded reports whether the entry at rel is left out, and whether only
// DefaultExclude leaves it out.
func (f *Filesystem) excluded(rel string) (drop, byDefault bool) {
	slashed := filepath.ToSlash(rel)
	if slices.Contains(f.opt.Skip, slashed) || match(fixedExclude, slashed) || match(f.opt.Exclude, slashed) {
		return true, false
	}
	if match(DefaultExclude, slashed) && !match(f.opt.Include, slashed) {
		return true, true
	}
	return false, false
}

func match(patterns []string, slashed string) bool {
	for _, p := range patterns {
		target := path.Base(slashed)
		if strings.Contains(p, "/") {
			target = slashed
		}
		if ok, _ := path.Match(p, target); ok {
			return true
		}
	}
	return false
}

// CaptureFilter lets other adapters follow the same exclusions while
// walking the project. Call it for directories before descending.
func (f *Filesystem) CaptureFilter(ctx context.Context) (func(string) bool, error) {
	g, err := f.withCaptured(ctx)
	if err != nil {
		return nil, err
	}
	return func(p string) bool {
		drop, _ := g.excluded(p)
		return !drop
	}, nil
}

// paths lists the worktree in lexical order, without excluded entries, and
// the entries only DefaultExclude leaves out.
func (f *Filesystem) paths() (out, byDefault, nested []string, err error) {
	// A hard link or an alias of a file owned by a different resource
	// must never make that file available to ordinary extraction.
	var owned []fs.FileInfo
	for _, name := range f.opt.Skip {
		info, e := os.Lstat(filepath.Join(f.opt.ProjectDir, filepath.FromSlash(name)))
		if e != nil && !errors.Is(e, fs.ErrNotExist) {
			return nil, nil, nil, e
		}
		if e == nil {
			owned = append(owned, info)
		}
	}
	err = filepath.WalkDir(f.opt.ProjectDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(f.opt.ProjectDir, p)
		if rel == "." && !d.IsDir() {
			return invalid("project root must be a directory, resolve any symlink before capture")
		}
		if err != nil {
			return err
		}
		if rel == "." {
			if f.root != nil {
				current, err := d.Info()
				if err != nil {
					return err
				}
				if !os.SameFile(current, f.root) {
					return invalid("project directory changed after discovery")
				}
			}
			return nil
		}
		if d.Name() == ".git" && rel != ".git" {
			nested = append(nested, filepath.ToSlash(filepath.Dir(rel)))
		}
		if drop, def := f.excluded(rel); drop {
			if def {
				byDefault = append(byDefault, filepath.ToSlash(rel))
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(owned) > 0 {
			info, err := d.Info()
			if err != nil {
				return err
			}
			for _, other := range owned {
				if os.SameFile(info, other) {
					return invalid("a worktree entry aliases a file or directory owned by another resource")
				}
			}
		}
		out = append(out, rel)
		return nil
	})
	return out, byDefault, nested, err
}

func (f *Filesystem) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	g, err := f.withCaptured(ctx)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	paths, byDefault, nested, err := g.paths()
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	for _, p := range f.opt.Required {
		if !slices.Contains(paths, filepath.FromSlash(p)) {
			return contracts.CaptureResult{}, missing(p)
		}
	}
	var executable []string
	if f.opt.Executable != nil && runtime.GOOS == "windows" {
		if executable, err = f.opt.Executable(ctx); err != nil {
			return contracts.CaptureResult{}, err
		}
	}
	w, err := out.Create(treeName, false)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	inv := platform.Inventory{}
	changed, err := platform.WriteIndexedTree(ctx, f.opt.ProjectDir, paths, executable, w, false, inv)
	if err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, withResource(err)
	}
	// Case conflicts can span the worktree and a different resource.
	// Compare their names together before declaring the archive portable.
	names := make([]string, 0, len(paths)+len(f.opt.Skip))
	for _, p := range paths {
		names = append(names, filepath.ToSlash(p))
	}
	names = append(names, f.opt.Skip...)
	res := contracts.CaptureResult{Platforms: platform.PortabilityLimits(names, runtime.GOOS)}
	if len(nested) > 0 {
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeNestedGit, Resource: resourceID, Message: fmt.Sprintf(
			"nested Git repositories have no history or index in the snapshot: %s", listed(nested))})
	}
	if len(changed) > 0 {
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeChangedWhileRead, Resource: resourceID, Message: fmt.Sprintf(
			"changed while they were read, so their copies may mix old and new content: %s; stop what writes them for a consistent copy",
			listed(changed))})
	}
	if len(byDefault) > 0 {
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeExcludedByDefault, Resource: resourceID, Message: fmt.Sprintf(
			"left out as dependencies or caches: %s; install them again after restore, or list them in source.include",
			listed(byDefault))})
	}
	if err := w.Close(); err != nil {
		return res, err
	}
	return res, inv.Save(out, paths, false)
}

// listed quotes the first entries of names and counts the rest.
func listed(names []string) string {
	quoted := make([]string, 0, maxListed)
	for _, n := range names[:min(len(names), maxListed)] {
		quoted = append(quoted, fmt.Sprintf("%q", n))
	}
	s := strings.Join(quoted, ", ")
	if len(names) > maxListed {
		s += fmt.Sprintf(" and %d more", len(names)-maxListed)
	}
	return s
}

func (f *Filesystem) Restore(ctx context.Context, _ contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	r, err := artifacts.Open(treeName)
	if err != nil {
		return contracts.RestoreResult{}, invalid("the worktree is missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	return contracts.RestoreResult{}, withResource(platform.ExtractTree(ctx, f.opt.ProjectDir, r))
}

// CapturedPaths returns the paths that exist as a file or directory and
// that neither they nor a directory above them is excluded.
func (f *Filesystem) CapturedPaths(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if !platform.LocalPath(p) {
			return nil, invalid("path %q must be a clean path inside the project", p)
		}
		info, err := os.Lstat(filepath.Join(f.opt.ProjectDir, filepath.FromSlash(p)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			continue
		}
		excluded := false
		for i := range len(p) + 1 {
			if i == len(p) || p[i] == '/' {
				if drop, _ := f.excluded(p[:i]); drop {
					excluded = true
					break
				}
			}
		}
		if !excluded {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *Filesystem) ExtractFiles(ctx context.Context, artifacts contracts.ArtifactReader, dir string, paths []string, secrets map[string]bool) ([]string, error) {
	r, err := artifacts.Open(treeName)
	if err != nil {
		return nil, invalid("the worktree is missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	files, err := platform.ExtractPaths(ctx, dir, r, paths, secrets)
	return files, withResource(err)
}

func withResource(err error) error {
	if de, ok := err.(*domain.Error); ok && de.Resource == "" {
		de.Resource = resourceID
	}
	return err
}
