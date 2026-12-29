// Package dockervolume is the Docker named-volume storage adapter. It copies
// a volume through a container of the slopack helper image, which sees only
// the volume; see docs/compatibility.md.
package dockervolume

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const ID = "storage.docker-volume"

// Image is the helper image, pinned by the digest that tools/helperimage
// reproduces from cmd/slopack-helper.
const Image = "ghcr.io/getslopack/helper@sha256:5abe6a8de5bb13e6f7ddc8bffc0563e32709561b3bfc11c83cb88c561d1b407f"

const (
	CodeInvalidArgument domain.Code = "volume.invalid_argument"
	CodeMissing         domain.Code = "volume.missing"
	CodeExists          domain.Code = "volume.exists"
)

const artifact = "volume.tar"

var volumeKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type Options struct {
	Runner platform.Runner
	// Image overrides the helper image, for tests.
	Image string
}

type Volume struct {
	opt Options
}

func New(opt Options) *Volume {
	if opt.Image == "" {
		opt.Image = Image
	}
	return &Volume{opt: opt}
}

// Metadata is the adapter metadata of a captured volume.
type Metadata struct {
	// Volume is the volume's key in the runtime, such as uploads.
	Volume string `yaml:"volume"`
}

func (v *Volume) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{domain.PhaseCapture, domain.PhaseImportData}, []domain.Feature{contracts.FeatureConcurrentImport})
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindStorage, PayloadVersion: 2, Capabilities: caps}
}

func invalid(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf(format, args...)}
}

// key is the volume key of a resource storage:<key>.
func key(id domain.ResourceID) (string, error) {
	k, ok := strings.CutPrefix(string(id), string(domain.KindStorage)+":")
	if !ok || !volumeKey.MatchString(k) {
		return "", invalid(id, "resource id must be storage:<volume>")
	}
	return k, nil
}

func provider(id domain.ResourceID, runtime any) (contracts.VolumeProvider, error) {
	p, ok := runtime.(contracts.VolumeProvider)
	if !ok {
		return nil, invalid(id, "the volume has no runtime that names it")
	}
	return p, nil
}

func (v *Volume) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	id := in.Resource.ID
	k, err := key(id)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	p, err := provider(id, in.Exec)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	name, _, err := p.Volume(ctx, k)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if ok, err := v.exists(ctx, name); err != nil || !ok {
		if err == nil {
			err = &domain.Error{Code: CodeMissing, Resource: id, Message: fmt.Sprintf(
				"volume %q (%s) does not exist; start the project once, so that Docker creates it", k, name)}
		}
		return contracts.CaptureResult{}, err
	}
	w, err := out.Create(artifact, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	var index volumeIndex
	warnings, err := v.readVolume(ctx, name, k, id, w, &index)
	cerr := w.Close()
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if cerr != nil {
		return contracts.CaptureResult{}, cerr
	}
	return contracts.CaptureResult{Metadata: Metadata{Volume: k}, Warnings: warnings}, index.entries.Save(out, index.order, true)
}

// readVolume always mounts the volume read-only, including the independent
// readback of a newly restored volume.
func (v *Volume) readVolume(ctx context.Context, name, k string, id domain.ResourceID, w io.Writer, index *volumeIndex) ([]error, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := v.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: v.helper(name, true), Stdout: pw})
		_ = pw.CloseWithError(err)
		done <- err
	}()
	// If the helper fails, the filter returns its error.
	warnings, ferr := index.filter(pr, w, id, k)
	// Stops the helper if the filter gave up early.
	_ = pr.CloseWithError(ferr)
	runErr := <-done
	if ferr != nil {
		return nil, ferr
	}
	return warnings, runErr
}

func (v *Volume) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	id := in.Resource.ID
	k, err := key(id)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	var meta Metadata
	if err := in.DecodeMetadata(&meta); err != nil || meta.Volume != k {
		return contracts.RestoreResult{}, invalid(id, "adapter metadata does not name volume %q: %v", k, err)
	}
	p, err := provider(id, in.Runtime)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	name, labels, err := p.Volume(ctx, k)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if ok, err := v.exists(ctx, name); err != nil || ok {
		if err == nil {
			err = &domain.Error{Code: CodeExists, Resource: id, Message: fmt.Sprintf(
				"volume %s already exists; slopack restores only into a new volume", name)}
		}
		return contracts.RestoreResult{}, err
	}
	f, err := artifacts.Open(artifact)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	defer func() { _ = f.Close() }()
	args := []string{"volume", "create"}
	for _, l := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--label", l+"="+labels[l])
	}
	if err := v.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: append(args, "--", name), Stdout: io.Discard}); err != nil {
		return contracts.RestoreResult{}, err
	}
	if err := v.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: v.helper(name, false), Stdin: f}); err != nil {
		return contracts.RestoreResult{}, err
	}
	if in.PayloadVersion == 1 {
		return contracts.RestoreResult{}, nil
	}
	want, err := platform.ReadInventory(artifacts)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	var actual volumeIndex
	warnings, err := v.readVolume(ctx, name, k, id, io.Discard, &actual)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	check, err := want.Compare(id, actual.entries)
	if err == nil && len(warnings) > 0 {
		err = &domain.Error{Code: platform.CodeInventoryMismatch, Resource: id, Message: "restored volume changed during verification or contains unsupported entries"}
	}
	return contracts.RestoreResult{FileCheck: &check}, err
}

func (v *Volume) exists(ctx context.Context, name string) (bool, error) {
	var out bytes.Buffer
	// The name filter matches substrings.
	if err := v.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: []string{
		"volume", "ls", "--quiet", "--filter", "name=" + name}, Stdout: &out}); err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(out.String()), name), nil
}

// helper is the docker run that captures or restores a volume. The
// container has no network and only the capabilities it needs: to read every
// file, or to set owners and modes. Its output is not logged, since it is
// the volume's data.
func (v *Volume) helper(name string, capture bool) []string {
	args := []string{"run", "--rm", "--pull", "missing", "--log-driver", "none", "--network", "none",
		"--read-only", "--security-opt", "no-new-privileges", "--user", "0:0", "--cap-drop", "ALL"}
	mount := "type=volume,src=" + name + ",dst=/data"
	cmd := "restore"
	if capture {
		args = append(args, "--cap-add", "DAC_READ_SEARCH")
		mount += ",readonly"
		cmd = "capture"
	} else {
		args = append(args, "-i", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER")
	}
	return append(args, "--mount", mount, v.opt.Image, cmd, "/data")
}
