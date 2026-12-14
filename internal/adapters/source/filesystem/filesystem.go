package filesystem

import (
	"context"
	"fmt"
	"io/fs"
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

	CodeInvalidArgument domain.Code = "source.invalid_argument"
)

const resourceID domain.ResourceID = "source:worktree"

const treeName = "files.tar"

// defaultExclude: .git belongs to source.git, and archives, including one
// being written into the project, are not source.
var defaultExclude = []string{".git", "*.slopack", ".*.slopack.tmp-*"}

type Options struct {
	// ProjectDir is read at capture and written at restore.
	ProjectDir string
	// Exclude adds patterns to the defaults. A pattern without a slash
	// matches a name at any depth; one with a slash matches the path from
	// the project root. Syntax is that of path.Match.
	Exclude []string
	// Skip are exact paths, relative to ProjectDir with forward slashes,
	// that other resources capture, such as secret files.
	Skip []string
}

type Filesystem struct {
	opt Options
}

func New(opt Options) (*Filesystem, error) {
	for _, p := range opt.Exclude {
		if _, err := path.Match(p, ""); err != nil || p == "" || strings.HasPrefix(p, "/") {
			return nil, invalid("exclude pattern %q is not valid", p)
		}
	}
	for _, p := range opt.Skip {
		if !platform.LocalPath(p) {
			return nil, invalid("skipped path %q must be a clean path inside the project", p)
		}
	}
	opt.Exclude = append(append([]string(nil), defaultExclude...), opt.Exclude...)
	return &Filesystem{opt: opt}, nil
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
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindSource, PayloadVersion: 1, Capabilities: caps}
}

// Discover finds the worktree, which every project has.
func (f *Filesystem) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindSource, AdapterID: ID, Required: true},
	}}, nil
}

func (f *Filesystem) excluded(rel string) bool {
	slashed := filepath.ToSlash(rel)
	if slices.Contains(f.opt.Skip, slashed) {
		return true
	}
	for _, p := range f.opt.Exclude {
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

// paths lists the worktree in lexical order, without excluded entries.
func (f *Filesystem) paths() ([]string, error) {
	var out []string
	err := filepath.WalkDir(f.opt.ProjectDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(f.opt.ProjectDir, p)
		if err != nil || rel == "." {
			return err
		}
		if f.excluded(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		out = append(out, rel)
		return nil
	})
	return out, err
}

func (f *Filesystem) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	paths, err := f.paths()
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	w, err := out.Create(treeName, false)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := platform.WriteTree(ctx, f.opt.ProjectDir, paths, w); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, withResource(err)
	}
	return contracts.CaptureResult{Platforms: platform.PortabilityLimits(paths, runtime.GOOS)}, w.Close()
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

func withResource(err error) error {
	if de, ok := err.(*domain.Error); ok && de.Resource == "" {
		de.Resource = resourceID
	}
	return err
}
