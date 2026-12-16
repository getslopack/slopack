package recipe

import (
	"context"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const ID = "runtime.recipe"

const (
	CodeUnknown            domain.Code = "recipe.unknown"
	CodeUndetected         domain.Code = "recipe.undetected"
	CodeAmbiguous          domain.Code = "recipe.ambiguous"
	CodeNoLockfile         domain.Code = "recipe.no_lockfile"
	CodeUnpinned           domain.Code = "recipe.unpinned_version"
	CodeToolchainMissing   domain.Code = "recipe.toolchain_missing"
	CodeNoStart            domain.Code = "recipe.no_start"
	CodeOfflineUnsupported domain.Code = "recipe.offline_unsupported"
	CodePlatformBound      domain.Code = "recipe.platform_bound"
	CodeOtherPlatform      domain.Code = "recipe.other_platform"
	CodeMiseMissing        domain.Code = "recipe.mise_missing"
	CodeNotIsolated        domain.Code = "recipe.not_isolated"
	CodePortInUse          domain.Code = "recipe.port_in_use"
	CodeNotHealthy         domain.Code = "recipe.not_healthy"
	CodeInvalidArgument    domain.Code = "recipe.invalid_argument"
)

// MainID is the runtime a project without Compose gets from detection.
const MainID domain.ResourceID = "runtime:main"

const (
	recipeArtifact       = "recipe.yaml"
	dependenciesArtifact = "dependencies.tar"
)

// Runtime is a runtime of the project: declared in .slopack.yaml, or the
// one detection finds.
type Runtime struct {
	ID       domain.ResourceID
	Required bool
	// Recipe is the id of the recipe; empty detects it.
	Recipe string
	// Dir is the runtime's directory in the project, slash-separated;
	// empty for the project itself.
	Dir string
	// Build and Start replace the recipe's; Port its health port.
	Build, Start *Command
	Port         int
}

type Options struct {
	ProjectDir string
	Runner     platform.Runner
	Library    *Library
	// Runtimes are those the config declares.
	Runtimes []Runtime
	// Detect looks for a stack in the project when no runtime is declared
	// and the project has no other runtime, such as Compose.
	Detect bool
	// Offline puts the dependencies into the snapshot.
	Offline bool
}

// Adapter captures runtimes described by recipes. A restore uses
// ForRestore or ForVerify instead.
type Adapter struct {
	opt Options
	rs  *restoreState
}

func New(opt Options) (*Adapter, error) {
	for _, rt := range opt.Runtimes {
		if rt.Dir != "" && !projectFile(rt.Dir) {
			return nil, invalidArg(rt.ID, "dir %q must be a directory inside the project", rt.Dir)
		}
		if rt.Port < 0 || rt.Port > 65535 {
			return nil, invalidArg(rt.ID, "port %d is not a port", rt.Port)
		}
	}
	return &Adapter{opt: opt}, nil
}

func invalidArg(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Resource: id, Message: fmt.Sprintf(format, args...)}
}

func (a *Adapter) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhasePreflight, domain.PhaseCapture, domain.PhasePrepareRuntime,
		domain.PhaseImportData, domain.PhaseStartApp, domain.PhaseCheck, domain.PhaseCleanup,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindRuntime, PayloadVersion: 1, Capabilities: caps}
}

// resolved is a runtime with its recipe and package manager chosen.
type resolved struct {
	Runtime
	recipe Loaded
	// dir is the runtime's directory on this machine.
	dir string
	pm  *PackageManager
	// lockfile is set if the package manager's lock file exists.
	lockfile bool
}

