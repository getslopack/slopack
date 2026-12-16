package recipe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/yamlstrict"
	"go.yaml.in/yaml/v4"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestValues(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".nvmrc":         "v20.11.1\n",
		".tool-versions": "# tools\nnodejs 18.19.0 20.0.0\npython 3.12.1\n",
		"go.mod":         "module example.com/app\n\ngo 1.22.0\n\ntoolchain go1.22.3\n",
		"Gemfile":        "source \"https://rubygems.org\"\nruby '3.3.0', engine: 'ruby'\n",
		"package.json":   `{"engines": {"node": ">=18"}, "packageManager": "pnpm@9.1.0+sha256.abc", "scripts": {"build": "next build"}}`,
		"mise.toml":      "[tools]\nnode = \"22.1.0\" # pinned\n\"python\" = '3.13.0'\n[env]\nX = 1\n",
		"pyproject.toml": "[project]\nname = \"app\"\nrequires-python = \">=3.11\"\n[tool.uv]\ndev-dependencies = []\n",
	})
	tests := []struct {
		v    Value
		want string
	}{
		{Value{File: ".nvmrc"}, "20.11.1"},
		{Value{File: ".tool-versions", Format: "tool-versions", Key: "nodejs"}, "18.19.0"},
		{Value{File: "go.mod", Format: "line", Key: "go"}, "1.22.0"},
		{Value{File: "go.mod", Format: "line", Key: "toolchain", Prefix: "go"}, "1.22.3"},
		{Value{File: "Gemfile", Format: "line", Key: "ruby"}, "3.3.0"},
		{Value{File: "package.json", Format: "json", Key: "engines.node"}, ">=18"},
		{Value{File: "package.json", Format: "json", Key: "packageManager", Prefix: "pnpm@"}, "9.1.0"},
		{Value{File: "package.json", Format: "json", Key: "packageManager", Prefix: "yarn@"}, ""},
		{Value{File: "package.json", Format: "json", Key: "scripts.start"}, ""},
		{Value{File: "mise.toml", Format: "toml", Key: "tools.node"}, "22.1.0"},
		{Value{File: "mise.toml", Format: "toml", Key: "tools.python"}, "3.13.0"},
		{Value{File: "mise.toml", Format: "toml", Key: "env.X"}, "1"},
		{Value{File: "pyproject.toml", Format: "toml", Key: "project.requires-python"}, ">=3.11"},
		{Value{File: "pyproject.toml", Format: "toml", Key: "tool.uv.dev-dependencies"}, ""},
	}
	for _, tt := range tests {
		got, exists, err := tt.v.read(dir)
		if err != nil || !exists || got != tt.want {
			t.Errorf("%+v = %q, %v, %v; want %q", tt.v, got, exists, err, tt.want)
		}
	}
	if _, exists, err := (Value{File: "missing"}).read(dir); exists || err != nil {
		t.Errorf("missing file: %v, %v", exists, err)
	}
	for v, want := range map[Value]bool{
		{File: "package.json", Format: "json", Key: "scripts.build"}: true,
		{File: "package.json", Format: "json", Key: "scripts.start"}: false,
		{File: "go.mod"}:  true,
		{File: "go.sum"}:  false,
		{File: "missing"}: false,
	} {
		if got, err := v.holds(dir); got != want || err != nil {
			t.Errorf("holds %+v = %v, %v", v, got, err)
		}
	}
}

func TestVersions(t *testing.T) {
	for v, want := range map[string]bool{"20.11.1": true, "3.13.0rc1": true, "1.22.0": true, "20": false, "3.12": false, ">=18": false, "lts/*": false, "": false} {
		if pinned(v) != want {
			t.Errorf("pinned(%q) = %v", v, !want)
		}
	}
	if !within("20.11.1", "20") || !within("3.12.4", "3.12") || within("3.120.1", "3.12") || within("21.0.0", "20") {
		t.Error("within")
	}
}

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	return dir
}

