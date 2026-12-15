package application

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/database/kvdir"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

func newKV(t *testing.T, dir string) *kvdir.KVDir {
	t.Helper()
	k, err := kvdir.New(kvdir.Options{Resource: "database:cache", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestAnotherDatabaseAdapter runs a database adapter with its own payload
// format, which the core knows nothing about, next to the fake one through
// snapshot, verify, and restore.
func TestAnotherDatabaseAdapter(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	for k, v := range map[string]string{"greeting": "hello", "count": "42"} {
		if err := os.WriteFile(filepath.Join(data, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(t, append(source(), newKV(t, data))...), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusPassed)

	f, err := os.Open(e.output)
	if err != nil {
		t.Fatal(err)
	}
	x, err := archive.Extract(f, []age.Identity{e.identity}, t.TempDir(), archive.DefaultLimits())
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(x.Manifest.Resources, func(r manifest.Resource) bool { return r.ID == "database:cache" })
	if i < 0 {
		t.Fatalf("resources = %+v", x.Manifest.Resources)
	}
	r := x.Manifest.Resources[i]
	var paths []string
	for _, a := range r.Artifacts {
		paths = append(paths, a.Path)
	}
	var meta kvdir.Metadata
	want := []string{"resources/database-cache/index.json", "resources/database-cache/values/count", "resources/database-cache/values/greeting"}
	if r.AdapterID != kvdir.ID || r.PayloadVersion != 2 || !slices.Equal(paths, want) || r.AdapterMetadata.Decode(&meta) != nil || meta.Keys != 2 {
		t.Errorf("resource = %+v, metadata %+v", r, meta)
	}

	restored := filepath.Join(t.TempDir(), "kv")
	tg := newTarget()
	res := e.restore(tg, filepath.Join(t.TempDir(), "restored"), func(in *RestoreInput) {
		in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
		in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
			return register(t, tg.db, tg.runtime, newKV(t, restored)), nil
		}
	})
	status(t, res, reporting.StatusPassed)
	for k, v := range map[string]string{"greeting": "hello", "count": "42"} {
		if b, err := os.ReadFile(filepath.Join(restored, k)); err != nil || string(b) != v {
			t.Errorf("%s = %q, %v", k, b, err)
		}
	}
	if data, _ := tg.db.Data("database:main"); string(data) != "rows" {
		t.Errorf("the fake database restored %q", data)
	}
}

// variant is kvdir writing a payload_version kvdir does not read, or
// discovering its database as optional.
type variant struct {
	*kvdir.KVDir
	newer, optional bool
}

func (v variant) Descriptor() contracts.AdapterDescriptor {
	d := v.KVDir.Descriptor()
	if v.newer {
		d.PayloadVersion++
	}
	return d
}

func (v variant) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	res, err := v.KVDir.Discover(ctx, in)
	for i := range res.Resources {
		res.Resources[i].Required = !v.optional
	}
	return res, err
}

// TestRestoreWithoutTheAdapter restores archives this build cannot fully
// read: integrity still verifies, a required resource blocks the restore
// before anything is written, and an optional one is left out.
func TestRestoreWithoutTheAdapter(t *testing.T) {
	for name, tc := range map[string]struct {
		newer, optional bool
		// restore registers kvdir for the restore.
		restore bool
		want    reporting.Status
		code    domain.Code
	}{
		"unknown adapter":          {false, false, false, reporting.StatusBlocked, registry.CodeAdapterNotFound},
		"newer payload":            {true, false, true, reporting.StatusBlocked, CodeUnsupportedPayload},
		"optional unknown adapter": {false, true, false, reporting.StatusPartial, registry.CodeAdapterNotFound},
		"optional newer payload":   {true, true, true, reporting.StatusPartial, CodeUnsupportedPayload},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if err := os.MkdirAll(e.project, 0o755); err != nil {
				t.Fatal(err)
			}
			kv := variant{newKV(t, t.TempDir()), tc.newer, tc.optional}
			rep := Snapshot(context.Background(), SnapshotInput{
				ProjectDir: e.project, ProjectName: "app", Output: e.output,
				Recipients: []age.Recipient{e.identity.Recipient()},
				Adapters:   register(t, append(source(), kv)...), Version: "0.0.0-test",
			})
			status(t, rep, reporting.StatusPassed)

			v := Verify(context.Background(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelIntegrity,
				StagingParent: t.TempDir(), Limits: archive.DefaultLimits()})
			status(t, v, reporting.StatusPassed)

			restored := filepath.Join(t.TempDir(), "kv")
			dir := filepath.Join(t.TempDir(), "restored")
			tg := newTarget()
			res := e.restore(tg, dir, func(in *RestoreInput) {
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
				in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
					if tc.restore {
						return register(t, tg.db, tg.runtime, newKV(t, restored)), nil
					}
					return register(t, tg.db, tg.runtime), nil
				}
			})
			if _, err := os.Lstat(restored); err == nil {
				t.Error("the database was restored")
			}
			if !tc.optional {
				status(t, res, tc.want, tc.code)
				if _, err := os.Lstat(dir); err == nil {
					t.Error("a blocked restore created the target")
				}
				return
			}
			status(t, res, tc.want)
			i := slices.IndexFunc(res.Resources, func(r reporting.ResourceResult) bool { return r.ID == "database:cache" })
			if i < 0 || res.Resources[i].Status != reporting.ItemNotVerified {
				t.Errorf("resources = %+v", res.Resources)
			}
			if len(res.Warnings) != 1 || res.Warnings[0].Code != tc.code {
				t.Errorf("warnings = %+v", res.Warnings)
			}
			if data, _ := tg.db.Data("database:main"); string(data) != "rows" {
				t.Errorf("the other database restored %q", data)
			}
		})
	}
}

