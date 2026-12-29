package application

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

const CodeNotFound domain.Code = "extract.not_found"

type ExtractInput struct {
	Archive    string
	Identities []age.Identity
	// Target is a new or empty directory.
	Target string
	// Paths are files or directories of the project, with forward slashes;
	// ContextPaths if empty.
	Paths []string
	// Adapters returns the adapters for the archive's resources, set up to
	// write into target.
	Adapters      func(m *manifest.Manifest, target string) (*registry.Registry, error)
	Trust         trust.Policy
	StagingParent string
	Limits        archive.Limits
}

// Extract writes files of the project an archive holds into a new
// directory, without restoring anything else: no secrets, data, or
// services, and nothing is run. It writes only after the archive passed
// its integrity and signature checks.
func Extract(ctx context.Context, in ExtractInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "extract")
	defer finish(rep, start)
	paths := in.Paths
	if len(paths) == 0 {
		paths = ContextPaths
	}
	if err := checkTarget(in.Target); err != nil {
		rep.Add(err)
		return rep
	}
	x, err := readArchive(in.Archive, in.Identities, in.StagingParent, in.Limits, false)
	if err != nil {
		rep.Add(err)
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemFailed})
		return rep
	}
	defer func() { _ = x.Remove() }()
	m := x.Manifest
	rep.SnapshotID = m.SnapshotID
	if !checkSignature(x, in.Trust, rep) {
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemBlocked})
		return rep
	}
	rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemPassed})

	reg, err := in.Adapters(m, in.Target)
	if err != nil {
		rep.Add(err)
		return rep
	}
	// Older archives can contain a worktree alias of a secret on a
	// case-insensitive filesystem. Filter those names before any write.
	secrets, err := secretNames(ctx, x.Dir, m)
	if err != nil {
		rep.Add(err)
		return rep
	}
	lookup := payloadCheck{reg, m}
	for _, mr := range m.Resources {
		if mr.Kind != domain.KindSource {
			continue
		}
		a, err := lookup.ForResource(domain.Resource{ID: mr.ID, Kind: mr.Kind, AdapterID: mr.AdapterID})
		if err != nil {
			rep.Add(err)
			return rep
		}
		fe, ok := a.(contracts.FileExtractor)
		if !ok {
			continue
		}
		if err := os.MkdirAll(in.Target, 0o700); err != nil {
			rep.Add(err)
			return rep
		}
		files, err := fe.ExtractFiles(ctx, stagedArtifacts(x.Dir, mr), in.Target, paths, secrets)
		rep.Files = append(rep.Files, files...)
		if err != nil {
			rep.Add(err)
			rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: mr.ID, Status: reporting.ItemFailed})
			return rep
		}
		rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: mr.ID, Status: reporting.ItemPassed})
	}
	if len(rep.Files) == 0 {
		rep.Add(&domain.Error{Code: CodeNotFound, Message: fmt.Sprintf(
			"the archive holds no files of the project under %s", strings.Join(paths, ", "))})
	}
	return rep
}

// Use the secret tree itself: payload v1 has no sidecar.
func secretNames(ctx context.Context, dir string, m *manifest.Manifest) (map[string]bool, error) {
	out := map[string]bool{}
	for _, r := range m.Resources {
		if r.Kind != domain.KindSecrets || r.TreeName() == "" {
			continue
		}
		if r.PayloadVersion > 2 {
			return nil, &domain.Error{Code: CodeUnsupportedPayload, Resource: r.ID, Message: "cannot identify secrets in this payload version"}
		}
		f, err := stagedArtifacts(dir, r).Open(r.TreeName())
		if err != nil {
			return nil, err
		}
		tr := tar.NewReader(f)
		for {
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				return nil, err
			}
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			out[strings.ToLower(h.Name)] = true
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