func library(t *testing.T, user, proj string) *Library {
	t.Helper()
	lib, err := Load(user, proj)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestLibrary(t *testing.T) {
	lib := library(t, "", "")
	for _, id := range []string{"go", "node", "python", "ruby", "static"} {
		if _, ok := lib.Get(id); !ok {
			t.Errorf("no built-in recipe %s", id)
		}
	}
	data, _ := builtinFS.ReadFile("builtin/node.yaml")
	user := project(t, map[string]string{"node.yaml": strings.Replace(string(data), "revision: 1", "revision: 7", 1)})
	proj := project(t, map[string]string{"node.yaml": strings.Replace(string(data), "revision: 1", "revision: 9", 1)})
	if l, _ := library(t, user, "").Get("node"); l.Revision != 7 || l.Origin != OriginUser {
		t.Errorf("user recipe: %d %s", l.Revision, l.Origin)
	}
	if l, _ := library(t, user, proj).Get("node"); l.Revision != 9 || l.Origin != OriginProject {
		t.Errorf("project recipe: %d %s", l.Revision, l.Origin)
	}
	bad := project(t, map[string]string{"x.yaml": "recipe_version: 1\nid: x\n"})
	if _, err := Load(bad, ""); err == nil || !strings.Contains(err.Error(), "x.yaml") {
		t.Errorf("invalid user recipe: %v", err)
	}

	for files, want := range map[string]string{
		"package.json":           "node",
		"pyproject.toml":         "python",
		"requirements.txt":       "python",
		"go.mod":                 "go",
		"Gemfile":                "ruby",
		"index.html":             "static",
		"index.html,Gemfile":     "ruby",
		"package.json,deno.json": "",
		"README.md":              "",
	} {
		m := map[string]string{}
		for _, f := range strings.Split(files, ",") {
			m[f] = "{}"
		}
		found, err := lib.Detect(project(t, m))
		var ids []string
		for _, f := range found {
			ids = append(ids, f.ID)
		}
		if err != nil || strings.Join(ids, ",") != want {
			t.Errorf("Detect(%s) = %v, %v; want %s", files, ids, err, want)
		}
	}
}

// runner answers version probes and records every other command.
type runner struct {
	versions map[string]string
	ran      []string
	fail     map[string]bool
}

func (r *runner) Run(_ context.Context, c platform.Command) error {
	line := strings.Join(append([]string{c.Path}, c.Args...), " ")
	if r.fail[c.Path] {
		return &domain.Error{Code: platform.CodeCommandNotFound, Message: c.Path}
	}
	if len(c.Args) > 0 && (c.Args[len(c.Args)-1] == "--version" || c.Args[0] == "version") && c.Path != "mise" {
		v, ok := r.versions[c.Path]
		if !ok {
			return &domain.Error{Code: platform.CodeCommandNotFound, Message: c.Path}
		}
		_, _ = io.WriteString(c.Stdout, c.Path+" v"+v+"\n")
		return nil
	}
	for k, v := range c.Settings {
		if strings.HasPrefix(v, "/") {
			v = "<abs>"
		}
		line = k + "=" + v + " " + line
	}
	r.ran = append(r.ran, line)
	return nil
}

func (r *runner) Spawn(c platform.Command, _ string) (int, error) {
	return 0, errors.New("not in unit tests")
}

type memory map[string]*bytes.Buffer

func (m memory) Create(name string, _ bool) (io.WriteCloser, error) {
	b := &bytes.Buffer{}
	m[name] = b
	return nopCloser{b}, nil
}

func (m memory) Open(name string) (io.ReadCloser, error) {
	b, ok := m[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func codes(errs []error) []domain.Code {
	var out []domain.Code
	for _, e := range errs {
		var de *domain.Error
		if errors.As(e, &de) {
			out = append(out, de.Code)
		}
	}
	return out
}

func TestDiscover(t *testing.T) {
	dir := project(t, map[string]string{"package.json": `{"engines": {"node": ">=18"}}`})
	a, err := New(Options{ProjectDir: dir, Library: library(t, "", ""), Detect: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(res.Resources) != 1 || res.Resources[0].ID != MainID || res.Resources[0].Summary != "Node.js, npm" {
		t.Fatalf("Discover = %+v, %v", res, err)
	}
	got := codes(res.Warnings)
	slices.Sort(got)
	if want := []domain.Code{CodeNoLockfile, CodeNoStart, CodeUnpinned}; !slices.Equal(got, want) {
		t.Errorf("warnings = %v, want %v", got, want)
	}

	none, _ := New(Options{ProjectDir: dir, Library: library(t, "", "")})
	if res, err := none.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir}); err != nil || len(res.Resources) != 0 {
		t.Errorf("without detection: %+v, %v", res, err)
	}

	both := project(t, map[string]string{"package.json": "{}", "requirements.txt": ""})
	a, _ = New(Options{ProjectDir: both, Library: library(t, "", ""), Detect: true})
	_, err = a.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: both})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeAmbiguous || !strings.Contains(de.ConfigFragment, "recipe: node") {
		t.Errorf("ambiguous: %v", err)
	}

	for rt, want := range map[*Runtime]domain.Code{
		{ID: "runtime:api", Recipe: "cobol"}: CodeUnknown,
		{ID: "runtime:api", Dir: "api"}:      CodeUndetected,
		{ID: "runtime:api", Recipe: "node", Start: &Command{Run: []string{"node", "${cache}"}}}: CodeInvalidArgument,
	} {
		a, _ := New(Options{ProjectDir: both, Library: library(t, "", ""), Runtimes: []Runtime{*rt}})
		_, err := a.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: both})
		if !errors.As(err, &de) || de.Code != want {
			t.Errorf("%+v: %v, want %s", rt, err, want)
		}
	}
	if _, err := New(Options{Runtimes: []Runtime{{ID: "runtime:api", Dir: "../x"}}}); !errors.As(err, &de) || de.Code != CodeInvalidArgument {
		t.Errorf("dir outside: %v", err)
	}
}

