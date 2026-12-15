package application

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

const (
	CodeQuiesceUnavailable domain.Code = "snapshot.quiesce_unavailable"
	CodeUnknownWriters     domain.Code = "snapshot.unknown_writers"
	CodeResumeFailed       domain.Code = "snapshot.resume_failed"
)

// quiescence tracks the runtimes a quiesced snapshot stopped, so that each
// is resumed once, even when the snapshot fails.
type quiescence struct {
	runtimes       []*quiescedRuntime
	started, ended time.Time
}

type quiescedRuntime struct {
	id        domain.ResourceID
	q         contracts.Quiescer
	res       contracts.Quiesced
	attempted bool
	failed    bool
}

// quiesce stops a runtime's writers and returns the journal data to resume
// them after a crash.
func (qs *quiescence) quiesce(ctx context.Context, reg *registry.Registry, g *domain.Graph, id domain.ResourceID, rep *reporting.Report) (json.RawMessage, error) {
	r, a, err := adapterFor(reg, g, id)
	if err != nil {
		return nil, err
	}
	q, ok := a.(contracts.Quiescer)
	if !ok {
		return nil, fmt.Errorf("%s: %w", id, errUnexpectedPhase)
	}
	res, err := q.Quiesce(ctx, contracts.QuiesceInput{Resource: r})
	if err != nil {
		return nil, err
	}
	qs.runtimes = append(qs.runtimes, &quiescedRuntime{id: id, q: q, res: res})
	qs.started = time.Now()
	if len(res.UnknownWriters) > 0 {
		rep.Warn(&domain.Error{Code: CodeUnknownWriters, Resource: id, Message: fmt.Sprintf(
			"the snapshot is consistent only if nothing else writes while it is taken: %s", strings.Join(res.UnknownWriters, "; "))})
	}
	return json.Marshal(struct {
		Token []byte `json:"token"`
	}{res.Token})
}

// resume starts again the writers of the runtime id, or of every runtime
// not resumed yet if id is empty. A runtime that cannot be resumed leaves
// the snapshot partial, with a manual action.
func (qs *quiescence) resume(ctx context.Context, id domain.ResourceID, rep *reporting.Report) {
	if qs.ended.IsZero() {
		qs.ended = time.Now()
	}
	// Stopped services are started again even if the snapshot was canceled.
	ctx = context.WithoutCancel(ctx)
	for _, rt := range qs.runtimes {
		if rt.attempted || id != "" && rt.id != id {
			continue
		}
		rt.attempted = true
		err := rt.q.Resume(ctx, rt.res.Token)
		if err == nil {
			continue
		}
		rt.failed = true
		stopped := strings.Join(rt.res.Stopped, ", ")
		rep.Warn(&domain.Error{Code: CodeResumeFailed, Resource: rt.id, Message: fmt.Sprintf(
			"services stopped for the snapshot could not be started again: %s: %v", stopped, err)})
		rep.ManualActions = append(rep.ManualActions, reporting.ManualAction{Resource: rt.id, Code: CodeResumeFailed,
			Message: "start the services the snapshot stopped: " + stopped})
	}
}

// consistency is what the manifest records of how the data was captured.
func (qs *quiescence) consistency(quiesced bool) *manifest.Consistency {
	if !quiesced {
		return &manifest.Consistency{Mode: manifest.ConsistencyLive}
	}
	c := &manifest.Consistency{Mode: manifest.ConsistencyQuiesced, Resumed: true,
		StartedAt: qs.started.UTC().Format(time.RFC3339Nano), EndedAt: qs.ended.UTC().Format(time.RFC3339Nano)}
	for _, rt := range qs.runtimes {
		c.Runtimes = append(c.Runtimes, manifest.QuiescedRuntime{Resource: rt.id, Method: rt.res.Method,
			Stopped: rt.res.Stopped, Running: rt.res.Running})
		c.UnknownWriters = append(c.UnknownWriters, rt.res.UnknownWriters...)
		c.Resumed = c.Resumed && !rt.failed
	}
	return c
}
