package contracts

import (
	"context"
	"io"

	"github.com/getslopack/slopack/internal/domain"
)

// AdapterDescriptor identifies an adapter and declares what it can do.
type AdapterDescriptor struct {
	ID             string // stable, e.g. "db.postgresql"
	Version        string
	Kind           domain.Kind
	PayloadVersion int
	Capabilities   domain.Capabilities
}

// FeatureEmbedded marks a database kept in the project's files, such as
// SQLite: no runtime serves it, so it does not depend on one.
const FeatureEmbedded domain.Feature = "embedded"

// FeatureConcurrentImport marks storage that can be restored alongside a
// database once the runtime has started its services and checked the target.
const FeatureConcurrentImport domain.Feature = "concurrent_import"

// Adapter is implemented by every adapter. An adapter implements only the
// phase interfaces below that match the phases it declares.
type Adapter interface {
	Descriptor() AdapterDescriptor
}

type DiscoveryInput struct {
	ProjectDir string
}

type DiscoveryResult struct {
	Resources []domain.Resource
	// Warnings say what the snapshot will leave out, as in CaptureResult.
	Warnings []error
	// NotCaptured say what the snapshot cannot keep, such as data outside
	// the project. Each is a *domain.Error with a stable code; it becomes a
	// manual action, and the snapshot is partial.
	NotCaptured []error
	// BeforeServices names storage that must be imported before a database
	// starts services of the given runtime, e.g. an extra mounted volume.
	BeforeServices map[domain.ResourceID][]domain.ResourceID
}

// Discoverer finds resources in a project. It must not mutate anything.
type Discoverer interface {
	Discover(ctx context.Context, in DiscoveryInput) (DiscoveryResult, error)
}

type PlanInput struct {
	Resource domain.Resource
}

type AdapterPlan struct {
	Phases []domain.Phase
}

// Planner describes what the adapter will do for a resource. It must not mutate anything.
type Planner interface {
	Plan(ctx context.Context, in PlanInput) (AdapterPlan, error)
}

type CaptureInput struct {
	Resource domain.Resource
	// Exec reaches the services of the resource's runtime. Nil if the
	// resource does not run inside one.
	Exec CommandExecutor
}

type CaptureResult struct {
	// Metadata is stored as the resource's adapter_metadata and handed back
	// at restore. It must hold no secrets and be encodable as YAML.
	Metadata any
	// Platforms limit the systems the captured data can be restored on,
	// for example because some cannot create its file names.
	Platforms []domain.PlatformLimit
	// Warnings say what the capture left out or could not keep. Each is a
	// *domain.Error with a stable code; the report shows it as a warning.
	Warnings []error
	// Environment is what a runtime needs to build and run. Only runtimes return one.
	Environment *domain.Environment
	// Engine is the server a database or storage resource is served by, if any.
	Engine *domain.Engine
}

type Capturer interface {
	Capture(ctx context.Context, in CaptureInput, out ArtifactWriter) (CaptureResult, error)
}

type RestoreInput struct {
	PayloadVersion int
	Resource       domain.Resource
	// Runtime reaches the services of the resource's runtime. The adapter
	// starts the services it needs; the core stops them at cleanup. Nil if
	// the resource does not run inside one.
	Runtime RuntimeController
	// OnImportReady, if set, may be called once after service startup and
	// target checks to let the core overlap an independent storage import.
	OnImportReady func()
	// DecodeMetadata strictly decodes the metadata returned at capture.
	DecodeMetadata func(v any) error
}

type RestoreResult struct {
	FileCheck *domain.FileCheck
	// Warnings say what the restore changed beyond the target, or could not
	// restore as it was. Each is a *domain.Error.
	Warnings []error
}

// RestoreChecker covers the preflight phase of a restore. Before the target
// is written, it returns issues: *domain.Error values whose codes say
// whether they stop the restore or only warn. It must not mutate anything.
type RestoreChecker interface {
	CheckRestore(ctx context.Context, in RestoreInput) ([]error, error)
}

type Restorer interface {
	Restore(ctx context.Context, in RestoreInput, artifacts ArtifactReader) (RestoreResult, error)
}

