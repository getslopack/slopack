// Package compose is the Docker Compose runtime adapter. It drives the
// docker compose CLI of the host; see docs/compatibility.md.
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

const (
	ID = "runtime.compose"

	CodeAmbiguousFiles  domain.Code = "compose.ambiguous_files"
	CodeDataBindMount   domain.Code = "compose.database_bind_mount"
	CodeInvalidArgument domain.Code = "compose.invalid_argument"
	CodeProjectExists   domain.Code = "compose.project_exists"
)

const resourceID domain.ResourceID = "runtime:main"

const configName = "config.json"

// defaultFiles are the names Compose looks for, in its order.
var defaultFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

var (
	projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	envName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	volumeName  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// volumeAdapter captures named volumes; adapters do not import each other.
const volumeAdapter = "storage.docker-volume"

type Options struct {
	ProjectDir string
	// Files are compose files relative to ProjectDir. If empty, they are
	// those of the running stack with Detect, or those Compose reads by
	// default; more than one default file is ambiguous.
	Files []string
	// Profiles and EnvFiles are passed to docker compose as --profile and
	// --env-file; EnvFiles are relative to ProjectDir.
	Profiles []string
	EnvFiles []string
	// From says where Files came from, for people, such as .slopack.yaml.
	From string
	// Detect takes what Options leave out from the stack of the project
	// that runs, and from COMPOSE_FILE and COMPOSE_PROFILES; see Selection.
	Detect bool
	// ProjectName is the Compose project. Empty means the Compose default,
	// which is derived from the directory name.
	ProjectName string
	Runner      platform.Runner
	// Databases are the services whose data a declared resource captures.
	Databases []string
	// RebuildableCaches names Redis services whose contents are disposable.
	RebuildableCaches []string
	// SaveImages puts the image of every service into the snapshot, so
	// that a restore needs no registry.
	SaveImages bool
	// Quiesce is set for a quiesced snapshot, which stops every service
	// but the declared databases and those in Keep.
	Quiesce bool
	Keep    []string
}

type Compose struct {
	opt Options
	// prepared is set once PrepareRuntime has found the project name unused,
	// so the project Cleanup stops is the restored one.
	prepared       bool
	healthServices map[string]bool
	// sandbox is set for a project run by verify and then removed.
	sandbox *Sandbox
	// sel is how the project runs, found once by selection.
	selectionMu sync.Mutex
	resolved    bool
	sel         Selection
	selWarnings []error
}

func New(opt Options) (*Compose, error) {
	if opt.ProjectName != "" && !projectName.MatchString(opt.ProjectName) {
		return nil, invalid("project name %q must be lowercase letters, digits, - and _", opt.ProjectName)
	}
	for _, f := range slices.Concat(opt.Files, opt.EnvFiles) {
		if !filepath.IsLocal(f) {
			return nil, invalid("compose file %q must be inside the project", f)
		}
	}
	for _, p := range opt.Profiles {
		if !profileName.MatchString(p) {
			return nil, invalid("profile %q must be letters, digits, ., - and _", p)
		}
	}
	return &Compose{opt: opt}, nil
}

// Metadata is the runtime's adapter metadata.
type Metadata struct {
	// Files are the compose files used at capture, relative to the project.
	Files []string `yaml:"files"`
	// Images are the images of the services, by service. Payload version 1
	// records none.
	Images []Image `yaml:"images,omitempty"`
	// Profiles and EnvFiles were passed to docker compose at capture.
	// Payload version 2 records none.
	Profiles []string `yaml:"profiles,omitempty"`
	EnvFiles []string `yaml:"env_files,omitempty"`
}

func decode(decodeMetadata func(v any) error) (Metadata, error) {
	var meta Metadata
	if err := decodeMetadata(&meta); err != nil {
		return Metadata{}, invalid("adapter metadata: %v", err)
	}
	for _, img := range meta.Images {
		if err := img.validate(); err != nil {
			return Metadata{}, err
		}
	}
	return meta, nil
}

// ForRestore returns the adapter for a project restored into dir, with the
// compose files used at capture. The project name is left to Compose, so that
// docker compose run by hand in dir finds the restored project.
func ForRestore(dir string, runner platform.Runner, decodeMetadata func(v any) error) (*Compose, error) {
	meta, err := decode(decodeMetadata)
	if err != nil {
		return nil, err
	}
	return New(Options{ProjectDir: dir, Files: meta.Files, Profiles: meta.Profiles, EnvFiles: meta.EnvFiles, Runner: runner})
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

func (c *Compose) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhasePreflight, domain.PhaseQuiesce, domain.PhaseCapture, domain.PhaseResume,
		domain.PhasePrepareRuntime, domain.PhaseImportData, domain.PhaseStartApp, domain.PhaseCheck, domain.PhaseCleanup,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindRuntime, PayloadVersion: 3, Capabilities: caps}
}

