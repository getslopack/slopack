package application

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/adapters/source/git"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

// TestModesDerivedOnWindows checks that a snapshot taken on Windows, whose
// permission bits are derived, says so when it is taken and wherever its
// executable bits would matter on restore.
func TestModesDerivedOnWindows(t *testing.T) {
	for name, tc := range map[string]struct {
		from, to          string
		snapshot, restore bool
	}{
		"windows to linux":   {"windows", "linux", true, true},
		"windows to windows": {"windows", "windows", true, false},
		"linux to linux":     {"linux", "linux", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func(old string) func() { return func() { hostOS = old } }(hostOS))
			e := newEnv(t)
			if err := os.MkdirAll(e.project, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(e.project, "seed.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			files := func(dir string) *registry.Registry {
				fs, err := filesystem.New(filesystem.Options{ProjectDir: dir, Skip: []string{StateDir}})
				if err != nil {
					t.Fatal(err)
				}
				return register(t, fs)
			}

			hostOS = tc.from
			rep := Snapshot(context.Background(), SnapshotInput{
				ProjectDir: e.project, ProjectName: "app", Output: e.output,
				Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: files(e.project), Version: "0.0.0-test",
			})
			status(t, rep, reporting.StatusPassed)
			warned(t, "snapshot", rep, tc.snapshot)

			f, err := os.Open(e.output)
			if err != nil {
				t.Fatal(err)
			}
			x, err := archive.Extract(f, []age.Identity{e.identity}, t.TempDir(), archive.DefaultLimits())
			_ = f.Close()
			if err != nil {
				t.Fatal(err)
			}
			doc, _ := os.ReadFile(filepath.Join(x.Dir, "RESTORE.md"))
			_ = x.Remove()
			if strings.Contains(string(doc), "chmod +x") != (tc.from == "windows") {
				t.Errorf("RESTORE.md:\n%s", doc)
			}

			hostOS = tc.to
			res := e.restore(nil, filepath.Join(t.TempDir(), "restored"), func(in *RestoreInput) {
				in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
				in.Adapters = func(_ *manifest.Manifest, target string) (*registry.Registry, error) { return files(target), nil }
			})
			status(t, res, reporting.StatusPassed)
			warned(t, "restore", res, tc.restore)
		})
	}
}

func warned(t *testing.T, op string, rep *reporting.Report, want bool) {
	t.Helper()
	got := slices.ContainsFunc(rep.Warnings, func(is reporting.Issue) bool { return is.Code == CodeModesDerived })
	if got != want {
		t.Errorf("%s warned of derived modes: %v, want %v; warnings %+v", op, got, want, rep.Warnings)
	}
}

// TestNamesLimitPlatforms checks that file names some systems cannot
// create keep the archive from being restored there.
func TestNamesLimitPlatforms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot create the name")
	}
	t.Cleanup(func(old string) func() { return func() { hostOS = old } }(hostOS))
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, "aux.c"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	files := func(dir string) *registry.Registry {
		fs, err := filesystem.New(filesystem.Options{ProjectDir: dir, Skip: []string{StateDir}})
		if err != nil {
			t.Fatal(err)
		}
		return register(t, fs)
	}
	strict := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output, RequirePortable: true,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: files(e.project), Version: "0.0.0-test",
	})
	status(t, strict, reporting.StatusBlocked, CodeNotPortable)
	if _, err := os.Lstat(e.output); err == nil {
		t.Error("--require-portable published the archive")
	}
	if op, _, err := journal.Read(filepath.Join(e.project, StateDir)); op != nil || err != nil {
		t.Errorf("journal left: %v, %v", op, err)
	}

	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: files(e.project), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusPassed)
	if !hasWarning(rep, CodePlatformBound) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}

	hostOS = "windows"
	dir := filepath.Join(t.TempDir(), "restored")
	res := e.restore(nil, dir, func(in *RestoreInput) {
		in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
		in.Adapters = func(_ *manifest.Manifest, target string) (*registry.Registry, error) { return files(target), nil }
	})
	status(t, res, reporting.StatusBlocked, CodePlatformUnsupported)
	if !strings.Contains(res.Blockers[0].Message, "aux.c") {
		t.Errorf("blocker = %+v", res.Blockers[0])
	}
}

// TestCaptureWarnings checks that what a capture leaves out is reported.
func TestCaptureWarnings(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, "node_modules", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs, err := filesystem.New(filesystem.Options{ProjectDir: e.project, Skip: []string{StateDir}})
	if err != nil {
		t.Fatal(err)
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, fs), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusPassed)
	if !hasWarning(rep, filesystem.CodeExcludedByDefault) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}
}

type noGit struct{}

func (noGit) Run(context.Context, platform.Command) error {
	return &domain.Error{Code: platform.CodeCommandNotFound, Message: "git is not installed or not in PATH"}
}

// TestDiscoveryWarnings checks that what discovery leaves out is reported.
func TestDiscoveryWarnings(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.project, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(t, append(source(), git.New(git.Options{ProjectDir: e.project, Runner: noGit{}}))...), Version: "0.0.0-test",
	})
	status(t, rep, reporting.StatusPartial)
	if !hasWarning(rep, git.CodeNotInstalled) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}
}

// composeConfig stands in for docker: docker compose config prints the
// config, and other commands print nothing.
type composeConfig string

func (c composeConfig) Run(_ context.Context, cmd platform.Command) error {
	if cmd.Stdout != nil && slices.Contains(cmd.Args, "config") {
		_, _ = io.WriteString(cmd.Stdout, string(c))
	}
	return nil
}

// TestNotCapturedMakesSnapshotPartial checks that data a snapshot cannot
// keep becomes a manual action, in a dry run and in the snapshot.
func TestNotCapturedMakesSnapshotPartial(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.project, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := compose.New(compose.Options{ProjectDir: e.project, Runner: composeConfig(
		`{"name":"app","services":{"web":{"volumes":[{"type":"bind","source":"/srv/data","target":"/d"}]}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		rep := Snapshot(context.Background(), SnapshotInput{
			ProjectDir: e.project, ProjectName: "app", Output: e.output, DryRun: dryRun,
			Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, c), Version: "0.0.0-test",
		})
		status(t, rep, reporting.StatusPartial)
		if len(rep.ManualActions) != 1 || rep.ManualActions[0].Code != compose.CodeNotCaptured ||
			rep.ManualActions[0].Resource != "runtime:main" || !strings.Contains(rep.ManualActions[0].Message, "/srv/data") {
			t.Errorf("dry run %v: manual actions %+v", dryRun, rep.ManualActions)
		}
	}
	if _, err := os.Stat(e.output); err != nil {
		t.Errorf("a partial snapshot is still written: %v", err)
	}
}
