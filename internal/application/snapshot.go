package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

type SnapshotInput struct {
	ProjectDir  string
	ProjectName string
	Output      string
	Recipients  []age.Recipient
	// Adapters are set up to read ProjectDir.
	Adapters *registry.Registry
	// Declared are the resources of the config; discovery finds the rest.
	Declared []domain.Resource
	DryRun   bool
	// Version is the slopack version recorded as the producer.
	Version string
	// Platforms limit the systems the archive can be restored on.
	Platforms []domain.PlatformLimit
	// RequirePortable refuses an archive that some systems could not restore.
	RequirePortable bool
	// Quiesce stops the writers of the runtimes while the data is captured,
	// and starts them again after.
	Quiesce bool
	// Checks are the application checks of the config, kept in the manifest.
	Checks []domain.Check
	// Sign, if set, signs the manifest.
	Sign trust.SignFunc
	// DetachedSignature also signs the encrypted file, into Output + ".sig".
	DetachedSignature bool
}

// Snapshot captures the project into a new archive. A live snapshot stops
// no service; a quiesced one stops writers while it captures the data, and
// starts them again. It changes nothing in the project except slopack's
// state directory.
func Snapshot(ctx context.Context, in SnapshotInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "snapshot")
	defer finish(rep, start)

	p, ok := prepare(ctx, in, rep)
	if !ok {
		return rep
	}
	g, plan := p.graph, p.plan
	if !plan.Executable() || in.DryRun {
		bound(rep, p.declared)
		return rep
	}
	if len(in.Recipients) == 0 {
		rep.Add(&domain.Error{Code: archive.CodeInvalidRecipient, Message: "no recipient: pass --recipient or --recipients-file"})
		return rep
	}

	lock, j, err := begin(in.ProjectDir, rep.OperationID, rep.Command)
	if err != nil {
		rep.Add(err)
		return rep
	}
	defer func() { _ = lock.Release() }()
	defer func() { _ = j.Finish() }()

	w, err := archive.Create(in.Output, in.Recipients)
	if err != nil {
		rep.Add(err)
		return rep
	}
	if in.Sign != nil {
		w.Sign = func(b []byte) ([]byte, error) {
			sig, err := in.Sign(ctx, trust.NamespaceArchive, bytes.NewReader(b))
			if s, perr := trust.ParseSignature(sig); err == nil && perr == nil {
				rep.Signature = &reporting.Signature{Status: string(trust.StatusSigned), Fingerprint: trust.Fingerprint(s.Key)}
			}
			return sig, err
		}
	}
	m := &manifest.Manifest{
		FormatVersion: manifest.FormatVersion,
		SnapshotID:    NewID(),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Producer:      manifest.Producer{Name: "slopack", Version: in.Version},
		Project: manifest.Project{Name: in.ProjectName, Platform: manifest.Platform{
			OS: hostOS, Architecture: runtime.GOARCH}},
	}
	for _, ch := range in.Checks {
		if ch.Type == domain.CheckSQL && !slices.ContainsFunc(plan.Steps, func(s planner.Step) bool { return s.Resource == ch.Resource }) {
			rep.Warn(&domain.Error{Code: CodeCheckDropped, Resource: ch.Resource, Message: fmt.Sprintf(
				"the check %q is left out: its resource is not in the snapshot", ch)})
			continue
		}
		m.Checks = append(m.Checks, ch)
	}
	c := captured{limits: slices.Clone(in.Platforms), context: p.context}
	var qs quiescence
	for _, s := range plan.Steps {
		stepStart := time.Now()
		var err error
		var data json.RawMessage
		if s.Phase == domain.PhasePack {
			m.Consistency = qs.consistency(in.Quiesce)
			for _, w := range c.warnings {
				rep.Warn(w)
			}
			for _, a := range rep.ManualActions {
				m.ManualActions = append(m.ManualActions, manifest.ManualAction{Resource: a.Resource, Code: a.Code, Message: a.Message})
			}
			for _, issue := range rep.Warnings {
				if reporting.PartialWarning(issue) && !slices.ContainsFunc(m.ManualActions, func(a manifest.ManualAction) bool {
					return a.Code == issue.Code && a.Resource == issue.Resource && (a.Message == issue.Message || a.Code == CodeResumeFailed)
				}) {
					m.ManualActions = append(m.ManualActions, manifest.ManualAction{Resource: issue.Resource, Code: issue.Code, Message: issue.Message})
				}
			}
			m.Project.RestorePlatforms, err = restorePlatforms(c.limits)
			if rp := m.Project.RestorePlatforms; err == nil && in.RequirePortable && rp != nil {
				err = notPortable(rp)
			} else {
				bound(rep, rp)
			}
		}
		if err == nil {
			switch s.Phase {
			case domain.PhaseQuiesce:
				data, err = qs.quiesce(ctx, in.Adapters, g, s.Resource, rep)
			case domain.PhaseResume:
				qs.resume(ctx, s.Resource, rep)
			default:
				err = snapshotStep(ctx, in.Adapters, g, w, m, s, &c)
			}
		}
		elapsed := time.Since(stepStart)
		if rerr := record(j, s, err, data); err == nil {
			err = rerr
		}
		if err != nil {
			qs.resume(ctx, "", rep)
			w.Abort()
			rep.Add(err)
			if s.Resource != "" {
				rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: s.Resource, Status: reporting.ItemFailed})
			}
			return rep
		}
		if s.Phase == domain.PhaseCapture {
			rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: s.Resource, Status: reporting.ItemPassed, CaptureMS: elapsed.Milliseconds()})
		}
	}
	rep.SnapshotID = m.SnapshotID
	if in.DetachedSignature && in.Sign != nil {
		if err := signFile(ctx, in.Output, in.Sign); err != nil {
			rep.Add(&domain.Error{Code: trust.CodeSignFailed, Message: fmt.Sprintf(
				"the archive is published, but its detached signature is not: %v", err)})
		}
	}
	return rep
}

