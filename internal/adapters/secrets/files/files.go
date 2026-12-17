package files

import (
	"context"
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

	CodeInvalidArgument domain.Code = "secrets.invalid_argument"
	CodeMissingFile     domain.Code = "secrets.missing_file"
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
}

type Files struct {
	opt Options
}

func New(opt Options) (*Files, error) {
	for _, f := range slices.Concat(opt.Files, opt.Extra) {
		if !platform.LocalPath(f) {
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
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindSecrets, PayloadVersion: 1, Capabilities: caps}
}

// Paths returns the files a capture of ProjectDir takes, so that the source
// can leave them out.
func (s *Files) Paths() ([]string, error) { return s.files(s.opt.ProjectDir) }

// files returns the files to capture from dir. Named files must exist; the
// default may be absent.
func (s *Files) files(dir string) ([]string, error) {
	files := slices.Clone(s.opt.Files)
	if len(files) == 0 {
		if _, err := os.Lstat(filepath.Join(dir, defaultFile)); err == nil {
			files = []string{defaultFile}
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
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindSecrets, AdapterID: ID, Required: true, Summary: strings.Join(files, ", ")},
	}}, nil
}

func (s *Files) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	files, err := s.files(s.opt.ProjectDir)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if len(files) == 0 {
		return contracts.CaptureResult{}, &domain.Error{Code: CodeMissingFile, Resource: resourceID,
			Message: fmt.Sprintf("%s is gone since discovery", defaultFile)}
	}
	w, err := out.Create(treeName, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := platform.WritePrivateTree(ctx, s.opt.ProjectDir, files, w); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, withResource(err)
	}
	return contracts.CaptureResult{Platforms: platform.PortabilityLimits(files, runtime.GOOS)}, w.Close()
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
