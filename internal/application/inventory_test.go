package application

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/secrets/files"
	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

// Simulate an adapter returning success after a bad write. The archive is
// good, so validating it again cannot detect any of these faults.
type faultyTree struct {
	*filesystem.Filesystem
	after func() error
}

func (f faultyTree) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	res, err := f.Filesystem.Restore(ctx, in, artifacts)
	if err == nil {
		err = f.after()
	}
	return res, err
}

func TestReadbackBeforeStartup(t *testing.T) {
	e := newEnv(t)
	const secret = "conf/secrets/token"
	if err := os.MkdirAll(filepath.Join(e.project, "conf/secrets"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", secret} {
		if err := os.WriteFile(filepath.Join(e.project, name), []byte("orig"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	adapters := func(dir string) (*filesystem.Filesystem, *files.Files) {
		fs, err := filesystem.New(filesystem.Options{ProjectDir: dir, Skip: []string{StateDir, secret}, Exclude: []string{"conf"}})
		if err != nil {
			t.Fatal(err)
		}
		s, err := files.New(files.Options{ProjectDir: dir, Files: []string{secret}})
		if err != nil {
			t.Fatal(err)
		}
		return fs, s
	}
	tree, secrets := adapters(e.project)
	all := append(source(), tree, secrets)
	snap := Snapshot(t.Context(), SnapshotInput{ProjectDir: e.project, ProjectName: "app", Output: e.output, Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, all...), Version: "test"})
	status(t, snap, reporting.StatusPassed)
	for _, tc := range []struct {
		name   string
		mutate func(string) error
		want   domain.FileCheck
	}{
		{"intact", func(string) error { return nil }, domain.FileCheck{Resource: "source:worktree", Expected: 2, Matched: 2}},
		{"missing", func(d string) error { return os.Remove(filepath.Join(d, "a")) }, domain.FileCheck{Resource: "source:worktree", Expected: 2, Matched: 1, Missing: 1}},
		{"same size", func(d string) error { return os.WriteFile(filepath.Join(d, "b"), []byte("diff"), 0600) }, domain.FileCheck{Resource: "source:worktree", Expected: 2, Matched: 1, Changed: 1}},
		{"unexpected", func(d string) error { return os.WriteFile(filepath.Join(d, "extra"), nil, 0600) }, domain.FileCheck{Resource: "source:worktree", Expected: 2, Matched: 2, Extra: 1}},
		{"secret", func(d string) error { return os.WriteFile(filepath.Join(d, secret), []byte("diff"), 0600) }, domain.FileCheck{Resource: "secrets:main", Expected: 1, Changed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tg := newTarget()
			called := false
			wire := func(_ *manifest.Manifest, target string) (*registry.Registry, error) {
				fs, s := adapters(target)
				return register(t, tg.db, tg.runtime, s, faultyTree{fs, func() error { called = true; return tc.mutate(target) }}), nil
			}
			rep := e.restore(tg, t.TempDir(), func(in *RestoreInput) {
				in.Adapters = wire
				in.Interactive, in.Start, in.Confirm = true, true, func(planner.Plan) bool { return true }
			})
			if tc.name == "same size" {
				boot := Verify(t.Context(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity},
					Limits: archive.DefaultLimits(), Level: reporting.LevelBoot, Adapters: wire, Interactive: true,
					Confirm: func(planner.Plan) bool { return true }})
				status(t, boot, reporting.StatusFailed, platform.CodeInventoryMismatch)
				if boot.AchievedLevel != reporting.LevelIntegrity || len(boot.FileChecks) != 2 {
					t.Fatal(boot)
				}
			}
			if !called {
				t.Fatal("restore never wrote files", rep)
			}
			if tc.name == "intact" {
				status(t, rep, reporting.StatusPassed)
			} else {
				status(t, rep, reporting.StatusFailed, platform.CodeInventoryMismatch)
				if !slices.ContainsFunc(rep.Resources, func(r reporting.ResourceResult) bool {
					return r.ID == tc.want.Resource && r.Status == reporting.ItemFailed
				}) {
					t.Fatalf("wrong resource reported: %+v", rep.Resources)
				}
				if !slices.Contains(rep.Checks, reporting.CheckResult{ID: "start runtime:app", Status: reporting.ItemNotVerified}) {
					t.Fatal("started app after mismatch", rep)
				}
			}
			if len(rep.FileChecks) != 2 || (rep.FileChecks[0] != tc.want && rep.FileChecks[1] != tc.want) {
				t.Fatalf("got %+v, want %+v", rep.FileChecks, tc.want)
			}
		})
	}
}

// A version 1 archive must remain restorable without claiming readback.
type legacySource struct {
	*filesystem.Filesystem
	dir string
}

func (l legacySource) Descriptor() contracts.AdapterDescriptor {
	d := l.Filesystem.Descriptor()
	d.PayloadVersion = 1
	return d
}
func (l legacySource) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	w, err := out.Create("files.tar", false)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	_, err = platform.WriteTree(ctx, l.dir, []string{"old"}, nil, w)
	if err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{}, w.Close()
}

func TestLegacyInventoryWarning(t *testing.T) {
	e := newEnv(t)
	if err := os.Mkdir(e.project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, "old"), []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	fs, err := filesystem.New(filesystem.Options{ProjectDir: e.project})
	if err != nil {
		t.Fatal(err)
	}
	r := Snapshot(t.Context(), SnapshotInput{ProjectDir: e.project, ProjectName: "app", Output: e.output, Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, legacySource{fs, e.project}), Version: "test"})
	status(t, r, reporting.StatusPassed)
	verify := Verify(t.Context(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity}, Limits: archive.DefaultLimits(), Level: reporting.LevelIntegrity})
	status(t, verify, reporting.StatusPassed)
	dst := t.TempDir()
	restore := e.restore(nil, dst, func(in *RestoreInput) {
		in.Adapters = func(_ *manifest.Manifest, target string) (*registry.Registry, error) {
			f, err := filesystem.New(filesystem.Options{ProjectDir: target})
			if err != nil {
				return nil, err
			}
			return register(t, f), nil
		}
		in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
	})
	status(t, restore, reporting.StatusPassed)
	if got, err := os.ReadFile(filepath.Join(dst, "old")); err != nil || string(got) != "legacy" || !hasWarning(verify, CodeNoInventory) || !hasWarning(restore, CodeNoInventory) || len(restore.FileChecks) != 0 {
		t.Fatal(verify, restore, err)
	}
}

