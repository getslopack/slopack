package compose

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeStackMismatch domain.Code = "compose.stack_mismatch"
	CodeOutside       domain.Code = "compose.outside_project"
	CodeStartCommand  domain.Code = "compose.start_command"
)

// overrideFiles are the files Compose merges into a default file, in its
// order; it takes the first that exists.
var overrideFiles = []string{"compose.override.yml", "compose.override.yaml", "docker-compose.override.yml", "docker-compose.override.yaml"}

// candidate matches the compose files of an environment, such as
// docker-compose.prod.yml, which Compose never reads by default.
var candidate = regexp.MustCompile(`^(docker-)?compose[.-].+\.ya?ml$`)

var profileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// Selection is how the project runs under Compose.
type Selection struct {
	// Files and EnvFiles are relative to the project.
	Files       []string
	Profiles    []string
	EnvFiles    []string
	ProjectName string
	// From says where the files came from, for people: the running stack,
	// the command line, the config, COMPOSE_FILE, or empty for the defaults
	// of Compose.
	From string
}

// override returns s with the fields set in o.
func (s Selection) override(o Selection) Selection {
	if len(o.Files) > 0 {
		s.Files, s.From = o.Files, o.From
	}
	if len(o.Profiles) > 0 {
		s.Profiles = o.Profiles
	}
	if len(o.EnvFiles) > 0 {
		s.EnvFiles = o.EnvFiles
	}
	if o.ProjectName != "" {
		s.ProjectName = o.ProjectName
	}
	return s
}

// String describes the selection, such as "compose.yaml + compose.prod.yaml,
// env file .env.prod, profile debug, from the running stack".
func (s Selection) String() string {
	parts := []string{strings.Join(s.Files, " + ")}
	if len(s.EnvFiles) > 0 {
		parts = append(parts, "env file "+strings.Join(s.EnvFiles, ", "))
	}
	switch len(s.Profiles) {
	case 0:
	case 1:
		parts = append(parts, "profile "+s.Profiles[0])
	default:
		parts = append(parts, "profiles "+strings.Join(s.Profiles, ", "))
	}
	if s.From != "" {
		parts = append(parts, "from "+s.From)
	}
	return strings.Join(parts, ", ")
}

// args are the arguments of docker compose that select s in dir.
func (s Selection) args(dir string) []string {
	args := []string{"compose", "--project-directory", dir}
	for _, f := range s.Files {
		args = append(args, "-f", filepath.Join(dir, f))
	}
	for _, f := range s.EnvFiles {
		args = append(args, "--env-file", filepath.Join(dir, f))
	}
	for _, p := range s.Profiles {
		args = append(args, "--profile", p)
	}
	if s.ProjectName != "" {
		args = append(args, "-p", s.ProjectName)
	}
	return args
}

// command is the docker compose command, run in the project, that starts s.
func (s Selection) command() string {
	args := []string{"docker", "compose"}
	for _, f := range s.Files {
		args = append(args, "-f", f)
	}
	for _, f := range s.EnvFiles {
		args = append(args, "--env-file", f)
	}
	for _, p := range s.Profiles {
		args = append(args, "--profile", p)
	}
	return strings.Join(append(args, "up", "--detach"), " ")
}

// flags are the slopack flags that choose s, for messages.
func (s Selection) flags() string {
	var b strings.Builder
	for _, f := range s.Files {
		fmt.Fprintf(&b, " --compose-file %s", f)
	}
	for _, f := range s.EnvFiles {
		fmt.Fprintf(&b, " --env-file %s", f)
	}
	for _, p := range s.Profiles {
		fmt.Fprintf(&b, " --profile %s", p)
	}
	return strings.TrimSpace(b.String())
}

// fragment is the .slopack.yaml that chooses s.
func (s Selection) fragment() string {
	frag := fmt.Sprintf("runtime:\n  adapter: %s\n  config:\n    files: [%s]\n", ID, strings.Join(s.Files, ", "))
	if len(s.EnvFiles) > 0 {
		frag += fmt.Sprintf("    env_files: [%s]\n", strings.Join(s.EnvFiles, ", "))
	}
	if len(s.Profiles) > 0 {
		frag += fmt.Sprintf("    profiles: [%s]\n", strings.Join(s.Profiles, ", "))
	}
	return frag
}

