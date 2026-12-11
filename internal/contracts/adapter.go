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
}

type CaptureResult struct{}

type Capturer interface {
	Capture(ctx context.Context, in CaptureInput, out ArtifactWriter) (CaptureResult, error)
}

type RestoreInput struct {
	Resource domain.Resource
}

type RestoreResult struct{}

type Restorer interface {
	Restore(ctx context.Context, in RestoreInput, artifacts ArtifactReader) (RestoreResult, error)
}

type VerifyInput struct {
	Resource domain.Resource
}

type CheckResult struct{}

type Verifier interface {
	Verify(ctx context.Context, in VerifyInput) (CheckResult, error)
}

type QuiesceInput struct {
	Resource domain.Resource
}

// ResumeToken is opaque to the core and must be persistable in the journal.
type ResumeToken []byte

type Quiescer interface {
	Quiesce(ctx context.Context, in QuiesceInput) (ResumeToken, error)
	Resume(ctx context.Context, token ResumeToken) error
}

type CleanupInput struct {
	Resource domain.Resource
}

type Cleaner interface {
	Cleanup(ctx context.Context, in CleanupInput) error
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
