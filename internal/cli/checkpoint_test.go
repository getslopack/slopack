package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/reporting"
)

func TestCheckpointLifecycle(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	run := checkpointRunner(t)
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
	for _, tc := range []struct{ id, target string }{
		{second.Checkpoints[0].ID, dst},
		{id, dst + "-other"},
	} {
		r := cli(t, "", false, "restore", tc.id, "--to", tc.target, "--approve", dry.PlanID, "--json")
		if r.code() != "plan.stale" {
			t.Errorf("reused approval for %s at %s: %s", tc.id, tc.target, r.out)
		}
		if _, err := os.Lstat(tc.target); !os.IsNotExist(err) {
			t.Fatalf("stale approval created %s", tc.target)
		}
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

func TestRestoreRejectsRedirectedTarget(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	run := checkpointRunner(t)
	id := run("checkpoint", "before change").Checkpoints[0].ID
	link := filepath.Join(t.TempDir(), "parent")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	dst := filepath.Join(link, "restored")
	dry := run("restore", id, "--to", dst, "--dry-run")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "restore", id, "--to", dst, "--approve", dry.PlanID, "--json"); r.code() != "plan.stale" {
		t.Fatalf("redirected approval: %s", r.out)
	}
}

func TestCheckpointAfterProjectDeletion(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	parent := filepath.Join(t.TempDir(), "deleted")
	src := filepath.Join(parent, "project")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	run := checkpointRunner(t)
	id := run("checkpoint", "before deletion", "--project-dir", src).Checkpoints[0].ID
	if err := os.RemoveAll(parent); err != nil {
		t.Fatal(err)
	}
	if got := run("history", "--project-dir", src).Checkpoints; len(got) != 1 || got[0].ID != id {
		t.Fatalf("lost history: %v", got)
	}
	dst := filepath.Join(t.TempDir(), "restored")
	dry := run("restore", id, "--project-dir", src, "--to", dst, "--dry-run")
	run("restore", id, "--project-dir", src, "--to", dst, "--approve", dry.PlanID)
	if r := cli(t, "", false, "checkpoint", "missing", "--project-dir", src); r.exit == 0 {
		t.Fatal("captured missing source")
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatal("recreated missing source")
	}
}

func checkpointRunner(t *testing.T) func(...string) reporting.Report {
	return func(args ...string) reporting.Report {
		t.Helper()
		r := cli(t, "", false, append(args, "--json")...)
		var rep reporting.Report
		if r.exit != 0 || json.Unmarshal([]byte(r.out), &rep) != nil || rep.Command != args[0] {
			t.Fatalf("%v: %s", args, r.out)
		}
		return rep
	}
}

func TestPrune(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	run := checkpointRunner(t)
	first := run("checkpoint", "first")
	id := first.Checkpoints[0].ID
	second := run("checkpoint", "second")
	newest := second.Checkpoints[0].ID
	preview := run("prune", "--dry-run")
	if len(preview.Checkpoints) != 1 || preview.Checkpoints[0].ID != id || len(run("history").Checkpoints) != 2 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if preview.Prune == nil || !preview.Prune.DryRun || preview.Prune.KeptID != newest || preview.Prune.Bytes != first.Checkpoints[0].SizeBytes {
		t.Fatalf("incorrect preview totals: %+v", preview.Prune)
	}
	lock, err := journal.Acquire(filepath.Dir(filepath.Dir(first.Archive)))
	if err != nil {
		t.Fatal(err)
	}
	busy := cli(t, "", false, "prune", "--delete", id, "--json")
	if err := lock.Release(); err != nil || busy.exit != reporting.ExitBlocked {
		t.Fatalf("concurrent prune: %v, %s", err, busy.out)
	}
	run("pin", id)
	if !run("show", id).Checkpoints[0].Pinned || len(run("prune", "--dry-run").Checkpoints) != 0 {
		t.Fatal("pinned checkpoint offered for deletion")
	}
	for _, args := range [][]string{{"prune"}, {"prune", id}, {"prune", "--delete", id}, {"prune", "--delete", newest},
		{"prune", "--delete", "../" + id}, {"prune", "--dry-run", "--delete", id}} {
		if r := cli(t, "", false, args...); r.exit == 0 {
			t.Fatalf("accepted %v", args)
		}
	}
	run("unpin", id)
	if err := os.WriteFile(second.Archive, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "prune", "--delete", id); r.exit == 0 {
		t.Fatal("discarded last intact checkpoint")
	}
	run("checkpoint", "replacement")
	extra := filepath.Join(filepath.Dir(second.Archive), "unrelated")
	if err := os.WriteFile(extra, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "", false, "prune", "--delete", newest); r.exit != reporting.ExitBlocked {
		t.Fatalf("unrelated file was not protected: %s", r.out)
	}
	if deleted := run("prune", "--delete", id); deleted.Prune.DryRun || deleted.Prune.Bytes != preview.Prune.Bytes {
		t.Fatalf("incorrect deletion result: %+v", deleted)
	}
	if _, err := os.Stat(first.Archive); !os.IsNotExist(err) || len(run("history").Checkpoints) != 2 {
		t.Fatalf("selected archive not deleted or unrelated archive lost: %v", err)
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
