package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/getslopack/slopack"

// compositionRoot is the only package that may import concrete adapters.
const compositionRoot = module + "/cmd/slopack"

// coreModules are the third-party modules the core may use. Provider SDKs,
// such as Docker or PostgreSQL clients, belong in adapters.
var coreModules = []string{"go.yaml.in/yaml/v4", "filippo.io/age", "github.com/klauspost/compress", "golang.org/x/crypto", "golang.org/x/term"}

// adapterImports are the slopack packages an adapter may use.
var adapterImports = []string{"/internal/domain", "/internal/contracts", "/internal/policy", "/internal/platform", "/internal/yamlstrict"}

// TestImportDirection checks the import rules of production code. Tests may
// import fakes and the contract suite.
func TestImportDirection(t *testing.T) {
	for pkg, imports := range packages(t) {
		adapter := strings.HasPrefix(pkg, module+"/internal/adapters/")
		for _, imp := range imports {
			switch {
			case adapter && strings.HasPrefix(imp, module+"/"):
				if !slices.ContainsFunc(adapterImports, func(p string) bool { return imp == module+p }) {
					t.Errorf("%s imports %s; an adapter may import only %v", pkg, imp, adapterImports)
				}
			case !adapter && strings.HasPrefix(imp, module+"/internal/adapters/"):
				if pkg != compositionRoot {
					t.Errorf("%s imports adapter %s; only %s may", pkg, imp, compositionRoot)
				}
			case !adapter && !strings.HasPrefix(imp, module+"/") && !stdlib(imp):
				if !slices.ContainsFunc(coreModules, func(m string) bool { return imp == m || strings.HasPrefix(imp, m+"/") }) {
					t.Errorf("%s imports %s, which is not allowed outside adapters", pkg, imp)
				}
			}
		}
	}
}

// TestBinaryHasNoTestAdapters checks that adapters kept for tests and
// examples are not compiled into slopack.
func TestBinaryHasNoTestAdapters(t *testing.T) {
	for _, imp := range packages(t)[compositionRoot] {
		for _, a := range []string{"/internal/adapters/fake", "/internal/adapters/database/kvdir"} {
			if imp == module+a {
				t.Errorf("%s imports %s", compositionRoot, imp)
			}
		}
	}
}

func stdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// packages maps each package under cmd/ and internal/ to its production imports.
func packages(t *testing.T) map[string][]string {
	t.Helper()
	modRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(modRoot, "go.mod")); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	fset := token.NewFileSet()
	for _, root := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(modRoot, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(modRoot, filepath.Dir(path))
			if err != nil {
				return err
			}
			pkg := module + "/" + filepath.ToSlash(rel)
			for _, spec := range f.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				out[pkg] = append(out[pkg], imp)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := out[module+"/internal/domain"]; !ok {
		t.Fatalf("walk found no internal/domain; found %d packages", len(out))
	}
	return out
}