// selection returns how the project runs, found once it is found. A restore
// asks before and after it writes the files, so a failure is not kept.
func (c *Compose) selection() (Selection, error) {
	c.selectionMu.Lock()
	defer c.selectionMu.Unlock()
	if c.resolved {
		return c.sel, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sel, warnings, err := c.resolve(ctx)
	if err != nil {
		return Selection{}, err
	}
	c.sel, c.selWarnings, c.resolved = sel, warnings, true
	return sel, nil
}

// resolve finds how the project runs. What Options name wins; with Detect,
// the rest comes from the stack of the project that runs, and without one
// from the rules of Compose.
func (c *Compose) resolve(ctx context.Context) (Selection, []error, error) {
	dir := c.opt.ProjectDir
	given := Selection{Files: c.opt.Files, Profiles: c.opt.Profiles, EnvFiles: c.opt.EnvFiles, ProjectName: c.opt.ProjectName, From: c.opt.From}
	for _, f := range slices.Concat(given.Files, given.EnvFiles) {
		if info, err := os.Lstat(filepath.Join(dir, f)); err != nil || !info.Mode().IsRegular() {
			return Selection{}, nil, invalid("%q is not a regular file in the project", f)
		}
	}
	if !c.opt.Detect {
		if len(given.Files) > 0 {
			return given, nil, nil
		}
		files, err := defaults(dir)
		given.Files = files
		return given, nil, err
	}

	stacks := c.stacks(ctx)
	if len(given.Files) > 0 {
		var match []stack
		for _, s := range stacks {
			if slices.Equal(s.Files, given.Files) {
				match = append(match, s)
			}
		}
		switch {
		case len(match) == 1:
			sel, err := c.fromStack(ctx, match[0])
			return sel.override(given), nil, err
		case len(match) > 1:
			return Selection{}, nil, &domain.Error{Code: CodeAmbiguousFiles, Resource: resourceID, Message: fmt.Sprintf(
				"Compose runs these files as several projects, %s; stop all but one", projectNames(match))}
		case len(stacks) > 0:
			return given, []error{&domain.Error{Code: CodeStackMismatch, Resource: resourceID, Message: fmt.Sprintf(
				"Compose runs this project with %s, not with the chosen %s; the snapshot takes the configuration of the chosen files, "+
					"which may not match the data of the services that run; to take the running stack, pass%s",
				stacks[0].Selection, strings.Join(given.Files, " + "), " "+stacks[0].flags())}}, nil
		}
		return given, nil, nil
	}
	switch len(stacks) {
	case 0:
	case 1:
		sel, err := c.fromStack(ctx, stacks[0])
		return sel.override(given), nil, err
	default:
		var choices []string
		for _, s := range stacks {
			choices = append(choices, fmt.Sprintf("%s (%s)", s.flags(), s.ProjectName))
		}
		return Selection{}, nil, &domain.Error{Code: CodeAmbiguousFiles, Resource: resourceID, Message: fmt.Sprintf(
			"Compose runs this project as several projects; choose one by passing to inspect and snapshot one of: %s",
			strings.Join(choices, "; ")), ConfigFragment: stacks[0].fragment()}
	}

	sel, err := c.composeRules(dir, given.EnvFiles)
	return sel.override(given), nil, err
}

// composeRules are the files and profiles docker compose would use in dir
// with no flags: COMPOSE_FILE and COMPOSE_PROFILES from the environment, or
// from the env file, then the default file and its override. Compose reads
// the rest of the env file itself.
func (c *Compose) composeRules(dir string, envFiles []string) (Selection, error) {
	vars := map[string]string{}
	if len(envFiles) == 0 {
		envFiles = []string{".env"}
	}
	for _, f := range envFiles {
		dotenv(filepath.Join(dir, f), vars)
	}
	lookup := func(name string) string {
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return vars[name]
	}
	var sel Selection
	if v := os.Getenv("COMPOSE_PROFILES"); v != "" {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				sel.Profiles = append(sel.Profiles, p)
			}
		}
	}
	files := lookup("COMPOSE_FILE")
	if files == "" {
		var err error
		sel.Files, err = defaults(dir)
		return sel, err
	}
	sep := lookup("COMPOSE_PATH_SEPARATOR")
	if sep == "" {
		sep = string(os.PathListSeparator)
	}
	for f := range strings.SplitSeq(files, sep) {
		rel, err := inProject(dir, dir, f)
		if err != nil {
			return Selection{}, err
		}
		sel.Files = append(sel.Files, rel)
	}
	sel.From = "COMPOSE_FILE"
	return sel, nil
}

