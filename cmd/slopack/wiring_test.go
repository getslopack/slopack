package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/getslopack/slopack/internal/adapters/source/filesystem"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/domain"
)

func TestSourceKeepsComposeFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Source.Include = []string{"node_modules"}
	if _, _, err := (wiring{}).Snapshot(dir, cfg); err != nil {
		t.Fatalf("include: %v", err)
	}
	cfg.Source.Exclude = []string{"*.yaml"}
	_, _, err := (wiring{}).Snapshot(dir, cfg)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != filesystem.CodeRequiredExcluded {
		t.Errorf("excluded compose file: error = %v", err)
	}
}
