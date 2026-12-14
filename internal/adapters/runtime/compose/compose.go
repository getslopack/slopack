// Package compose is the Docker Compose runtime adapter. It drives the
// docker compose CLI of the host; see docs/compatibility.md.
package compose

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

const (
	ID = "runtime.compose"

	CodeAmbiguousFiles  domain.Code = "compose.ambiguous_files"
	CodeInvalidArgument domain.Code = "compose.invalid_argument"
)

const resourceID domain.ResourceID = "runtime:main"

const configName = "config.json"

// defaultFiles are the names Compose looks for, in its order.
var defaultFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

var (
	projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type Options struct {
	ProjectDir string
	// Files are compose files relative to ProjectDir. If empty, the default
	// file is used, and more than one default file is ambiguous.
	Files []string
	// ProjectName is the Compose project. Empty means the Compose default,
	// which is derived from the directory name.
	ProjectName string
	Runner      platform.Runner
}

type Compose struct {
	opt Options
}

func New(opt Options) (*Compose, error) {
	if opt.ProjectName != "" && !projectName.MatchString(opt.ProjectName) {
		return nil, invalid("project name %q must be lowercase letters, digits, - and _", opt.ProjectName)
	}
	for _, f := range opt.Files {
		if !filepath.IsLocal(f) {
			return nil, invalid("compose file %q must be inside the project", f)
		}
	}
	return &Compose{opt: opt}, nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

func (c *Compose) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhasePrepareRuntime, domain.PhaseStartApp,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindRuntime, PayloadVersion: 1, Capabilities: caps}
}

// files returns the compose files of dir. None found is not an error: the
// project has no Compose runtime.
func (c *Compose) files(dir string) ([]string, error) {
	if len(c.opt.Files) > 0 {
		for _, f := range c.opt.Files {
			if info, err := os.Lstat(filepath.Join(dir, f)); err != nil || !info.Mode().IsRegular() {
				return nil, invalid("compose file %q is not a regular file in the project", f)
			}
		}
		return c.opt.Files, nil
	}
	var found []string
	for _, f := range defaultFiles {
		if info, err := os.Lstat(filepath.Join(dir, f)); err == nil && info.Mode().IsRegular() {
			found = append(found, f)
		}
	}
	if len(found) > 1 {
		return nil, &domain.Error{Code: CodeAmbiguousFiles, Resource: resourceID, Message: fmt.Sprintf(
			"found %s; name the compose files in .slopack.yaml under runtime.config.files", strings.Join(found, ", "))}
	}
	return found, nil
}

func (c *Compose) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	files, err := c.files(in.ProjectDir)
	if err != nil || len(files) == 0 {
		return contracts.DiscoveryResult{}, err
	}
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindRuntime, AdapterID: ID, Required: true},
	}}, nil
}

// run runs docker compose with the project's files and name.
func (c *Compose) run(ctx context.Context, cmd platform.Command, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, err := c.files(c.opt.ProjectDir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return invalid("no compose file in %s", c.opt.ProjectDir)
	}
	base := []string{"compose", "--project-directory", c.opt.ProjectDir}
	for _, f := range files {
		base = append(base, "-f", filepath.Join(c.opt.ProjectDir, f))
	}
	if c.opt.ProjectName != "" {
		base = append(base, "-p", c.opt.ProjectName)
	}
	cmd.Path = "docker"
	cmd.Args = append(base, args...)
	return c.opt.Runner.Run(ctx, cmd)
}

// Capture stores the effective configuration. It holds interpolated values
// and env_file contents, so it is sensitive.
func (c *Compose) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	w, err := out.Create(configName, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := c.run(ctx, platform.Command{Stdout: w}, "config", "--format", "json"); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{}, w.Close()
}

func (c *Compose) Exec(ctx context.Context, cmd contracts.ServiceCommand) error {
	if err := checkServices(cmd.Service); err != nil {
		return err
	}
	args := []string{"exec", "-T"}
	for _, name := range slices.Sorted(maps.Keys(cmd.Env)) {
		if !envName.MatchString(name) || policy.Inherited(name) ||
			strings.HasPrefix(name, "DOCKER_") || strings.HasPrefix(name, "COMPOSE_") {
			return invalid("variable %q cannot be passed to a service", name)
		}
		// Only the name: docker compose takes the value from its own environment.
		args = append(args, "-e", name)
	}
	args = append(append(args, cmd.Service), cmd.Args...)
	return c.run(ctx, platform.Command{Env: cmd.Env, Stdin: cmd.Stdin, Stdout: cmd.Stdout}, args...)
}

// StartServices never builds or pulls: images must already be present.
func (c *Compose) StartServices(ctx context.Context, services ...string) error {
	if err := checkServices(services...); err != nil {
		return err
	}
	args := append([]string{"up", "--detach", "--wait", "--no-build", "--pull", "never"}, services...)
	return c.run(ctx, platform.Command{}, args...)
}

func (c *Compose) StopServices(ctx context.Context, services ...string) error {
	if err := checkServices(services...); err != nil {
		return err
	}
	return c.run(ctx, platform.Command{}, append([]string{"stop"}, services...)...)
}

func checkServices(services ...string) error {
	for _, s := range services {
		if !serviceName.MatchString(s) {
			return invalid("service name %q is not valid", s)
		}
	}
	return nil
}
