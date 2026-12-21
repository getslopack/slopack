package planner

import (
	"errors"
	"fmt"
	"slices"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeDependencyUnavailable domain.Code = "plan.dependency_unavailable"
	CodeUnsupportedOperation  domain.Code = "plan.unsupported_operation"
	CodeMissingFeature        domain.Code = "plan.missing_feature"
)

type Operation string

const (
	Snapshot Operation = "snapshot"
	Restore  Operation = "restore"
	Verify   Operation = "verify"
)

// AdapterLookup resolves the adapter of a resource. *registry.Registry implements it.
type AdapterLookup interface {
	ForResource(domain.Resource) (contracts.Adapter, error)
}

type Input struct {
	Operation Operation
	Graph     *domain.Graph
	Adapters  AdapterLookup
	// Features every planned resource's adapter must have, such as offline restore for a portable archive.
	Features []domain.Feature
	// Start activates the application on restore. Verify always starts it.
	Start bool
	// Quiesce stops writers around capture; without it a snapshot is live.
	Quiesce bool
}

// Step is one phase of one resource. An empty Resource means the core runs the phase.
type Step struct {
	Phase    domain.Phase
	Resource domain.ResourceID
}

// Plan is the execution order of an operation. Discovery and planning run
// before a plan exists, so their phases are not steps.
type Plan struct {
	Operation    Operation
	Steps        []Step
	restoreScope string
	// Skipped lists optional resources left out of the plan, with the reason.
	Skipped []*domain.Error
	// Blockers lists required resources that cannot take part in the operation.
	Blockers []*domain.Error
	// Checks describe the application checks the check steps run.
	Checks []string
	// Commands are what runtimes run from the archive on this machine, one
	// line each, prefixed with the resource.
	Commands []string
}

func (p Plan) Executable() bool { return len(p.Blockers) == 0 }

type phaseSpec struct {
	phase domain.Phase
	core  bool
	// reverse runs dependents before their dependencies, as when stopping or cleaning up.
	reverse bool
	// kinds limits the phase to resources whose kind it accepts. Nil accepts all.
	kinds func(domain.Kind) bool
}

// fileKind: source and secrets are restored before the runtime is prepared,
// because the runtime reads its configuration from the restored files.
func fileKind(k domain.Kind) bool { return k == domain.KindSource || k == domain.KindSecrets }

func notFileKind(k domain.Kind) bool { return !fileKind(k) }

func runtimeKind(k domain.Kind) bool { return k == domain.KindRuntime }

func notRuntimeKind(k domain.Kind) bool { return !runtimeKind(k) }

func sequence(op Operation, start, quiesce bool) ([]phaseSpec, []domain.Phase, error) {
	switch op {
	case Snapshot:
		seq := []phaseSpec{{phase: domain.PhasePreflight, core: true}}
		if quiesce {
			// Runtimes are captured first: their configuration and images
			// do not change while writers run, and saving images is slow.
			seq = append(seq,
				phaseSpec{phase: domain.PhaseCapture, kinds: runtimeKind},
				phaseSpec{phase: domain.PhaseQuiesce, reverse: true},
				phaseSpec{phase: domain.PhaseCapture, kinds: notRuntimeKind},
				phaseSpec{phase: domain.PhaseResume})
		} else {
			seq = append(seq, phaseSpec{phase: domain.PhaseCapture})
		}
		seq = append(seq, phaseSpec{phase: domain.PhasePack, core: true})
		return seq, []domain.Phase{domain.PhaseCapture}, nil
	case Restore, Verify:
		seq := []phaseSpec{
			{phase: domain.PhasePreflight},
			{phase: domain.PhaseExtract, core: true},
			{phase: domain.PhaseImportData, kinds: fileKind},
			{phase: domain.PhasePrepareRuntime},
			{phase: domain.PhaseImportData, kinds: notFileKind},
		}
		if op == Verify || start {
			seq = append(seq, phaseSpec{phase: domain.PhaseStartApp}, phaseSpec{phase: domain.PhaseCheck})
		}
		seq = append(seq, phaseSpec{phase: domain.PhaseCleanup, reverse: true})
		return seq, []domain.Phase{domain.PhasePrepareRuntime, domain.PhaseImportData}, nil
	}
	return nil, nil, fmt.Errorf("planner: unknown operation %q", op)
}