// PathLister is a source of project files. It reports which of paths,
// files or directories relative to the project with forward slashes, a
// snapshot would capture. It must not mutate anything.
type PathLister interface {
	CapturedPaths(paths []string) ([]string, error)
}

// FileExtractor writes the captured files that are one of paths or inside
// one into dir, except names in the lowercased secret set, and returns the files it wrote.
type FileExtractor interface {
	ExtractFiles(ctx context.Context, artifacts ArtifactReader, dir string, paths []string, secrets map[string]bool) ([]string, error)
}

type VerifyInput struct {
	Resource domain.Resource
	Exec     CommandExecutor
	// Checks are the application checks the resource runs, after its own.
	Checks []domain.Check
}

type CheckResult struct {
	// Checks hold, in the order of VerifyInput.Checks, nil for a check that
	// passed and why one failed. An error of Verify means none ran.
	Checks []error
}

type Verifier interface {
	Verify(ctx context.Context, in VerifyInput) (CheckResult, error)
}

type QuiesceInput struct {
	Resource domain.Resource
}

// ResumeToken is opaque to the core and must be persistable in the journal.
type ResumeToken []byte

// Quiesced describes what Quiesce did, for the manifest and the report.
type Quiesced struct {
	Token ResumeToken
	// Method names how writers were stopped, such as "docker compose stop".
	Method string
	// Stopped are the services stopped; Running those left running, such as
	// databases that captures read through.
	Stopped []string
	Running []string
	// UnknownWriters are what may still write while the snapshot is taken,
	// such as a database reachable from outside the project.
	UnknownWriters []string
}

// Quiescer stops the writers of a runtime for the length of a snapshot.
type Quiescer interface {
	Quiesce(ctx context.Context, in QuiesceInput) (Quiesced, error)
	Resume(ctx context.Context, token ResumeToken) error
}

type CleanupInput struct {
	Resource domain.Resource
	// KeepRunning is set when the restore started the application from
	// this resource, which must stay running.
	KeepRunning bool
}

type Cleaner interface {
	Cleanup(ctx context.Context, in CleanupInput) error
}

// ServiceCommand is a command run inside a service of a runtime.
type ServiceCommand struct {
	Service string
	Args    []string
	// Env sets variables inside the service. Values are passed through the
	// environment, never as arguments, so they may be secrets.
	Env    map[string]string
	Stdin  io.Reader
	Stdout io.Writer
}

// CommandExecutor runs commands inside runtime services. A database adapter
// uses it to reach its server without a published port.
type CommandExecutor interface {
	Exec(ctx context.Context, cmd ServiceCommand) error
}

// CommandPlanner lists the commands a runtime will run on this machine from
// the archive, such as a recipe's install, build, and start, so that the
// plan shows them before it is approved. It must not mutate anything.
type CommandPlanner interface {
	PlanCommands(ctx context.Context, in RestoreInput, start bool) ([]string, error)
}

// RuntimePreparer covers the prepare_runtime phase: it checks that the target
// can hold a new runtime, for example that no project of the same name
// exists, before anything is started.
type RuntimePreparer interface {
	PrepareRuntime(ctx context.Context) error
}

// RuntimeController starts and stops the services of a runtime. It covers the
// start_app phase; adapters that import data start their own services.
type RuntimeController interface {
	CommandExecutor
	// StartServices starts the named services, or all services if none are
	// named, and waits until they are running and healthy.
	StartServices(ctx context.Context, services ...string) error
	// StopServices stops the named services, or all of them, keeping their data.
	StopServices(ctx context.Context, services ...string) error
}

// VolumeProvider names the volumes of a runtime. A storage adapter finds the
// volume it copies through it, in CaptureInput.Exec or RestoreInput.Runtime.
type VolumeProvider interface {
	// Volume returns the engine name of the volume with the given key, and
	// the labels a new volume needs for the runtime to adopt it.
	Volume(ctx context.Context, key string) (name string, labels map[string]string, err error)
}

// ArtifactWriter stores payload files of one resource. The core decides where
// they live in the archive; name is relative to the resource namespace.
type ArtifactWriter interface {
	Create(name string, sensitive bool) (io.WriteCloser, error)
}

// ArtifactReader opens payload files of one resource by the names used at capture.
type ArtifactReader interface {
	Open(name string) (io.ReadCloser, error)
}
