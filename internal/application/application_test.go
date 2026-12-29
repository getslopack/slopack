package application

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/fake"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

type env struct {
	t        *testing.T
	project  string
	output   string
	identity *age.HybridIdentity
}

func newEnv(t *testing.T) *env {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return &env{t: t, project: filepath.Join(dir, "project"), output: filepath.Join(dir, "app.slopack"), identity: id}
}

func register(t *testing.T, adapters ...contracts.Adapter) *registry.Registry {
	t.Helper()
	reg := registry.New()
	for _, a := range adapters {
		if err := reg.Register(a); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func source() []contracts.Adapter {
	return []contracts.Adapter{
		fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}),
		fake.NewRuntime([]byte(`{"services":["db"]}`), "database:main"),
	}
}

func (e *env) snapshot(dryRun bool, declared ...domain.Resource) *reporting.Report {
	e.t.Helper()
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(e.t, source()...), Declared: declared, DryRun: dryRun, Version: "0.0.0-test",
	})
}

// target is what a restore runs against: fresh adapters, as on a new machine.
type target struct {
	db      *fake.Database
	runtime *counting
}

type counting struct {
	*fake.Runtime
	cleanups    int
	keepRunning bool
	startErr    error
}

func (c *counting) Cleanup(ctx context.Context, in contracts.CleanupInput) error {
	c.cleanups++
	c.keepRunning = in.KeepRunning
	return c.Runtime.Cleanup(ctx, in)
}

func (c *counting) StartServices(ctx context.Context, services ...string) error {
	if c.startErr != nil {
		return c.startErr
	}
	return c.Runtime.StartServices(ctx, services...)
}

func newTarget() *target {
	return &target{db: fake.NewDatabase("db.fake", nil), runtime: &counting{Runtime: fake.NewRuntime(nil, "database:main")}}
}

func (e *env) restore(tg *target, dir string, mutate func(*RestoreInput)) *reporting.Report {
	e.t.Helper()
	in := RestoreInput{
		Archive: e.output, Identities: []age.Identity{e.identity}, Target: dir,
		Adapters: func(*manifest.Manifest, string) (*registry.Registry, error) {
			return registry.New(), nil
		},
		StagingParent: e.t.TempDir(), Limits: archive.DefaultLimits(),
	}
	in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
		reg := registry.New()
		for _, a := range []contracts.Adapter{tg.db, tg.runtime} {
			if err := reg.Register(a); err != nil {
				return nil, err
			}
		}
		return reg, nil
	}
	if mutate != nil {
		mutate(&in)
	}
	return Restore(context.Background(), in)
}

func status(t *testing.T, rep *reporting.Report, want reporting.Status, codes ...domain.Code) {
	t.Helper()
	rep.Finalize()
	var got []domain.Code
	for _, list := range [][]reporting.Issue{rep.Errors, rep.Blockers} {
		for _, is := range list {
			got = append(got, is.Code)
		}
	}
	if rep.Status != want || !slices.Equal(got, codes) {
		t.Fatalf("status %s, issues %+v %+v; want %s with %v", rep.Status, rep.Errors, rep.Blockers, want, codes)
	}
}

func TestSnapshotVerifyRestore(t *testing.T) {
	e := newEnv(t)
	rep := e.snapshot(false)
	status(t, rep, reporting.StatusPassed)
	if rep.SnapshotID == "" || rep.PlanID == "" || len(rep.Resources) != 2 {
		t.Fatalf("report = %+v", rep)
	}

	v := Verify(context.Background(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelIntegrity,
		StagingParent: t.TempDir(), Limits: archive.DefaultLimits()})
	status(t, v, reporting.StatusPassed)
	if v.SnapshotID != rep.SnapshotID || v.AchievedLevel != reporting.LevelIntegrity {
		t.Errorf("verify = %+v", v)
	}

	f, err := os.Open(e.output)
	if err != nil {
		t.Fatal(err)
	}
	x, err := archive.Extract(f, []age.Identity{e.identity}, t.TempDir(), archive.DefaultLimits())
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, a := range x.Manifest.Artifacts() {
		paths = append(paths, a.Path)
	}
	want := []string{"RESTORE.md", "resources/database-main/dump.bin", "resources/runtime-app/runtime.json"}
	if !slices.Equal(paths, want) || x.Manifest.Project.Name != "app" {
		t.Errorf("artifacts = %q, want %q", paths, want)
	}
	doc, _ := os.ReadFile(filepath.Join(x.Dir, "RESTORE.md"))
	if !strings.Contains(string(doc), "`database:main` (db.fake)") || !strings.Contains(string(doc), rep.SnapshotID) {
		t.Errorf("RESTORE.md:\n%s", doc)
	}

	tg := newTarget()
	dir := filepath.Join(t.TempDir(), "restored")
	r := e.restore(tg, dir, func(in *RestoreInput) { in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true } })
	status(t, r, reporting.StatusPassed)
	if data, _ := tg.db.Data("database:main"); string(data) != "rows" {
		t.Errorf("restored %q", data)
	}
	if tg.runtime.cleanups != 1 || r.Cleanup != reporting.ItemPassed {
		t.Errorf("cleanups = %d, report cleanup %s", tg.runtime.cleanups, r.Cleanup)
	}
	if op, _, err := journal.Read(filepath.Join(dir, StateDir)); op != nil || err != nil {
		t.Errorf("journal left: %v, %v", op, err)
	}
}