func TestLegacySecretOwnership(t *testing.T) {
	for _, test := range []string{"reserved", "alias"} {
		t.Run(test, func(t *testing.T) {
			e := newEnv(t)
			w, err := archive.Create(e.output, []age.Recipient{e.identity.Recipient()})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Abort()
			m := &manifest.Manifest{FormatVersion: 2, SnapshotID: NewID(), CreatedAt: time.Now().UTC().Format(time.RFC3339),
				Producer: manifest.Producer{Name: "slopack", Version: "0.1.0"},
				Project:  manifest.Project{Name: "demo", Platform: manifest.Platform{OS: "darwin", Architecture: "arm64"}}}
			tree := func(id domain.ResourceID, kind domain.Kind, adapter, name string) {
				p := "resources/" + namespace(id) + "/files.tar"
				f, err := w.Create(p, kind == domain.KindSecrets)
				if err != nil {
					t.Fatal(err)
				}
				tw := tar.NewWriter(f)
				if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: 4, Typeflag: tar.TypeReg}); err != nil {
					t.Fatal(err)
				}
				if _, err := tw.Write([]byte("test")); err != nil {
					t.Fatal(err)
				}
				if err := tw.Close(); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				m.Resources = append(m.Resources, manifest.Resource{ID: id, Kind: kind, AdapterID: adapter, AdapterVersion: "0.1.0", PayloadVersion: 1, Required: true, Artifacts: []manifest.Artifact{w.Written()[p]}})
			}
			if test == "alias" {
				tree("source:worktree", domain.KindSource, filesystem.ID, ".ENV")
				tree("secrets:main", domain.KindSecrets, files.ID, ".env")
			} else {
				tree("source:worktree", domain.KindSource, filesystem.ID, "notes")
				tree("secrets:main", domain.KindSecrets, files.ID, ".slopack/config.key")
			}
			if err := w.Close(m); err != nil {
				t.Fatal(err)
			}
			dst := t.TempDir()
			adapters := func(_ *manifest.Manifest, target string) (*registry.Registry, error) {
				fs, err := filesystem.New(filesystem.Options{ProjectDir: target})
				if err != nil {
					return nil, err
				}
				s, err := files.New(files.Options{ProjectDir: target})
				if err != nil {
					return nil, err
				}
				return register(t, fs, s), nil
			}
			if test == "alias" {
				r := Extract(t.Context(), ExtractInput{Archive: e.output, Identities: []age.Identity{e.identity}, Target: dst, Paths: []string{".ENV"}, Adapters: adapters, Limits: archive.DefaultLimits()})
				if _, err := os.Stat(filepath.Join(dst, ".ENV")); !os.IsNotExist(err) || !hasWarning(r, CodeNotFound) || len(r.Files) != 0 {
					t.Fatal(r, err)
				}
				return
			}
			rep := e.restore(nil, dst, func(in *RestoreInput) {
				in.Adapters = adapters
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
			})
			status(t, rep, reporting.StatusPassed)
			if b, err := os.ReadFile(filepath.Join(dst, StateDir, "config.key")); err != nil || string(b) != "test" {
				t.Fatal(err)
			}
		})
	}
}
