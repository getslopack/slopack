package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/reporting"
)

func TestCheckpointLifecycle(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	run := func(args ...string) reporting.Report {
		t.Helper()
		r := cli(t, "", false, append(args, "--json")...)
		var rep reporting.Report
		if r.exit != 0 || json.Unmarshal([]byte(r.out), &rep) != nil || rep.Command != args[0] {
			t.Fatalf("%v: %s", args, r.out)
		}
		return rep
	}
	if len(run("history").Checkpoints) != 0 {
		t.Fatal("new project has history")
	}
	first := run("checkpoint", "before migration")
	if first.AchievedLevel != reporting.LevelIntegrity || len(first.Checkpoints) != 1 {
		t.Fatalf("checkpoint: %+v", first)
	}
	id := first.Checkpoints[0].ID
	second := run("checkpoint", "another change")
	history := run("history").Checkpoints
	if len(history) != 2 || history[0].ID != second.Checkpoints[0].ID || history[1].ID != id || history[0].ID == id {
		t.Fatalf("history: %+v", history)
	}
	if got := run("history", "--project-dir", t.TempDir()); len(got.Checkpoints) != 0 {
		t.Fatal("independent copy shares history")
	}
	show := run("show", id)
	if show.SnapshotID != first.SnapshotID || show.Checkpoints[0].Label != "before migration" || len(show.Resources) == 0 {
		t.Fatalf("show: %+v", show)
	}
	if r := cli(t, "", false, "history"); !strings.Contains(r.out, id) || !strings.Contains(r.out, "before migration") {
		t.Fatal(r.out)
	}
	files, err := os.ReadDir(filepath.Dir(first.Archive))
	if err != nil || len(files) < 2 {
		t.Fatalf("checkpoint files: %v, %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(first.Archive), f.Name()))
		if err != nil || bytes.Contains(b, []byte("before migration")) {
			t.Fatalf("unreadable or plaintext checkpoint: %v", err)
		}
	}
	dst := filepath.Join(t.TempDir(), "recovered")
	dry := run("restore", id, "--to", dst, "--dry-run")
	if dry.PlanID == "" {
		t.Fatal("missing restore plan")
	}
	run("restore", id, "--to", dst, "--approve", dry.PlanID)
	other, err := os.ReadFile(second.Archive)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.Archive, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "restore", id, "--to", t.TempDir(), "--dry-run"); !strings.Contains(r.out, "does not match") {
		t.Fatalf("wrong archive: %s", r.out)
	}
	if err := os.WriteFile(first.Archive, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "restore", id, "--to", t.TempDir(), "--dry-run"); r.exit == 0 {
		t.Fatal("restored a damaged checkpoint")
	}
	if r := cli(t, "", false, "show", "../"+id); r.exit == 0 {
		t.Fatal("accepted a path as a checkpoint ID")
	}
}

func TestCheckpointStorage(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	if r := cli(t, "", false, "checkpoint", "unsafe", "--json"); r.code() != string(CodeUsage) {
		t.Fatalf("storage inside source: %s", r.out)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	store, err := checkpointDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(store, ".pending-interrupted"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "checkpoint", "failed", "--consistency", "invalid"); r.exit == 0 {
		t.Fatal("bad mode accepted")
	}
	if r := cli(t, "", false, "history"); r.exit != 0 || !strings.Contains(r.out, "No checkpoints") {
		t.Fatal(r.out)
	}
}
