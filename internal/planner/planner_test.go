package planner

import (
	"slices"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

type fake struct{ d contracts.AdapterDescriptor }

func (f fake) Descriptor() contracts.AdapterDescriptor { return f.d }

type lookup map[string]contracts.AdapterDescriptor

func (l lookup) ForResource(r domain.Resource) (contracts.Adapter, error) {
	d, ok := l[r.AdapterID]
	if !ok {
		return nil, &domain.Error{Code: "registry.adapter_not_found", Resource: r.ID, Message: "not found"}
	}
	return fake{d}, nil
}

func adapter(t *testing.T, id string, phases []domain.Phase, features ...domain.Feature) contracts.AdapterDescriptor {
	t.Helper()
	c, err := domain.NewCapabilities(phases, features)
	if err != nil {
		t.Fatal(err)
	}
	return contracts.AdapterDescriptor{ID: id, Capabilities: c}
}

func graph(t *testing.T, rs ...domain.Resource) *domain.Graph {
	t.Helper()
	g, err := domain.NewGraph(rs)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func resource(id string, kind domain.Kind, adapterID string, required bool, deps ...domain.ResourceID) domain.Resource {
	return domain.Resource{ID: domain.ResourceID(id), Kind: kind, AdapterID: adapterID, Required: required, DependsOn: deps}
}

// The database runs inside the runtime, and the application needs the
// database. Phase barriers order this without a cycle.
func runtimeAndDBAdapters(t *testing.T) lookup {
	return lookup{
		"runtime.fake": adapter(t, "runtime.fake", []domain.Phase{
			domain.PhaseQuiesce, domain.PhaseResume, domain.PhaseCapture,
			domain.PhasePrepareRuntime, domain.PhaseStartApp, domain.PhaseCheck, domain.PhaseCleanup,
		}),
		"db.fake": adapter(t, "db.fake", []domain.Phase{
			domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck,
		}),
	}
}

func runtimeAndDB() []domain.Resource {
	return []domain.Resource{
		resource("runtime:app", domain.KindRuntime, "runtime.fake", true, "database:main"),
		resource("database:main", domain.KindDatabase, "db.fake", true),
	}
}

func TestVerifyOrdersRuntimeAndDatabaseWithoutCycle(t *testing.T) {
	l := runtimeAndDBAdapters(t)
	plan, err := Build(Input{Operation: Verify, Graph: graph(t, runtimeAndDB()...), Adapters: l})
	if err != nil {
		t.Fatal(err)
	}
	want := []Step{
		{Phase: domain.PhaseExtract},
		{Phase: domain.PhasePrepareRuntime, Resource: "runtime:app"},
		{Phase: domain.PhaseImportData, Resource: "database:main"},
		{Phase: domain.PhaseStartApp, Resource: "runtime:app"},
		{Phase: domain.PhaseCheck, Resource: "database:main"},
		{Phase: domain.PhaseCheck, Resource: "runtime:app"},
		{Phase: domain.PhaseCleanup, Resource: "runtime:app"},
	}
	if !slices.Equal(plan.Steps, want) || !plan.Executable() {
		t.Fatalf("steps = %v, blockers = %v\nwant %v", plan.Steps, plan.Blockers, want)
	}
}

func TestSnapshotQuiescesDependentsFirst(t *testing.T) {
	l := runtimeAndDBAdapters(t)
	l["runtime.worker"] = l["runtime.fake"]
	rs := append(runtimeAndDB(), resource("runtime:worker", domain.KindRuntime, "runtime.worker", true, "runtime:app"))
	plan, err := Build(Input{Operation: Snapshot, Graph: graph(t, rs...), Adapters: l, Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []Step{
		{Phase: domain.PhasePreflight},
		{Phase: domain.PhaseQuiesce, Resource: "runtime:worker"},
		{Phase: domain.PhaseQuiesce, Resource: "runtime:app"},
		{Phase: domain.PhaseCapture, Resource: "database:main"},
		{Phase: domain.PhaseCapture, Resource: "runtime:app"},
		{Phase: domain.PhaseCapture, Resource: "runtime:worker"},
		{Phase: domain.PhaseResume, Resource: "runtime:app"},
		{Phase: domain.PhaseResume, Resource: "runtime:worker"},
		{Phase: domain.PhasePack},
	}
	if !slices.Equal(plan.Steps, want) {
		t.Fatalf("steps = %v\nwant %v", plan.Steps, want)
	}

	live, err := Build(Input{Operation: Snapshot, Graph: graph(t, rs...), Adapters: l})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(live.Steps, func(s Step) bool { return s.Phase == domain.PhaseQuiesce || s.Phase == domain.PhaseResume }) {
		t.Fatalf("a live snapshot quiesces: %v", live.Steps)
	}
}

// The runtime reads its configuration from the restored source, so files come
// back before the runtime is prepared and data is imported after.
func TestRestoreRestoresFilesBeforeRuntime(t *testing.T) {
	l := runtimeAndDBAdapters(t)
	l["source.fake"] = adapter(t, "source.fake", []domain.Phase{domain.PhaseCapture, domain.PhaseImportData})
	rs := append(runtimeAndDB(),
		resource("source:worktree", domain.KindSource, "source.fake", true),
		resource("secrets:main", domain.KindSecrets, "source.fake", true))
	plan, err := Build(Input{Operation: Restore, Graph: graph(t, rs...), Adapters: l})
	if err != nil {
		t.Fatal(err)
	}
	want := []Step{
		{Phase: domain.PhaseExtract},
		{Phase: domain.PhaseImportData, Resource: "secrets:main"},
		{Phase: domain.PhaseImportData, Resource: "source:worktree"},
		{Phase: domain.PhasePrepareRuntime, Resource: "runtime:app"},
		{Phase: domain.PhaseImportData, Resource: "database:main"},
		{Phase: domain.PhaseCleanup, Resource: "runtime:app"},
	}
	if !slices.Equal(plan.Steps, want) {
		t.Fatalf("steps = %v\nwant %v", plan.Steps, want)
	}
}

func TestRestoreStartsOnlyWhenAsked(t *testing.T) {
	l := runtimeAndDBAdapters(t)
	for _, start := range []bool{false, true} {
		plan, err := Build(Input{Operation: Restore, Graph: graph(t, runtimeAndDB()...), Adapters: l, Start: start})
		if err != nil {
			t.Fatal(err)
		}
		started := slices.Contains(plan.Steps, Step{Phase: domain.PhaseStartApp, Resource: "runtime:app"})
		if started != start {
			t.Fatalf("start = %v, but start_app planned = %v", start, started)
		}
	}
}

func TestRequiredResourceProblemsAreBlockers(t *testing.T) {
	l := lookup{"db.nocapture": adapter(t, "db.nocapture", []domain.Phase{domain.PhaseImportData})}
	plan, err := Build(Input{
		Operation: Snapshot,
		Adapters:  l,
		Graph: graph(t,
			resource("database:a", domain.KindDatabase, "db.missing", true),
			resource("database:b", domain.KindDatabase, "db.nocapture", true),
			resource("runtime:app", domain.KindRuntime, "db.nocapture", true, "database:a"),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := codes(plan.Blockers)
	want := []domain.Code{"registry.adapter_not_found", CodeUnsupportedOperation, CodeDependencyUnavailable}
	if plan.Executable() || !slices.Equal(got, want) {
		t.Fatalf("blockers = %v, want %v", got, want)
	}
}

func TestOptionalResourceIsSkippedAndSkipPropagates(t *testing.T) {
	l := lookup{"db.fake": adapter(t, "db.fake", []domain.Phase{domain.PhaseCapture})}
	plan, err := Build(Input{
		Operation: Snapshot,
		Adapters:  l,
		Graph: graph(t,
			resource("database:main", domain.KindDatabase, "db.fake", true),
			resource("database:cache", domain.KindDatabase, "db.missing", false),
			resource("storage:tmp", domain.KindStorage, "db.fake", false, "database:cache"),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Executable() {
		t.Fatalf("blockers = %v", plan.Blockers)
	}
	if got := codes(plan.Skipped); !slices.Equal(got, []domain.Code{"registry.adapter_not_found", CodeDependencyUnavailable}) {
		t.Fatalf("skipped = %v", got)
	}
	if slices.ContainsFunc(plan.Steps, func(s Step) bool { return s.Resource == "database:cache" || s.Resource == "storage:tmp" }) {
		t.Fatalf("skipped resources are planned: %v", plan.Steps)
	}
}

func TestRequiredFeature(t *testing.T) {
	l := lookup{"db.fake": adapter(t, "db.fake", []domain.Phase{domain.PhaseImportData})}
	plan, err := Build(Input{
		Operation: Restore,
		Adapters:  l,
		Graph:     graph(t, resource("database:main", domain.KindDatabase, "db.fake", true)),
		Features:  []domain.Feature{"offline_restore"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(plan.Blockers); !slices.Equal(got, []domain.Code{CodeMissingFeature}) {
		t.Fatalf("blockers = %v", got)
	}
}

func TestInvalidInput(t *testing.T) {
	g := graph(t)
	for name, in := range map[string]Input{
		"no graph":           {Operation: Snapshot, Adapters: lookup{}},
		"unknown operation":  {Operation: "deploy", Graph: g, Adapters: lookup{}},
		"start on snapshot":  {Operation: Snapshot, Graph: g, Adapters: lookup{}, Start: true},
		"quiesce on restore": {Operation: Restore, Graph: g, Adapters: lookup{}, Quiesce: true},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Build(in); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func codes(issues []*domain.Error) []domain.Code {
	out := make([]domain.Code, len(issues))
	for i, e := range issues {
		out[i] = e.Code
	}
	return out
}