func TestSnapshotDryRunWritesNothing(t *testing.T) {
	e := newEnv(t)
	rep := e.snapshot(true)
	status(t, rep, reporting.StatusPassed)
	if rep.PlanID == "" {
		t.Error("no plan_id")
	}
	for _, p := range []string{e.output, filepath.Join(e.project, StateDir)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after a dry run", p)
		}
	}
}

func TestSnapshotBlockedByMissingAdapter(t *testing.T) {
	e := newEnv(t)
	rep := e.snapshot(false, domain.Resource{ID: "database:other", Kind: domain.KindDatabase, AdapterID: "db.missing", Required: true})
	status(t, rep, reporting.StatusBlocked, registry.CodeAdapterNotFound)
	if _, err := os.Lstat(e.output); !errors.Is(err, os.ErrNotExist) {
		t.Error("an archive was written")
	}
}

func TestSnapshotFailureLeavesNoArchive(t *testing.T) {
	e := newEnv(t)
	// Declared, but the fake has no such database to capture.
	rep := e.snapshot(false, domain.Resource{ID: "database:ghost", Kind: domain.KindDatabase, AdapterID: "db.fake", Required: true})
	status(t, rep, reporting.StatusFailed, fake.CodeNotFound)
	entries, _ := os.ReadDir(filepath.Dir(e.output))
	for _, en := range entries {
		if en.Name() != "project" {
			t.Errorf("left %s next to the archive", en.Name())
		}
	}
	if op, _, _ := journal.Read(filepath.Join(e.project, StateDir)); op != nil {
		t.Error("the journal of a handled failure was kept")
	}
}

func TestSnapshotRefusesUnfinishedOperation(t *testing.T) {
	e := newEnv(t)
	state := filepath.Join(e.project, StateDir)
	j, err := journal.Begin(state, journal.Operation{ID: "x", Command: "restore", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Windows cannot remove the directory while the file is open.
	t.Cleanup(func() { _ = j.Finish() })
	status(t, e.snapshot(false), reporting.StatusBlocked, journal.CodeUnfinished)
}

func TestRestoreApproval(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)

	approvedDir := filepath.Join(t.TempDir(), "restored")
	dry := e.restore(newTarget(), approvedDir, func(in *RestoreInput) { in.DryRun = true })
	status(t, dry, reporting.StatusPassed)

	cases := map[string]struct {
		mutate func(*RestoreInput)
		want   reporting.Status
		codes  []domain.Code
	}{
		"no terminal":  {func(*RestoreInput) {}, reporting.StatusBlocked, []domain.Code{planner.CodeApprovalRequired}},
		"stale":        {func(in *RestoreInput) { in.Approve = strings.Repeat("0", 64) }, reporting.StatusBlocked, []domain.Code{planner.CodeStale}},
		"declined":     {func(in *RestoreInput) { in.Interactive, in.Confirm = true, func(planner.Plan) bool { return false } }, reporting.StatusBlocked, []domain.Code{planner.CodeApprovalRequired}},
		"approved":     {func(in *RestoreInput) { in.Approve = dry.PlanID }, reporting.StatusPassed, nil},
		"other target": {func(in *RestoreInput) { in.Approve = dry.PlanID }, reporting.StatusBlocked, []domain.Code{planner.CodeStale}},
		"--json alone": {func(in *RestoreInput) { in.Interactive = false }, reporting.StatusBlocked, []domain.Code{planner.CodeApprovalRequired}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "restored")
			if name == "approved" {
				dir = approvedDir
			}
			status(t, e.restore(newTarget(), dir, c.mutate), c.want, c.codes...)
			_, err := os.Lstat(dir)
			if created := err == nil; created != (c.want == reporting.StatusPassed) {
				t.Errorf("target created = %v", created)
			}
		})
	}
}

