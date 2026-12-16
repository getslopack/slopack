package recipe

import (
	"errors"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestBuiltin(t *testing.T) {
	rs, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range rs {
		ids[r.ID] = true
	}
	if !ids["node"] || !ids["python"] {
		t.Errorf("built-in recipes: %v", ids)
	}
}

func node(t *testing.T) *Recipe {
	t.Helper()
	data, err := builtinFS.ReadFile("builtin/node.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestValidateRejects(t *testing.T) {
	pm := func(r *Recipe) *PackageManager { return &r.PackageManagers[0] }
	tests := map[string]func(*Recipe){
		"id":                          func(r *Recipe) { r.ID = "Node" },
		"no revision":                 func(r *Recipe) { r.Revision = 0 },
		"nothing to detect":           func(r *Recipe) { r.Detect = Detect{NoneOf: []string{"deno.json"}} },
		"detect outside":              func(r *Recipe) { r.Detect.AllOf = []string{"../package.json"} },
		"toolchain twice":             func(r *Recipe) { r.Toolchains = append(r.Toolchains, r.Toolchains[0]) },
		"unknown format":              func(r *Recipe) { r.Toolchains[0].Sources[0].Format = "yaml" },
		"format without key":          func(r *Recipe) { r.Toolchains[0].Sources[2].Key = "" },
		"absolute source":             func(r *Recipe) { r.Toolchains[0].Sources[0].File = "/etc/nvmrc" },
		"two defaults":                func(r *Recipe) { pm(r).Default = true },
		"no default":                  func(r *Recipe) { r.PackageManagers[2].Default = false },
		"no lock file":                func(r *Recipe) { pm(r).Lockfile = "" },
		"no install":                  func(r *Recipe) { pm(r).Install = nil },
		"empty command":               func(r *Recipe) { pm(r).Install[0].Run = nil },
		"control character":           func(r *Recipe) { pm(r).Install[0].Run = []string{"pnpm", "a\x1bb"} },
		"unknown variable":            func(r *Recipe) { r.Build.Run = []string{"${pm}", "run", "${target}"} },
		"cache outside offline":       func(r *Recipe) { pm(r).Install[0].Run = []string{"pnpm", "--store-dir", "${cache}"} },
		"undeclared toolchain":        func(r *Recipe) { r.Build.Run = []string{"${toolchain.bun.version}"} },
		"offline without fetch":       func(r *Recipe) { pm(r).Offline.Fetch = nil },
		"offline without inputs":      func(r *Recipe) { pm(r).Offline.Inputs = nil },
		"offline cache outside":       func(r *Recipe) { pm(r).Offline.Cache = "../cache" },
		"offline glob input":          func(r *Recipe) { pm(r).Offline.Inputs = []string{"packages/*/package.json"} },
		"offline deep glob input":     func(r *Recipe) { pm(r).Offline.Inputs = []string{"**/packages/package.json"} },
		"before without version":      func(r *Recipe) { r.PackageManagers[1].Before.Version = 0 },
		"before without install":      func(r *Recipe) { r.PackageManagers[1].Before.Install = nil },
		"before offline no fetch":     func(r *Recipe) { r.PackageManagers[1].Before.Offline.Fetch = nil },
		"bad env name":                func(r *Recipe) { r.Start.Env = map[string]string{"P-ORT": "1"} },
		"start without health":        func(r *Recipe) { r.Health = nil },
		"health with both checks":     func(r *Recipe) { r.Health.Command = &Command{Run: []string{"true"}} },
		"port out of range":           func(r *Recipe) { r.Health.Port.Default = 70000 },
		"relative http path":          func(r *Recipe) { r.Health.HTTP.Path = "health" },
		"static with start":           func(r *Recipe) { r.Static = &Static{Dir: "dist"} },
		"binding without engines":     func(r *Recipe) { r.Bindings[0].Engines = nil },
		"empty dockerfile":            func(r *Recipe) { r.Container.Dockerfile = " \n" },
		"dockerfile unknown variable": func(r *Recipe) { r.Container.Dockerfile += "RUN ${cache}\n" },
		"dockerfile start without start": func(r *Recipe) {
			r.Start, r.Health = nil, nil
		},
	}
	for name, change := range tests {
		r := node(t)
		change(r)
		err := r.validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		code(t, err, CodeInvalid)
	}
}

func TestParseRejects(t *testing.T) {
	data, err := builtinFS.ReadFile("builtin/node.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	_, err = Parse([]byte(strings.Replace(doc, "recipe_version: 1", "recipe_version: 2", 1)))
	code(t, err, CodeUnsupportedVersion)
	for name, d := range map[string]string{
		"unknown field": doc + "extra: 1\n",
		"too large":     doc + "#" + strings.Repeat("x", MaxSize),
		"alias":         strings.Replace(doc, "revision: 1", "revision: &r 1\nname2: *r", 1),
	} {
		var de *domain.Error
		if _, err := Parse([]byte(d)); !errors.As(err, &de) || de.Code != CodeInvalid {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}
