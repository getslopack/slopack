package filesystem

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
			want := []string{"compose.yaml", "docs", "docs/a.md", "docs/keep.txt", "node_modules", "node_modules/x",
				"node_modules/x/index.js", "src", "src/docs", "src/docs/a.md", "src/empty", "src/empty/.keep", "src/main.go"}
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
	got, err := roundTrip(t, project(t), "node_modules", "docs/*.md", "empty")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"compose.yaml", "docs", "docs/keep.txt", "src", "src/docs", "src/docs/a.md", "src/main.go"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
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
	for _, p := range []string{"", "[", "/abs"} {
		_, err := New(Options{ProjectDir: t.TempDir(), Exclude: []string{p}})
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
			t.Errorf("pattern %q: error = %v", p, err)
		}
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(CodeInvalidArgument)) + "` \\|").Match(b) {
		t.Errorf("%s is not in docs/error-codes.md", CodeInvalidArgument)
	}
}
