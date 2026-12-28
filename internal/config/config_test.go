package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

// specExample is the full example config from the product specification.
const specExample = `config_version: 1
project: my-app
runtime:
  adapter: runtime.compose
  config:
    files: [compose.yaml, compose.prod.yaml]
    profiles: [web]
    env_files: [.env]
resources:
  - id: database:main
    kind: database
    adapter: db.postgresql
    required: true
    config:
      service: db
      databases: [app]
  - id: storage:uploads
    kind: storage
    adapter: storage.docker-volume
    required: true
    config:
      volume: uploads
source:
  include: [src, public, Dockerfile, compose.yaml, compose.prod.yaml, package.json, package-lock.json]
  exclude: [node_modules, .git, '*.slopack']
secrets:
  files: [.env]
checks:
  - type: http
    service: web
    port: 3000
    path: /health
    expected_status: 200
  - type: exec
    service: web
    command: [node, scripts/check.js]
  - type: sql
    resource: database:main
    query: select count(*) from users
    expected: "1"
external_dependencies:
  - id: external:stripe
    kind: external
    required: true
    restore: manual
`

func TestParseSpecExample(t *testing.T) {
	c, err := Parse([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if c.Project != "my-app" || len(c.Resources) != 2 || len(c.Checks) != 3 || len(c.ExternalDependencies) != 1 {
		t.Fatalf("config = %+v", c)
	}

	var pg struct {
		Service   string   `yaml:"service"`
		Databases []string `yaml:"databases"`
	}
	if err := c.Resources[0].Config.Decode(&pg); err != nil {
		t.Fatal(err)
	}
	if pg.Service != "db" || len(pg.Databases) != 1 {
		t.Fatalf("adapter config = %+v", pg)
	}

	var strict struct {
		Service string `yaml:"service"`
	}
	if err := c.Resources[0].Config.Decode(&strict); err == nil {
		t.Fatal("adapter config with an unknown field decoded without error")
	}
}

func TestParseMinimal(t *testing.T) {
	c, err := Parse([]byte("config_version: 1\nproject: a\n"))
	if err != nil || c.Platforms != nil {
		t.Fatalf("config = %+v, %v", c, err)
	}
}

func TestParsePlatforms(t *testing.T) {
	c, err := Parse([]byte("config_version: 1\nproject: a\nplatforms: [windows, linux]\n"))
	if err != nil || len(c.Platforms) != 2 {
		t.Fatalf("config = %+v, %v", c, err)
	}
}

func TestParseRejects(t *testing.T) {
	const head = "config_version: 1\nproject: a\n"
	tests := map[string]string{
		"empty":            "",
		"unknown field":    head + "projekt: b\n",
		"duplicate key":    head + "project: b\n",
		"two documents":    head + "---\n" + head,
		"anchor and alias": head + "source:\n  include: &x [a]\n  exclude: *x\n",
		"wrong version":    "config_version: 3\nproject: a\n",
		"no project":       "config_version: 1\n",
		"runtime adapter":  head + "runtime:\n  config: {}\n",
		"bad resource id":  head + "resources:\n  - {id: main, kind: database, adapter: db.postgresql, required: true}\n",
		"no required":      head + "resources:\n  - {id: database:main, kind: database, adapter: db.postgresql}\n",
		"duplicate id":     head + "resources:\n  - {id: database:main, kind: database, adapter: db.a, required: true}\n  - {id: database:main, kind: database, adapter: db.b, required: true}\n",
		"external kind":    head + "external_dependencies:\n  - {id: database:x, kind: database, required: true, restore: manual}\n",
		"external restore": head + "external_dependencies:\n  - {id: external:x, kind: external, required: true, restore: auto}\n",
		"absolute path":    head + "secrets:\n  files: [/etc/passwd]\n",
		"escaping path":    head + "source:\n  include: [../other]\n",
		"check type":       head + "checks:\n  - {type: shell, service: web, port: 80, path: /, expected_status: 200}\n",
		"check port":       head + "checks:\n  - {type: http, service: web, port: 0, path: /, expected_status: 200}\n",
		"check path":       head + "checks:\n  - {type: http, service: web, port: 80, path: health, expected_status: 200}\n",
		"check status":     head + "checks:\n  - {type: http, service: web, port: 80, path: /}\n",
		"check field":      head + "checks:\n  - {type: exec, service: web, command: [true], query: x}\n",
		"check undeclared": head + "checks:\n  - {type: sql, resource: database:main, query: select 1}\n",
		"oversized":        head + "# " + strings.Repeat("x", MaxSize) + "\n",
		"no platforms":     head + "platforms: []\n",
		"unknown platform": head + "platforms: [plan9]\n",
		"go name only":     head + "platforms: [macos]\n",
		"platform twice":   head + "platforms: [linux, linux]\n",
	}
	for name, src := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(src))
			var de *domain.Error
			if !errors.As(err, &de) || de.Code != CodeInvalid {
				t.Fatalf("error = %v, want %s", err, CodeInvalid)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	c, err := Load(dir)
	if c != nil || err != nil {
		t.Fatalf("missing file: %+v, %v", c, err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(specExample), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(dir)
	if err != nil || c.Project != "my-app" {
		t.Fatalf("load: %+v, %v", c, err)
	}
}

func TestRequiredPathsVersion(t *testing.T) {
	for _, value := range []string{"[assets]", "[]", "null"} {
		body := "\nproject: app\nsource:\n  required: " + value + "\n"
		if _, err := Parse([]byte("config_version: 1" + body)); err == nil {
			t.Errorf("v1 accepted %s", value)
		}
		if _, err := Parse([]byte("config_version: 2" + body)); err != nil {
			t.Errorf("v2: %v", err)
		}
	}
}