// files returns the compose files of the project. None found is not an
// error: the project has no Compose runtime.
func (c *Compose) files() ([]string, error) {
	sel, err := c.selection()
	return sel.Files, err
}

// Files returns the compose files of the project, relative to it with
// forward slashes, or none if it has no Compose runtime.
func (c *Compose) Files() ([]string, error) {
	files, err := c.files()
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, path.Clean(filepath.ToSlash(f)))
	}
	return out, err
}

// EnvFiles returns the env files docker compose reads for the project,
// relative to it with forward slashes.
func (c *Compose) EnvFiles() ([]string, error) {
	sel, err := c.selection()
	return sel.EnvFiles, err
}

func (c *Compose) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	files, err := c.files()
	if err != nil || len(files) == 0 {
		return contracts.DiscoveryResult{}, err
	}
	f, err := c.classify(ctx)
	if err != nil {
		return contracts.DiscoveryResult{}, err
	}
	if n := len(f.unsupported); n > 0 {
		msg := strings.Join(f.unsupported[:min(n, maxUnsupported)], "; ")
		if n > maxUnsupported {
			msg += fmt.Sprintf("; and %d more", n-maxUnsupported)
		}
		return contracts.DiscoveryResult{}, &domain.Error{Code: CodeUnsupportedKey, Resource: resourceID, Message: fmt.Sprintf(
			"slopack does not support these Compose settings yet: %s; see docs/compatibility.md", msg)}
	}
	res := contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindRuntime, AdapterID: ID, Required: true, Summary: "Compose, " + c.sel.String() + "; " + servicesSummary(f.services)},
	}, Warnings: c.selWarnings}
	for _, msg := range f.unsafe {
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeUnsafe, Resource: resourceID,
			Message: msg + "; a sandboxed verify (L3, L4) will refuse to start it"})
	}
	for _, msg := range f.notCaptured {
		res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: msg})
	}
	if err := c.databaseCoverage(f, &res); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	for _, server := range f.servers {
		if slices.Contains(c.opt.Databases, server.Service) {
			continue
		}
		msg := fmt.Sprintf("service %q may run %s, but no logical database dump is planned. A raw copy of its files may be inconsistent", server.Service, server.Engine)
		if server.Uncertain {
			msg += ". Check its custom command and declare the database explicitly"
		}
		res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeUndeclaredDatabase, Resource: resourceID, Message: msg,
			ConfigFragment: fmt.Sprintf("resources:\n  - id: database:%s\n    kind: database\n    adapter: %s\n    required: true\n    config:\n      service: %s\n", server.Service, server.Adapter, server.Service)})
	}
	for _, svc := range f.services {
		if wordpress, wp := f.wordpress[svc]; wp {
			if db, ok := f.server(wordpress.host); !ok || (db.Adapter != "db.mysql" && db.Adapter != "db.mariadb") {
				res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: fmt.Sprintf(
					"WordPress service %q has no matching MySQL or MariaDB service. Check WORDPRESS_DB_HOST and back up any external database separately", svc)})
			}
			if !f.capturesUploads(svc) {
				res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: fmt.Sprintf(
					"WordPress service %q has no captured mount covering wp-content/uploads. Back up uploaded files separately", svc)})
			}
		}
		if _, ok := f.server(svc); ok {
			continue
		}
		if slices.ContainsFunc(f.mounts[svc], func(t string) bool { return path.Clean(t) == "/var/lib/mysql" }) {
			res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: fmt.Sprintf(
				"service %q mounts /var/lib/mysql without a recognized database server. Its files cannot establish a consistent SQL backup", svc)})
		}
	}
	res.Resources = append(res.Resources, c.volumes(f, &res)...)
	for _, m := range c.dataMounts(f) {
		if m.mixed {
			res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: fmt.Sprintf(
				"bind mount %q overlaps the database directory of %q. Only the logical database is captured. Back up other files in this directory separately", m.path, m.service)})
		}
		res.Warnings = append(res.Warnings, &domain.Error{Code: CodeDataBindMount, Resource: resourceID, Message: fmt.Sprintf(
			"service %q keeps its data directory in %s, a bind mount in the project; its database resource captures the data, "+
				"so the source leaves the directory out", m.service, m.path)})
	}
	return res, nil
}

