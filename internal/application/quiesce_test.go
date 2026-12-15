package application

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/fake"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/reporting"
)

// failingCapture fails its capture after checking that the runtime is stopped.
type failingCapture struct {
	*fake.Database
	runtime *fake.Runtime
	stopped bool
}

func (d *failingCapture) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	d.stopped = d.runtime.Stopped()
	return contracts.CaptureResult{}, errors.New("dump failed")
}

// stuck cannot start its services again.
type stuck struct{ *fake.Runtime }

func (s stuck) Resume(context.Context, contracts.ResumeToken) error {
	return errors.New("no such container")
}

func (e *env) quiesced(adapters ...contracts.Adapter) *reporting.Report {
	e.t.Helper()
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(e.t, adapters...), Version: "0.0.0-test", Quiesce: true,
	})
}

func (e *env) manifest() *manifest.Manifest {
	e.t.Helper()
	f, err := os.Open(e.output)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	x, err := archive.Extract(f, []age.Identity{e.identity}, e.t.TempDir(), archive.DefaultLimits())
	if err != nil {
		e.t.Fatal(err)
	}
	return x.Manifest
}

func TestQuiescedSnapshot(t *testing.T) {
	e := newEnv(t)
	rt := fake.NewRuntime([]byte(`{"services":["db"]}`), "database:main")
	rep := e.quiesced(fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}), rt)
	status(t, rep, reporting.StatusPassed)
	if rt.Stopped() {
		t.Error("the runtime was left stopped")
	}
	c := e.manifest().Consistency
	if c == nil || c.Mode != manifest.ConsistencyQuiesced || !c.Resumed || c.StartedAt == "" || c.EndedAt < c.StartedAt ||
		len(c.Runtimes) != 1 || c.Runtimes[0].Resource != "runtime:app" || !slices.Equal(c.Runtimes[0].Stopped, []string{"app"}) {
		t.Fatalf("consistency = %+v", c)
	}
	if _, err := os.Stat(filepath.Join(e.project, StateDir, journal.FileName)); err == nil {
		t.Error("the journal was left behind")
	}

	live := newEnv(t)
	status(t, live.snapshot(false), reporting.StatusPassed)
	if c := live.manifest().Consistency; c == nil || c.Mode != manifest.ConsistencyLive || len(c.Runtimes) != 0 {
		t.Errorf("live consistency = %+v", c)
	}
}

func TestQuiescedSnapshotResumesAfterAFailure(t *testing.T) {
	e := newEnv(t)
	rt := fake.NewRuntime(nil, "database:main")
	db := &failingCapture{Database: fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}), runtime: rt}
	rep := e.quiesced(db, rt)
	rep.Finalize()
	if rep.Status != reporting.StatusFailed || !db.stopped || rt.Stopped() {
		t.Fatalf("status %s, stopped during capture %t, after %t", rep.Status, db.stopped, rt.Stopped())
	}
	if _, err := os.Stat(e.output); err == nil {
		t.Error("a failed snapshot published an archive")
	}
}

func TestQuiescedSnapshotThatCannotResume(t *testing.T) {
	e := newEnv(t)
	rep := e.quiesced(fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}),
		stuck{fake.NewRuntime(nil, "database:main")})
	rep.Finalize()
	if rep.Status != reporting.StatusPartial || len(rep.Warnings) != 1 || rep.Warnings[0].Code != CodeResumeFailed ||
		len(rep.ManualActions) != 1 || !strings.Contains(rep.ManualActions[0].Message, "app") {
		t.Fatalf("report = %+v", rep)
	}
	if c := e.manifest().Consistency; c == nil || c.Resumed {
		t.Errorf("consistency = %+v", c)
	}
}

func TestQuiesceUnavailable(t *testing.T) {
	e := newEnv(t)
	rep := e.quiesced(fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}))
	status(t, rep, reporting.StatusBlocked, CodeQuiesceUnavailable)
}

func TestUnfinishedQuiescedSnapshot(t *testing.T) {
	e := newEnv(t)
	state := filepath.Join(e.project, StateDir)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"operation":{"id":"op-1","command":"snapshot","started_at":"2026-12-15T10:00:00Z"}}` + "\n" +
		`{"entry":{"time":"2026-12-15T10:00:01Z","phase":"quiesce","resource":"runtime:app","event":"completed","data":{"token":"e30="}}}` + "\n"
	if err := os.WriteFile(filepath.Join(state, journal.FileName), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := Inspect(context.Background(), InspectInput{ProjectDir: e.project, Adapters: register(t, source()...)})
	status(t, rep, reporting.StatusBlocked, journal.CodeUnfinished)
	if msg := rep.Blockers[0].Message; !strings.Contains(msg, "may not have started them again") {
		t.Errorf("message %q", msg)
	}
}