// defaults are the files docker compose reads in dir with no flags and no
// COMPOSE_FILE: the default file and the first override file. Several
// default files, or none but files of environments, are ambiguous.
func defaults(dir string) ([]string, error) {
	var found []string
	for _, f := range defaultFiles {
		if regular(filepath.Join(dir, f)) {
			found = append(found, f)
		}
	}
	if len(found) > 1 {
		return nil, &domain.Error{Code: CodeAmbiguousFiles, Resource: resourceID, Message: fmt.Sprintf(
			"found %s; choose with --compose-file, such as --compose-file %s, or name the compose files in .slopack.yaml under runtime.config.files",
			strings.Join(found, ", "), found[0]),
			ConfigFragment: Selection{Files: found[:1]}.fragment()}
	}
	if len(found) == 1 {
		for _, f := range overrideFiles {
			if regular(filepath.Join(dir, f)) {
				return append(found, f), nil
			}
		}
		return found, nil
	}
	entries, _ := os.ReadDir(dir)
	var envs []string
	for _, e := range entries {
		if candidate.MatchString(e.Name()) && !slices.Contains(overrideFiles, e.Name()) && e.Type().IsRegular() {
			envs = append(envs, e.Name())
		}
	}
	if len(envs) > 0 {
		return nil, &domain.Error{Code: CodeAmbiguousFiles, Resource: resourceID, Message: fmt.Sprintf(
			"found %s, and no compose file that Compose reads by default; choose with --compose-file, such as --compose-file %s, "+
				"or name the compose files in .slopack.yaml under runtime.config.files",
			strings.Join(envs, ", "), envs[len(envs)-1]),
			ConfigFragment: Selection{Files: envs[len(envs)-1:]}.fragment()}
	}
	return nil, nil
}

func regular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// dotenv adds the variables of an env file to vars. It reads the plain
// NAME=value lines that COMPOSE_FILE and its kin are written in.
func dotenv(path string, vars map[string]string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimPrefix(strings.TrimSpace(s.Text()), "export ")
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		vars[strings.TrimSpace(name)] = value
	}
}

// inProject returns path, absolute or relative to base, relative to dir,
// if it is inside dir.
func inProject(dir, base, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", &domain.Error{Code: CodeOutside, Resource: resourceID, Message: fmt.Sprintf(
			"Compose reads %s, which is outside the project, so the snapshot cannot keep it; move it into the project", path)}
	}
	return filepath.ToSlash(rel), nil
}

// stack is a Compose project that runs from the project directory.
type stack struct {
	Selection
	services []string
	err      error
}

