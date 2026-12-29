package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/adapters/database/mysql"
	"github.com/getslopack/slopack/internal/adapters/database/postgresql"
	"github.com/getslopack/slopack/internal/adapters/database/sqlite"
	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/adapters/runtime/recipe"
	"github.com/getslopack/slopack/internal/adapters/secrets/files"
	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/adapters/source/git"
	"github.com/getslopack/slopack/internal/adapters/storage/dockervolume"
	"github.com/getslopack/slopack/internal/application"
	"github.com/getslopack/slopack/internal/cli"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/registry"
)

// wiring builds the adapters built into slopack.
type wiring struct {
	runner platform.Runner
	// helper overrides the pinned helper image, for tests.
	helper string
	// recipeSandbox overrides the pinned image of the recipe sandbox.
	recipeSandbox string
}

func configError(format string, args ...any) error {
	return &domain.Error{Code: config.CodeInvalid, Message: fmt.Sprintf(format, args...)}
}

func (w wiring) Snapshot(dir string, cfg *config.Config, mode cli.SnapshotMode) (*registry.Registry, []domain.Resource, error) {
	if cfg == nil {
		cfg = &config.Config{}
	}
	var adapters []contracts.Adapter

	var runtimeOpt struct {
		Files             []string `yaml:"files"`
		Profiles          []string `yaml:"profiles"`
		EnvFiles          []string `yaml:"env_files"`
		RebuildableCaches []string `yaml:"rebuildable_caches"`
		Quiesce           struct {
			// Keep are services a quiesced snapshot leaves running.
			Keep []string `yaml:"keep"`
		} `yaml:"quiesce"`
	}
	var runtimes []recipe.Runtime
	if cfg.Runtime != nil {
		switch cfg.Runtime.Adapter {
		case compose.ID:
			if err := cfg.Runtime.Config.Decode(&runtimeOpt); err != nil {
				return nil, nil, configError("runtime.config: %v", err)
			}
		case recipe.ID:
			rt, err := recipeRuntime(recipe.MainID, true, cfg.Runtime.Config)
			if err != nil {
				return nil, nil, configError("runtime.config: %v", err)
			}
			runtimes = append(runtimes, rt)
		default:
			return nil, nil, configError("runtime.adapter %q is not available; this build has %s and %s", cfg.Runtime.Adapter, compose.ID, recipe.ID)
		}
	}
	var declared []domain.Resource
	var databases []string
	servers := map[domain.ResourceID]postgresql.Options{}
	sqlites := map[domain.ResourceID]string{}
	my := map[string]map[domain.ResourceID]mysql.Options{mysql.ID: {}, mysql.MariaID: {}}
	byService := map[string]string{}
	for i, r := range cfg.Resources {
		switch r.Adapter {
		case recipe.ID:
			// The recipe adapter discovers the runtimes it is given.
			rt, err := recipeRuntime(r.ID, *r.Required, r.Config)
			if err != nil {
				return nil, nil, configError("resources[%d].config: %v", i, err)
			}
			runtimes = append(runtimes, rt)
			continue
		case sqlite.ID:
			var opt struct {
				Path string `yaml:"path"`
			}
			if err := r.Config.Decode(&opt); err != nil {
				return nil, nil, configError("resources[%d].config: %v", i, err)
			}
			sqlites[r.ID] = opt.Path
		}
		declared = append(declared, domain.Resource{ID: r.ID, Kind: r.Kind, AdapterID: r.Adapter, Required: *r.Required})
		if r.Adapter == sqlite.ID {
			declared[len(declared)-1].Summary = "SQLite, " + sqlites[r.ID]
		}
		if r.Adapter == mysql.ID || r.Adapter == mysql.MariaID {
			var opt mysql.Options
			if err := r.Config.Decode(&opt); err != nil {
				return nil, nil, configError("resources[%d].config: %v", i, err)
			}
			if _, ok := byService[opt.Service]; ok {
				return nil, nil, configError("duplicate database service %q", opt.Service)
			}
			byService[opt.Service] = r.Adapter
			my[r.Adapter][r.ID] = opt
			declared[len(declared)-1].Summary = r.Adapter + ", logical dump of service " + opt.Service
			databases = append(databases, opt.Service)
			continue
		}
		if r.Adapter != postgresql.ID {
			// Not built in: the planner reports it.
			continue
		}
		var opt struct {
			Service   string            `yaml:"service"`
			Database  string            `yaml:"database"`
			User      string            `yaml:"user"`
			Exclude   []string          `yaml:"exclude"`
			Passwords map[string]string `yaml:"passwords"`
		}
		if err := r.Config.Decode(&opt); err != nil {
			return nil, nil, configError("resources[%d].config: %v", i, err)
		}
		if _, ok := byService[opt.Service]; ok {
			return nil, nil, configError("duplicate database service %q", opt.Service)
		}
		byService[opt.Service] = r.Adapter
		declared[len(declared)-1].Summary = "PostgreSQL, service " + opt.Service
		servers[r.ID] = postgresql.Options{Service: opt.Service, Database: opt.Database, User: opt.User,
			Exclude: opt.Exclude, Passwords: opt.Passwords, Quiesce: mode.Quiesce}
		databases = append(databases, opt.Service)
	}
	opt := compose.Options{ProjectDir: dir, Files: cleanPaths(runtimeOpt.Files), Profiles: runtimeOpt.Profiles, EnvFiles: cleanPaths(runtimeOpt.EnvFiles),
		Detect: cfg.Runtime == nil || cfg.Runtime.Adapter == compose.ID, Runner: w.runner, Databases: databases,
		RebuildableCaches: runtimeOpt.RebuildableCaches,
		SaveImages:        mode.Offline, Quiesce: mode.Quiesce, Keep: runtimeOpt.Quiesce.Keep}
	if len(opt.Files) > 0 {
		opt.From = config.FileName
	}
	if cfg.Runtime != nil && cfg.Runtime.Adapter == recipe.ID && len(mode.ComposeFiles)+len(mode.Profiles)+len(mode.EnvFiles) > 0 {
		return nil, nil, configError("--compose-file, --profile, and --env-file choose a Compose runtime, but %s sets runtime.adapter: %s", config.FileName, recipe.ID)
	}
	if len(mode.ComposeFiles) > 0 {
		opt.Files, opt.From = cleanPaths(projectPaths(dir, mode.ComposeFiles)), "--compose-file"
	}
	if len(mode.Profiles) > 0 {
		opt.Profiles = mode.Profiles
	}
	if len(mode.EnvFiles) > 0 {
		opt.EnvFiles = cleanPaths(projectPaths(dir, mode.EnvFiles))
	}
	c, err := compose.New(opt)
	if err != nil {
		return nil, nil, err
	}
	// Use a single classification for automatic declarations and for
	// resolving the data directories of explicitly configured servers.
	if opt.Detect && (len(cfg.Resources) == 0 || len(byService) > 0) {
		detected, err := c.DatabaseServers(context.Background())
		if err != nil {
			return nil, nil, err
		}
		for _, db := range detected {
			svc := db.Service
			if chosen, ok := byService[svc]; ok && chosen != db.Adapter {
				return nil, nil, configError("service %q runs %s, incompatible with %s", svc, db.Engine, chosen)
			}
			if len(cfg.Resources) == 0 && !db.Uncertain {
				id := domain.ResourceID("database:" + svc)
				declared = append(declared, domain.Resource{ID: id, Kind: domain.KindDatabase, AdapterID: db.Adapter, Required: true,
					Summary: db.Engine + ", service " + svc + ", from the compose file"})
				if db.Adapter == postgresql.ID {
					servers[id] = postgresql.Options{Service: svc, Quiesce: mode.Quiesce}
				} else {
					my[db.Adapter][id] = mysql.Options{Service: svc}
				}
				c.Declare(svc)
			}
			for id, o := range my[db.Adapter] {
				if o.Service == svc {
					o.DataDir = db.DataDir
					o.RequiredSchemas = db.RequiredSchemas
					my[db.Adapter][id] = o
				}
			}
		}
	}
	for _, engine := range []string{mysql.ID, mysql.MariaID} {
		if len(my[engine]) == 0 {
			continue
		}
		a, err := mysql.New(engine, my[engine])
		if err != nil {
			return nil, nil, err
		}
		adapters = append(adapters, a)
	}
	adapters = append(adapters, c)
	if len(servers) > 0 {
		p, err := postgresql.New(servers)
		if err != nil {
			return nil, nil, err
		}
		adapters = append(adapters, p)
	}

	composeFiles, err := c.Files()
	if err != nil {
		return nil, nil, err
	}
	if len(composeFiles) == 0 && len(runtimeOpt.RebuildableCaches) != 0 {
		return nil, nil, configError("rebuildable_caches needs a Compose project with Redis services")
	}
	lib, err := recipes(dir)
	if err != nil {
		return nil, nil, err
	}
	rec, err := recipe.New(recipe.Options{ProjectDir: dir, Runner: w.runner, Library: lib, Runtimes: runtimes,
		Detect: cfg.Runtime == nil && len(composeFiles) == 0, Offline: mode.Offline})
	if err != nil {
		return nil, nil, err
	}
	var sqlitePaths []string
	for _, p := range sqlites {
		sqlitePaths = append(sqlitePaths, p)
	}

	envFiles, err := c.EnvFiles()
	if err != nil {
		return nil, nil, err
	}
	secrets, err := files.New(files.Options{ProjectDir: dir, Files: cfg.Secrets.Files, Extra: envFiles, CheckDatabaseURLs: len(composeFiles) == 0})
	if err != nil {
		return nil, nil, err
	}
	secretPaths, err := secrets.Paths()
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(sqlitePaths)
	owned := slices.Concat(secretPaths, sqlite.Paths(sqlitePaths))
	if err := validateOwners(dir, owned); err != nil {
		return nil, nil, err
	}
	repo := git.New(git.Options{ProjectDir: dir, Runner: w.runner})
	source, err := filesystem.New(filesystem.Options{
		ProjectDir: dir, Exclude: cfg.Source.Exclude, Include: cfg.Source.Include, Required: slices.Concat(composeFiles, cfg.Source.Required),
		Skip: slices.Concat([]string{application.StateDir}, owned), Executable: repo.Executables,
		Captured: func(ctx context.Context) ([]string, error) {
			now, err := secrets.Paths()
			if err != nil {
				return nil, err
			}
			if !slices.Equal(now, secretPaths) {
				return nil, configError("secret files changed after planning the worktree")
			}
			return c.DataMounts(ctx)
		},
	})
	if err != nil {
		return nil, nil, err
	}
	db, err := sqlite.New(sqlite.Options{ProjectDir: dir, Runner: w.runner, Databases: sqlites, Worktree: source.CaptureFilter})
	if err != nil {
		return nil, nil, err
	}
	adapters = append(adapters, rec, db, secrets, source, repo,
		dockervolume.New(dockervolume.Options{Runner: w.runner, Image: w.helper}))

	reg, err := register(adapters)
	return reg, declared, err
}