type dataMount struct {
	service, path string
	mixed         bool
}

// Explicit PGDATA (including env_file) wins. Official images changed the
// default from data to <major>/docker in PostgreSQL 18.
func (f findings) dataDir(svc string) string {
	if server, ok := f.server(svc); ok && server.DataDir != "" {
		return server.DataDir
	}
	if dir := f.pgdata[svc]; dir != "" {
		if !path.IsAbs(dir) {
			return ""
		}
		return path.Clean(dir)
	}
	ref, _, _ := strings.Cut(f.images[svc], "@")
	_, tag, _ := strings.Cut(path.Base(ref), ":")
	major, _, _ := strings.Cut(tag, "-")
	major, _, _ = strings.Cut(major, ".")
	n, err := strconv.Atoi(major)
	if err != nil || !postgresImage(ref) {
		return ""
	}
	if n >= 18 {
		return "/var/lib/postgresql/" + major + "/docker"
	}
	return "/var/lib/postgresql/data"
}

func containsDir(parent, child string) bool {
	return parent == child || strings.HasPrefix(child, strings.TrimSuffix(parent, "/")+"/")
}

// A deeper mount hides the entire PGDATA subtree from its ancestors.
// Descendants (e.g. pg_wal) still belong to the database. Only an exact
// mount can be treated as dedicated without assuming what else it holds.
func (f findings) dataTarget(svc, target string) (data, mixed bool) {
	target, dir := path.Clean(target), f.dataDir(svc)
	if dir == "" {
		// An unversioned tag or a custom image is not evidence that a
		// particular mount contains only PostgreSQL data.
		const base = "/var/lib/postgresql"
		if containsDir(target, base) || containsDir(base+"/data", target) {
			return true, true
		}
		if rel, ok := strings.CutPrefix(target, base+"/"); ok {
			major, _, _ := strings.Cut(rel, "/")
			if n, err := strconv.Atoi(major); err == nil && n >= 18 {
				d := base + "/" + major + "/docker"
				if containsDir(target, d) || containsDir(d, target) {
					return true, true
				}
			}
		}
		return false, false
	}
	if containsDir(dir, target) {
		return true, target != dir
	}
	if !containsDir(target, dir) {
		return false, false
	}
	for _, other := range f.mounts[svc] {
		other = path.Clean(other)
		if other != target && containsDir(target, other) && containsDir(other, dir) {
			return false, false
		}
	}
	return true, true
}

// dataMounts are the bind mounts in the project that hold the data directory
// of a declared database service, with paths relative to the project.
func (c *Compose) dataMounts(f findings) []dataMount {
	root, err := filepath.Abs(c.opt.ProjectDir)
	if err != nil {
		return nil
	}
	var out []dataMount
	for _, svc := range c.opt.Databases {
		for _, m := range f.binds[svc] {
			data, mixed := f.dataTarget(svc, m.Target)
			rel, err := filepath.Rel(root, m.Source)
			if data && err == nil && filepath.IsLocal(rel) {
				// Unlike a named volume, the same bind source may appear
				// under different paths, including a subdirectory.
				for service, mounts := range f.binds {
					for _, other := range mounts {
						if (service != svc || other.Target != m.Target) && inside(m.Source, other.Source) {
							mixed = true
						}
					}
				}
				out = append(out, dataMount{svc, filepath.ToSlash(rel), mixed})
			}
		}
	}
	return out
}