// leaky is kvdir that cannot keep something.
type leaky struct{ *kvdir.KVDir }

func (l leaky) Discover(ctx context.Context, in contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	res, err := l.KVDir.Discover(ctx, in)
	res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: "kv.not_captured", Resource: "database:cache",
		Message: "the cache keeps its index in memory"})
	return res, err
}

// TestManualActionsReachTheRestore checks that what a snapshot cannot keep
// is recorded in the archive and reported again by the restore.
func TestManualActionsReachTheRestore(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(t, append(source(), leaky{newKV(t, t.TempDir())})...), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusPartial)

	f, err := os.Open(e.output)
	if err != nil {
		t.Fatal(err)
	}
	x, err := archive.Extract(f, []age.Identity{e.identity}, t.TempDir(), archive.DefaultLimits())
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := os.ReadFile(filepath.Join(x.Dir, restoreDoc))
	_ = x.Remove()
	want := manifest.ManualAction{Resource: "database:cache", Code: "kv.not_captured", Message: "the cache keeps its index in memory"}
	if !slices.Equal(x.Manifest.ManualActions, []manifest.ManualAction{want}) {
		t.Errorf("manifest manual actions = %+v", x.Manifest.ManualActions)
	}
	if !strings.Contains(string(doc), "- the cache keeps its index in memory (`kv.not_captured`)") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}

	tg := newTarget()
	res := e.restore(tg, filepath.Join(t.TempDir(), "restored"), func(in *RestoreInput) {
		in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
		in.Adapters = func(*manifest.Manifest, string) (*registry.Registry, error) {
			return register(t, tg.db, tg.runtime, newKV(t, filepath.Join(t.TempDir(), "kv"))), nil
		}
	})
	status(t, res, reporting.StatusPartial)
	if len(res.ManualActions) != 1 || res.ManualActions[0] != (reporting.ManualAction{
		Resource: want.Resource, Code: want.Code, Message: want.Message}) {
		t.Errorf("restore manual actions = %+v", res.ManualActions)
	}
}
