package recipe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

// metadata is what a restore needs: the commands the snapshot chose from
// the recipe, with the variables only a restore knows, ${port} and
// ${cache}, left in.
type metadata struct {
	Recipe   string `yaml:"recipe"`
	Revision int    `yaml:"revision"`
	Origin   string `yaml:"origin"`
	SHA256   string `yaml:"sha256"`
	Dir      string `yaml:"dir,omitempty"`
	// Tools are what mise installs, as tool@version.
	Tools   []string  `yaml:"tools,omitempty"`
	Install []command `yaml:"install,omitempty"`
	Build   []command `yaml:"build,omitempty"`
	Start   *command  `yaml:"start,omitempty"`
	Health  *health   `yaml:"health,omitempty"`
	// Static is the directory of a static site's files.
	Static  string `yaml:"static,omitempty"`
	Offline bool   `yaml:"offline,omitempty"`
	// Cache is the directory of the project the dependencies go into, or
	// else one of slopack's.
	Cache string `yaml:"cache,omitempty"`
	// Platform is the os/arch the dependencies were fetched for, if they
	// may hold native code.
	Platform string `yaml:"platform,omitempty"`
}

var platformName = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)

type command struct {
	Run []string          `yaml:"run"`
	Env map[string]string `yaml:"env,omitempty"`
}

type health struct {
	Port    int      `yaml:"port"`
	PortEnv string   `yaml:"port_env,omitempty"`
	HTTP    string   `yaml:"http,omitempty"`
	Command *command `yaml:"command,omitempty"`
}

func (m *metadata) validate() error {
	switch {
	case m.Recipe == "" || !identifier.MatchString(m.Recipe):
		return fmt.Errorf("recipe %q is not a recipe id", m.Recipe)
	case m.Dir != "" && !projectFile(m.Dir):
		return fmt.Errorf("dir %q is not a directory of the project", m.Dir)
	case m.Static != "" && m.Static != "." && !projectFile(m.Static):
		return fmt.Errorf("static %q is not a directory of the project", m.Static)
	case m.Cache != "" && (!m.Offline || !projectFile(m.Cache)):
		return fmt.Errorf("cache %q is not a directory of the project", m.Cache)
	case m.Platform != "" && (!m.Offline || !platformName.MatchString(m.Platform)):
		return fmt.Errorf("platform %q is not os/arch", m.Platform)
	}
	for _, t := range m.Tools {
		name, version, ok := strings.Cut(t, "@")
		if !ok || !toolName.MatchString(name) || version == "" || !printable(version) || strings.ContainsAny(version, " @") {
			return fmt.Errorf("tool %q is not tool@version", t)
		}
	}
	all := append(append([]command{}, m.Install...), m.Build...)
	if m.Start != nil {
		all = append(all, *m.Start)
	}
	if m.Health != nil {
		if m.Health.Port < 1 || m.Health.Port > 65535 || m.Health.PortEnv != "" && !variableName.MatchString(m.Health.PortEnv) {
			return fmt.Errorf("health port %d is not valid", m.Health.Port)
		}
		if m.Health.HTTP != "" && (!strings.HasPrefix(m.Health.HTTP, "/") || !printable(m.Health.HTTP)) {
			return fmt.Errorf("health path %q is not valid", m.Health.HTTP)
		}
		if m.Health.Command != nil {
			all = append(all, *m.Health.Command)
		}
	}
	if m.Start != nil && m.Health == nil {
		return fmt.Errorf("a start command needs a health check")
	}
	vars := map[string]bool{"port": true, "cache": true}
	for _, c := range all {
		if err := (Command{Run: c.Run, Env: c.Env}).validate(vars); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	rts, err := a.runtimes()
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	var r *resolved
	for i := range rts {
		if rts[i].ID == in.Resource.ID {
			r = &rts[i]
		}
	}
	if r == nil {
		return contracts.CaptureResult{}, invalidArg(in.Resource.ID, "no runtime %s in this project", in.Resource.ID)
	}
	var res contracts.CaptureResult
	warn := func(code domain.Code, format string, args ...any) {
		res.Warnings = append(res.Warnings, &domain.Error{Code: code, Resource: r.ID, Message: fmt.Sprintf(format, args...)})
	}

	env := &domain.Environment{Dependencies: domain.DependenciesLockfile}
	vars := map[string]string{}
	meta := metadata{Recipe: r.recipe.ID, Revision: r.recipe.Revision, Origin: r.recipe.Origin, SHA256: r.recipe.sum(), Dir: r.Dir}
	toolchains := map[string]bool{}
	for _, t := range r.recipe.Toolchains {
		toolchains[t.Name] = true
		v, src, err := r.toolchainSource(t)
		if err != nil {
			return res, err
		}
		installed := probe(ctx, a.opt.Runner, r.dir, t.Name)
		var version string
		switch {
		case pinned(v):
			version = v
		case installed != "" && (!partialVersion.MatchString(v) || within(installed, v)):
			version = installed
		case partialVersion.MatchString(v):
			version = v
			warn(CodeToolchainMissing, "%s pins %s %s, which does not run here; the snapshot records %s, "+
				"and a restore installs its newest release", src, t.Name, v, v)
		default:
			warn(CodeToolchainMissing, "%s does not run here and no file pins one release, so the snapshot records no version of it; "+
				"a restore uses whatever %s it finds", t.Name, t.Name)
			continue
		}
		env.Toolchains = append(env.Toolchains, domain.Toolchain{Name: t.Name, Version: version, Source: src})
		meta.Tools = append(meta.Tools, t.Name+"@"+version)
		vars["toolchain."+t.Name+".version"] = version
		vars["toolchain."+t.Name+".major"], _, _ = strings.Cut(version, ".")
	}
	if pm := r.pm; pm != nil {
		vars["pm"] = pm.Name
		tool := pm.Tool
		if tool == "" {
			tool = pm.Name
		}
		toolVersion, err := r.toolVersion(ctx, a.opt.Runner, tool)
		if err != nil {
			return res, err
		}
		version := ""
		if pm.Version != nil {
			if version, _, err = pm.Version.read(r.dir); err != nil {
				return res, err
			}
		}
		switch {
		case pinned(version):
		case tool == pm.Name:
			version = toolVersion
		default:
			version = probe(ctx, a.opt.Runner, r.dir, pm.Name)
		}
		if tool == pm.Name && pinned(version) {
			toolVersion = version
		}
		if !toolchains[tool] {
			if toolVersion == "" {
				warn(CodeToolchainMissing, "%s, which %s needs, does not run here and no file pins it, so the snapshot records no version of it", tool, pm.Name)
			} else {
				meta.Tools = append(meta.Tools, tool+"@"+toolVersion)
			}
		}
		lock := ""
		if r.lockfile {
			lock = r.file(pm.Lockfile)
		}
		env.PackageManagers = append(env.PackageManagers, domain.PackageManager{Name: pm.Name, Version: version, Lockfile: lock})

		install, offline := pm.Install, pm.Offline
		if b := pm.Before; b != nil {
			if major, err := strconv.Atoi(strings.SplitN(version, ".", 2)[0]); err == nil && major < b.Version {
				install, offline = b.Install, b.Offline
			}
		}
		if a.opt.Offline {
			if offline == nil {
				return res, &domain.Error{Code: CodeOfflineUnsupported, Resource: r.ID, Message: fmt.Sprintf(
					"recipe %s cannot put the dependencies of %s %s into the archive; take the snapshot without --offline", r.recipe.ID, pm.Name, version)}
			}
			install = offline.Install
			if err := a.fetch(ctx, *r, offline, vars, meta.Tools, out); err != nil {
				return res, err
			}
			meta.Offline, meta.Cache = true, offline.Cache
			env.Dependencies = domain.DependenciesOffline
			if offline.PlatformBound {
				meta.Platform = runtime.GOOS + "/" + runtime.GOARCH
				res.Platforms = append(res.Platforms, domain.PlatformLimit{OS: []string{runtime.GOOS}, Code: CodePlatformBound, Message: fmt.Sprintf(
					"the dependencies of %s in the archive were fetched for %s/%s and may hold native code", r.ID, runtime.GOOS, runtime.GOARCH)})
			}
		}
		if meta.Install, err = r.commands(install, vars); err != nil {
			return res, err
		}
	}
	if b := r.build(); b != nil {
		if meta.Build, err = r.commands([]Command{*b}, vars); err != nil {
			return res, err
		}
	}
	if s := r.start(); s != nil {
		cmds, err := r.commands([]Command{*s}, vars)
		if err != nil {
			return res, err
		}
		if len(cmds) > 0 {
			meta.Start = &cmds[0]
		}
	}
	if h := r.recipe.Health; h != nil && meta.Start != nil {
		meta.Health = &health{Port: h.Port.Default, PortEnv: h.Port.Env}
		if r.Port != 0 {
			meta.Health.Port = r.Port
		}
		if h.HTTP != nil {
			meta.Health.HTTP = h.HTTP.Path
		} else {
			c := command{Run: expandAll(h.Command.Run, vars), Env: expandMap(h.Command.Env, vars)}
			meta.Health.Command = &c
		}
	}
	if s := r.recipe.Static; s != nil {
		meta.Static = s.Dir
	}

	w, err := out.Create(recipeArtifact, false)
	if err != nil {
		return res, err
	}
	if _, err := w.Write(r.recipe.Data); err != nil {
		_ = w.Close()
		return res, err
	}
	if err := w.Close(); err != nil {
		return res, err
	}
	res.Metadata, res.Environment = meta, env
	return res, nil
}

// toolVersion is the version of a tool the project pins in mise.toml or
// .tool-versions, or else the one that runs here.
func (r resolved) toolVersion(ctx context.Context, runner platform.Runner, tool string) (string, error) {
	for _, v := range []Value{
		{File: "mise.toml", Format: "toml", Key: "tools." + tool},
		{File: ".tool-versions", Format: "tool-versions", Key: tool},
	} {
		version, _, err := v.read(r.dir)
		if err != nil {
			return "", err
		}
		if pinned(version) {
			return version, nil
		}
	}
	return probe(ctx, runner, r.dir, tool), nil
}

// commands keeps the commands whose when holds, with the variables the
// snapshot knows replaced.
func (r resolved) commands(list []Command, vars map[string]string) ([]command, error) {
	var out []command
	for _, c := range list {
		if c.When != nil {
			ok, err := c.When.holds(r.dir)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		out = append(out, command{Run: expandAll(c.Run, vars), Env: expandMap(c.Env, vars)})
	}
	return out, nil
}

func expandAll(args []string, vars map[string]string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = expand(a, vars)
	}
	return out
}

func expandMap(m map[string]string, vars map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = expand(v, vars)
	}
	return out
}

