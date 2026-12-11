package domain

import "slices"

// Phase is an operation phase. The set of phases is fixed by the core.
type Phase string

const (
	PhaseDiscover       Phase = "discover"
	PhasePreflight      Phase = "preflight"
	PhasePlan           Phase = "plan"
	PhaseQuiesce        Phase = "quiesce"
	PhaseCapture        Phase = "capture"
	PhaseResume         Phase = "resume"
	PhasePack           Phase = "pack"
	PhaseExtract        Phase = "extract"
	PhasePrepareRuntime Phase = "prepare_runtime"
	PhaseImportData     Phase = "import_data"
	PhaseStartApp       Phase = "start_app"
	PhaseCheck          Phase = "check"
	PhaseCleanup        Phase = "cleanup"
)

var corePhases = []Phase{
	PhaseDiscover, PhasePreflight, PhasePlan, PhaseQuiesce, PhaseCapture,
	PhaseResume, PhasePack, PhaseExtract, PhasePrepareRuntime, PhaseImportData,
	PhaseStartApp, PhaseCheck, PhaseCleanup,
}

// Phases returns every phase defined by the core.
func Phases() []Phase {
	return slices.Clone(corePhases)
}

// Feature is an adapter capability beyond phase support, such as offline restore.
// The set is open and defined by adapters.
type Feature string

// Capabilities declares which phases and features an adapter supports.
type Capabilities struct {
	phases   map[Phase]struct{}
	features map[Feature]struct{}
}

// NewCapabilities rejects phases the core does not define.
func NewCapabilities(phases []Phase, features []Feature) (Capabilities, error) {
	c := Capabilities{
		phases:   make(map[Phase]struct{}, len(phases)),
		features: make(map[Feature]struct{}, len(features)),
	}
	for _, p := range phases {
		if !slices.Contains(corePhases, p) {
			return Capabilities{}, newError(CodeInvalidPhase, "", "unknown phase %q", p)
		}
		c.phases[p] = struct{}{}
	}
	for _, f := range features {
		c.features[f] = struct{}{}
	}
	return c, nil
}

func (c Capabilities) SupportsPhase(p Phase) bool {
	_, ok := c.phases[p]
	return ok
}

func (c Capabilities) Has(f Feature) bool {
	_, ok := c.features[f]
	return ok
}
