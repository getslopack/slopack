package fake

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
)

func TestDatabaseContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{
		New: func(*testing.T) contracts.Adapter {
			return NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")})
		},
		Empty: func(*testing.T) contracts.Adapter { return NewDatabase("db.fake", nil) },
		Restored: func(t *testing.T, target contracts.Adapter, r domain.Resource) {
			if b, _ := target.(*Database).Data(r.ID); string(b) != "rows" {
				t.Errorf("restored %q, want %q", b, "rows")
			}
		},
	})
}

func TestRuntimeContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{
		New:   func(*testing.T) contracts.Adapter { return NewRuntime([]byte(`{"services":["web"]}`)) },
		Empty: func(*testing.T) contracts.Adapter { return NewRuntime(nil) },
		Restored: func(t *testing.T, target contracts.Adapter, _ domain.Resource) {
			if got := string(target.(*Runtime).Config()); got != `{"services":["web"]}` {
				t.Errorf("restored config %q", got)
			}
		},
	})
}

// mixedProject has two databases of one kind behind different adapters, and
// a runtime that needs both.
func mixedProject(t *testing.T) (*registry.Registry, *domain.Graph) {
	t.Helper()
	adapters := []contracts.Adapter{
		NewRuntime([]byte("{}"), "database:main", "database:cache"),
		NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("a")}),
		NewDatabase("db.fake-kv", map[domain.ResourceID][]byte{"database:cache": []byte("b")}),
	}
	reg := registry.New()
	var resources []domain.Resource
	for _, a := range adapters {
		if err := reg.Register(a); err != nil {
			t.Fatal(err)
		}
		res, err := a.(contracts.Discoverer).Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		resources = append(resources, res.Resources...)
	}
	g, err := domain.NewGraph(resources)
	if err != nil {
		t.Fatal(err)
	}
	return reg, g
}

func TestMixedProjectSnapshot(t *testing.T) {
	reg, g := mixedProject(t)
	plan, err := planner.Build(planner.Input{Operation: planner.Snapshot, Graph: g, Adapters: reg})
	if err != nil {
		t.Fatal(err)
	}
	want := []planner.Step{
		{Phase: domain.PhasePreflight},
		{Phase: domain.PhaseQuiesce, Resource: "runtime:app"},
		{Phase: domain.PhaseCapture, Resource: "database:cache"},
		{Phase: domain.PhaseCapture, Resource: "database:main"},
		{Phase: domain.PhaseCapture, Resource: "runtime:app"},
		{Phase: domain.PhaseResume, Resource: "runtime:app"},
		{Phase: domain.PhasePack},
	}
	if !slices.Equal(plan.Steps, want) || !plan.Executable() {
		t.Fatalf("steps = %v, blockers = %v; want %v", plan.Steps, plan.Blockers, want)
	}
}

// The runtime has nothing to restore offline, so a portable restore must not
// be offered for it.
func TestPlannerRefusesUnsupportedFeature(t *testing.T) {
	reg, g := mixedProject(t)
	plan, err := planner.Build(planner.Input{
		Operation: planner.Restore, Graph: g, Adapters: reg, Features: []domain.Feature{FeatureOfflineRestore},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Executable() || len(plan.Blockers) != 1 || plan.Blockers[0].Resource != "runtime:app" {
		t.Fatalf("blockers = %v, want one on runtime:app", plan.Blockers)
	}
}

func TestTwoAdaptersOfOneKindAreNotGuessed(t *testing.T) {
	reg, _ := mixedProject(t)
	_, err := reg.Select(domain.KindDatabase, FeatureLogicalDump)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != registry.CodeAmbiguousAdapter {
		t.Fatalf("Select = %v, want %s", err, registry.CodeAmbiguousAdapter)
	}
}