// runtimes are the declared runtimes, or the detected one.
func (a *Adapter) runtimes() ([]resolved, error) {
	list := a.opt.Runtimes
	if len(list) == 0 && a.opt.Detect {
		found, err := a.opt.Library.Detect(a.opt.ProjectDir)
		if err != nil || len(found) == 0 {
			return nil, err
		}
		list = []Runtime{{ID: MainID, Required: true}}
	}
	out := make([]resolved, 0, len(list))
	for _, rt := range list {
		r, err := a.resolve(rt)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (a *Adapter) resolve(rt Runtime) (resolved, error) {
	r := resolved{Runtime: rt, dir: filepath.Join(a.opt.ProjectDir, filepath.FromSlash(rt.Dir))}
	if rt.Recipe != "" {
		l, ok := a.opt.Library.Get(rt.Recipe)
		if !ok {
			return r, &domain.Error{Code: CodeUnknown, Resource: rt.ID, Message: fmt.Sprintf(
				"no recipe has the id %q; slopack has %s", rt.Recipe, strings.Join(a.opt.Library.IDs(), ", "))}
		}
		r.recipe = l
	} else {
		found, err := a.opt.Library.Detect(r.dir)
		if err != nil {
			return r, err
		}
		switch len(found) {
		case 0:
			return r, &domain.Error{Code: CodeUndetected, Resource: rt.ID, Message: fmt.Sprintf(
				"no recipe recognizes the stack in %s; name one with recipe: (%s)", r.where(), strings.Join(a.opt.Library.IDs(), ", "))}
		case 1:
			r.recipe = found[0]
		default:
			ids := make([]string, len(found))
			for i, f := range found {
				ids[i] = f.ID
			}
			return r, &domain.Error{Code: CodeAmbiguous, Resource: rt.ID, Message: fmt.Sprintf(
				"%s matches the recipes %s; name the one to use in .slopack.yaml", r.where(), strings.Join(ids, ", ")),
				ConfigFragment: fmt.Sprintf("runtime:\n  adapter: %s\n  config:\n    recipe: %s\n", ID, ids[0])}
		}
	}
	vars := r.vars()
	for name, c := range map[string]*Command{"build": rt.Build, "start": rt.Start} {
		if c == nil {
			continue
		}
		if err := c.validate(vars); err != nil {
			return r, invalidArg(rt.ID, "%s: %v", name, err)
		}
	}
	if rt.Start != nil && r.recipe.Health == nil {
		return r, invalidArg(rt.ID, "recipe %s has no health check, so a start command cannot be checked", r.recipe.ID)
	}
	for i := range r.recipe.PackageManagers {
		pm := &r.recipe.PackageManagers[i]
		ok, err := Value{File: pm.Lockfile}.holds(r.dir)
		if err != nil {
			return r, err
		}
		if ok {
			r.pm, r.lockfile = pm, true
			break
		}
	}
	if r.pm == nil {
		for i := range r.recipe.PackageManagers {
			if pm := &r.recipe.PackageManagers[i]; pm.Default {
				r.pm = pm
			}
		}
	}
	return r, nil
}

func (r resolved) where() string {
	if r.Dir == "" {
		return "the project"
	}
	return r.Dir
}

// file is a file of the runtime as a path of the project.
func (r resolved) file(name string) string { return path.Join(r.Dir, name) }

// vars are the variables the runtime's commands may use.
func (r resolved) vars() map[string]bool {
	vars := map[string]bool{"pm": len(r.recipe.PackageManagers) > 0, "port": r.recipe.Health != nil}
	for _, t := range r.recipe.Toolchains {
		vars["toolchain."+t.Name+".version"], vars["toolchain."+t.Name+".major"] = true, true
	}
	return vars
}

func (r resolved) start() *Command {
	if r.Start != nil {
		return r.Start
	}
	return r.recipe.Start
}

func (r resolved) build() *Command {
	if r.Build != nil {
		return r.Build
	}
	return r.recipe.Build
}

func (r resolved) summary() string {
	s := r.recipe.Name
	if r.pm != nil {
		s += ", " + r.pm.Name
	}
	if r.Dir != "" {
		s += ", in " + r.Dir
	}
	return s
}

// Discover returns the runtimes, with warnings about what their files
// leave unpinned. It runs no program.
func (a *Adapter) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	rts, err := a.runtimes()
	if err != nil {
		return contracts.DiscoveryResult{}, err
	}
	var res contracts.DiscoveryResult
	for _, r := range rts {
		res.Resources = append(res.Resources, domain.Resource{ID: r.ID, Kind: domain.KindRuntime, AdapterID: ID,
			Required: r.Required, Summary: r.summary()})
		warn := func(code domain.Code, format string, args ...any) {
			res.Warnings = append(res.Warnings, &domain.Error{Code: code, Resource: r.ID, Message: fmt.Sprintf(format, args...)})
		}
		if r.pm != nil && !r.lockfile {
			warn(CodeNoLockfile, "%s has no lock file (%s), so a restore installs the newest dependencies its manifest allows, "+
				"not the ones it runs with now", r.where(), r.file(r.pm.Lockfile))
		}
		for _, t := range r.recipe.Toolchains {
			v, src, err := r.toolchainSource(t)
			if err != nil {
				return contracts.DiscoveryResult{}, err
			}
			switch {
			case v == "":
				warn(CodeUnpinned, "no file pins the version of %s; the snapshot records the version on this machine", t.Name)
			case !pinned(v):
				warn(CodeUnpinned, "%s gives %s %q, which is not one release; the snapshot records the version on this machine", src, t.Name, v)
			}
		}
		starts := false
		if c := r.start(); c != nil {
			if starts = c.When == nil; !starts {
				if starts, err = c.When.holds(r.dir); err != nil {
					return contracts.DiscoveryResult{}, err
				}
			}
		}
		if !starts && r.recipe.Static == nil {
			warn(CodeNoStart, "%s has no start command, so restore --start and verify only install and build it; "+
				"add start: to the runtime's config to run it", r.where())
		}
	}
	return res, nil
}

// toolchainSource returns the version the first source yields, and the
// project file it came from.
func (r resolved) toolchainSource(t Toolchain) (string, string, error) {
	for _, s := range t.Sources {
		v, _, err := s.read(r.dir)
		if err != nil {
			return "", "", err
		}
		if v != "" {
			return v, r.file(s.File), nil
		}
	}
	return "", "", nil
}

// expand replaces the variables of s.
func expand(s string, vars map[string]string) string {
	return reference.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vars[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// shellWords writes a command for people, quoting what needs it.
func shellWords(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if a == "" || strings.ContainsFunc(a, func(r rune) bool { return r <= ' ' || strings.ContainsRune(`"'\$*?;&|<>()`+"`", r) }) &&
			!strings.HasPrefix(a, "${") {
			out[i] = strconv.Quote(a)
		}
	}
	return strings.Join(out, " ")
}

func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }
