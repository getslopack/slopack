package registry

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeInvalidAdapter   domain.Code = "registry.invalid_adapter"
	CodeDuplicateAdapter domain.Code = "registry.duplicate_adapter"
	CodeAdapterNotFound  domain.Code = "registry.adapter_not_found"
	CodeAdapterKind      domain.Code = "registry.adapter_kind_mismatch"
	CodeAmbiguousAdapter domain.Code = "registry.ambiguous_adapter"
)

// phaseContracts maps each phase an adapter may declare to the interface that
// implements it. Phases not listed here are run by the core.
var phaseContracts = map[domain.Phase]func(contracts.Adapter) bool{
	domain.PhaseDiscover:       implements[contracts.Discoverer],
	domain.PhasePreflight:      implements[contracts.RestoreChecker],
	domain.PhasePlan:           implements[contracts.Planner],
	domain.PhaseQuiesce:        implements[contracts.Quiescer],
	domain.PhaseResume:         implements[contracts.Quiescer],
	domain.PhaseCapture:        implements[contracts.Capturer],
	domain.PhasePrepareRuntime: implements[contracts.RuntimePreparer],
	domain.PhaseImportData:     implements[contracts.Restorer],
	domain.PhaseStartApp:       implements[contracts.RuntimeController],
	domain.PhaseCheck:          implements[contracts.Verifier],
	domain.PhaseCleanup:        implements[contracts.Cleaner],
}

func implements[T any](a contracts.Adapter) bool {
	_, ok := a.(T)
	return ok
}

// Registry holds the adapters built into the binary.
type Registry struct {
	byID map[string]contracts.Adapter
}

func New() *Registry {
	return &Registry{byID: make(map[string]contracts.Adapter)}
}

// Register adds an adapter after checking that its declared phases match the
// interfaces it implements.
func (r *Registry) Register(a contracts.Adapter) error {
	d := a.Descriptor()
	if d.ID == "" || d.Kind == "" || d.Version == "" || d.PayloadVersion < 1 {
		return invalid(d.ID, "id, kind, version, and a positive payload version are required")
	}
	for _, p := range domain.Phases() {
		declared := d.Capabilities.SupportsPhase(p)
		check, adapterPhase := phaseContracts[p]
		switch {
		case declared && !adapterPhase:
			return invalid(d.ID, "phase %q is run by the core, not by adapters", p)
		case adapterPhase && declared != check(a):
			if declared {
				return invalid(d.ID, "declares phase %q but does not implement its interface", p)
			}
			return invalid(d.ID, "implements the interface for phase %q but does not declare it", p)
		}
	}
	if _, dup := r.byID[d.ID]; dup {
		return &domain.Error{Code: CodeDuplicateAdapter, Message: fmt.Sprintf("adapter %q is registered twice", d.ID)}
	}
	r.byID[d.ID] = a
	return nil
}

// Adapters returns the registered adapters ordered by ID.
func (r *Registry) Adapters() []contracts.Adapter {
	out := make([]contracts.Adapter, 0, len(r.byID))
	for _, id := range slices.Sorted(maps.Keys(r.byID)) {
		out = append(out, r.byID[id])
	}
	return out
}

// ForResource returns the adapter named by the resource and checks that it handles its kind.
func (r *Registry) ForResource(res domain.Resource) (contracts.Adapter, error) {
	a, ok := r.byID[res.AdapterID]
	if !ok {
		return nil, &domain.Error{Code: CodeAdapterNotFound, Resource: res.ID,
			Message: fmt.Sprintf("adapter %q is not available in this build", res.AdapterID)}
	}
	if kind := a.Descriptor().Kind; kind != res.Kind {
		return nil, &domain.Error{Code: CodeAdapterKind, Resource: res.ID,
			Message: fmt.Sprintf("adapter %q handles kind %q, not %q", res.AdapterID, kind, res.Kind)}
	}
	return a, nil
}

// Select returns the only adapter of a kind that has all the given features.
// Several matches are an error: the choice must be made explicitly.
func (r *Registry) Select(kind domain.Kind, features ...domain.Feature) (contracts.Adapter, error) {
	var matches []string
	for id, a := range r.byID {
		d := a.Descriptor()
		if d.Kind != kind {
			continue
		}
		if !slices.ContainsFunc(features, func(f domain.Feature) bool { return !d.Capabilities.Has(f) }) {
			matches = append(matches, id)
		}
	}
	switch len(matches) {
	case 0:
		return nil, &domain.Error{Code: CodeAdapterNotFound,
			Message: fmt.Sprintf("no adapter for kind %q with features %v", kind, features)}
	case 1:
		return r.byID[matches[0]], nil
	}
	slices.Sort(matches)
	return nil, &domain.Error{Code: CodeAmbiguousAdapter,
		Message: fmt.Sprintf("several adapters match kind %q: %s; set the adapter explicitly", kind, strings.Join(matches, ", "))}
}

func invalid(id, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidAdapter, Message: fmt.Sprintf("adapter %q: ", id) + fmt.Sprintf(format, args...)}
}