// signFile writes the detached signature of an archive file beside it,
// which anyone can check without decrypting the archive.
func signFile(ctx context.Context, path string, sign trust.SignFunc) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	sig, err := sign(ctx, trust.NamespaceFile, f)
	_ = f.Close()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(path+trust.SignatureSuffix, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = out.Write(sig)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// prepared is a planned snapshot, before anything is captured.
type prepared struct {
	graph *domain.Graph
	plan  planner.Plan
	// declared are the systems the config limits restores to; nil if all.
	declared *manifest.RestorePlatforms
	// context are the ContextPaths the snapshot keeps.
	context []string
}

// prepare discovers the project and plans its snapshot, recording in rep
// what it finds. It returns false if there is no plan to run or show.
func prepare(ctx context.Context, in SnapshotInput, rep *reporting.Report) (prepared, bool) {
	resources, d, err := discover(ctx, in.Adapters, in.ProjectDir, in.Declared)
	for _, w := range d.Warnings {
		rep.Warn(w)
	}
	for _, e := range d.NotCaptured {
		a := reporting.ManualAction{Message: e.Error()}
		var de *domain.Error
		if errors.As(e, &de) {
			a = reporting.ManualAction{Resource: de.Resource, Code: de.Code, Message: de.Message, ConfigFragment: de.ConfigFragment}
		}
		rep.ManualActions = append(rep.ManualActions, a)
	}
	if err != nil {
		rep.Add(err)
		return prepared{}, false
	}
	g, err := domain.NewGraph(resources)
	if err != nil {
		rep.Add(err)
		return prepared{}, false
	}
	plan, err := planner.Build(planner.Input{Operation: planner.Snapshot, Graph: g, Adapters: in.Adapters, Quiesce: in.Quiesce})
	if err != nil {
		rep.Add(err)
		return prepared{}, false
	}
	addPlan(rep, plan)
	for _, e := range plan.Skipped {
		rep.ManualActions = append(rep.ManualActions, reporting.ManualAction{Resource: e.Resource, Code: e.Code, Message: e.Message})
	}
	if in.Quiesce && !slices.ContainsFunc(plan.Steps, func(s planner.Step) bool { return s.Phase == domain.PhaseQuiesce }) {
		rep.Add(&domain.Error{Code: CodeQuiesceUnavailable, Message: "no runtime of the project can stop its services, so the snapshot cannot be quiesced; take a live one"})
		return prepared{}, false
	}
	// The declared limits are checked before anything is written; those of
	// file names are known only after the capture.
	declared, err := restorePlatforms(in.Platforms)
	if err == nil && in.RequirePortable && declared != nil {
		err = notPortable(declared)
	}
	if err != nil {
		rep.Add(err)
		return prepared{}, false
	}
	if hostOS == "windows" {
		if err := modesDerived(g, "Windows keeps no permission bits: files are recorded as 0644, or 0600 if only you can access them or they are secrets, "+
			"directories as 0755 or 0700, and only files Git tracks as executable keep an executable bit"); err != nil {
			rep.Add(err)
		}
	}
	return prepared{graph: g, plan: plan, declared: declared, context: contextFiles(in.Adapters, g, rep)}, true
}

// captured collects what the captures report beyond their artifacts.
type captured struct {
	limits   []domain.PlatformLimit
	warnings []error
	// context are the ContextPaths the snapshot keeps, for RESTORE.md.
	context []string
}

func snapshotStep(ctx context.Context, reg *registry.Registry, g *domain.Graph, w *archive.Writer, m *manifest.Manifest, s planner.Step, c *captured) error {
	switch s.Phase {
	case domain.PhasePreflight:
		return nil
	case domain.PhaseCapture:
		return capture(ctx, reg, g, w, m, s.Resource, c)
	case domain.PhasePack:
		return pack(w, m, c.context)
	}
	return fmt.Errorf("%s: %w", s.Phase, errUnexpectedPhase)
}

func capture(ctx context.Context, reg *registry.Registry, g *domain.Graph, w *archive.Writer, m *manifest.Manifest, id domain.ResourceID, c *captured) error {
	r, a, err := adapterFor(reg, g, id)
	if err != nil {
		return err
	}
	prefix := "resources/" + namespace(id) + "/"
	in := contracts.CaptureInput{Resource: r}
	if rc := runtimeFor(r, g, reg); rc != nil {
		in.Exec = rc
	}
	res, err := a.(contracts.Capturer).Capture(ctx, in, prefixed{w, prefix})
	if err != nil {
		return err
	}
	d := a.Descriptor()
	mr := manifest.Resource{
		ID: r.ID, Kind: r.Kind, AdapterID: r.AdapterID, AdapterVersion: d.Version, PayloadVersion: d.PayloadVersion,
		Required: r.Required, DependsOn: r.DependsOn, Environment: res.Environment, Engine: res.Engine,
	}
	written := w.Written()
	for _, p := range slices.Sorted(maps.Keys(written)) {
		if strings.HasPrefix(p, prefix) {
			mr.Artifacts = append(mr.Artifacts, written[p])
		}
	}
	if res.Metadata != nil {
		if err := mr.AdapterMetadata.Set(res.Metadata); err != nil {
			return fmt.Errorf("%s: adapter metadata: %w", id, err)
		}
	}
	m.Resources = append(m.Resources, mr)
	c.limits = append(c.limits, res.Platforms...)
	c.warnings = append(c.warnings, res.Warnings...)
	return nil
}

// prefixed places a resource's artifacts in its namespace.
type prefixed struct {
	w      *archive.Writer
	prefix string
}

func (p prefixed) Create(name string, sensitive bool) (io.WriteCloser, error) {
	return p.w.Create(p.prefix+name, sensitive)
}

// pack writes RESTORE.md and the manifest, and publishes the archive.
func pack(w *archive.Writer, m *manifest.Manifest, contextKept []string) error {
	doc, err := w.Create(restoreDoc, false)
	if err != nil {
		return err
	}
	if _, err := doc.Write([]byte(restoreText(m, contextKept))); err != nil {
		_ = doc.Close()
		return err
	}
	if err := doc.Close(); err != nil {
		return err
	}
	m.Files = []manifest.Artifact{w.Written()[restoreDoc]}
	return w.Close(m)
}

// discover returns the declared resources and those the adapters find. When
// the project has one runtime, each database runs inside it.
// discover returns the resources, and in a DiscoveryResult without
// resources what the adapters reported beyond them.
func discover(ctx context.Context, reg *registry.Registry, dir string, declared []domain.Resource) ([]domain.Resource, contracts.DiscoveryResult, error) {
	out := slices.Clone(declared)
	var found contracts.DiscoveryResult
	beforeServices := map[domain.ResourceID][]domain.ResourceID{}
	for _, a := range reg.Adapters() {
		d, ok := a.(contracts.Discoverer)
		if !ok {
			continue
		}
		res, err := d.Discover(ctx, contracts.DiscoveryInput{ProjectDir: dir})
		if err != nil {
			return nil, found, err
		}
		out = append(out, res.Resources...)
		found.Warnings = append(found.Warnings, res.Warnings...)
		found.NotCaptured = append(found.NotCaptured, res.NotCaptured...)
		for rt, ids := range res.BeforeServices {
			beforeServices[rt] = append(beforeServices[rt], ids...)
		}
	}
	var runtimes []domain.ResourceID
	for _, r := range out {
		if r.Kind == domain.KindRuntime {
			runtimes = append(runtimes, r.ID)
		}
	}
	if len(runtimes) == 1 {
		for i, r := range out {
			if r.Kind != domain.KindDatabase || len(r.DependsOn) > 0 {
				continue
			}
			if a, err := reg.ForResource(r); err == nil && a.Descriptor().Capabilities.Has(contracts.FeatureEmbedded) {
				continue
			}
			out[i].DependsOn = slices.Clone(runtimes)
			// A runtime that depends on the database is not where it runs.
			if _, err := domain.NewGraph(out); err != nil {
				out[i].DependsOn = nil
			}
		}
	}
	// Persist the ordering in the graph so restore and sandbox verification
	// both populate these volumes before Compose can create them empty.
	for i, r := range out {
		if r.Kind != domain.KindDatabase {
			continue
		}
		for _, dep := range r.DependsOn {
			for _, id := range beforeServices[dep] {
				if !slices.Contains(out[i].DependsOn, id) {
					out[i].DependsOn = append(out[i].DependsOn, id)
				}
			}
		}
	}
	return out, found, nil
}
