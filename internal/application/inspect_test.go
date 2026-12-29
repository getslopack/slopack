package application

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

// composeProject writes a compose file into dir and returns the adapters of
// a project whose docker compose config prints cfg.
func composeProject(t *testing.T, dir, cfg string) *registry.Registry {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := compose.New(compose.Options{ProjectDir: dir, Runner: composeConfig(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	return register(t, c)
}

func TestInspect(t *testing.T) {
	e := newEnv(t)
	reg := composeProject(t, e.project, `{"name":"app","services":{"db":{"image":"postgres:17"},"web":{"image":"nginx"}}}`)
	rep := Inspect(context.Background(), InspectInput{
		ProjectDir: e.project, ProjectName: "app", Adapters: reg,
		Declared: []domain.Resource{{ID: "external:mail", Kind: domain.KindExternal, AdapterID: "external.none"}},
	})
	status(t, rep, reporting.StatusPartial)
	want := []reporting.ResourceResult{
		{ID: "external:mail", Status: reporting.ItemSkipped, Kind: domain.KindExternal, Adapter: "external.none"},
		{ID: "runtime:main", Status: reporting.ItemPlanned, Kind: domain.KindRuntime, Adapter: compose.ID, Summary: "Compose, compose.yaml; 2 services: db, web"},
	}
	if len(rep.Resources) != len(want) {
		t.Fatalf("resources %+v", rep.Resources)
	}
	for _, w := range want {
		if !slices.Contains(rep.Resources, w) {
			t.Errorf("resources %+v, want %+v", rep.Resources, w)
		}
	}
	if len(rep.ManualActions) != 2 || rep.ManualActions[1].Resource != "external:mail" || rep.ManualActions[0].Code != compose.CodeUndeclaredDatabase ||
		!strings.Contains(rep.ManualActions[0].ConfigFragment, "service: db") {
		t.Errorf("manual actions %+v", rep.ManualActions)
	}
	if rep.Project != "app" || rep.PlanID != "" || rep.Command != "inspect" {
		t.Errorf("project %q, plan %q, command %q", rep.Project, rep.PlanID, rep.Command)
	}
	if _, err := os.Lstat(filepath.Join(e.project, StateDir)); err == nil {
		t.Error("inspect created the state directory")
	}
}

func TestInspectBlocked(t *testing.T) {
	e := newEnv(t)
	reg := composeProject(t, e.project, `{"name":"app","services":{"web":{}}}`)
	rep := Inspect(context.Background(), InspectInput{
		ProjectDir: e.project, Adapters: reg,
		Declared: []domain.Resource{{ID: "database:main", Kind: domain.KindDatabase, AdapterID: "db.none", Required: true}},
	})
	rep.Finalize()
	if rep.Status != reporting.StatusBlocked || len(rep.Blockers) != 1 {
		t.Fatalf("status %s, blockers %+v", rep.Status, rep.Blockers)
	}
	if !slices.Contains(rep.Resources, reporting.ResourceResult{ID: "database:main", Status: reporting.ItemBlocked, Kind: domain.KindDatabase, Adapter: "db.none"}) {
		t.Errorf("resources %+v", rep.Resources)
	}
}

// leaveJournal writes the journal of an operation that stopped after one step.
func leaveJournal(t *testing.T, dir, command string) {
	t.Helper()
	state := filepath.Join(dir, StateDir)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"operation":{"id":"op-1","command":"` + command + `","started_at":"2026-12-15T10:00:00Z"}}` + "\n" +
		`{"entry":{"time":"2026-12-15T10:00:01Z","phase":"preflight","event":"completed"}}` + "\n"
	if err := os.WriteFile(filepath.Join(state, journal.FileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestUnfinishedOperation checks that inspect shows an operation that did
// not finish with how to clean up, and that a snapshot refuses with the same.
func TestUnfinishedOperation(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	leaveJournal(t, e.project, "snapshot")
	rep := Inspect(context.Background(), InspectInput{ProjectDir: e.project, Adapters: register(t, source()...)})
	status(t, rep, reporting.StatusBlocked, journal.CodeUnfinished)
	if msg := rep.Blockers[0].Message; !strings.Contains(msg, "op-1 (snapshot)") || !strings.Contains(msg, "steps recorded: 1") ||
		!strings.Contains(msg, "still runs") || !strings.Contains(msg, ".slopack/operation.jsonl") {
		t.Errorf("message %q", msg)
	}

	rep = Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, source()...), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusBlocked, journal.CodeUnfinished)
	if msg := rep.Blockers[0].Message; strings.Contains(msg, "still runs") || !strings.Contains(msg, "it stopped") {
		t.Errorf("message %q", msg)
	}

	leaveJournal(t, e.project, "restore")
	rep = Inspect(context.Background(), InspectInput{ProjectDir: e.project, Adapters: register(t, source()...)})
	status(t, rep, reporting.StatusBlocked, journal.CodeUnfinished)
	if msg := rep.Blockers[0].Message; !strings.Contains(msg, "docker compose down --volumes") || strings.Contains(msg, "operation.jsonl") {
		t.Errorf("message %q", msg)
	}
}