// Build orders every resource-phase pair. Phases act as barriers: all
// resources finish a phase before the next phase starts, so a database that
// runs inside a runtime the application also needs does not form a cycle.
// Within a phase, resources follow the dependency order.
func Build(in Input) (Plan, error) {
	if in.Graph == nil || in.Adapters == nil {
		return Plan{}, errors.New("planner: graph and adapters are required")
	}
	if in.Start && in.Operation != Restore {
		return Plan{}, fmt.Errorf("planner: start applies only to %s", Restore)
	}
	if in.Quiesce && in.Operation != Snapshot {
		return Plan{}, fmt.Errorf("planner: quiesce applies only to %s", Snapshot)
	}
	seq, essential, err := sequence(in.Operation, in.Start, in.Quiesce)
	if err != nil {
		return Plan{}, err
	}

	plan := Plan{Operation: in.Operation}
	order := in.Graph.Order()
	planned := make(map[domain.ResourceID]domain.Capabilities, len(order))
	kinds := make(map[domain.ResourceID]domain.Kind, len(order))
	var ids []domain.ResourceID
	for _, r := range order {
		caps, issue := admit(r, in, essential, planned)
		if issue != nil {
			if r.Required {
				plan.Blockers = append(plan.Blockers, issue)
			} else {
				plan.Skipped = append(plan.Skipped, issue)
			}
			continue
		}
		planned[r.ID] = caps
		kinds[r.ID] = r.Kind
		ids = append(ids, r.ID)
	}

	reversed := slices.Clone(ids)
	slices.Reverse(reversed)
	for _, s := range seq {
		if s.core {
			plan.Steps = append(plan.Steps, Step{Phase: s.phase})
			continue
		}
		list := ids
		if s.reverse {
			list = reversed
		}
		for _, id := range list {
			if planned[id].SupportsPhase(s.phase) && (s.kinds == nil || s.kinds(kinds[id])) {
				plan.Steps = append(plan.Steps, Step{Phase: s.phase, Resource: id})
			}
		}
	}
	return plan, nil
}

func admit(r domain.Resource, in Input, essential []domain.Phase, planned map[domain.ResourceID]domain.Capabilities) (domain.Capabilities, *domain.Error) {
	for _, dep := range r.DependsOn {
		if _, ok := planned[dep]; !ok {
			return domain.Capabilities{}, &domain.Error{Code: CodeDependencyUnavailable, Resource: r.ID,
				Message: fmt.Sprintf("dependency %q is not part of the plan", dep)}
		}
	}
	a, err := in.Adapters.ForResource(r)
	if err != nil {
		var de *domain.Error
		if errors.As(err, &de) {
			return domain.Capabilities{}, de
		}
		return domain.Capabilities{}, &domain.Error{Code: CodeUnsupportedOperation, Resource: r.ID, Message: err.Error()}
	}
	d := a.Descriptor()
	if !slices.ContainsFunc(essential, d.Capabilities.SupportsPhase) {
		return domain.Capabilities{}, &domain.Error{Code: CodeUnsupportedOperation, Resource: r.ID,
			Message: fmt.Sprintf("adapter %q does not support %s", d.ID, in.Operation)}
	}
	for _, f := range in.Features {
		if !d.Capabilities.Has(f) {
			return domain.Capabilities{}, &domain.Error{Code: CodeMissingFeature, Resource: r.ID,
				Message: fmt.Sprintf("adapter %q lacks feature %q", d.ID, f)}
		}
	}
	return d.Capabilities, nil
}
