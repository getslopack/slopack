package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/adapters/database/postgresql"
	"github.com/getslopack/slopack/internal/adapters/runtime/compose"
	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/cli"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

func TestSourceKeepsComposeFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Source.Include = []string{"node_modules"}
	w := wiring{runner: printConfig(`{"name":"app","services":{}}`)}
	if _, _, err := w.Snapshot(dir, cfg, cli.SnapshotMode{}); err != nil {
		t.Fatalf("include: %v", err)
	}
	cfg.Source.Exclude = []string{"*.yaml"}
	_, _, err := w.Snapshot(dir, cfg, cli.SnapshotMode{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != filesystem.CodeRequiredExcluded {
		t.Errorf("excluded compose file: error = %v", err)
	}
}

// printConfig stands in for docker: every command prints a config.
type printConfig string

func (p printConfig) Run(_ context.Context, cmd platform.Command) error {
	if cmd.Stdout != nil {
		_, _ = io.WriteString(cmd.Stdout, string(p))
	}
	return nil
}

// TestDatabasesWithoutConfig checks that, with no resources declared, every
// PostgreSQL service is captured, with the user of its image.
func TestDatabasesWithoutConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := wiring{runner: printConfig(`{"name":"app","services":{"db":{"image":"postgres:17"},"web":{"image":"nginx"}}}`)}
	reg, declared, err := w.Snapshot(dir, nil, cli.SnapshotMode{})
	if err != nil {
		t.Fatal(err)
	}
	if len(declared) != 1 || declared[0].ID != "database:db" || declared[0].AdapterID != postgresql.ID || !declared[0].Required {
		t.Fatalf("declared %+v", declared)
	}
	if _, err := reg.ForResource(declared[0]); err != nil {
		t.Errorf("no adapter captures it: %v", err)
	}
}