func TestRestoreRefusesUsedTarget(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	approve := func(in *RestoreInput) { in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true } }

	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	status(t, e.restore(newTarget(), full, approve), reporting.StatusBlocked, CodeTargetNotEmpty)

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	status(t, e.restore(newTarget(), link, approve), reporting.StatusBlocked, CodeTargetNotEmpty)

	// An empty directory is a valid target.
	status(t, e.restore(newTarget(), t.TempDir(), approve), reporting.StatusPassed)
}

type failingDB struct {
	*fake.Database
	code domain.Code
}

func (f failingDB) Restore(context.Context, contracts.RestoreInput, contracts.ArtifactReader) (contracts.RestoreResult, error) {
	return contracts.RestoreResult{}, &domain.Error{Code: f.code, Resource: "database:main", Message: "boom"}
}

func TestRestoreFailureStillCleansUp(t *testing.T) {
	for _, tc := range []struct {
		code     domain.Code
		want     reporting.Status
		resource reporting.ItemStatus
	}{
		{fake.CodeNotFound, reporting.StatusFailed, reporting.ItemFailed},
		{CodeTargetNotEmpty, reporting.StatusBlocked, reporting.ItemBlocked},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			e := newEnv(t)
			status(t, e.snapshot(false), reporting.StatusPassed)
			tg := newTarget()
			dir := filepath.Join(t.TempDir(), "restored")
			rep := e.restore(tg, dir, func(in *RestoreInput) {
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
				in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
					return register(t, failingDB{tg.db, tc.code}, tg.runtime), nil
				}
			})
			status(t, rep, tc.want, tc.code)
			if tg.runtime.cleanups != 1 || rep.Cleanup != reporting.ItemPassed || len(rep.ManualActions) != 1 {
				t.Errorf("cleanups %d, cleanup %s, manual actions %v", tg.runtime.cleanups, rep.Cleanup, rep.ManualActions)
			}
			i := slices.IndexFunc(rep.Resources, func(r reporting.ResourceResult) bool { return r.ID == "database:main" })
			if i < 0 || rep.Resources[i].Status != tc.resource {
				t.Errorf("resources = %+v", rep.Resources)
			}
		})
	}
}

type importProbe struct {
	*fake.Database
	storage bool
	started chan struct{}
	fail    bool
}

func (p importProbe) Descriptor() contracts.AdapterDescriptor {
	d := p.Database.Descriptor()
	if p.storage {
		d.Kind = domain.KindStorage
		d.Capabilities, _ = domain.NewCapabilities([]domain.Phase{
			domain.PhaseDiscover, domain.PhasePlan, domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck,
		}, []domain.Feature{contracts.FeatureConcurrentImport})
	}
	return d
}

func (p importProbe) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	res, err := p.Database.Discover(ctx, in)
	if p.storage {
		for i := range res.Resources {
			res.Resources[i].Kind = domain.KindStorage
			res.Resources[i].DependsOn = []domain.ResourceID{"runtime:app"}
		}
	}
	return res, err
}

func (p importProbe) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if p.storage {
		close(p.started)
	} else {
		if in.OnImportReady == nil {
			return contracts.RestoreResult{}, errors.New("missing import callback")
		}
		in.OnImportReady()
		select {
		case <-p.started:
		case <-time.After(5 * time.Second):
			return contracts.RestoreResult{}, errors.New("storage did not start during database import")
		}
	}
	if p.fail {
		return contracts.RestoreResult{}, &domain.Error{Code: fake.CodeNotFound, Resource: in.Resource.ID, Message: "import failed"}
	}
	return p.Database.Restore(ctx, in, artifacts)
}

