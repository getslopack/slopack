package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/getslopack/slopack/internal/adapters/database/postgresql"
	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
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
		Files   []string `yaml:"files"`
		Quiesce struct {
			// Keep are services a quiesced snapshot leaves running.
			Keep []string `yaml:"keep"`
		} `yaml:"quiesce"`
	}
	if cfg.Runtime != nil {
		if cfg.Runtime.Adapter != compose.ID {
			return nil, nil, configError("runtime.adapter %q is not available; this build has %s", cfg.Runtime.Adapter, compose.ID)
		}
		if err := cfg.Runtime.Config.Decode(&runtimeOpt); err != nil {
			return nil, nil, configError("runtime.config: %v", err)
		}
	}
	var declared []domain.Resource
	var databases []string
	servers := map[domain.ResourceID]postgresql.Options{}
	for i, r := range cfg.Resources {
		declared = append(declared, domain.Resource{ID: r.ID, Kind: r.Kind, AdapterID: r.Adapter, Required: *r.Required})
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
		servers[r.ID] = postgresql.Options{Service: opt.Service, Database: opt.Database, User: opt.User,
			Exclude: opt.Exclude, Passwords: opt.Passwords}
		databases = append(databases, opt.Service)
	}
	if len(servers) > 0 {
		p, err := postgresql.New(servers)
		if err != nil {
			return nil, nil, err
		}
		adapters = append(adapters, p)
	}
	c, err := compose.New(compose.Options{ProjectDir: dir, Files: runtimeOpt.Files, Runner: w.runner, Databases: databases,
		SaveImages: mode.Offline, Quiesce: mode.Quiesce, Keep: runtimeOpt.Quiesce.Keep})
	if err != nil {
		return nil, nil, err
	}
	adapters = append([]contracts.Adapter{c}, adapters...)

	secrets, err := files.New(files.Options{ProjectDir: dir, Files: cfg.Secrets.Files})
	if err != nil {
		return nil, nil, err
	}
	secretPaths, err := secrets.Paths()
	if err != nil {
		return nil, nil, err
	}
	composeFiles, err := c.Files()
	if err != nil {
		return nil, nil, err
	}
	repo := git.New(git.Options{ProjectDir: dir, Runner: w.runner})
	source, err := filesystem.New(filesystem.Options{
		ProjectDir: dir, Exclude: cfg.Source.Exclude, Include: cfg.Source.Include, Required: composeFiles,
		Skip: append([]string{application.StateDir}, secretPaths...), Executable: repo.Executables, Captured: c.DataMounts,
	})
	if err != nil {
		return nil, nil, err
	}
	adapters = append(adapters, secrets, source, repo,
		dockervolume.New(dockervolume.Options{Runner: w.runner, Image: w.helper}))

	reg, err := register(adapters)
	return reg, declared, err
}

func (w wiring) Restore(m *manifest.Manifest, target string) (*registry.Registry, error) {
	return w.restore(m, target, nil)
}

// Verify names the sandbox's Compose project at random, so it shares
// nothing with another project, whatever the compose file names it.
func (w wiring) Verify(m *manifest.Manifest, target string, allowNetwork bool) (*registry.Registry, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	helper := w.helper
	if helper == "" {
		helper = dockervolume.Image
	}
	return w.restore(m, target, &compose.Sandbox{ProjectName: "slopack-verify-" + hex.EncodeToString(b), AllowNetwork: allowNetwork, Helper: helper})
}

func (w wiring) restore(m *manifest.Manifest, target string, sandbox *compose.Sandbox) (*registry.Registry, error) {
	var adapters []contracts.Adapter
	databases := map[domain.ResourceID]func(any) error{}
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
		case postgresql.ID:
			// One adapter restores every server.
			databases[r.ID] = r.AdapterMetadata.Decode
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
	if len(databases) > 0 {
		p, err := postgresql.ForRestore(databases)
		if err != nil {
			return nil, err
		}
		adapters = append(adapters, p)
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
