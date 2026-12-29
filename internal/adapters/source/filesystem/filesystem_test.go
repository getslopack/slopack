package filesystem

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T) string {
	dir := t.TempDir()
	write(t, dir, "compose.yaml", "services: {}\n")
	write(t, dir, "src/main.go", "package main\n")
	write(t, dir, "src/empty/.keep", "")
	write(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	write(t, dir, "old.slopack", "archive")
	write(t, dir, ".new.slopack.tmp-123", "partial archive")
	write(t, dir, "node_modules/x/index.js", "")
	write(t, dir, "docs/a.md", "")
	write(t, dir, "docs/keep.txt", "")
	write(t, dir, "src/docs/a.md", "")
	return dir
}

func adapter(t *testing.T, dir string, exclude ...string) *Filesystem {
	t.Helper()
	f, err := New(Options{ProjectDir: dir, Exclude: exclude})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func listing(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel != "." {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestContract(t *testing.T) {
	var restored string
	contracttest.Run(t, contracttest.Case{
		New: func(t *testing.T) contracts.Adapter { return adapter(t, project(t)) },
		Empty: func(t *testing.T) contracts.Adapter {
			restored = t.TempDir()
			return adapter(t, restored)
		},
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			want := []string{"compose.yaml", "docs", "docs/a.md", "docs/keep.txt",
				"src", "src/docs", "src/docs/a.md", "src/empty", "src/empty/.keep", "src/main.go"}
			if got := listing(t, restored); !slices.Equal(got, want) {
				t.Errorf("restored %q\nwant %q", got, want)
			}
		},
	})
}

type memory map[string]*bytes.Buffer

type closer struct{ io.Writer }

func (closer) Close() error { return nil }

func (m memory) Create(name string, sensitive bool) (io.WriteCloser, error) {
	if sensitive {
		return nil, errors.New("the worktree is not marked sensitive")
	}
	m[name] = &bytes.Buffer{}
	return closer{m[name]}, nil
}

func (m memory) Open(name string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(m[name].Bytes())), nil
}

func roundTrip(t *testing.T, src string, exclude ...string) ([]string, error) {
	t.Helper()
	store := memory{}
	if _, err := adapter(t, src, exclude...).Capture(context.Background(), contracts.CaptureInput{}, store); err != nil {
		return nil, err
	}
	dst := t.TempDir()
	if _, err := adapter(t, dst).Restore(context.Background(), contracts.RestoreInput{}, store); err != nil {
		t.Fatal(err)
	}
	return listing(t, dst), nil
}

func TestExclude(t *testing.T) {
	got, err := roundTrip(t, project(t), "docs/*.md", "empty")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"compose.yaml", "docs", "docs/keep.txt", "src", "src/docs", "src/docs/a.md", "src/main.go"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

var (
	_ contracts.PathLister    = (*Filesystem)(nil)
	_ contracts.FileExtractor = (*Filesystem)(nil)
)

func TestCapturedPaths(t *testing.T) {
	f := adapter(t, project(t), "docs/*.md", "src")
	got, err := f.CapturedPaths([]string{"docs", "docs/a.md", "docs/keep.txt", "src/docs", "node_modules/x", ".git", "missing.md"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"docs", "docs/keep.txt"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := f.CapturedPaths([]string{"../x"}); err == nil {
		t.Error("a path outside the project was accepted")
	}
}

func TestExtractFiles(t *testing.T) {
	store := memory{}
	if _, err := adapter(t, project(t)).Capture(context.Background(), contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	got, err := adapter(t, dst).ExtractFiles(context.Background(), store, dst, []string{"docs", "compose.yaml", "src/doc"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"compose.yaml", "docs/a.md", "docs/keep.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("extracted %q, want %q", got, want)
	}
	if got := listing(t, dst); !slices.Equal(got, []string{"compose.yaml", "docs", "docs/a.md", "docs/keep.txt"}) {
		t.Errorf("wrote %q", got)
	}
}

func TestDefaultExclude(t *testing.T) {
	dir := project(t)
	write(t, dir, "web/node_modules/y/index.js", "")
	write(t, dir, "web/node_modules/.cache/z", "")
	write(t, dir, "app/__pycache__/m.pyc", "")
	for _, c := range []struct {
		name             string
		include, exclude []string
		want             []string
		warned           []string
	}{
		{"defaults", nil, nil, nil, []string{"app/__pycache__", "node_modules", "web/node_modules"}},
		{"include by name", []string{"node_modules"}, nil,
			[]string{"node_modules/x/index.js", "web/node_modules/.cache/z", "web/node_modules/y/index.js"}, []string{"app/__pycache__"}},
		{"include by path", []string{"web/node_modules"}, nil,
			[]string{"web/node_modules/.cache/z", "web/node_modules/y/index.js"}, []string{"app/__pycache__", "node_modules"}},
		{"exclude wins", []string{"node_modules"}, []string{"web/node_modules/.cache", "__pycache__"},
			[]string{"node_modules/x/index.js", "web/node_modules/y/index.js"}, nil},
		{"a file inside an excluded directory stays out", []string{"web/node_modules/y/index.js"}, nil, nil,
			[]string{"app/__pycache__", "node_modules", "web/node_modules"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, err := New(Options{ProjectDir: dir, Include: c.include, Exclude: c.exclude})
			if err != nil {
				t.Fatal(err)
			}
			store := memory{}
			res, err := f.Capture(context.Background(), contracts.CaptureInput{}, store)
			if err != nil {
				t.Fatal(err)
			}
			dst := t.TempDir()
			if _, err := adapter(t, dst).Restore(context.Background(), contracts.RestoreInput{}, store); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range listing(t, dst) {
				if info, err := os.Stat(filepath.Join(dst, p)); err == nil && !info.IsDir() && slices.ContainsFunc(DefaultExclude, func(d string) bool {
					return slices.Contains(strings.Split(p, "/"), d)
				}) {
					got = append(got, p)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("restored %q\nwant %q", got, c.want)
			}
			if len(c.warned) == 0 {
				if len(res.Warnings) != 0 {
					t.Errorf("warnings = %v", res.Warnings)
				}
				return
			}
			var de *domain.Error
			if len(res.Warnings) != 1 || !errors.As(res.Warnings[0], &de) || de.Code != CodeExcludedByDefault || de.Resource != resourceID {
				t.Fatalf("warnings = %v", res.Warnings)
			}
			for _, w := range c.warned {
				if !strings.Contains(de.Message, fmt.Sprintf("%q", w)) {
					t.Errorf("warning %q does not name %q", de.Message, w)
				}
			}
		})
	}
}

func TestWarningIsBounded(t *testing.T) {
	dir := t.TempDir()
	for i := range maxListed + 2 {
		write(t, dir, fmt.Sprintf("p%d/node_modules/x", i), "")
	}
	res, err := adapter(t, dir).Capture(context.Background(), contracts.CaptureInput{}, memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.HasSuffix(res.Warnings[0].Error(), "\"p4/node_modules\" and 2 more; install them again after restore, or list them in source.include") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestRequired(t *testing.T) {
	for _, c := range []struct {
		required []string
		exclude  []string
		ok       bool
	}{
		{[]string{"compose.yaml"}, nil, true},
		{[]string{"deploy/compose.yaml"}, []string{"docs"}, true},
		{[]string{"compose.yaml"}, []string{"*.yaml"}, false},
		{[]string{"deploy/compose.yaml"}, []string{"deploy"}, false},
		{[]string{".venv/compose.yaml"}, nil, false},
		{[]string{"a.slopack/compose.yaml"}, nil, false},
	} {
		_, err := New(Options{ProjectDir: t.TempDir(), Required: c.required, Exclude: c.exclude})
		var de *domain.Error
		if c.ok && err != nil || !c.ok && (!errors.As(err, &de) || de.Code != CodeRequiredExcluded) {
			t.Errorf("required %q, exclude %q: error = %v", c.required, c.exclude, err)
		}
	}
}

func TestRequiredAtCapture(t *testing.T) {
	for _, byOwner := range []bool{false, true} {
		dir := project(t)
		var owned []string
		f, err := New(Options{ProjectDir: dir, Required: []string{"src/main.go"}, Captured: func(context.Context) ([]string, error) { return owned, nil }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Discover(t.Context(), contracts.DiscoveryInput{}); err != nil {
			t.Fatal(err)
		}
		if byOwner {
			owned = []string{"src"}
		} else if err := os.Remove(filepath.Join(dir, "src/main.go")); err != nil {
			t.Fatal(err)
		}
		_, err = f.Capture(t.Context(), contracts.CaptureInput{}, memory{})
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != CodeRequiredMissing {
			t.Fatal("lost required path after discovery", err)
		}
	}
}

func TestMissingOrReplacedProjectRoot(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "project")
	f := adapter(t, dir)
	if _, err := f.Discover(t.Context(), contracts.DiscoveryInput{}); err == nil {
		t.Fatal("accepted a missing root")
	}
	write(t, dir, "asset", "data")
	if _, err := f.Discover(t.Context(), contracts.DiscoveryInput{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store := memory{}
	_, err := f.Capture(t.Context(), contracts.CaptureInput{}, store)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeInvalidArgument || len(store) != 0 {
		t.Fatalf("capture after project replacement: error = %v, artifacts = %d", err, len(store))
	}
}

func TestUnresolvedProjectSymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(project(t), link); err != nil {
		t.Skip(err)
	}
	f := adapter(t, link)
	var de *domain.Error
	if _, err := f.Discover(t.Context(), contracts.DiscoveryInput{}); !errors.As(err, &de) || de.Code != CodeInvalidArgument {
		t.Fatal("discovered project through symlink", err)
	}
	_, err := f.Capture(t.Context(), contracts.CaptureInput{}, memory{})
	if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
		t.Fatal("captured empty tree through symlink", err)
	}
}

func TestSkipIsExact(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "secret")
	write(t, dir, "sub/.env", "not the secret file")
	store := memory{}
	f, err := New(Options{ProjectDir: dir, Skip: []string{".env"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Capture(context.Background(), contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, err := adapter(t, dst).Restore(context.Background(), contracts.RestoreInput{}, store); err != nil {
		t.Fatal(err)
	}
	if got := listing(t, dst); !slices.Equal(got, []string{"sub", "sub/.env"}) {
		t.Errorf("restored %q", got)
	}
	_, err = New(Options{ProjectDir: dir, Skip: []string{"../x"}})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
		t.Errorf("error = %v", err)
	}
}

func TestCaptured(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "pgdata/PG_VERSION", "17")
	write(t, dir, "app.py", "")
	store := memory{}
	captured := []string{"pgdata"}
	f, err := New(Options{ProjectDir: dir, Captured: func(context.Context) ([]string, error) { return captured, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Capture(context.Background(), contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if _, err := adapter(t, dst).Restore(context.Background(), contracts.RestoreInput{}, store); err != nil {
		t.Fatal(err)
	}
	if got := listing(t, dst); !slices.Equal(got, []string{"app.py"}) {
		t.Errorf("restored %q", got)
	}
	captured = []string{"../x"}
	_, err = f.Capture(context.Background(), contracts.CaptureInput{}, memory{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
		t.Errorf("error = %v", err)
	}
}

func TestCaptureRefusesSymlinks(t *testing.T) {
	dir := project(t)
	if err := os.Symlink("/etc", filepath.Join(dir, "src", "etc")); err != nil {
		t.Fatal(err)
	}
	_, err := roundTrip(t, dir)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != platform.CodeUnsupportedFile || de.Resource != resourceID {
		t.Fatalf("error = %v", err)
	}
	// An excluded symlink is not read.
	if _, err := roundTrip(t, dir, "src/etc"); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureFindsNamesNotPortable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot create these names")
	}
	dir := project(t)
	res, err := adapter(t, dir).Capture(context.Background(), contracts.CaptureInput{}, memory{})
	if err != nil || len(res.Platforms) != 0 {
		t.Fatalf("a portable project: %+v, %v", res.Platforms, err)
	}
	write(t, dir, "src/aux.c", "")
	write(t, dir, "node_modules/con", "")
	res, err = adapter(t, dir, "node_modules").Capture(context.Background(), contracts.CaptureInput{}, memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Platforms) != 1 || res.Platforms[0].Code != platform.CodeNameNotPortable || slices.Contains(res.Platforms[0].OS, "windows") {
		t.Errorf("limits = %+v; want one for src/aux.c only", res.Platforms)
	}
}

func TestNewRejectsBadPatterns(t *testing.T) {
	for _, opt := range []Options{
		{Exclude: []string{""}}, {Exclude: []string{"["}}, {Exclude: []string{"/abs"}},
		{Include: []string{"["}}, {Required: []string{"../compose.yaml"}},
	} {
		opt.ProjectDir = t.TempDir()
		_, err := New(opt)
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
			t.Errorf("%+v: error = %v", opt, err)
		}
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeExcludedByDefault, CodeRequiredExcluded, CodeRequiredMissing, CodeChangedWhileRead} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

// TestExecutable checks that the listed files are recorded as executable
// on Windows, and that elsewhere, where the files keep their bits, the list
// is not asked for.
func TestExecutable(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "run.sh", "#!/bin/sh\n")
	boom := errors.New("boom")
	f, err := New(Options{ProjectDir: dir, Executable: func(context.Context) ([]string, error) { return nil, boom }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Capture(context.Background(), contracts.CaptureInput{}, memory{})
	if windows := runtime.GOOS == "windows"; errors.Is(err, boom) != windows || !windows && err != nil {
		t.Errorf("error = %v", err)
	}

	f, err = New(Options{ProjectDir: dir, Executable: func(context.Context) ([]string, error) { return []string{"run.sh"}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	store := memory{}
	if _, err := f.Capture(context.Background(), contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}
	h, err := tar.NewReader(store[treeName]).Next()
	if err != nil {
		t.Fatal(err)
	}
	if h.Mode&0o100 != 0 != (runtime.GOOS == "windows") {
		t.Errorf("run.sh mode %o", h.Mode)
	}
}

func TestPortabilityAcrossResourceOwners(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "Notes/db.sqlite", "data")
	if _, err := os.Stat(filepath.Join(dir, "notes")); err == nil {
		t.Skip("case-insensitive filesystem")
	}
	write(t, dir, "notes/content", "file")
	src, err := New(Options{ProjectDir: dir, Skip: []string{"Notes/db.sqlite"}, Exclude: []string{"Notes"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := src.Capture(t.Context(), contracts.CaptureInput{}, memory{})
	if err != nil || !slices.ContainsFunc(res.Platforms, func(l domain.PlatformLimit) bool { return l.Code == platform.CodeCaseConflict }) {
		t.Fatal(res, err)
	}
}