func TestOverlappingImports(t *testing.T) {
	e := newEnv(t)
	db := importProbe{Database: fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")})}
	vol := importProbe{Database: fake.NewDatabase("storage.fake", map[domain.ResourceID][]byte{"storage:uploads": []byte("files")}), storage: true}
	status(t, Snapshot(t.Context(), SnapshotInput{
		ProjectDir: t.TempDir(), ProjectName: "app", Output: e.output, Version: "0.0.0-test",
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, fake.NewRuntime([]byte("{}")), db, vol),
	}), reporting.StatusPassed)
	for _, failure := range []string{"none", "database", "storage", "both"} {
		t.Run(failure, func(t *testing.T) {
			tg := newTarget()
			db.started = make(chan struct{})
			vol.started = db.started
			db.fail = failure == "database" || failure == "both"
			vol.fail = failure == "storage" || failure == "both"
			rep := e.restore(tg, t.TempDir(), func(in *RestoreInput) {
				in.Interactive, in.Start, in.Confirm = true, true, func(planner.Plan) bool { return true }
				in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
					return register(t, tg.runtime, db, vol), nil
				}
			})
			switch failure {
			case "none":
				status(t, rep, reporting.StatusPassed)
			case "both":
				status(t, rep, reporting.StatusFailed, fake.CodeNotFound, fake.CodeNotFound)
			default:
				status(t, rep, reporting.StatusFailed, fake.CodeNotFound)
			}
			if tg.runtime.cleanups != 1 || tg.runtime.keepRunning != (failure == "none") || len(rep.Resources) != 2 ||
				rep.Resources[0].ID != "database:main" || rep.Resources[1].ID != "storage:uploads" ||
				(rep.Resources[0].Status == reporting.ItemFailed) != db.fail || (rep.Resources[1].Status == reporting.ItemFailed) != vol.fail {
				t.Fatalf("cleanups=%d keepRunning=%t imports=%+v", tg.runtime.cleanups, tg.runtime.keepRunning, rep.Resources)
			}
		})
	}
}

func TestRestoreStart(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	approve := func(in *RestoreInput) { in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true } }
	start := func(in *RestoreInput) { approve(in); in.Start = true }
	startCheck := func(rep *reporting.Report) reporting.ItemStatus {
		for _, c := range rep.Checks {
			if strings.HasPrefix(c.ID, "start ") {
				return c.Status
			}
		}
		return ""
	}

	t.Run("plan", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "r")
		dry := e.restore(newTarget(), dir, func(in *RestoreInput) { in.DryRun = true })
		dryStart := e.restore(newTarget(), dir, func(in *RestoreInput) { in.DryRun, in.Start = true, true })
		if dry.PlanID == dryStart.PlanID {
			t.Fatal("starting the application does not change the plan")
		}
		rep := e.restore(newTarget(), dir, func(in *RestoreInput) { in.Start, in.Approve = true, dry.PlanID })
		status(t, rep, reporting.StatusBlocked, planner.CodeStale)
	})

	t.Run("started", func(t *testing.T) {
		tg := newTarget()
		rep := e.restore(tg, filepath.Join(t.TempDir(), "r"), start)
		status(t, rep, reporting.StatusPassed)
		if startCheck(rep) != reporting.ItemPassed || !tg.runtime.keepRunning || tg.runtime.Stopped() {
			t.Errorf("checks %+v, keep running %v, stopped %v", rep.Checks, tg.runtime.keepRunning, tg.runtime.Stopped())
		}
	})

	t.Run("start fails", func(t *testing.T) {
		tg := newTarget()
		tg.runtime.startErr = &domain.Error{Code: fake.CodeNotFound, Message: "boom"}
		rep := e.restore(tg, filepath.Join(t.TempDir(), "r"), start)
		status(t, rep, reporting.StatusFailed, fake.CodeNotFound)
		if startCheck(rep) != reporting.ItemFailed || tg.runtime.cleanups != 1 || tg.runtime.keepRunning {
			t.Errorf("checks %+v, cleanups %d, keep running %v", rep.Checks, tg.runtime.cleanups, tg.runtime.keepRunning)
		}
	})

	t.Run("import fails", func(t *testing.T) {
		tg := newTarget()
		rep := e.restore(tg, filepath.Join(t.TempDir(), "r"), func(in *RestoreInput) {
			start(in)
			in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
				return register(t, failingDB{tg.db, fake.CodeNotFound}, tg.runtime), nil
			}
		})
		status(t, rep, reporting.StatusFailed, fake.CodeNotFound)
		if startCheck(rep) != reporting.ItemNotVerified || tg.runtime.keepRunning {
			t.Errorf("checks %+v, keep running %v", rep.Checks, tg.runtime.keepRunning)
		}
	})
}

