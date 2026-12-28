package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/application"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/reporting"
)

var checkpointID = regexp.MustCompile(`^cp_[0-9a-f]{12}$`)

// Scope history to the physical working directory, not a repository URL.
func checkpointDir(dir string) (string, error) {
	root, err := platform.PhysicalPath(dir)
	if err != nil {
		return "", err
	}
	return checkpointStore(root)
}

func checkpointStore(root string) (string, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(home, ".local", "state")
	}
	store := filepath.Join(state, "slopack", "checkpoints", fmt.Sprintf("%x", sha256.Sum256([]byte(root))))
	key, err := DefaultKeyPath()
	if err != nil {
		return "", err
	}
	for _, path := range []string{store, key} {
		if !filepath.IsAbs(path) {
			return "", usageError("checkpoint storage and key paths must be absolute")
		}
		resolved, err := platform.PhysicalPath(path)
		if err != nil {
			return "", err
		}
		if rel, err := filepath.Rel(root, resolved); err == nil && filepath.IsLocal(rel) {
			return "", usageError("keep XDG_STATE_HOME and the slopack key outside the project")
		}
	}
	return store, nil
}

func checkpointPath(store, id string) string {
	return filepath.Join(store, id, "project.slopack")
}

func checkpoints(ctx context.Context, args []string, streams IO, w Wiring, version string) (*reporting.Report, bool, error) {
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	dir := fs.String("project-dir", ".", "")
	asJSON := fs.Bool("json", false, "")
	mode := manifest.ConsistencyLive
	var dry bool
	var remove list
	if cmd == "prune" {
		fs.BoolVar(&dry, "dry-run", false, "")
		fs.Var(&remove, "delete", "")
	}
	if cmd == "checkpoint" {
		fs.StringVar(&mode, "consistency", mode, "")
	}
	pos, err := parse(fs, args[1:])
	if err != nil {
		return nil, *asJSON, err
	}
	root, err := platform.PhysicalPath(*dir)
	if err != nil {
		return nil, *asJSON, err
	}
	store, err := checkpointStore(root)
	if err != nil {
		return nil, *asJSON, err
	}
	switch cmd {
	case "checkpoint":
		if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
			return nil, *asJSON, usageError("checkpoint takes one non-empty label")
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return nil, *asJSON, usageError("checkpoint requires an existing project directory: %s", *dir)
		}
		rep, err := saveCheckpoint(ctx, streams, w, version, root, store, pos[0], mode)
		return rep, *asJSON, err
	case "prune":
		if len(pos) != 0 || (dry && len(remove) != 0) || (!dry && (len(remove) != 1 || !checkpointID.MatchString(remove[0]))) {
			return nil, *asJSON, usageError("use prune --dry-run or prune --delete CHECKPOINT")
		}
		rep, err := prune(ctx, store, strings.Join(remove, ""), w)
		return rep, *asJSON, err
	case "show", "pin", "unpin":
		if len(pos) != 1 || !checkpointID.MatchString(pos[0]) {
			return nil, *asJSON, usageError("%s takes one checkpoint ID", cmd)
		}
		if cmd != "show" {
			rep, err := setPin(store, pos[0], cmd)
			return rep, *asJSON, err
		}
		rep, err := readCheckpoint(store, pos[0])
		return rep, *asJSON, err
	default:
		if len(pos) != 0 {
			return nil, *asJSON, usageError("history takes no arguments")
		}
		return history(store), *asJSON, nil
	}
}

func history(store string) *reporting.Report {
	rep := reporting.New(application.NewID(), "history")
	entries, err := os.ReadDir(store)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		rep.Add(err)
		return rep
	}
	for _, entry := range entries {
		if !entry.IsDir() || !checkpointID.MatchString(entry.Name()) {
			continue
		}
		item, err := readCheckpoint(store, entry.Name())
		if err != nil {
			rep.Add(err)
			continue
		}
		rep.Checkpoints = append(rep.Checkpoints, item.Checkpoints[0])
	}
	slices.SortFunc(rep.Checkpoints, func(a, b reporting.Checkpoint) int {
		return strings.Compare(b.CreatedAt, a.CreatedAt)
	})
	return rep
}

// Publish the encrypted archive and its encrypted report in one rename.
func saveCheckpoint(ctx context.Context, streams IO, w Wiring, version, dir, store, label, mode string) (*reporting.Report, error) {
	if err := os.MkdirAll(store, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(store, ".pending-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	id := "cp_" + strings.ReplaceAll(application.NewID(), "-", "")[:12]
	path := checkpointPath(store, filepath.Base(tmp))
	rep, _, err := snapshot(ctx, []string{"--project-dir", dir, "--output", path, "--consistency", mode,
		"--verify", "integrity"}, streams, w, version)
	if err != nil {
		return nil, err
	}
	rep.Command, rep.Archive, rep.Next = "checkpoint", "", ""
	rep.Finalize()
	if rep.AchievedLevel != reporting.LevelIntegrity || rep.Status == reporting.StatusFailed || rep.Status == reporting.StatusBlocked {
		return rep, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	rep.Archive = checkpointPath(store, id)
	rep.Checkpoints = []reporting.Checkpoint{{
		ID: id, Label: label, CreatedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"),
		SizeBytes: info.Size(), Consistency: mode, Status: rep.Status,
	}}
	recipient, _, err := userRecipient()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writer, err := age.Encrypt(&buf, recipient)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(rep.WriteJSON(writer, streams.Redactor), writer.Close()); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tmp, "report.age"), buf.Bytes(), 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(store, id)); err != nil {
		return nil, err
	}
	return rep, nil
}

func readCheckpoint(store, id string) (*reporting.Report, error) {
	data, err := os.ReadFile(filepath.Join(store, id, "report.age"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, usageError("no checkpoint %s for this project", id)
	}
	if err != nil {
		return nil, err
	}
	ids, err := userIdentities()
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(data), ids...)
	if err != nil {
		return nil, fmt.Errorf("cannot decrypt checkpoint %s: %w", id, err)
	}
	plain, err := io.ReadAll(r)
	var rep reporting.Report
	if err != nil || json.Unmarshal(plain, &rep) != nil || len(rep.Checkpoints) != 1 || rep.Checkpoints[0].ID != id {
		return nil, usageError("invalid checkpoint report for %s", id)
	}
	// Older reports could label a capture passed despite a warning
	// that data was skipped. Reclassify it in memory for history and show.
	if rep.Checkpoints[0].Status == reporting.StatusPassed && rep.Finalize() == reporting.ExitPartial {
		rep.Checkpoints[0].Status = reporting.StatusPartial
	}
	rep.Command, rep.OperationID = "show", application.NewID()
	rep.Archive = checkpointPath(store, id)
	_, err = os.Lstat(filepath.Join(store, id, "pinned"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	rep.Checkpoints[0].Pinned = err == nil
	return &rep, nil
}
