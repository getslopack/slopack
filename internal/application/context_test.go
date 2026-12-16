package application

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/secrets/files"
	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

// projectSources are the adapters that read the files and secrets of dir.
func projectSources(t *testing.T, dir string) *registry.Registry {
	t.Helper()
	secrets, err := files.New(files.Options{ProjectDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	paths, err := secrets.Paths()
	if err != nil {
		t.Fatal(err)
	}
	fs, err := filesystem.New(filesystem.Options{ProjectDir: dir, Skip: append([]string{StateDir}, paths...)})
	if err != nil {
		t.Fatal(err)
	}
	return register(t, fs, secrets)
}

func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestContextFiles checks that the files that say what a project is for
// are reported, named in RESTORE.md, and extracted without anything else.
func TestContextFiles(t *testing.T) {
	e := newEnv(t)
	writeFiles(t, e.project, "PROJECT.md", "docs/adr/0001-db.md", "src/main.go", ".env")

	in := Inspect(context.Background(), InspectInput{ProjectDir: e.project, ProjectName: "app", Adapters: projectSources(t, e.project)})
	status(t, in, reporting.StatusPassed)
	if want := []string{"PROJECT.md", "docs/adr"}; !slices.Equal(in.ContextFiles, want) || hasWarning(in, CodeNoContext) {
		t.Fatalf("context = %q, warnings %+v", in.ContextFiles, in.Warnings)
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: projectSources(t, e.project), Version: "0.0.0-test",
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
	doc, _ := os.ReadFile(filepath.Join(x.Dir, "RESTORE.md"))
	if !strings.Contains(string(doc), "- `PROJECT.md`\n- `docs/adr`\n") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}

	extract := func(target string, paths ...string) *reporting.Report {
		return Extract(context.Background(), ExtractInput{
			Archive: e.output, Identities: []age.Identity{e.identity}, Target: target, Paths: paths,
			Adapters: func(_ *manifest.Manifest, target string) (*registry.Registry, error) {
				return projectSources(t, target), nil
			},
			StagingParent: t.TempDir(), Limits: archive.DefaultLimits(),
		})
	}
	target := filepath.Join(t.TempDir(), "context")
	x1 := extract(target)
	status(t, x1, reporting.StatusPassed)
	if want := []string{"PROJECT.md", "docs/adr/0001-db.md"}; !slices.Equal(x1.Files, want) || !slices.Equal(listFiles(t, target), want) {
		t.Errorf("extracted %q, wrote %q", x1.Files, listFiles(t, target))
	}
	status(t, extract(target), reporting.StatusBlocked, CodeTargetNotEmpty)

	other := filepath.Join(t.TempDir(), "src")
	status(t, extract(other, "src/main.go", ".env"), reporting.StatusPassed)
	if got := listFiles(t, other); !slices.Equal(got, []string{"src/main.go"}) {
		t.Errorf("wrote %q; a secret file is not extracted", got)
	}
	missing := extract(filepath.Join(t.TempDir(), "none"), "README.md")
	status(t, missing, reporting.StatusPassed)
	if !hasWarning(missing, CodeNotFound) {
		t.Errorf("warnings = %+v", missing.Warnings)
	}
}

// TestNoContextWarns checks that a project without such files is told so,
// and one whose sources cannot list their files is not.
func TestNoContextWarns(t *testing.T) {
	e := newEnv(t)
	writeFiles(t, e.project, "src/main.go")
	for _, c := range []struct {
		adapters *registry.Registry
		warned   bool
	}{
		{projectSources(t, e.project), true},
		{register(t, source()...), false},
	} {
		in := Inspect(context.Background(), InspectInput{ProjectDir: e.project, ProjectName: "app", Adapters: c.adapters})
		if hasWarning(in, CodeNoContext) != c.warned {
			t.Errorf("warned = %v, want %v: %+v", !c.warned, c.warned, in.Warnings)
		}
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output, DryRun: true,
		Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: projectSources(t, e.project), Version: "0.0.0-test",
	})
	if !hasWarning(rep, CodeNoContext) {
		t.Errorf("snapshot warnings = %+v", rep.Warnings)
	}
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