// Exact slash paths are used for worktree exclusions and restoration. Check
// the spelling of every existing component, including on case-insensitive
// and normalization-insensitive filesystems. Missing SQLite journals are OK.
func validateOwners(dir string, paths []string) error {
	seen := map[string]bool{}
	var owners []os.FileInfo
	listed := map[string]map[string]bool{}
	for _, p := range paths {
		if !platform.LocalPath(p) || p == "." {
			return configError("resource file must be a clean project-relative path")
		}
		first, _, _ := strings.Cut(p, "/")
		if strings.EqualFold(first, application.StateDir) || strings.EqualFold(first, ".git") {
			return configError("resource files cannot use the reserved directory %q", first)
		}
		if seen[p] {
			return configError("multiple resources claim the same file %q", p)
		}
		seen[p] = true
		parent := dir
		var info os.FileInfo
		for _, part := range strings.Split(p, "/") {
			next := filepath.Join(parent, part)
			var err error
			info, err = os.Lstat(next)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return configError("a resource file path contains a symlink")
			}
			if listed[parent] == nil {
				entries, err := os.ReadDir(parent)
				if err != nil {
					return err
				}
				listed[parent] = map[string]bool{}
				for _, entry := range entries {
					listed[parent][entry.Name()] = true
				}
			}
			if !listed[parent][part] {
				return configError("resource path %q must match the name on disk exactly", p)
			}
			parent = next
		}
		if info == nil {
			continue
		}
		if !info.Mode().IsRegular() {
			return configError("resource path %q must be a regular file", p)
		}
		for _, other := range owners {
			if os.SameFile(info, other) {
				return configError("multiple resource paths refer to the same file")
			}
		}
		owners = append(owners, info)
	}
	return nil
}

