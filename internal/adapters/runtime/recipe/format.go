// Package recipe describes stacks, such as Node.js or Python, in YAML
// recipes that say how to recognize, install, build, start, and
// containerize a project.
package recipe

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/yamlstrict"
)

const (
	CodeInvalid            domain.Code = "recipe.invalid"
	CodeUnsupportedVersion domain.Code = "recipe.unsupported_version"
)

const (
	// Version is the recipe format this slopack reads.
	Version = 1
	// MaxSize bounds a recipe file.
	MaxSize = 64 << 10
)

type Recipe struct {
	RecipeVersion   int              `yaml:"recipe_version"`
	ID              string           `yaml:"id"`
	Name            string           `yaml:"name"`
	Revision        int              `yaml:"revision"`
	Detect          Detect           `yaml:"detect"`
	Toolchains      []Toolchain      `yaml:"toolchains"`
	PackageManagers []PackageManager `yaml:"package_managers"`
	Build           *Command         `yaml:"build"`
	Start           *Command         `yaml:"start"`
	Health          *Health          `yaml:"health"`
	Static          *Static          `yaml:"static"`
	Bindings        []Binding        `yaml:"bindings"`
	Container       *Container       `yaml:"container"`
}

// Detect: the stack is present if every file of AllOf exists, at least one
// of AnyOf if it is set, and none of NoneOf.
type Detect struct {
	AllOf  []string `yaml:"all_of"`
	AnyOf  []string `yaml:"any_of"`
	NoneOf []string `yaml:"none_of"`
}

// Value is read from a project file: its first line without Format, or the
// value at the dotted Key.
type Value struct {
	File   string `yaml:"file"`
	Format string `yaml:"format"`
	Key    string `yaml:"key"`
	Prefix string `yaml:"prefix"`
}

var formats = []string{"", "tool-versions", "line", "json", "toml"}

// Toolchain is a tool named as mise names it. The first source that yields
// a version wins.
type Toolchain struct {
	Name    string  `yaml:"name"`
	Sources []Value `yaml:"sources"`
}

type PackageManager struct {
	Name string `yaml:"name"`
	// Tool is the mise tool that provides the package manager, Name if
	// empty; a toolchain's name means it comes with that toolchain.
	Tool     string    `yaml:"tool"`
	Lockfile string    `yaml:"lockfile"`
	Default  bool      `yaml:"default"`
	Version  *Value    `yaml:"version"`
	Install  []Command `yaml:"install"`
	Offline  *Offline  `yaml:"offline"`
	// Before replaces Install and Offline for older releases, such as
	// Yarn 1, which has other flags and another cache.
	Before *Before `yaml:"before"`
}

// Before applies to the releases whose major version is below Version. An
// unknown release is taken to be newer.
type Before struct {
	Version int       `yaml:"version"`
	Install []Command `yaml:"install"`
	Offline *Offline  `yaml:"offline"`
}

// Offline fetches the dependencies at snapshot, in a scratch directory that
// holds copies of Inputs, files or directories, and installs them at
// restore.
type Offline struct {
	Inputs []string  `yaml:"inputs"`
	Fetch  []Command `yaml:"fetch"`
	// Cache is the directory of the project a restore puts the
	// dependencies into, for package managers that keep reading them after
	// the install, as Yarn's Plug'n'Play does; a directory of slopack's if
	// empty.
	Cache         string    `yaml:"cache"`
	Install       []Command `yaml:"install"`
	PlatformBound bool      `yaml:"platform_bound"`
}

// Command is an argument list, never a shell line.
type Command struct {
	When *Value            `yaml:"when"`
	Run  []string          `yaml:"run"`
	Env  map[string]string `yaml:"env"`
}

type Health struct {
	Port    Port       `yaml:"port"`
	HTTP    *HTTPCheck `yaml:"http"`
	Command *Command   `yaml:"command"`
}

// Port is read from the variable Env, or else is Default.
type Port struct {
	Env     string `yaml:"env"`
	Default int    `yaml:"default"`
}

type HTTPCheck struct {
	Path string `yaml:"path"`
}

// Static is the directory, after the build, that holds the files of a static site.
type Static struct {
	Dir string `yaml:"dir"`
}

type Binding struct {
	Variable string   `yaml:"variable"`
	Engines  []string `yaml:"engines"`
}

type Container struct {
	Dockerfile string `yaml:"dockerfile"`
}

// Parse reads a recipe and checks it.
func Parse(data []byte) (*Recipe, error) {
	var r Recipe
	if err := yamlstrict.Decode(data, MaxSize, &r); err != nil {
		return nil, invalid("%v", err)
	}
	if r.RecipeVersion != Version {
		return nil, &domain.Error{Code: CodeUnsupportedVersion, Message: fmt.Sprintf(
			"recipe_version %d is not supported; this slopack reads version %d", r.RecipeVersion, Version)}
	}
	if err := r.validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalid, Message: "recipe: " + fmt.Sprintf(format, args...)}
}

