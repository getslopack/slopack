// Package config reads and validates .slopack.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v4"

	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeInvalid domain.Code = "config.invalid"

	// FileName is the config file in the project root.
	FileName = ".slopack.yaml"
	// MaxSize bounds the config file. A real config is a few kilobytes.
	MaxSize = 1 << 20
	// Version is the only config_version this build reads.
	Version = 1
)

type Config struct {
	ConfigVersion        int        `yaml:"config_version"`
	Project              string     `yaml:"project"`
	Runtime              *Runtime   `yaml:"runtime"`
	Resources            []Resource `yaml:"resources"`
	Source               Source     `yaml:"source"`
	Secrets              Secrets    `yaml:"secrets"`
	Checks               []Check    `yaml:"checks"`
	ExternalDependencies []External `yaml:"external_dependencies"`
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
	Include []string `yaml:"include"`
	Exclude []string `yaml:"exclude"`
}

type Secrets struct {
	Files []string `yaml:"files"`
}

type Check struct {
	Type           string `yaml:"type"`
	Service        string `yaml:"service"`
	Port           int    `yaml:"port"`
	Path           string `yaml:"path"`
	ExpectedStatus int    `yaml:"expected_status"`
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
	if len(data) > MaxSize {
		return nil, invalid("file is larger than %d bytes", MaxSize)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, invalid("file is empty")
		}
		return nil, invalid("%v", err)
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, invalid("file must contain exactly one YAML document")
	}
	if hasAlias(&doc) {
		return nil, invalid("YAML anchors and aliases are not allowed")
	}
	var c Config
	if err := decodeStrict(data, &c); err != nil {
		return nil, invalid("%v", err)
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

func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	for _, c := range n.Content {
		if hasAlias(c) {
			return true
		}
	}
	return false
}

func (c *Config) validate() error {
	if c.ConfigVersion != Version {
		return invalid("config_version %d is not supported; this slopack reads version %d", c.ConfigVersion, Version)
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
		{"source.exclude", c.Source.Exclude},
		{"secrets.files", c.Secrets.Files},
	} {
		for _, p := range group.paths {
			if !filepath.IsLocal(p) {
				return invalid("%s: %q must be a relative path inside the project", group.field, p)
			}
		}
	}

	for i, ch := range c.Checks {
		field := fmt.Sprintf("checks[%d]", i)
		switch {
		case ch.Type != "http":
			return invalid("%s.type must be \"http\"", field)
		case ch.Service == "":
			return invalid("%s.service is required", field)
		case ch.Port < 1 || ch.Port > 65535:
			return invalid("%s.port must be between 1 and 65535", field)
		case len(ch.Path) == 0 || ch.Path[0] != '/':
			return invalid("%s.path must start with /", field)
		case ch.ExpectedStatus < 100 || ch.ExpectedStatus > 599:
			return invalid("%s.expected_status must be an HTTP status code", field)
		}
	}
	return nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...)}
}