// projectPaths makes absolute paths from the command line relative to the
// project; relative ones already are.
func projectPaths(dir string, paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = p
		if rel, err := filepath.Rel(dir, p); err == nil && filepath.IsAbs(p) {
			out[i] = rel
		}
	}
	return out
}

// cleanPaths cleans paths relative to the project and writes them with
// forward slashes, as the compose adapter compares them.
func cleanPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, path.Clean(filepath.ToSlash(p)))
	}
	return out
}

// recipeRuntime reads the config of a runtime.recipe runtime.
func recipeRuntime(id domain.ResourceID, required bool, c config.AdapterConfig) (recipe.Runtime, error) {
	var opt struct {
		Recipe string          `yaml:"recipe"`
		Dir    string          `yaml:"dir"`
		Build  *recipe.Command `yaml:"build"`
		Start  *recipe.Command `yaml:"start"`
		Port   int             `yaml:"port"`
	}
	if err := c.Decode(&opt); err != nil {
		return recipe.Runtime{}, err
	}
	return recipe.Runtime{ID: id, Required: required, Recipe: opt.Recipe, Dir: opt.Dir, Build: opt.Build, Start: opt.Start, Port: opt.Port}, nil
}

// recipes loads the built-in recipes, then the user's from
// $XDG_CONFIG_HOME/slopack/recipes or ~/.config/slopack/recipes, then the
// project's from .slopack/recipes.
func recipes(dir string) (*recipe.Library, error) {
	user := os.Getenv("XDG_CONFIG_HOME")
	if user == "" {
		if home, err := os.UserHomeDir(); err == nil {
			user = filepath.Join(home, ".config")
		}
	}
	if user != "" {
		user = filepath.Join(user, "slopack", "recipes")
	}
	return recipe.Load(user, filepath.Join(dir, application.StateDir, "recipes"))
}

