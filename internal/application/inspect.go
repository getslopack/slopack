package application

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

type InspectInput struct {
	ProjectDir  string
	ProjectName string
	// Adapters are set up to read ProjectDir.
	Adapters  *registry.Registry
	Declared  []domain.Resource
	Platforms []domain.PlatformLimit
}

// Inspect reports what a snapshot of the project would capture and what
// keeps it from being complete. It writes nothing, not even slopack's state
// directory, and takes no lock.
func Inspect(ctx context.Context, in InspectInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "inspect")
	defer finish(rep, start)
	rep.Project = in.ProjectName

	if err := unfinished(in.ProjectDir, false); err != nil {
		rep.Add(err)
	}
	p, ok := prepare(ctx, SnapshotInput{ProjectDir: in.ProjectDir, Adapters: in.Adapters, Declared: in.Declared, Platforms: in.Platforms}, rep)
	// A snapshot is approved by the plan_id of snapshot --dry-run.
	rep.PlanID = ""
	if !ok {
		return rep
	}
	bound(rep, p.declared)
	status := map[domain.ResourceID]reporting.ItemStatus{}
	for _, e := range p.plan.Blockers {
		status[e.Resource] = reporting.ItemBlocked
	}
	for _, e := range p.plan.Skipped {
		status[e.Resource] = reporting.ItemSkipped
	}
	for _, r := range p.graph.Order() {
		s, ok := status[r.ID]
		if !ok {
			s = reporting.ItemPlanned
		}
		rep.Resources = append(rep.Resources, reporting.ResourceResult{
			ID: r.ID, Status: s, Kind: r.Kind, Adapter: r.AdapterID, Summary: r.Summary})
	}
	return rep
}

// unfinished reports the operation whose journal is left in dir, and how to
// clean up after it. Nil if there is none. locked means the caller holds the
// project lock, so the operation no longer runs.
// stoppedServices reports whether a runtime was quiesced and not resumed.
func stoppedServices(entries []journal.Entry) bool {
	stopped := map[domain.ResourceID]bool{}
	for _, e := range entries {
		switch {
		case e.Phase == domain.PhaseQuiesce && e.Event == journal.EventCompleted:
			stopped[e.Resource] = true
		case e.Phase == domain.PhaseResume:
			delete(stopped, e.Resource)
		}
	}
	return len(stopped) > 0
}

func unfinished(dir string, locked bool) error {
	op, entries, err := journal.Read(filepath.Join(dir, StateDir))
	if err != nil || op == nil {
		return err
	}
	cleanup := fmt.Sprintf("it published no archive; delete the .*.slopack.tmp-* file it may have left next to its output, then delete %s",
		path.Join(StateDir, journal.FileName))
	if op.Command == "restore" {
		cleanup = "this directory is partly restored, and services it started may still run; " +
			"run docker compose down --volumes here, delete the directory, and restore again"
	}
	if stoppedServices(entries) {
		cleanup = "it stopped services for a quiesced snapshot and may not have started them again; " +
			"check with docker compose ps and start them. Then " + cleanup
	}
	state := "it stopped. To clean up"
	if !locked {
		state = "it still runs or it stopped. Once no slopack runs"
	}
	return &domain.Error{Code: journal.CodeUnfinished, Message: fmt.Sprintf(
		"operation %s (%s) started at %s and did not finish (steps recorded: %d); %s: %s",
		op.ID, op.Command, op.StartedAt.Format(time.RFC3339), len(entries), state, cleanup)}
}
