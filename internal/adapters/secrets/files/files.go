package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	ID = "secrets.files"

	CodeInvalidArgument  domain.Code = "secrets.invalid_argument"
	CodeMissingFile      domain.Code = "secrets.missing_file"
	CodeExternalDatabase domain.Code = "secrets.external_database"
)

const resourceID domain.ResourceID = "secrets:main"

const treeName = "files.tar"

// defaultFile is captured when no files are named and it exists.
const defaultFile = ".env"

type Options struct {
	// ProjectDir is read at capture and written at restore.
	ProjectDir string
	// Files are relative to ProjectDir, with forward slashes. If empty, .env
	// is used when present.
	Files []string
	// Extra are captured besides Files or .env, such as the env files that
	// docker compose reads.
	Extra []string
	// Without Compose, there is no service environment to inspect.
	CheckDatabaseURLs bool
}

type Files struct {
	opt     Options
	planned []string
}

func New(opt Options) (*Files, error) {
	for _, f := range slices.Concat(opt.Files, opt.Extra) {
		if !platform.LocalPath(f) || f == "." {
			return nil, invalid("secret file %q must be a clean path inside the project", f)
		}
	}
	return &Files{opt: opt}, nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

func (s *Files) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindSecrets, PayloadVersion: 2, Capabilities: caps}
}

// Paths returns the files a capture of ProjectDir takes, so that the source
// can leave them out.
func (s *Files) Paths() ([]string, error) { return s.files(s.opt.ProjectDir) }

// files returns the files to capture from dir. Named files must exist; the
// default may be absent.
func (s *Files) files(dir string) ([]string, error) {
	files := slices.Clone(s.opt.Files)
	if len(files) == 0 {
		// Lookup may succeed for .ENV. Use the actual directory spelling
		// both for the archive and the worktree exclusion.
		info, err := os.Lstat(filepath.Join(dir, defaultFile))
		if err == nil {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if !strings.EqualFold(entry.Name(), defaultFile) {
					continue
				}
				if actual, e := entry.Info(); e == nil && os.SameFile(info, actual) {
					files = []string{entry.Name()}
					break
				}
			}
			if len(files) == 0 {
				return nil, invalid("default secret changed while listing the project")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	for _, f := range s.opt.Extra {
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	for _, f := range files {
		info, err := os.Lstat(filepath.Join(dir, f))
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("not a regular file")
		}
		if err != nil {
			return nil, &domain.Error{Code: CodeMissingFile, Resource: resourceID, Message: fmt.Sprintf(
				"secret file %s cannot be captured: %v", f, err)}
		}
	}
	return files, nil
}

// Discover finds the secret files. No files is not an error: the project
// keeps no secrets in files.
func (s *Files) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	files, err := s.files(in.ProjectDir)
	if err != nil || len(files) == 0 {
		return contracts.DiscoveryResult{}, err
	}
	s.planned = files
	res := contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindSecrets, AdapterID: ID, Required: true, Summary: fmt.Sprintf("files: %d", len(files))},
	}}
	if s.opt.CheckDatabaseURLs {
		res.NotCaptured, err = externalDatabases(ctx, in.ProjectDir, files)
	}
	return res, err
}

func (s *Files) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	files, err := s.files(s.opt.ProjectDir)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if len(files) == 0 || s.planned != nil && !slices.Equal(s.planned, files) {
		return contracts.CaptureResult{}, &domain.Error{Code: CodeMissingFile, Resource: resourceID,
			Message: "the secret file list changed after discovery"}
	}
	w, err := out.Create(treeName, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	inv := platform.Inventory{}
	changed, err := platform.WriteIndexedTree(ctx, s.opt.ProjectDir, files, nil, w, true, inv)
	if err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, withResource(err)
	}
	if err := w.Close(); err != nil {
		return contracts.CaptureResult{}, err
	}
	if len(changed) > 0 {
		return contracts.CaptureResult{}, &domain.Error{Code: platform.CodeFileChanged, Resource: resourceID, Message: "secret files changed during capture"}
	}
	return contracts.CaptureResult{Platforms: platform.PortabilityLimits(files, runtime.GOOS)}, inv.Save(out, files, true)
}

func (s *Files) Restore(ctx context.Context, _ contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	r, err := artifacts.Open(treeName)
	if err != nil {
		return contracts.RestoreResult{}, invalid("the secret files are missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	return contracts.RestoreResult{}, withResource(platform.ExtractTree(ctx, s.opt.ProjectDir, r))
}

func withResource(err error) error {
	if de, ok := err.(*domain.Error); ok && de.Resource == "" {
		de.Resource = resourceID
	}
	return err
}
