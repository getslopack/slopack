package application

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/database/kvdir"
	"github.com/getslopack/slopack/internal/archive"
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