func TestVerifyBoot(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	verify := func(tg *target, staging string, mutate func(*VerifyInput)) *reporting.Report {
		in := VerifyInput{
			Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelBoot,
			StagingParent: staging, Limits: archive.DefaultLimits(),
			Adapters: func(*manifest.Manifest, string) (*registry.Registry, error) {
				return register(t, tg.db, tg.runtime), nil
			},
			Interactive: true, Confirm: func(planner.Plan) bool { return true },
		}
		if mutate != nil {
			mutate(&in)
		}
		return Verify(context.Background(), in)
	}
	check := func(rep *reporting.Report, id string) reporting.ItemStatus {
		for _, c := range rep.Checks {
			if c.ID == id {
				return c.Status
			}
		}
		return ""
	}
	// removed fails if the sandbox directory is left behind.
	removed := func(t *testing.T, staging string) {
		t.Helper()
		if entries, err := os.ReadDir(staging); err != nil || len(entries) > 0 {
			t.Errorf("staging holds %v, %v", entries, err)
		}
	}

	t.Run("booted", func(t *testing.T) {
		tg, staging := newTarget(), t.TempDir()
		rep := verify(tg, staging, nil)
		status(t, rep, reporting.StatusPassed)
		if rep.AchievedLevel != reporting.LevelBoot || check(rep, "integrity") != reporting.ItemPassed ||
			check(rep, "start runtime:app") != reporting.ItemPassed {
			t.Errorf("level %s, checks %+v", rep.AchievedLevel, rep.Checks)
		}
		if tg.runtime.cleanups != 1 || tg.runtime.keepRunning || rep.Cleanup != reporting.ItemPassed {
			t.Errorf("cleanups %d, keep running %v, cleanup %s", tg.runtime.cleanups, tg.runtime.keepRunning, rep.Cleanup)
		}
		removed(t, staging)
	})

	t.Run("start fails", func(t *testing.T) {
		tg, staging := newTarget(), t.TempDir()
		tg.runtime.startErr = &domain.Error{Code: fake.CodeNotFound, Message: "boom"}
		rep := verify(tg, staging, nil)
		status(t, rep, reporting.StatusFailed, fake.CodeNotFound)
		if rep.AchievedLevel != reporting.LevelIntegrity || check(rep, "start runtime:app") != reporting.ItemFailed {
			t.Errorf("level %s, checks %+v", rep.AchievedLevel, rep.Checks)
		}
		if tg.runtime.cleanups != 1 || len(rep.ManualActions) != 0 {
			t.Errorf("cleanups %d, manual actions %v", tg.runtime.cleanups, rep.ManualActions)
		}
		removed(t, staging)
	})

	t.Run("dry run", func(t *testing.T) {
		tg, staging := newTarget(), t.TempDir()
		rep := verify(tg, staging, func(in *VerifyInput) { in.DryRun = true })
		// Planning does not boot the archive.
		status(t, rep, reporting.StatusPartial)
		if rep.AchievedLevel != reporting.LevelIntegrity || rep.PlanID == "" || tg.runtime.cleanups != 0 {
			t.Errorf("level %s, plan %q, cleanups %d", rep.AchievedLevel, rep.PlanID, tg.runtime.cleanups)
		}
		removed(t, staging)
	})

	t.Run("not approved", func(t *testing.T) {
		tg, staging := newTarget(), t.TempDir()
		rep := verify(tg, staging, func(in *VerifyInput) { in.Interactive = false })
		status(t, rep, reporting.StatusBlocked, planner.CodeApprovalRequired)
		if rep.AchievedLevel != reporting.LevelIntegrity || tg.runtime.cleanups != 0 {
			t.Errorf("level %s, cleanups %d", rep.AchievedLevel, tg.runtime.cleanups)
		}
	})

	t.Run("network allowed", func(t *testing.T) {
		rep := verify(newTarget(), t.TempDir(), func(in *VerifyInput) { in.AllowNetwork = true })
		status(t, rep, reporting.StatusPassed)
		if rep.AchievedLevel != reporting.LevelBoot || len(rep.Warnings) != 1 || rep.Warnings[0].Code != CodeNetworkAllowed {
			t.Errorf("level %s, warnings %+v", rep.AchievedLevel, rep.Warnings)
		}
	})
}