var (
	identifier   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	toolName     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	reference    = regexp.MustCompile(`\$\{([^}]*)\}`)
)

func (r *Recipe) validate() error {
	switch {
	case !identifier.MatchString(r.ID):
		return invalid("id %q must be lowercase letters, digits, and dashes", r.ID)
	case !printable(r.Name) || r.Revision < 1:
		return invalid("%s: a name and a revision of at least 1 are required", r.ID)
	}
	if err := r.Detect.validate(); err != nil {
		return invalid("%s: detect: %v", r.ID, err)
	}

	vars := map[string]bool{"pm": len(r.PackageManagers) > 0}
	tools := map[string]bool{}
	for _, t := range r.Toolchains {
		if !toolName.MatchString(t.Name) || tools[t.Name] {
			return invalid("%s: toolchain %q is not a tool name or is listed twice", r.ID, t.Name)
		}
		tools[t.Name] = true
		vars["toolchain."+t.Name+".version"], vars["toolchain."+t.Name+".major"] = true, true
		for _, s := range t.Sources {
			if err := s.validate(); err != nil {
				return invalid("%s: toolchain %s: %v", r.ID, t.Name, err)
			}
		}
	}
	if r.Health != nil {
		vars["port"] = true
	}
	if err := r.validatePackageManagers(vars); err != nil {
		return err
	}

	for name, c := range map[string]*Command{"build": r.Build, "start": r.Start} {
		if c != nil {
			if err := c.validate(vars); err != nil {
				return invalid("%s: %s: %v", r.ID, name, err)
			}
		}
	}
	if err := r.validateRunning(vars); err != nil {
		return err
	}
	for _, b := range r.Bindings {
		if !variableName.MatchString(b.Variable) || len(b.Engines) == 0 || slices.ContainsFunc(b.Engines, func(e string) bool { return !identifier.MatchString(e) }) {
			return invalid("%s: binding %q needs a variable name and the engines it leads to", r.ID, b.Variable)
		}
	}
	if c := r.Container; c != nil {
		dockerfile := with(vars, map[string]bool{"install": len(r.PackageManagers) > 0, "build": r.Build != nil, "start": r.Start != nil})
		if strings.TrimSpace(c.Dockerfile) == "" || !utf8.ValidString(c.Dockerfile) {
			return invalid("%s: container: the Dockerfile is empty", r.ID)
		}
		if err := references(c.Dockerfile, dockerfile); err != nil {
			return invalid("%s: container: %v", r.ID, err)
		}
	}
	return nil
}

func (r *Recipe) validatePackageManagers(vars map[string]bool) error {
	names := map[string]bool{}
	defaults := 0
	for _, p := range r.PackageManagers {
		tool := p.Tool
		if tool == "" {
			tool = p.Name
		}
		switch {
		case !toolName.MatchString(p.Name) || names[p.Name]:
			return invalid("%s: package manager %q is not a tool name or is listed twice", r.ID, p.Name)
		case !toolName.MatchString(tool):
			return invalid("%s: package manager %s: tool %q is not a tool name", r.ID, p.Name, tool)
		case !projectFile(p.Lockfile):
			return invalid("%s: package manager %s needs a lock file in the project", r.ID, p.Name)
		case len(p.Install) == 0:
			return invalid("%s: package manager %s needs install commands", r.ID, p.Name)
		}
		names[p.Name] = true
		if p.Default {
			defaults++
		}
		if p.Version != nil {
			if err := p.Version.validate(); err != nil {
				return invalid("%s: package manager %s: version: %v", r.ID, p.Name, err)
			}
		}
		if err := validateInstall(p.Install, p.Offline, vars); err != nil {
			return invalid("%s: package manager %s: %v", r.ID, p.Name, err)
		}
		if b := p.Before; b != nil {
			if b.Version < 1 || len(b.Install) == 0 {
				return invalid("%s: package manager %s: before needs a major version and install commands", r.ID, p.Name)
			}
			if err := validateInstall(b.Install, b.Offline, vars); err != nil {
				return invalid("%s: package manager %s: before: %v", r.ID, p.Name, err)
			}
		}
	}
	if len(r.PackageManagers) > 0 && defaults != 1 {
		return invalid("%s: exactly one package manager must be the default", r.ID)
	}
	return nil
}