func capture(t *testing.T, a *Adapter, id domain.ResourceID) (contracts.CaptureResult, memory, metadata) {
	t.Helper()
	out := memory{}
	res, err := a.Capture(context.Background(), contracts.CaptureInput{Resource: domain.Resource{ID: id}}, out)
	if err != nil {
		t.Fatal(err)
	}
	b, err := yaml.Marshal(res.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	var m metadata
	if err := yamlstrict.Decode(b, 1<<20, &m); err != nil {
		t.Fatal(err)
	}
	return res, out, m
}

func TestCaptureNode(t *testing.T) {
	dir := project(t, map[string]string{
		"web/package.json":   `{"packageManager": "pnpm@9.1.0", "scripts": {"build": "vite build"}}`,
		"web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
		"web/.nvmrc":         "20\n",
	})
	r := &runner{versions: map[string]string{"node": "20.11.1", "pnpm": "8.0.0"}}
	a, _ := New(Options{ProjectDir: dir, Runner: r, Library: library(t, "", ""), Runtimes: []Runtime{{
		ID: "runtime:web", Required: true, Dir: "web", Start: &Command{Run: []string{"${pm}", "exec", "vite", "preview", "--port", "${port}"}}, Port: 4173,
	}}})
	res, out, m := capture(t, a, "runtime:web")
	env := res.Environment
	if env == nil || env.Dependencies != domain.DependenciesLockfile ||
		!slices.Equal(env.Toolchains, []domain.Toolchain{{Name: "node", Version: "20.11.1", Source: "web/.nvmrc"}}) ||
		!slices.Equal(env.PackageManagers, []domain.PackageManager{{Name: "pnpm", Version: "9.1.0", Lockfile: "web/pnpm-lock.yaml"}}) {
		t.Errorf("environment = %+v", env)
	}
	if !slices.Equal(m.Tools, []string{"node@20.11.1", "pnpm@9.1.0"}) || m.Dir != "web" || m.Recipe != "node" || m.Origin != OriginBuiltin || len(m.SHA256) != 64 {
		t.Errorf("metadata = %+v", m)
	}
	if len(m.Install) != 1 || strings.Join(m.Install[0].Run, " ") != "pnpm install --frozen-lockfile" ||
		len(m.Build) != 1 || strings.Join(m.Build[0].Run, " ") != "pnpm run build" ||
		m.Start == nil || strings.Join(m.Start.Run, " ") != "pnpm exec vite preview --port ${port}" ||
		m.Health == nil || m.Health.Port != 4173 || m.Health.PortEnv != "PORT" || m.Health.HTTP != "/" {
		t.Errorf("commands = %+v %+v %+v %+v", m.Install, m.Build, m.Start, m.Health)
	}
	if data, _ := builtinFS.ReadFile("builtin/node.yaml"); out[recipeArtifact] == nil || !bytes.Equal(out[recipeArtifact].Bytes(), data) {
		t.Error("the recipe is not in the archive")
	}
	if len(res.Warnings) != 0 || len(r.ran) != 0 {
		t.Errorf("warnings %v, ran %v", res.Warnings, r.ran)
	}

	// Yarn 1 has other flags and its cache only during the install; later
	// releases keep reading theirs, in the project.
	for version, want := range map[string]struct{ install, cache string }{
		"1.22.22": {"YARN_ENABLE_NETWORK= yarn install --frozen-lockfile --non-interactive --offline --cache-folder ${cache}", ""},
		"4.19.0":  {"YARN_ENABLE_NETWORK=false yarn install --immutable", ".yarn/cache"},
	} {
		yarn := project(t, map[string]string{"package.json": `{"packageManager": "yarn@` + version + `"}`, "yarn.lock": "", ".nvmrc": "20.11.1"})
		a, _ = New(Options{ProjectDir: yarn, Runner: r, Library: library(t, "", ""), Detect: true, Offline: true})
		_, _, m := capture(t, a, MainID)
		if len(m.Install) != 1 || "YARN_ENABLE_NETWORK="+m.Install[0].Env["YARN_ENABLE_NETWORK"]+" "+strings.Join(m.Install[0].Run, " ") != want.install || m.Cache != want.cache {
			t.Errorf("yarn %s: install %+v, cache %q", version, m.Install, m.Cache)
		}
		if m.Platform != runtime.GOOS+"/"+runtime.GOARCH {
			t.Errorf("yarn %s: platform %q", version, m.Platform)
		}
	}

	// Offline with a package manager the recipe cannot fetch for.
	tiny := project(t, map[string]string{"tiny.yaml": "recipe_version: 1\nid: tiny\nname: Tiny\nrevision: 1\n" +
		"detect: {all_of: [tiny.lock]}\npackage_managers:\n  - {name: tiny, lockfile: tiny.lock, default: true, install: [{run: [tiny, install]}]}\n"})
	a, _ = New(Options{ProjectDir: project(t, map[string]string{"tiny.lock": ""}), Runner: r, Library: library(t, "", tiny), Detect: true, Offline: true})
	_, err := a.Capture(context.Background(), contracts.CaptureInput{Resource: domain.Resource{ID: MainID}}, memory{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeOfflineUnsupported {
		t.Errorf("offline tiny: %v", err)
	}
}

func TestCopyInputs(t *testing.T) {
	dir := project(t, map[string]string{"package.json": "{}", ".yarn/releases/yarn-4.19.0.cjs": "yarn", ".yarn/cache/x.zip": "zip"})
	scratch := t.TempDir()
	if err := copyInputs(dir, scratch, []string{"package.json", ".yarn/releases", ".yarnrc.yml"}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"package.json": "{}", ".yarn/releases/yarn-4.19.0.cjs": "yarn"} {
		if b, err := os.ReadFile(filepath.Join(scratch, filepath.FromSlash(name))); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(scratch, ".yarn", "cache")); err == nil {
		t.Error("copied a directory that is not an input")
	}
	if err := copyInputs(dir, scratch, []string{"../x"}); err == nil {
		t.Error("copied a path outside the project")
	}
}

func TestCopyInputsAnywhere(t *testing.T) {
	dir := project(t, map[string]string{
		"package.json": "root", "packages/app/package.json": "app", "packages/app/index.js": "js",
		"node_modules/x/package.json": "dependency", ".yarn/sdks/package.json": "sdk",
	})
	for _, c := range []struct {
		inputs, want []string
	}{
		{[]string{"**/package.json"}, []string{"package.json", "packages/app/package.json"}},
		{[]string{".", "package.json"}, []string{"package.json", "packages/app/index.js", "packages/app/package.json"}},
	} {
		scratch := t.TempDir()
		if err := copyInputs(dir, scratch, c.inputs); err != nil {
			t.Fatal(err)
		}
		var got []string
		_ = filepath.WalkDir(scratch, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(scratch, p)
				got = append(got, filepath.ToSlash(rel))
			}
			return err
		})
		if !slices.Equal(got, c.want) {
			t.Errorf("%q copied %q, want %q", c.inputs, got, c.want)
		}
	}
}

func TestCapturePythonTools(t *testing.T) {
	dir := project(t, map[string]string{
		"pyproject.toml": "[project]\nrequires-python = \">=3.11\"\n",
		"uv.lock":        "",
		"mise.toml":      "[tools]\nuv = \"0.5.1\"\n",
	})
	r := &runner{versions: map[string]string{"python3": "3.12.4"}}
	a, _ := New(Options{ProjectDir: dir, Runner: r, Library: library(t, "", ""), Detect: true})
	res, _, m := capture(t, a, MainID)
	if !slices.Equal(m.Tools, []string{"python@3.12.4", "uv@0.5.1"}) {
		t.Errorf("tools = %v", m.Tools)
	}
	if env := res.Environment; env.Toolchains[0].Source != "pyproject.toml" || env.PackageManagers[0].Version != "0.5.1" {
		t.Errorf("environment = %+v", env)
	}
	if m.Start != nil || m.Health != nil {
		t.Errorf("python has no start of its own: %+v %+v", m.Start, m.Health)
	}

	// Nothing runs and nothing pins: no version, and a warning.
	a, _ = New(Options{ProjectDir: project(t, map[string]string{"requirements.txt": ""}), Runner: &runner{}, Library: library(t, "", ""), Detect: true})
	res, _, m = capture(t, a, MainID)
	if len(m.Tools) != 0 || len(res.Environment.Toolchains) != 0 ||
		!slices.Equal(codes(res.Warnings), []domain.Code{CodeToolchainMissing, CodeToolchainMissing}) {
		t.Errorf("tools %v, warnings %v", m.Tools, res.Warnings)
	}
}

func TestRestore(t *testing.T) {
	meta := metadata{Recipe: "node", Revision: 1, Origin: OriginBuiltin, SHA256: strings.Repeat("0", 64), Dir: "web",
		Tools:   []string{"node@20.11.1"},
		Install: []command{{Run: []string{"npm", "ci", "--offline", "--cache", "${cache}"}}},
		Build:   []command{{Run: []string{"npm", "run", "build"}, Env: map[string]string{"NODE_ENV": "production"}}},
		Start:   &command{Run: []string{"npm", "start"}},
		Health:  &health{Port: 3000, PortEnv: "PORT", HTTP: "/"},
		Offline: true,
	}
	decode := func(v any) error {
		b, err := yaml.Marshal(meta)
		if err != nil {
			return err
		}
		return yamlstrict.Decode(b, 1<<20, v)
	}
	target := t.TempDir()
	r := &runner{fail: map[string]bool{}}
	a, err := ForRestore(RestoreOptions{Dir: target, State: filepath.Join(target, ".slopack"), Runner: r,
		Metadata: map[domain.ResourceID]func(any) error{MainID: decode}, Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	in := contracts.RestoreInput{Resource: domain.Resource{ID: MainID}}
	cmds, err := a.PlanCommands(context.Background(), in, true)
	want := []string{"mise install node@20.11.1", "(in web) npm ci --offline --cache ${cache}",
		"(in web) NODE_ENV=production npm run build", "start: (in web) PORT=${port} npm start"}
	if err != nil || !slices.Equal(cmds, want) {
		t.Errorf("PlanCommands = %q, %v", cmds, err)
	}
	if cmds, _ := a.PlanCommands(context.Background(), in, false); len(cmds) != 3 {
		t.Errorf("without start: %q", cmds)
	}

	issues, err := a.CheckRestore(context.Background(), in)
	if err != nil || !slices.Equal(codes(issues), []domain.Code{CodeNotIsolated}) {
		t.Errorf("CheckRestore = %v, %v", issues, err)
	}
	r.fail["mise"] = true
	if issues, _ := a.CheckRestore(context.Background(), in); !slices.Equal(codes(issues), []domain.Code{CodeMiseMissing, CodeNotIsolated}) {
		t.Errorf("without mise: %v", issues)
	}
	r.fail["mise"] = false

	// Dependencies fetched for another platform block the restore.
	meta.Platform = "plan9/mips"
	other, err := ForRestore(RestoreOptions{Dir: target, State: filepath.Join(target, ".slopack"), Runner: r,
		Metadata: map[domain.ResourceID]func(any) error{MainID: decode}})
	if err != nil {
		t.Fatal(err)
	}
	if issues, _ := other.CheckRestore(context.Background(), in); !slices.Equal(codes(issues), []domain.Code{CodeOtherPlatform}) {
		t.Errorf("other platform: %v", issues)
	}
	meta.Platform = runtime.GOOS + "/" + runtime.GOARCH
	if same, err := ForRestore(RestoreOptions{Dir: target, State: filepath.Join(target, ".slopack"), Runner: r,
		Metadata: map[domain.ResourceID]func(any) error{MainID: decode}}); err != nil {
		t.Fatal(err)
	} else if issues, _ := same.CheckRestore(context.Background(), in); len(issues) != 0 {
		t.Errorf("this platform: %v", issues)
	}
	meta.Platform = ""
	r.ran = nil

	var deps bytes.Buffer
	cache := project(t, map[string]string{"_cacache/index": "x"})
	if err := writeCache(context.Background(), cache, &deps); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Restore(context.Background(), in, memory{dependenciesArtifact: &deps}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(target, ".slopack", "dependencies", "runtime-main", "_cacache", "index")); err != nil || string(b) != "x" {
		t.Errorf("cache: %q, %v", b, err)
	}
	real, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	wantRan := []string{
		"MISE_YES=1 mise install node@20.11.1",
		"MISE_YES=1 mise exec node@20.11.1 -- npm ci --offline --cache " + filepath.Join(real, ".slopack", "dependencies", "runtime-main"),
		"NODE_ENV=production MISE_YES=1 mise exec node@20.11.1 -- npm run build",
	}
	if len(r.ran) != 3 || r.ran[0] != wantRan[0] || r.ran[1] != wantRan[1] || !strings.HasSuffix(r.ran[2], "mise exec node@20.11.1 -- npm run build") {
		t.Errorf("ran %q\nwant %q", r.ran, wantRan)
	}

	// A cache in the project keeps the files it already holds.
	meta.Cache = ".yarn/cache"
	web := filepath.Join(target, "web")
	write(t, web, map[string]string{".yarn/cache/a.zip": "old"})
	deps.Reset()
	if err := writeCache(context.Background(), project(t, map[string]string{"a.zip": "new", "b.zip": "b"}), &deps); err != nil {
		t.Fatal(err)
	}
	r.ran = nil
	a, err = ForRestore(RestoreOptions{Dir: target, State: filepath.Join(target, ".slopack"), Runner: r,
		Metadata: map[domain.ResourceID]func(any) error{MainID: decode}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Restore(context.Background(), in, memory{dependenciesArtifact: &deps}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.zip": "old", "b.zip": "b"} {
		if b, err := os.ReadFile(filepath.Join(web, ".yarn", "cache", name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	if want := "--cache " + filepath.Join(real, "web", ".yarn", "cache"); len(r.ran) != 3 || !strings.HasSuffix(r.ran[1], want) {
		t.Errorf("ran %q, want %s", r.ran, want)
	}
	meta.Cache = ""

	for name, bad := range map[string]func(*metadata){
		"tool":          func(m *metadata) { m.Tools = []string{"node"} },
		"dir":           func(m *metadata) { m.Dir = "../x" },
		"no command":    func(m *metadata) { m.Build = []command{{}} },
		"variable":      func(m *metadata) { m.Build = []command{{Run: []string{"${pm}"}}} },
		"no health":     func(m *metadata) { m.Health = nil },
		"cache outside": func(m *metadata) { m.Cache = "../x" },
		"cache online":  func(m *metadata) { m.Offline, m.Cache = false, ".yarn/cache" },
		"platform":      func(m *metadata) { m.Platform = "darwin" },
	} {
		m := meta
		bad(&m)
		if err := m.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCache(t *testing.T) {
	src := project(t, map[string]string{"archive-v0/abc/pkg.py": "print(1)", "wheels/pkg.http": "x"})
	if err := os.Symlink("../archive-v0/abc", filepath.Join(src, "wheels", "pkg")); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := writeCache(context.Background(), src, &b); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := extractCache(context.Background(), dst, bytes.NewReader(b.Bytes())); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dst, "wheels", "pkg", "pkg.py")); err != nil || string(got) != "print(1)" {
		t.Errorf("through the link: %q, %v", got, err)
	}

	out := t.TempDir()
	if err := os.Symlink("../../etc", filepath.Join(out, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := writeCache(context.Background(), out, io.Discard); err == nil {
		t.Error("a link outside the cache was written")
	}
	for name, target := range map[string]string{"a": "/etc", "d/b": "../../x"} {
		if inside(name, target) {
			t.Errorf("inside(%q, %q)", name, target)
		}
	}
	if !inside("wheels/pkg", "../archive-v0/abc") {
		t.Error("a link inside was refused")
	}
}