func TestVerifyApplication(t *testing.T) {
	web := domain.Check{Type: domain.CheckHTTP, Service: "web", Port: 80, Path: "/health", ExpectedStatus: 200}
	ok := domain.Check{Type: domain.CheckExec, Service: "web", Command: []string{"true"}}
	rows := domain.Check{Type: domain.CheckSQL, Resource: "database:main", Query: "select name from items", Expected: "rows"}
	snap := func(t *testing.T, checks ...domain.Check) *env {
		e := newEnv(t)
		if err := os.MkdirAll(e.project, 0o755); err != nil {
			t.Fatal(err)
		}
		rep := Snapshot(context.Background(), SnapshotInput{
			ProjectDir: e.project, ProjectName: "app", Output: e.output, Recipients: []age.Recipient{e.identity.Recipient()},
			Adapters: register(t, source()...), Version: "0.0.0-test", Checks: checks,
		})
		status(t, rep, reporting.StatusPassed)
		return e
	}
	verify := func(t *testing.T, e *env, level reporting.Level, mutate func(*VerifyInput)) (*reporting.Report, *target) {
		tg := newTarget()
		in := VerifyInput{
			Archive: e.output, Identities: []age.Identity{e.identity}, Level: level,
			StagingParent: t.TempDir(), Limits: archive.DefaultLimits(),
			Adapters: func(*manifest.Manifest, string) (*registry.Registry, error) {
				return register(t, tg.db, tg.runtime), nil
			},
			Interactive: true, Confirm: func(planner.Plan) bool { return true },
		}
		if mutate != nil {
			mutate(&in)
		}
		return Verify(context.Background(), in), tg
	}
	statuses := func(rep *reporting.Report) map[string]reporting.ItemStatus {
		out := map[string]reporting.ItemStatus{}
		for _, c := range rep.Checks {
			out[c.ID] = c.Status
		}
		return out
	}

	t.Run("passed", func(t *testing.T) {
		rep, tg := verify(t, snap(t, web, ok, rows), reporting.LevelApplication, nil)
		status(t, rep, reporting.StatusPassed)
		got := statuses(rep)
		for _, c := range []domain.Check{web, ok, rows} {
			if got[c.String()] != reporting.ItemPassed {
				t.Errorf("%s: %s", c, got[c.String()])
			}
		}
		if rep.AchievedLevel != reporting.LevelApplication || tg.runtime.cleanups != 1 {
			t.Errorf("level %s, cleanups %d", rep.AchievedLevel, tg.runtime.cleanups)
		}
	})

	t.Run("failed", func(t *testing.T) {
		bad := domain.Check{Type: domain.CheckExec, Service: "web", Command: []string{"false"}}
		wrong := rows
		wrong.Expected = "nothing"
		rep, tg := verify(t, snap(t, web, bad, wrong), reporting.LevelApplication, nil)
		status(t, rep, reporting.StatusFailed, CodeCheckFailed, CodeCheckFailed)
		got := statuses(rep)
		if got[web.String()] != reporting.ItemPassed || got[bad.String()] != reporting.ItemFailed || got[wrong.String()] != reporting.ItemFailed {
			t.Errorf("checks %+v", rep.Checks)
		}
		if rep.AchievedLevel != reporting.LevelBoot || tg.runtime.cleanups != 1 {
			t.Errorf("level %s, cleanups %d", rep.AchievedLevel, tg.runtime.cleanups)
		}
	})

	t.Run("boot runs no application checks", func(t *testing.T) {
		rep, _ := verify(t, snap(t, web), reporting.LevelBoot, nil)
		status(t, rep, reporting.StatusPassed)
		if _, ran := statuses(rep)[web.String()]; ran || rep.AchievedLevel != reporting.LevelBoot {
			t.Errorf("level %s, checks %+v", rep.AchievedLevel, rep.Checks)
		}
	})

	t.Run("no checks", func(t *testing.T) {
		rep, tg := verify(t, snap(t), reporting.LevelApplication, nil)
		status(t, rep, reporting.StatusBlocked, CodeNoChecks)
		if rep.AchievedLevel != reporting.LevelIntegrity || tg.runtime.cleanups != 0 {
			t.Errorf("level %s, cleanups %d", rep.AchievedLevel, tg.runtime.cleanups)
		}
	})

	t.Run("plan", func(t *testing.T) {
		e := snap(t, web, ok)
		dry := func(level reporting.Level) *reporting.Report {
			rep, _ := verify(t, e, level, func(in *VerifyInput) { in.DryRun = true })
			return rep
		}
		app, boot := dry(reporting.LevelApplication), dry(reporting.LevelBoot)
		if app.PlanID == boot.PlanID {
			t.Error("the application checks do not change the plan")
		}
		if got := statuses(app); got[web.String()] != reporting.ItemPlanned || got[ok.String()] != reporting.ItemPlanned {
			t.Errorf("planned checks %+v", app.Checks)
		}
		rep, _ := verify(t, e, reporting.LevelApplication, func(in *VerifyInput) { in.Interactive, in.Approve = false, boot.PlanID })
		status(t, rep, reporting.StatusBlocked, planner.CodeStale)
	})

	t.Run("dropped", func(t *testing.T) {
		other := domain.Check{Type: domain.CheckSQL, Resource: "database:other", Query: "select 1"}
		e := newEnv(t)
		if err := os.MkdirAll(e.project, 0o755); err != nil {
			t.Fatal(err)
		}
		rep := Snapshot(context.Background(), SnapshotInput{
			ProjectDir: e.project, ProjectName: "app", Output: e.output, Recipients: []age.Recipient{e.identity.Recipient()},
			Adapters: register(t, source()...), Version: "0.0.0-test", Checks: []domain.Check{web, other},
		})
		if len(rep.Warnings) != 1 || rep.Warnings[0].Code != CodeCheckDropped {
			t.Fatalf("warnings %+v", rep.Warnings)
		}
		v, _ := verify(t, e, reporting.LevelApplication, nil)
		if _, kept := statuses(v)[other.String()]; kept || v.AchievedLevel != reporting.LevelApplication {
			t.Errorf("level %s, checks %+v", v.AchievedLevel, v.Checks)
		}
	})
}

