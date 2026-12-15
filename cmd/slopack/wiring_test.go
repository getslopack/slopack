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
	if _, _, err := (wiring{}).Snapshot(dir, cfg, cli.SnapshotMode{}); err != nil {
		t.Fatalf("include: %v", err)
	}
	cfg.Source.Exclude = []string{"*.yaml"}
	_, _, err := (wiring{}).Snapshot(dir, cfg, cli.SnapshotMode{})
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
		if _, _, err := (wiring{}).Snapshot(dir, cfg, cli.SnapshotMode{Quiesce: true}); (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
	}
}