// stacks are the Compose projects with containers running from the project
// directory, by the labels Compose gives their containers. Without Docker
// there are none.
func (c *Compose) stacks(ctx context.Context) []stack {
	root, err := realPath(c.opt.ProjectDir)
	if err != nil || c.opt.Runner == nil {
		return nil
	}
	var ids bytes.Buffer
	if err := c.opt.Runner.Run(ctx, platform.Command{Path: "docker", Stdout: &ids,
		Args: []string{"ps", "--quiet", "--filter", "label=com.docker.compose.project.working_dir"}}); err != nil {
		return nil
	}
	if len(strings.Fields(ids.String())) == 0 {
		return nil
	}
	var labels bytes.Buffer
	args := append([]string{"inspect", "--format", "{{json .Config.Labels}}"}, strings.Fields(ids.String())...)
	if err := c.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: args, Stdout: &labels}); err != nil {
		return nil
	}
	byName := map[string]*stack{}
	var out []*stack
	dec := json.NewDecoder(&labels)
	for {
		var l map[string]string
		if dec.Decode(&l) != nil {
			break
		}
		wd := l["com.docker.compose.project.working_dir"]
		if real, err := realPath(wd); err != nil || real != root {
			continue
		}
		name := l["com.docker.compose.project"]
		s := byName[name]
		if s == nil {
			s = &stack{Selection: Selection{ProjectName: name, From: "the running stack"}}
			s.Files, s.err = splitPaths(wd, l["com.docker.compose.project.config_files"])
			if s.err == nil {
				s.EnvFiles, s.err = splitPaths(wd, l["com.docker.compose.project.environment_file"])
			}
			if !projectName.MatchString(name) || len(s.Files) == 0 && s.err == nil {
				continue
			}
			byName[name] = s
			out = append(out, s)
		}
		s.services = append(s.services, l["com.docker.compose.service"])
	}
	stacks := make([]stack, len(out))
	for i, s := range out {
		stacks[i] = *s
	}
	slices.SortFunc(stacks, func(a, b stack) int { return strings.Compare(a.ProjectName, b.ProjectName) })
	return stacks
}

// splitPaths splits the comma-separated paths of a label into paths
// relative to wd, the project directory as Compose names it.
func splitPaths(wd, list string) ([]string, error) {
	var out []string
	for p := range strings.SplitSeq(list, ",") {
		if p == "" {
			continue
		}
		rel, err := inProject(wd, wd, p)
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, nil
}

func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if runtime.GOOS == "windows" {
		real = strings.ToLower(real)
	}
	return real, err
}

// fromStack is the selection of a running stack, with the profiles that
// enable the services it runs.
func (c *Compose) fromStack(ctx context.Context, s stack) (Selection, error) {
	if s.err != nil {
		return Selection{}, s.err
	}
	all := s.Selection
	all.Profiles = []string{"*"}
	var cfg bytes.Buffer
	cmd := platform.Command{Path: "docker", Stdout: &cfg, Args: append(all.args(c.opt.ProjectDir), "config", "--no-interpolate", "--format", "json")}
	if err := c.opt.Runner.Run(ctx, cmd); err != nil {
		return Selection{}, configCommandError(err)
	}
	var parsed struct {
		Services map[string]struct {
			Profiles []string `json:"profiles"`
		} `json:"services"`
	}
	if err := json.Unmarshal(cfg.Bytes(), &parsed); err != nil {
		return Selection{}, invalid("cannot read the compose configuration: %v", err)
	}
	sel := s.Selection
	for _, svc := range slices.Sorted(slices.Values(s.services)) {
		profiles := parsed.Services[svc].Profiles
		if len(profiles) > 0 && !slices.ContainsFunc(profiles, func(p string) bool { return slices.Contains(sel.Profiles, p) }) {
			sel.Profiles = append(sel.Profiles, profiles[0])
		}
	}
	return sel, nil
}

// startCommand warns when docker compose up alone, in the restored project,
// would not run it as it was captured.
func (c *Compose) startCommand(meta Metadata) error {
	if c.sandbox != nil {
		return nil
	}
	plain, err := c.composeRules(c.opt.ProjectDir, nil)
	if err == nil && slices.Equal(plain.Files, meta.Files) && slices.Equal(plain.Profiles, meta.Profiles) && len(meta.EnvFiles) == 0 {
		return nil
	}
	captured := Selection{Files: meta.Files, Profiles: meta.Profiles, EnvFiles: meta.EnvFiles}
	return &domain.Error{Code: CodeStartCommand, Resource: resourceID, Message: fmt.Sprintf(
		"docker compose up alone would not run the project as it was captured; start it with: %s", captured.command())}
}

func projectNames(stacks []stack) string {
	var names []string
	for _, s := range stacks {
		names = append(names, s.ProjectName)
	}
	return strings.Join(names, ", ")
}