// checkedDB reports issues at the preflight of a restore.
type checkedDB struct {
	*fake.Database
	issues []error
}

func (c checkedDB) Descriptor() contracts.AdapterDescriptor {
	d := c.Database.Descriptor()
	var phases []domain.Phase
	for _, p := range domain.Phases() {
		if d.Capabilities.SupportsPhase(p) || p == domain.PhasePreflight {
			phases = append(phases, p)
		}
	}
	caps, err := domain.NewCapabilities(phases, nil)
	if err != nil {
		panic(err)
	}
	d.Capabilities = caps
	return d
}

func (c checkedDB) CheckRestore(ctx context.Context, in contracts.RestoreInput) ([]error, error) {
	return c.issues, ctx.Err()
}

func TestRestorePreflight(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	missing := &domain.Error{Code: "compose.image_missing", Resource: "database:main", Message: "no image"}
	differs := &domain.Error{Code: "compose.image_differs", Resource: "database:main", Message: "another image"}
	for name, tc := range map[string]struct {
		issues   []error
		dryRun   bool
		want     reporting.Status
		codes    []domain.Code
		warnings int
	}{
		"blocker, dry run": {[]error{missing}, true, reporting.StatusBlocked, []domain.Code{"compose.image_missing"}, 0},
		"blocker":          {[]error{differs, missing}, false, reporting.StatusBlocked, []domain.Code{"compose.image_missing"}, 1},
		"warning":          {[]error{differs}, false, reporting.StatusPassed, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			tg := newTarget()
			dir := filepath.Join(t.TempDir(), "restored")
			rep := e.restore(tg, dir, func(in *RestoreInput) {
				in.DryRun = tc.dryRun
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
				in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
					return register(t, checkedDB{tg.db, tc.issues}, tg.runtime), nil
				}
			})
			status(t, rep, tc.want, tc.codes...)
			if len(rep.Warnings) != tc.warnings {
				t.Errorf("warnings = %+v", rep.Warnings)
			}
			if _, err := os.Lstat(dir); (err == nil) != (tc.want == reporting.StatusPassed) {
				t.Errorf("target created = %v", err == nil)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	verify := func(path string, id age.Identity, level reporting.Level) *reporting.Report {
		return Verify(context.Background(), VerifyInput{Archive: path, Identities: []age.Identity{id}, Level: level,
			StagingParent: t.TempDir(), Limits: archive.DefaultLimits()})
	}
	status(t, verify(e.output, other, reporting.LevelIntegrity), reporting.StatusFailed, archive.CodeDecryptFailed)
	status(t, verify(e.output, e.identity, reporting.LevelCompleteness), reporting.StatusBlocked, CodeUnsupportedLevel)
	status(t, verify(e.output+".missing", e.identity, reporting.LevelIntegrity), reporting.StatusFailed, CodeUnreadable)
}

func TestDiscoverPutsTheDatabaseInTheRuntime(t *testing.T) {
	db := func() contracts.Adapter {
		return fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": nil})
	}
	for name, tc := range map[string]struct {
		runtime contracts.Adapter
		want    []domain.ResourceID
	}{
		"independent runtime":          {fake.NewRuntime(nil), []domain.ResourceID{"runtime:app"}},
		"runtime needing the database": {fake.NewRuntime(nil, "database:main"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := discover(context.Background(), register(t, db(), tc.runtime), t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(got, func(r domain.Resource) bool { return r.ID == "database:main" })
			if i < 0 || !slices.Equal(got[i].DependsOn, tc.want) {
				t.Errorf("resources = %+v", got)
			}
		})
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeUnreadable, CodeTargetNotEmpty, CodeUnsupportedLevel, CodeUnsupportedPayload} {
		if !strings.Contains(string(b), "\n| `"+string(c)+"` |") {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

// TestDamagedArchiveChangesNothing: a restore of an archive that fails to
// decrypt or authenticate stops before the target exists and leaves no
// staging behind, and verify reports the integrity check failed.
func TestDamagedArchiveChangesNothing(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	data, err := os.ReadFile(e.output)
	if err != nil {
		t.Fatal(err)
	}
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	flip := func(i int) []byte {
		b := slices.Clone(data)
		b[i] ^= 1
		return b
	}
	for name, tc := range map[string]struct {
		data []byte
		id   age.Identity
		// codes are the acceptable codes. Which one a damaged header gives
		// depends on the byte: it may break parsing or unwrapping.
		codes []domain.Code
	}{
		"truncated":      {data[:len(data)-100], e.identity, []domain.Code{archive.CodeCorrupt}},
		"damaged data":   {flip(len(data) - 50), e.identity, []domain.Code{archive.CodeCorrupt}},
		"damaged header": {flip(100), e.identity, []domain.Code{archive.CodeCorrupt, archive.CodeDecryptFailed}},
		"wrong key":      {data, other, []domain.Code{archive.CodeDecryptFailed}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "damaged.slopack")
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			staging := t.TempDir()
			dir := filepath.Join(t.TempDir(), "restored")
			rep := e.restore(newTarget(), dir, func(in *RestoreInput) {
				in.Archive, in.Identities, in.StagingParent = path, []age.Identity{tc.id}, staging
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
			})
			failed(t, rep, tc.codes)
			if _, err := os.Lstat(dir); err == nil {
				t.Error("the target was created")
			}
			v := Verify(context.Background(), VerifyInput{Archive: path, Identities: []age.Identity{tc.id}, Level: reporting.LevelIntegrity,
				StagingParent: staging, Limits: archive.DefaultLimits()})
			failed(t, v, tc.codes)
			if len(v.Checks) != 1 || v.Checks[0].Status != reporting.ItemFailed || v.AchievedLevel != "" {
				t.Errorf("verify = %+v", v)
			}
			if entries, _ := os.ReadDir(staging); len(entries) != 0 {
				t.Errorf("staging holds %d entries", len(entries))
			}
		})
	}
}

// failed checks that rep failed with a single error of one of codes, and
// the exit code of that error.
func failed(t *testing.T, rep *reporting.Report, codes []domain.Code) {
	t.Helper()
	exit := rep.Finalize()
	if rep.Status != reporting.StatusFailed || len(rep.Errors) != 1 || len(rep.Blockers) != 0 || !slices.Contains(codes, rep.Errors[0].Code) {
		t.Fatalf("status %s, errors %+v, blockers %+v; want one of %v", rep.Status, rep.Errors, rep.Blockers, codes)
	}
	want := map[domain.Code]int{archive.CodeCorrupt: reporting.ExitFailed, archive.CodeDecryptFailed: reporting.ExitInput}[rep.Errors[0].Code]
	if exit != want {
		t.Errorf("exit %d, want %d", exit, want)
	}
}