// TestDeclaredDatabaseIsCaptured checks that only a PostgreSQL service no
// declared resource names is reported as not captured, and that only its
// volume is copied.
func TestDeclaredDatabaseIsCaptured(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(`config_version: 1
project: app
runtime:
  adapter: runtime.compose
resources:
  - id: database:main
    kind: database
    adapter: db.postgresql
    required: true
    config: {service: db, database: app, user: app}
`))
	if err != nil {
		t.Fatal(err)
	}
	w := wiring{runner: printConfig(`{"name":"app","services":{` +
		`"db":{"image":"postgres:17","volumes":[{"type":"volume","source":"pgdata","target":"/var/lib/postgresql/data"}]},` +
		`"old":{"image":"postgres:9","volumes":[{"type":"volume","source":"olddata","target":"/var/lib/postgresql/data"}]}},` +
		`"volumes":{"pgdata":{},"olddata":{}}}`)}
	reg, _, err := w.Snapshot(dir, cfg, cli.SnapshotMode{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := reg.ForResource(domain.Resource{ID: "runtime:main", Kind: domain.KindRuntime, AdapterID: compose.ID})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.(contracts.Discoverer).Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(res.NotCaptured) != 1 || !strings.Contains(res.NotCaptured[0].Error(), `"old"`) {
		t.Errorf("not captured %v, %v", res.NotCaptured, err)
	}
	var ids []domain.ResourceID
	for _, r := range res.Resources {
		ids = append(ids, r.ID)
	}
	var de *domain.Error
	if !slices.Equal(ids, []domain.ResourceID{"runtime:main", "storage:olddata"}) || len(res.Warnings) != 1 ||
		!errors.As(res.Warnings[0], &de) || de.Code != compose.CodeDatabaseVolume || de.Resource != "storage:olddata" {
		t.Errorf("resources %v, warnings %v", ids, res.Warnings)
	}
}

func TestQuiesceKeepConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for body, ok := range map[string]bool{
		"quiesce:\n      keep: [proxy]\n": true,
		"quiesce:\n      stop: [web]\n":   false,
	} {
		cfg, err := config.Parse([]byte("config_version: 1\nproject: app\nruntime:\n  adapter: runtime.compose\n  config:\n    " + body))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := (wiring{runner: printConfig(`{"name":"app","services":{}}`)}).Snapshot(dir, cfg, cli.SnapshotMode{Quiesce: true}); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// TestRecipeRuntime checks that a stack is detected only in a project
// without Compose, and that the config can name the recipe instead.
func TestRecipeRuntime(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	runtimes := func(dir string, cfg *config.Config) []string {
		t.Helper()
		w := wiring{runner: printConfig(`{"name":"app","services":{}}`)}
		reg, declared, err := w.Snapshot(dir, cfg, cli.SnapshotMode{})
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, r := range declared {
			out = append(out, string(r.ID)+" "+r.AdapterID)
		}
		for _, a := range reg.Adapters() {
			d, ok := a.(contracts.Discoverer)
			if !ok {
				continue
			}
			res, err := d.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res.Resources {
				if r.Kind == domain.KindRuntime {
					out = append(out, string(r.ID)+" "+r.AdapterID)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runtimes(dir, nil); !slices.Equal(got, []string{"runtime:main runtime.recipe"}) {
		t.Errorf("without Compose: %v", got)
	}
	cfg, err := config.Parse([]byte("config_version: 1\nproject: app\nresources:\n" +
		"  - {id: runtime:api, kind: runtime, adapter: runtime.recipe, required: true, config: {recipe: python, dir: api}}\n" +
		"  - {id: database:main, kind: database, adapter: db.sqlite, required: true, config: {path: app.db}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runtimes(dir, nil); !slices.Equal(got, []string{"runtime:main runtime.compose"}) {
		t.Errorf("with Compose: %v", got)
	}
	if got := runtimes(dir, cfg); !slices.Equal(got, []string{"database:main db.sqlite", "runtime:api runtime.recipe", "runtime:main runtime.compose"}) {
		t.Errorf("declared: %v", got)
	}

	for body, ok := range map[string]bool{
		"runtime:\n  adapter: runtime.recipe\n  config: {recipe: node, port: 8080}\n": true,
		"runtime:\n  adapter: runtime.recipe\n  config: {files: [compose.yaml]}\n":    false,
		"runtime:\n  adapter: runtime.nix\n":                                          false,
	} {
		cfg, err := config.Parse([]byte("config_version: 1\nproject: app\n" + body))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := (wiring{runner: printConfig(`{"name":"app","services":{}}`)}).Snapshot(dir, cfg, cli.SnapshotMode{}); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func TestMySQLComposeResources(t *testing.T) {
	dir := t.TempDir()
	putProjectFile(t, dir, "compose.yaml", "services: {}\n")
	w := wiring{runner: printConfig(`{"name":"app","services":{
		"db":{"image":"registry:5000/library/mysql:8.4@sha256:abc","command":["mysqld","--datadir=/srv/blog"],"volumes":[
			{"type":"volume","source":"state","target":"/srv/blog"},
			{"type":"volume","source":"imports","target":"/imports"}]},
		"old":{"image":"mariadb:10.11","volumes":[{"type":"volume","source":"legacy","target":"/var/lib/mysql"}]},
		"pg":{"image":"postgres:17"},
		"tool":{"image":"mysql:8.4","command":["mysql","-hdb"]},
		"web":{"image":"wordpress:php8.3-apache","environment":{"WORDPRESS_DB_HOST":"db:3306"},"volumes":[{"type":"volume","source":"site","target":"/var/www/html"}]}
	},"volumes":{"state":{},"legacy":{},"imports":{},"site":{}}}`)}
	reg, declared, err := w.Snapshot(dir, nil, cli.SnapshotMode{Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	want := map[domain.ResourceID]string{"database:db": "db.mysql", "database:old": "db.mariadb", "database:pg": "db.postgresql"}
	for _, r := range declared {
		if _, err := reg.ForResource(r); err != nil || !r.Required || r.AdapterID != want[r.ID] {
			t.Fatalf("%+v %v", r, err)
		}
		delete(want, r.ID)
	}
	if len(want) > 0 {
		t.Fatal(want)
	}
	a, err := reg.ForResource(domain.Resource{ID: "runtime:main", Kind: domain.KindRuntime, AdapterID: compose.ID})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.(contracts.Discoverer).Discover(t.Context(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(res.NotCaptured) != 0 || len(res.Warnings) != 0 || len(res.Resources) != 3 ||
		res.Resources[1].ID != "storage:imports" || res.Resources[2].ID != "storage:site" ||
		!slices.Equal(res.BeforeServices["runtime:main"], []domain.ResourceID{"storage:imports"}) {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestMySQLInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	putProjectFile(t, dir, "compose.yaml", "services: {}\n")
	w := wiring{runner: printConfig(`{"name":"app","services":{"db":{"image":"mysql:8.4"}}}`)}
	const header = "config_version: 2\nproject: app\nresources:\n"
	const resource = "  - id: database:main\n    kind: database\n    required: true\n    adapter: db.mysql\n    config: {service: db}\n"
	for _, body := range []string{
		strings.Replace(resource, "db.mysql", "db.mariadb", 1),
		strings.Replace(resource, "service: db", "service: missing", 1),
		strings.Replace(resource, "service: db", "service: db, passwords: {reader: 'bad-var'}", 1),
		strings.Replace(resource, "service: db", "service: db, typo: true", 1),
		resource + strings.Replace(resource, "database:main", "database:other", 1),
	} {
		cfg, err := config.Parse([]byte(header + body))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.Snapshot(dir, cfg, cli.SnapshotMode{}); err == nil {
			t.Fatal(body)
		}
	}
}
