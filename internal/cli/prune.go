package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/getslopack/slopack/internal/application"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/reporting"
)

func setPin(store, id, cmd string) (*reporting.Report, error) {
	lock, err := journal.Acquire(store)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Release() }()
	dir := filepath.Join(store, id)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, usageError("no checkpoint %s for this project", id)
	}
	item, err := readCheckpoint(store, id)
	if err != nil {
		return nil, err
	}
	cp := item.Checkpoints[0]
	path := filepath.Join(dir, "pinned")
	if cmd == "pin" && !cp.Pinned {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if cmd == "unpin" && cp.Pinned {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	rep := reporting.New(application.NewID(), cmd)
	cp.Pinned = cmd == "pin"
	rep.Checkpoints = []reporting.Checkpoint{cp}
	return rep, nil
}

// Only offer checkpoints older than a complete, freshly verified capture.
// Never trust a cached success as evidence that a surviving file is intact.
func prune(ctx context.Context, store, remove string) (*reporting.Report, error) {
	if remove != "" {
		lock, err := journal.Acquire(store)
		if err != nil {
			return nil, err
		}
		defer func() { _ = lock.Release() }()
	}
	items := history(store)
	if items.Finalize() != reporting.ExitOK {
		items.Command = "prune"
		items.Checkpoints = nil
		return items, nil
	}
	rep := reporting.New(application.NewID(), "prune")
	rep.Prune = &reporting.PruneResult{DryRun: remove == ""}
	for _, cp := range items.Checkpoints {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if rep.Prune.KeptID == "" {
			if cp.Status != reporting.StatusPassed {
				continue
			}
			item, err := readCheckpoint(store, cp.ID)
			if err != nil {
				return nil, err
			}
			info, err := os.Lstat(item.Archive)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			ids, err := userIdentities()
			if err != nil {
				return nil, err
			}
			check := application.Verify(ctx, application.VerifyInput{
				Archive: item.Archive, Identities: ids, Level: reporting.LevelIntegrity, Limits: archive.DefaultLimits(),
			})
			if check.Finalize() == reporting.ExitOK && check.SnapshotID == item.SnapshotID {
				rep.Prune.KeptID = cp.ID
			}
			continue
		}
		if cp.Pinned || remove != "" && cp.ID != remove {
			continue
		}
		dir := filepath.Join(store, cp.ID)
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		// Never recursively remove unrelated files or follow symlinks.
		if len(files) != 2 || files[0].Name() != "project.slopack" || files[1].Name() != "report.age" ||
			!files[0].Type().IsRegular() || !files[1].Type().IsRegular() {
			continue
		}
		info, err := files[0].Info()
		if err != nil {
			return nil, err
		}
		cp.SizeBytes = info.Size()
		if remove != "" {
			if err := deleteCheckpoint(store, cp.ID); err != nil {
				return nil, err
			}
		}
		rep.Checkpoints = append(rep.Checkpoints, cp)
		rep.Prune.Bytes += cp.SizeBytes
		if remove != "" {
			return rep, nil
		}
	}
	if remove != "" {
		return nil, &domain.Error{Code: "checkpoint.protected", Message: "checkpoint is not eligible for deletion; check history and prune --dry-run"}
	}
	return rep, nil
}

func deleteCheckpoint(store, id string) error {
	dir := filepath.Join(store, id)
	trash := filepath.Join(store, ".deleting-"+id)
	if err := os.Rename(dir, trash); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(trash, "project.slopack")); err != nil {
		return errors.Join(err, os.Rename(trash, dir))
	}
	if err := os.Remove(filepath.Join(trash, "report.age")); err != nil {
		return err
	}
	return os.Remove(trash)
}
