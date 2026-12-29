// Package config reads and validates .slopack.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v4"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/yamlstrict"
)

const (
	CodeInvalid domain.Code = "config.invalid"

	// FileName is the config file in the project root.
	FileName = ".slopack.yaml"
	// MaxSize bounds the config file. A real config is a few kilobytes.
	MaxSize = 1 << 20
	// Version is the current config_version. Readers also accept version 1.
	Version = 2
)

type Config struct {
	ConfigVersion        int            `yaml:"config_version"`
	Project              string         `yaml:"project"`
	Runtime              *Runtime       `yaml:"runtime"`
	Resources            []Resource     `yaml:"resources"`
	Source               Source         `yaml:"source"`
	Secrets              Secrets        `yaml:"secrets"`
	Checks               []domain.Check `yaml:"checks"`
	ExternalDependencies []External     `yaml:"external_dependencies"`
	// Platforms, if set, are the only systems the project can be restored
	// on, by Go name: darwin, linux, windows.
	Platforms []string `yaml:"platforms"`
}

type Runtime struct {
	Adapter string        `yaml:"adapter"`
	Config  AdapterConfig `yaml:"config"`
}

type Resource struct {
	ID       domain.ResourceID `yaml:"id"`
	Kind     domain.Kind       `yaml:"kind"`
	Adapter  string            `yaml:"adapter"`
	Required *bool             `yaml:"required"`
	Config   AdapterConfig     `yaml:"config"`
}

// Source adjusts the captured worktree. The whole worktree is the base;
// include brings back files the default exclusions drop, exclude drops more.
type Source struct {
	Include  []string `yaml:"include"`
	Required []string `yaml:"required"`
	Exclude  []string `yaml:"exclude"`
}

type Secrets struct {
	Files []string `yaml:"files"`
}

type External struct {
	ID       domain.ResourceID `yaml:"id"`
	Kind     domain.Kind       `yaml:"kind"`
	Required *bool             `yaml:"required"`
	Restore  string            `yaml:"restore"`
}

// AdapterConfig holds an adapter's own settings. The adapter decodes and
// validates them against its schema.
type AdapterConfig struct {
	node yaml.Node
}

func (a *AdapterConfig) UnmarshalYAML(n *yaml.Node) error {
	a.node = *n
	return nil
}

// Decode strictly decodes the settings into v. Missing settings leave v unchanged.
func (a AdapterConfig) Decode(v any) error {
	if a.node.Kind == 0 {
		return nil
	}
	b, err := yaml.Marshal(&a.node)
	if err != nil {
		return err
	}
	return decodeStrict(b, v)
}

// Load reads the config file in projectDir. A missing file returns nil
// without error: the config is optional.
func Load(projectDir string) (*Config, error) {
	f, err := os.Open(filepath.Join(projectDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse decodes and validates a config. It rejects oversized input, several
// documents, anchors and aliases, unknown fields, and duplicate keys.
func Parse(data []byte) (*Config, error) {
	var c Config
	if err := yamlstrict.Decode(data, MaxSize, &c); err != nil {
		return nil, invalid("%v", err)
	}
	// Even a null or empty required key was unknown to strict v1 readers.
	if c.ConfigVersion == 1 {
		var fields struct {
			Source map[string]yaml.Node `yaml:"source"`
		}
		if err := yaml.Unmarshal(data, &fields); err != nil {
			return nil, invalid("%v", err)
		}
		if _, ok := fields.Source["required"]; ok {
			return nil, invalid("source.required needs config_version 2")
		}
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func decodeStrict(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	return dec.Decode(v)
}

func (c *Config) validate() error {
	if c.ConfigVersion < 1 || c.ConfigVersion > Version {
		return invalid("config_version %d is not supported; this slopack reads versions 1 to %d", c.ConfigVersion, Version)
	}
	if c.Project == "" {
		return invalid("project is required")
	}
	if c.Runtime != nil && c.Runtime.Adapter == "" {
		return invalid("runtime.adapter is required")
	}

	ids := make(map[domain.ResourceID]bool)
	for i, r := range c.Resources {
		field := fmt.Sprintf("resources[%d]", i)
		if err := (domain.Resource{ID: r.ID, Kind: r.Kind, AdapterID: r.Adapter}).Validate(); err != nil {
			return invalid("%s: %v", field, err)
		}
		if r.Required == nil {
			return invalid("%s.required must be set", field)
		}
		if ids[r.ID] {
			return invalid("%s: id %q is declared twice", field, r.ID)
		}
		ids[r.ID] = true
	}
	for i, e := range c.ExternalDependencies {
		field := fmt.Sprintf("external_dependencies[%d]", i)
		if err := (domain.Resource{ID: e.ID, Kind: e.Kind, AdapterID: "external.inventory"}).Validate(); err != nil {
			return invalid("%s: %v", field, err)
		}
		if e.Kind != domain.KindExternal {
			return invalid("%s.kind must be %q", field, domain.KindExternal)
		}
		if e.Required == nil {
			return invalid("%s.required must be set", field)
		}
		if e.Restore != "manual" {
			return invalid("%s.restore must be \"manual\"", field)
		}
		if ids[e.ID] {
			return invalid("%s: id %q is declared twice", field, e.ID)
		}
		ids[e.ID] = true
	}

	for _, group := range []struct {
		field string
		paths []string
	}{
		{"source.include", c.Source.Include},
		{"source.required", c.Source.Required},
		{"source.exclude", c.Source.Exclude},
		{"secrets.files", c.Secrets.Files},
	} {
		for _, p := range group.paths {
			if !filepath.IsLocal(p) {
				return invalid("%s: %q must be a relative path inside the project", group.field, p)
			}
		}
	}

	if c.Platforms != nil && len(c.Platforms) == 0 {
		return invalid("platforms must list at least one system, or be left out")
	}
	for i, p := range c.Platforms {
		if !slices.Contains(domain.OperatingSystems, p) || slices.Index(c.Platforms, p) != i {
			return invalid("platforms: %q is not one of %v, or is listed twice", p, domain.OperatingSystems)
		}
	}

	for i, ch := range c.Checks {
		if err := ch.Validate(); err != nil {
			return invalid("checks[%d]: %v", i, err)
		}
		if ch.Type == domain.CheckSQL && !slices.ContainsFunc(c.Resources, func(r Resource) bool { return r.ID == ch.Resource }) {
			return invalid("checks[%d]: resource %s is not declared under resources", i, ch.Resource)
		}
	}
	return nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...)}
}