// DatabaseServers returns the detected database services, or none if
// the project has no Compose runtime.
func (c *Compose) DatabaseServers(ctx context.Context) ([]DatabaseServer, error) {
	files, err := c.files()
	if err != nil || len(files) == 0 {
		return nil, err
	}
	f, err := c.classify(ctx)
	if err != nil {
		return nil, err
	}
	for i, server := range f.servers {
		for _, svc := range f.services {
			db := f.wordpress[svc]
			if db.host == server.Service && db.name != "" {
				f.servers[i].RequiredSchemas = append(f.servers[i].RequiredSchemas, db.name)
			}
		}
	}
	return f.servers, nil
}

// Declare adds services whose data a declared resource captures.
func (c *Compose) Declare(databases ...string) {
	c.opt.Databases = append(c.opt.Databases, databases...)
}

// DataMounts returns the paths, relative to the project, of bind mounts that
// hold the data directory of a declared database service. Its resource
// captures the data, so the source must not.
func (c *Compose) DataMounts(ctx context.Context) ([]string, error) {
	files, err := c.files()
	if err != nil || len(files) == 0 {
		return nil, err
	}
	f, err := c.classify(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range c.dataMounts(f) {
		out = append(out, m.path)
	}
	return out, nil
}

// volumes are the storage resources of the named volumes. A volume of a
// database data directory belongs to its logical dump. Other volumes
// mounted by the service must be restored before that service starts.
func (c *Compose) volumes(f findings, res *contracts.DiscoveryResult) []domain.Resource {
	var out []domain.Resource
	for _, v := range slices.Sorted(maps.Keys(f.volumes)) {
		services := f.volumes[v]
		dataService := ""
		extra, mixed := false, false
		for _, svc := range services {
			if !slices.Contains(c.opt.Databases, svc) {
				continue
			}
			for _, m := range f.targets[svc] {
				if m.Source != v {
					continue
				}
				if data, overlap := f.dataTarget(svc, m.Target); data {
					mixed = mixed || overlap
					dataService = svc
				} else {
					extra = true
				}
			}
		}
		if dataService != "" {
			if len(services) > 1 || extra || mixed {
				res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeNotCaptured, Resource: resourceID, Message: fmt.Sprintf(
					"volume %q is mounted by the database service %q, so slopack captures only its database; "+
						"other files the services %s keep in it are not in the snapshot", v, dataService, strings.Join(services, ", "))})
			}
			continue
		}
		id := domain.ResourceID(string(domain.KindStorage) + ":" + v)
		if extra {
			if res.BeforeServices == nil {
				res.BeforeServices = map[domain.ResourceID][]domain.ResourceID{}
			}
			res.BeforeServices[resourceID] = append(res.BeforeServices[resourceID], id)
		}
		for _, s := range services {
			server, ok := f.server(s)
			if !ok || slices.Contains(c.opt.Databases, s) {
				continue
			}
			msg := "volume %q may hold the files of the %s service %q; they are copied live, so the copy may be inconsistent; " +
				"declare the database to capture it with a dump"
			if c.opt.Quiesce && !slices.Contains(c.opt.Keep, s) {
				msg = "volume %q may hold the files of the %s service %q; they are copied while it is stopped, " +
					"so they restore only on a compatible server version; declare the database to capture it with a portable dump"
			}
			res.Warnings = append(res.Warnings, &domain.Error{Code: CodeDatabaseVolume, Resource: id, Message: fmt.Sprintf(msg, v, server.Engine, s)})
		}
		out = append(out, domain.Resource{ID: id, Kind: domain.KindStorage, AdapterID: volumeAdapter, Required: true,
			DependsOn: []domain.ResourceID{resourceID}, Summary: "mounted by " + strings.Join(services, ", ")})
	}
	return out
}