func (w wiring) Restore(m *manifest.Manifest, target string) (*registry.Registry, error) {
	return w.restore(m, target, nil, false)
}

// Verify names the sandbox's Compose project at random, so it shares
// nothing with another project, whatever the compose file names it.
func (w wiring) Verify(m *manifest.Manifest, target string, allowNetwork, onHost bool) (*registry.Registry, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	helper := w.helper
	if helper == "" {
		helper = dockervolume.Image
	}
	return w.restore(m, target, &compose.Sandbox{ProjectName: "slopack-verify-" + hex.EncodeToString(b), AllowNetwork: allowNetwork, Helper: helper}, onHost)
}

// restore wires the adapters that restore m into target, or, with sandbox,
// that verify it there; onHost runs recipe runtimes outside the sandbox.
func (w wiring) restore(m *manifest.Manifest, target string, sandbox *compose.Sandbox, onHost bool) (*registry.Registry, error) {
	var adapters []contracts.Adapter
	databases := map[domain.ResourceID]func(any) error{}
	recipes := map[domain.ResourceID]func(any) error{}
	sqlites := map[domain.ResourceID]func(any) error{}
	my := map[string]map[domain.ResourceID]mysql.Options{}
	for _, r := range m.Resources {
		var a contracts.Adapter
		var err error
		switch r.AdapterID {
		case compose.ID:
			if sandbox != nil {
				a, err = compose.ForVerify(target, w.runner, r.AdapterMetadata.Decode, *sandbox)
			} else {
				a, err = compose.ForRestore(target, w.runner, r.AdapterMetadata.Decode)
			}
		case mysql.ID, mysql.MariaID:
			// Register even for newer versions so the planner can report
			// an unsupported payload without decoding unknown metadata.
			if my[r.AdapterID] == nil {
				my[r.AdapterID] = map[domain.ResourceID]mysql.Options{}
			}
			if r.PayloadVersion == 1 {
				if len(r.Artifacts) != 1 || path.Base(r.Artifacts[0].Path) != mysql.Artifact {
					return nil, mysql.InvalidDump(r.ID)
				}
				opt, err := mysql.RestoreOptions(r.ID, r.AdapterID, r.AdapterMetadata.Decode, r.Artifacts[0].SHA256)
				if err != nil {
					return nil, err
				}
				my[r.AdapterID][r.ID] = opt
			}
			continue
		case postgresql.ID:
			// One adapter restores every server.
			databases[r.ID] = r.AdapterMetadata.Decode
			continue
		case recipe.ID:
			recipes[r.ID] = r.AdapterMetadata.Decode
			continue
		case sqlite.ID:
			sqlites[r.ID] = r.AdapterMetadata.Decode
			continue
		case filesystem.ID:
			a, err = filesystem.New(filesystem.Options{ProjectDir: target})
		case files.ID:
			a, err = files.New(files.Options{ProjectDir: target})
		case git.ID:
			a = git.New(git.Options{ProjectDir: target, Runner: w.runner})
		case dockervolume.ID:
			// One adapter restores every volume.
			if slices.ContainsFunc(adapters, func(a contracts.Adapter) bool { return a.Descriptor().ID == dockervolume.ID }) {
				continue
			}
			a = dockervolume.New(dockervolume.Options{Runner: w.runner, Image: w.helper})
		default:
			// Not built in: the planner reports it.
			continue
		}
		if err != nil {
			return nil, err
		}
		adapters = append(adapters, a)
	}
	for _, engine := range []string{mysql.ID, mysql.MariaID} {
		if my[engine] == nil {
			continue
		}
		a, err := mysql.New(engine, my[engine])
		if err != nil {
			return nil, err
		}
		adapters = append(adapters, a)
	}
	if len(databases) > 0 {
		p, err := postgresql.ForRestore(databases)
		if err != nil {
			return nil, err
		}
		adapters = append(adapters, p)
	}
	if len(recipes) > 0 {
		runner, ok := w.runner.(recipe.Process)
		if !ok {
			return nil, fmt.Errorf("the runner cannot start an application")
		}
		opt := recipe.RestoreOptions{Dir: target, State: filepath.Join(target, application.StateDir),
			Runner: runner, Metadata: recipes, Verify: sandbox != nil}
		if sandbox != nil && !onHost {
			image := w.recipeSandbox
			if image == "" {
				image = recipe.SandboxImage
			}
			opt.Sandbox = &recipe.Sandbox{Name: sandbox.ProjectName, Image: image, AllowNetwork: sandbox.AllowNetwork}
		}
		r, err := recipe.ForRestore(opt)
		if err != nil {
			return nil, err
		}
		adapters = append(adapters, r)
	}
	if len(sqlites) > 0 {
		adapters = append(adapters, sqlite.ForRestore(target, w.runner, sqlites))
	}
	return register(adapters)
}

func register(adapters []contracts.Adapter) (*registry.Registry, error) {
	reg := registry.New()
	for _, a := range adapters {
		if err := reg.Register(a); err != nil {
			return nil, err
		}
	}
	return reg, nil
}
