package files

import (
	"bytes"
	"context"
	"errors"
	"io"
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

func write(t *testing.T, dir, name, data string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	if mode&0o077 == 0 {
		if err := platform.MakePrivate(p); err != nil {
			t.Fatal(err)
		}
	}
}

func adapter(t *testing.T, dir string, files ...string) *Files {
	t.Helper()
	s, err := New(Options{ProjectDir: dir, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func fill(t *testing.T, dir string) {
	write(t, dir, ".env", "POSTGRES_PASSWORD=synthetic\n", 0o600)
	write(t, dir, "secrets/api_key", "synthetic-key\n", 0o640)
	write(t, dir, "src/main.go", "package main\n", 0o644)
}

func TestContract(t *testing.T) {
	src := t.TempDir()
	fill(t, src)
	var restored string
	contracttest.Run(t, contracttest.Case{
		New:     func(t *testing.T) contracts.Adapter { return adapter(t, src, ".env", "secrets/api_key") },
		Project: fill,
		Empty: func(t *testing.T) contracts.Adapter {
			restored = t.TempDir()
			return adapter(t, restored, ".env", "secrets/api_key")
		},
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			for name, mode := range map[string]os.FileMode{".env": 0o600, "secrets/api_key": 0o640} {
				a, _ := os.ReadFile(filepath.Join(src, name))
				b, err := os.ReadFile(filepath.Join(restored, name))
				if err != nil || !bytes.Equal(a, b) {
					t.Errorf("%s: %v", name, err)
				}
				wantMode(t, filepath.Join(restored, name), mode)
			}
			if _, err := os.Stat(filepath.Join(restored, "src")); !os.IsNotExist(err) {
				t.Errorf("a file that is not a secret was restored: %v", err)
			}
		},
	})
}

type memory struct {
	files     map[string]*bytes.Buffer
	sensitive bool
}

type closer struct{ io.Writer }

func (closer) Close() error { return nil }

func (m *memory) Create(name string, sensitive bool) (io.WriteCloser, error) {
	if m.files == nil {
		m.files = map[string]*bytes.Buffer{}
		m.sensitive = true
	}
	m.files[name] = &bytes.Buffer{}
	m.sensitive = m.sensitive && sensitive
	return closer{m.files[name]}, nil
}

func TestCaptureIsSensitive(t *testing.T) {
	dir := t.TempDir()
	fill(t, dir)
	m := &memory{}
	if _, err := adapter(t, dir).Capture(context.Background(), contracts.CaptureInput{}, m); err != nil {
		t.Fatal(err)
	}
	if !m.sensitive || len(m.files) != 2 || m.files[treeName] == nil || m.files[platform.InventoryName] == nil {
		t.Error("expected a sensitive tar and inventory")
	}
}

func TestCaptureFindsNamesNotPortable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot create this name")
	}
	dir := t.TempDir()
	fill(t, dir)
	write(t, dir, "secrets/key:prod", "synthetic\n", 0o600)
	res, err := adapter(t, dir, ".env", "secrets/key:prod").Capture(context.Background(), contracts.CaptureInput{}, &memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Platforms) != 1 || res.Platforms[0].Code != platform.CodeNameNotPortable {
		t.Errorf("limits = %+v", res.Platforms)
	}
}

func TestDiscoverySummaryOmitsSecretPaths(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "nested/private-key", "synthetic", 0600)
	res, err := adapter(t, dir, "nested/private-key").Discover(t.Context(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(res.Resources) != 1 || res.Resources[0].Summary != "files: 1" {
		t.Fatal(res, err)
	}
}

func TestDefaultSecretDisappearsWithExtraFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "first", 0600)
	write(t, dir, ".env.prod", "second", 0600)
	s, err := New(Options{ProjectDir: dir, Extra: []string{".env.prod"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Discover(t.Context(), contracts.DiscoveryInput{ProjectDir: dir}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	_, err = s.Capture(t.Context(), contracts.CaptureInput{}, &memory{})
	code(t, err, CodeMissingFile)
}

func TestDiscover(t *testing.T) {
	ctx := context.Background()
	empty := t.TempDir()
	if res, err := adapter(t, empty).Discover(ctx, contracts.DiscoveryInput{ProjectDir: empty}); err != nil || len(res.Resources) != 0 {
		t.Errorf("project without .env: %v, %v", res, err)
	}
	_, err := adapter(t, empty, "config/.env").Discover(ctx, contracts.DiscoveryInput{ProjectDir: empty})
	code(t, err, CodeMissingFile)

	dir := t.TempDir()
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	_, err = adapter(t, dir).Discover(ctx, contracts.DiscoveryInput{ProjectDir: dir})
	code(t, err, CodeMissingFile)
}

func TestNewRejectsPathsOutsideProject(t *testing.T) {
	for _, f := range []string{"../.env", "/etc/passwd", "a/../.env", ""} {
		_, err := New(Options{ProjectDir: t.TempDir(), Files: []string{f}})
		code(t, err, CodeInvalidArgument)
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeMissingFile, CodeExternalDatabase} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

func TestPaths(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".env", "A=1", 0o600)
	write(t, dir, "config/local.env", "B=2", 0o600)
	got, err := adapter(t, dir, ".env", "config/local.env").Paths()
	if err != nil || !slices.Equal(got, []string{".env", "config/local.env"}) {
		t.Errorf("Paths() = %q, %v", got, err)
	}
	_, err = adapter(t, dir, "missing.env").Paths()
	code(t, err, CodeMissingFile)
}

// wantMode checks mode where the system keeps it, and on Windows, where
// secrets are captured as private, that the file is private.
func wantMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if ok, err := platform.IsPrivate(path); !ok || err != nil {
			t.Errorf("%s is not private: %v", path, err)
		}
		return
	}
	if info, err := os.Stat(path); err != nil || info.Mode() != mode {
		t.Errorf("%s: mode %v, %v; want %v", path, info, err, mode)
	}
}

func TestDatabaseSettingsInCapturedEnvFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "app.env", "OTHER="+strings.Repeat("x", 70000)+"\n# DATABASE_URL=postgres://unused\nREDIS_URL=\"\" # ignored\nexport MONGODB_URI='mongodb+srv://private_host/private_db'\r\nMONGODB_URI=private_again\n", 0600)
	write(t, dir, ".env.prod", "\ufeffREDIS_URL=rediss://private_value\nDATABASE_URL=file:local.db\n", 0600)
	write(t, dir, "api.key", "DATABASE_URL=private_literal", 0600)
	for _, check := range []bool{false, true} {
		a, err := New(Options{ProjectDir: dir, Files: []string{"app.env", ".env.prod", "api.key"}, CheckDatabaseURLs: check})
		if err != nil {
			t.Fatal(err)
		}
		res, err := a.Discover(t.Context(), contracts.DiscoveryInput{ProjectDir: dir})
		if err != nil || !check && len(res.NotCaptured) != 0 || check && len(res.NotCaptured) != 2 {
			t.Fatal(res, err)
		}
		for i, issue := range res.NotCaptured {
			code(t, issue, CodeExternalDatabase)
			if strings.Contains(issue.Error(), "private_") || !strings.Contains(issue.Error(), []string{"MONGODB_URI", "REDIS_URL"}[i]) {
				t.Fatal(issue)
			}
		}
	}
}