// Volume returns the name Docker knows the volume by, and the labels with
// which Compose adopts a volume it did not create.
func (c *Compose) Volume(ctx context.Context, key string) (string, map[string]string, error) {
	var cfg bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--format", "json"); err != nil {
		return "", nil, err
	}
	var parsed struct {
		Name    string `json:"name"`
		Volumes map[string]struct {
			Name string `json:"name"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(cfg.Bytes(), &parsed); err != nil || !projectName.MatchString(parsed.Name) {
		return "", nil, invalid("cannot read the project name from the compose configuration")
	}
	v, ok := parsed.Volumes[key]
	if !ok || !volumeName.MatchString(v.Name) {
		return "", nil, invalid("the compose configuration has no volume %q", key)
	}
	return v.Name, map[string]string{"com.docker.compose.project": parsed.Name, "com.docker.compose.volume": key}, nil
}

// servicesSummary names the services, up to maxUnsupported of them.
func servicesSummary(services []string) string {
	n := len(services)
	if n == 0 {
		return "no services"
	}
	s := fmt.Sprintf("%d services: %s", n, strings.Join(services[:min(n, maxUnsupported)], ", "))
	if n == 1 {
		s = "1 service: " + services[0]
	}
	if n > maxUnsupported {
		s += fmt.Sprintf(", and %d more", n-maxUnsupported)
	}
	return s
}

// classify checks the effective configuration. It holds interpolated
// values, so it stays in memory, and findings name no values.
func (c *Compose) classify(ctx context.Context) (findings, error) {
	root, err := filepath.Abs(c.opt.ProjectDir)
	if err != nil {
		return findings{}, err
	}
	var cfg bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--no-env-resolution", "--format", "json"); err != nil {
		return findings{}, err
	}
	f, err := classify(cfg.Bytes(), root)
	if err != nil {
		return f, err
	}
	// The first pass preserves env_file paths for the coverage report.
	// Compose resolves env_file precedence, interpolation and overrides.
	if len(f.envFiles) > 0 {
		cfg.Reset()
		if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--format", "json"); err != nil {
			return f, err
		}
		resolved, err := classify(cfg.Bytes(), root)
		if err != nil {
			return f, err
		}
		if !maps.Equal(f.images, resolved.images) {
			return f, invalid("Compose services or images changed while resolving environment files. Retry with a stable configuration")
		}
		f.pgdata = resolved.pgdata
		f.wordpress = resolved.wordpress
		f.databaseCoverage = resolved.databaseCoverage
	}
	files, err := c.files()
	if err != nil {
		return f, err
	}
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = filepath.Join(root, file)
	}
	return f, references(&f, root, paths)
}

// run runs docker compose with the project's files and name.
func (c *Compose) run(ctx context.Context, cmd platform.Command, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, err := c.files()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return invalid("no compose file in %s", c.opt.ProjectDir)
	}
	cmd.Path = "docker"
	cmd.Args = append(c.sel.args(c.opt.ProjectDir), args...)
	err = c.opt.Runner.Run(ctx, cmd)
	if len(args) > 0 && args[0] == "config" {
		return configCommandError(err)
	}
	return err
}

// Compose can echo a failing env_file line or an interpolated URL on
// stderr, including its hostname, query string and tokens.
func configCommandError(err error) error {
	var de *domain.Error
	if errors.As(err, &de) && de.Code == platform.CodeCommandFailed {
		return &domain.Error{Code: de.Code, Resource: resourceID, Message: "docker compose config failed. Check the Compose and environment files locally"}
	}
	return err
}

// Capture stores the effective configuration, which holds interpolated values
// and env_file contents, so it is sensitive, and the services' images.
func (c *Compose) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	files, err := c.files()
	if err != nil {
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
	if err := w.Close(); err != nil {
		return contracts.CaptureResult{}, err
	}
	images, warnings, err := c.captureImages(ctx, out)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	meta := Metadata{Files: files, Images: images, Profiles: c.sel.Profiles, EnvFiles: c.sel.EnvFiles}
	return contracts.CaptureResult{Metadata: meta, Warnings: warnings, Environment: c.environment(images)}, nil
}

// Restore provides the services' images: it runs after PrepareRuntime and
// before any service starts.
func (c *Compose) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	meta, err := decode(in.DecodeMetadata)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	r, err := artifacts.Open(configName)
	if err != nil {
		return contracts.RestoreResult{}, invalid("the compose configuration is missing: %v", err)
	}
	_ = r.Close()
	loaded, err := c.restoreImages(ctx, meta.Images, artifacts)
	if w := c.startCommand(meta); w != nil {
		loaded = append(loaded, w)
	}
	return contracts.RestoreResult{Warnings: loaded}, err
}

// PrepareRuntime refuses a project name that Docker already knows: the
// restored project must not share containers, volumes, or networks with
// another one, such as the project the snapshot was taken from.
func (c *Compose) PrepareRuntime(ctx context.Context) error {
	if c.sandbox != nil {
		if err := c.isolate(ctx); err != nil {
			return err
		}
	}
	var cfg bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--format", "json"); err != nil {
		return err
	}
	var parsed restoreConfig
	if err := json.Unmarshal(cfg.Bytes(), &parsed); err != nil || !projectName.MatchString(parsed.Name) {
		return invalid("cannot read the project name from the compose configuration")
	}
	label := "label=com.docker.compose.project=" + parsed.Name
	for _, check := range []struct {
		what string
		args []string
	}{
		{"containers", []string{"ps", "--all", "--quiet", "--filter", label}},
		{"volumes", []string{"volume", "ls", "--quiet", "--filter", label}},
		{"networks", []string{"network", "ls", "--quiet", "--filter", label}},
	} {
		var out bytes.Buffer
		if err := c.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: check.args, Stdout: &out}); err != nil {
			return err
		}
		if strings.TrimSpace(out.String()) != "" {
			return &domain.Error{Code: CodeProjectExists, Resource: resourceID, Message: fmt.Sprintf(
				"Docker already has %s of Compose project %q; restore into a directory with another name",
				check.what, parsed.Name)}
		}
	}
	if err := c.checkConflicts(ctx, parsed); err != nil {
		return err
	}
	if c.sandbox == nil {
		c.healthServices = healthServices(cfg.Bytes())
	}
	c.prepared = true
	return nil
}

// Cleanup stops the services started for the restore, keeping their data,
// unless the application was started. A sandbox is removed with its
// containers, networks, and volumes. Without a successful PrepareRuntime
// the name may belong to another project, so it does nothing.
func (c *Compose) Cleanup(ctx context.Context, in contracts.CleanupInput) error {
	if !c.prepared {
		return ctx.Err()
	}
	if c.sandbox != nil {
		return c.run(ctx, platform.Command{}, "down", "--volumes", "--remove-orphans", "--timeout", "10")
	}
	if in.KeepRunning {
		return ctx.Err()
	}
	return c.StopServices(ctx)
}

// Verify checks, in a sandbox, that the running project is isolated, then
// runs the application checks. A restored project has nothing to check.
func (c *Compose) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	if c.sandbox == nil {
		if len(in.Checks) > 0 {
			return contracts.CheckResult{}, invalid("application checks run only in a sandbox")
		}
		return contracts.CheckResult{}, ctx.Err()
	}
	if err := c.checkIsolation(ctx); err != nil {
		return contracts.CheckResult{}, err
	}
	return c.runChecks(ctx, in.Checks), nil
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
	poll := len(c.healthServices) > 0 && (len(services) == 0 || len(services) == 1 && c.healthServices[services[0]])
	args := []string{"up", "--detach"}
	if !poll {
		args = append(args, "--wait")
	}
	args = append(args, "--no-build", "--pull", "never")
	if c.sandbox != nil {
		args = append(args, "--wait-timeout", strconv.Itoa(sandboxWait))
	}
	if err := c.run(ctx, platform.Command{}, append(args, services...)...); err != nil || !poll {
		return err
	}
	if len(services) == 0 {
		services = slices.Sorted(maps.Keys(c.healthServices))
	}
	return c.waitHealthy(ctx, services)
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