func validateInstall(install []Command, o *Offline, vars map[string]bool) error {
	if err := commands(install, vars); err != nil {
		return fmt.Errorf("install: %v", err)
	}
	if o == nil {
		return nil
	}
	if len(o.Inputs) == 0 || slices.ContainsFunc(o.Inputs, func(s string) bool { return !input(s) }) {
		return fmt.Errorf("offline needs its input files")
	}
	if len(o.Fetch) == 0 || len(o.Install) == 0 {
		return fmt.Errorf("offline needs fetch and install commands")
	}
	if o.Cache != "" && !projectFile(o.Cache) {
		return fmt.Errorf("offline: cache %q is not a directory of the project", o.Cache)
	}
	if err := commands(slices.Concat(o.Fetch, o.Install), with(vars, map[string]bool{"cache": true})); err != nil {
		return fmt.Errorf("offline: %v", err)
	}
	return nil
}

// validateRunning checks how the application runs: a static site has
// files to serve; anything else that starts has a health check.
func (r *Recipe) validateRunning(vars map[string]bool) error {
	if r.Static != nil && (r.Start != nil || r.Static.Dir != "." && !projectFile(r.Static.Dir)) {
		return invalid("%s: a static site has a directory in the project, and no start command", r.ID)
	}
	if r.Start != nil && r.Health == nil {
		return invalid("%s: a recipe that starts the application needs a health check", r.ID)
	}
	h := r.Health
	if h == nil {
		return nil
	}
	switch {
	case h.Port.Default < 1 || h.Port.Default > 65535 || h.Port.Env != "" && !variableName.MatchString(h.Port.Env):
		return invalid("%s: health: the port needs a default from 1 to 65535, and its variable a name", r.ID)
	case (h.HTTP == nil) == (h.Command == nil):
		return invalid("%s: health: give either an HTTP path or a command", r.ID)
	case h.HTTP != nil && (!strings.HasPrefix(h.HTTP.Path, "/") || !printable(h.HTTP.Path)):
		return invalid("%s: health: the HTTP path must start with /", r.ID)
	case h.Command != nil:
		if err := h.Command.validate(vars); err != nil {
			return invalid("%s: health: %v", r.ID, err)
		}
	}
	return nil
}

func (d Detect) validate() error {
	if len(d.AllOf) == 0 && len(d.AnyOf) == 0 {
		return fmt.Errorf("all_of or any_of must name a file")
	}
	for _, f := range slices.Concat(d.AllOf, d.AnyOf, d.NoneOf) {
		if !projectFile(f) {
			return fmt.Errorf("%q is not a file of the project", f)
		}
	}
	return nil
}

func (v Value) validate() error {
	switch {
	case !projectFile(v.File):
		return fmt.Errorf("%q is not a file of the project", v.File)
	case !slices.Contains(formats, v.Format):
		return fmt.Errorf("format %q is not one of %q", v.Format, formats[1:])
	case (v.Format == "") != (v.Key == ""):
		return fmt.Errorf("a key goes with a format, and only with one")
	case v.Key != "" && !printable(v.Key), v.Prefix != "" && !printable(v.Prefix):
		return fmt.Errorf("the key and prefix must be printable")
	}
	return nil
}

func commands(list []Command, vars map[string]bool) error {
	for _, c := range list {
		if err := c.validate(vars); err != nil {
			return err
		}
	}
	return nil
}

func (c Command) validate(vars map[string]bool) error {
	if len(c.Run) == 0 || c.Run[0] == "" {
		return fmt.Errorf("a command needs a program to run")
	}
	if c.When != nil {
		if err := c.When.validate(); err != nil {
			return fmt.Errorf("when: %v", err)
		}
	}
	for _, a := range c.Run {
		if !utf8.ValidString(a) || strings.ContainsFunc(a, unicode.IsControl) {
			return fmt.Errorf("argument %q has control characters", a)
		}
		if err := references(a, vars); err != nil {
			return err
		}
	}
	for k, v := range c.Env {
		if !variableName.MatchString(k) || !printable(v) {
			return fmt.Errorf("variable %q needs a name and a printable value", k)
		}
		if err := references(v, vars); err != nil {
			return err
		}
	}
	return nil
}

// references checks that s uses only the variables vars allows.
func references(s string, vars map[string]bool) error {
	for _, m := range reference.FindAllStringSubmatch(s, -1) {
		if !vars[m[1]] {
			return fmt.Errorf("${%s} is not available here", m[1])
		}
	}
	return nil
}

func with(base, extra map[string]bool) map[string]bool {
	out := maps.Clone(base)
	maps.Copy(out, extra)
	return out
}

// projectFile reports whether p is a relative, slash-separated path that
// stays inside the project.
func projectFile(p string) bool {
	if !printable(p) || strings.Contains(p, `\`) {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." {
			return false
		}
	}
	return true
}

// input reports whether p is an offline input: a path of the project, **/
// and a file name, or . for the whole project.
func input(p string) bool {
	if p == "." {
		return true
	}
	if name, ok := strings.CutPrefix(p, "**/"); ok {
		p = name
		if strings.Contains(p, "/") {
			return false
		}
	}
	return projectFile(p) && !strings.Contains(p, "*")
}

func printable(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}