// fetch runs the offline fetch commands in a scratch directory that holds
// copies of the inputs, and writes the fetched cache to the archive. The
// project itself is not touched. With mise, the commands run with the
// recorded tools, so that packages with native code match them.
func (a *Adapter) fetch(ctx context.Context, r resolved, o *Offline, vars map[string]string, tools []string, out contracts.ArtifactWriter) error {
	scratch, err := os.MkdirTemp("", "slopack-fetch-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	cache, work := filepath.Join(scratch, "cache"), filepath.Join(scratch, "project")
	for _, d := range []string{cache, work} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
	}
	if err := copyInputs(r.dir, work, o.Inputs); err != nil {
		return err
	}
	fetchVars := map[string]string{"cache": cache}
	for k, v := range vars {
		fetchVars[k] = v
	}
	cmds, err := resolved{dir: work}.commands(o.Fetch, fetchVars)
	if err != nil {
		return err
	}
	mise := len(tools) > 0 && a.opt.Runner.Run(ctx, platform.Command{Path: "mise", Args: []string{"--version"}}) == nil
	for _, c := range cmds {
		cmd := platform.Command{Path: c.Run[0], Args: c.Run[1:], Settings: c.Env, Dir: work}
		if mise {
			cmd.Path, cmd.Args = "mise", slices.Concat([]string{"exec"}, tools, []string{"--"}, c.Run)
			cmd.Settings = miseSettings()
			maps.Copy(cmd.Settings, c.Env)
		}
		if err := a.opt.Runner.Run(ctx, cmd); err != nil {
			return fmt.Errorf("fetching the dependencies of %s: %w", r.ID, err)
		}
	}
	w, err := out.Create(dependenciesArtifact, true)
	if err != nil {
		return err
	}
	if err := writeCache(ctx, cache, w); err != nil {
		_ = w.Close()
		return fmt.Errorf("the dependencies of %s: %w", r.ID, err)
	}
	return w.Close()
}

// skipped are directories the inputs . and **/ do not enter: dependencies
// and caches.
var skipped = []string{".git", ".slopack", ".yarn", "node_modules", ".venv", "venv", "__pycache__", "vendor", ".next", "target"}

// copyInputs copies the offline inputs that exist from dir to scratch: a
// file, the regular files of a directory, such as Yarn's releases, **/name,
// the files of that name anywhere in the project, such as the manifests of
// a workspace, or ., the whole project, for package managers that build it.
func copyInputs(dir, scratch string, inputs []string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	project := root.FS()
	for _, input := range inputs {
		start, base := input, ""
		if name, ok := strings.CutPrefix(input, "**/"); ok {
			start, base = ".", name
		}
		err := fs.WalkDir(project, start, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if start == "." && d.IsDir() && name != "." && slices.Contains(skipped, d.Name()) {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() || base != "" && d.Name() != base {
				return nil
			}
			dst := filepath.Join(scratch, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
			return copyFile(project, name, dst)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(project fs.FS, name, dst string) error {
	src, err := project.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, src); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
