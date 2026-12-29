package application

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

type RestoreInput struct {
	Archive    string
	Identities []age.Identity
	// Target is a new or empty directory.
	Target string
	// Adapters returns the adapters for the archive's resources, set up to
	// restore into target.
	Adapters func(m *manifest.Manifest, target string) (*registry.Registry, error)
	DryRun   bool
	// Start starts the application after the data is imported, and leaves it running.
	Start bool
	// AppChecks runs the application checks of the manifest, for verify
	// --level application.
	AppChecks bool
	// Trust is whom the signature check trusts.
	Trust trust.Policy
	// manifestData, if set, receives the manifest of an archive that
	// passed its integrity and signature checks.
	manifestData *[]byte
	// Approve is the plan_id approved with --approve.
	Approve     string
	Interactive bool
	// Confirm asks the user to confirm the plan. It is called only when
	// Interactive is set and Approve is empty.
	Confirm       func(planner.Plan) bool
	StagingParent string
	Limits        archive.Limits
}

// Restore restores an archive into a new directory. Services started to
// import data are stopped at the end, unless Start starts the application.
func Restore(ctx context.Context, in RestoreInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "restore")
	defer finish(rep, start)
	run(ctx, in, planner.Restore, rep)
	return rep
}

// run restores an archive into in.Target, for a restore or for a verify
// that starts and checks the project, and reports whether the archive
// passed its integrity and signature checks.
func run(ctx context.Context, in RestoreInput, op planner.Operation, rep *reporting.Report) (extracted bool) {
	if err := checkTarget(in.Target); err != nil {
		rep.Add(err)
		return false
	}
	if op == planner.Restore {
		target, err := platform.PhysicalPath(in.Target)
		if err != nil {
			rep.Add(err)
			return false
		}
		in.Target = target
	}
	x, err := readArchive(in.Archive, in.Identities, in.StagingParent, in.Limits, in.DryRun)
	if err != nil {
		rep.Add(err)
		return false
	}
	if !in.DryRun {
		defer func() { _ = x.Remove() }()
	}
	m := x.Manifest
	rep.SnapshotID = m.SnapshotID
	if !checkSignature(x, in.Trust, rep) {
		return false
	}
	if in.manifestData != nil {
		*in.manifestData = x.ManifestData
	}
	if err := platformCheck(m); err != nil {
		rep.Add(err)
		return true
	}
	reportCoverage(m, rep)

	reg, err := in.Adapters(m, in.Target)
	if err != nil {
		rep.Add(err)
		return true
	}
	g, err := graphOf(m)
	if err != nil {
		rep.Add(err)
		return true
	}
	if m.Project.Platform.OS == "windows" && hostOS != "windows" {
		if err := modesDerived(g, "the snapshot was taken on Windows, so its files have derived permissions, and only those Git tracked as executable "+
			"have an executable bit; run chmod +x on other scripts that need it"); err != nil {
			rep.Add(err)
		}
	}
	plan, err := planner.Build(planner.Input{Operation: op, Graph: g, Adapters: payloadCheck{reg, m}, Start: in.Start && op == planner.Restore})
	if err != nil {
		rep.Add(err)
		return true
	}
	if op == planner.Restore {
		plan.BindRestore(x.ManifestData, in.Target)
	}
	if plan.Commands, err = planCommands(ctx, reg, g, resources(m), plan, op == planner.Verify || in.Start); err != nil {
		rep.Add(err)
		return true
	}
	var assigned map[domain.ResourceID][]int
	if in.AppChecks {
		if assigned, err = assignChecks(m.Checks, plan); err != nil {
			rep.Add(err)
			return true
		}
		for _, c := range m.Checks {
			plan.Checks = append(plan.Checks, c.String())
		}
	}
	addPlan(rep, plan)
	// The archive holds them, but they are not restored.
	for _, e := range plan.Skipped {
		rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: e.Resource, Status: reporting.ItemNotVerified})
	}
	if plan.Executable() && !preflight(ctx, reg, g, resources(m), plan, rep) {
		return true
	}
	if !plan.Executable() || in.DryRun {
		for _, c := range plan.Checks {
			rep.Checks = append(rep.Checks, reporting.CheckResult{ID: c, Status: reporting.ItemPlanned})
		}
		return true
	}
	approval, err := planner.Approve(plan, in.Approve, in.Interactive)
	if err != nil {
		rep.Add(err)
		return true
	}
	if approval == planner.Prompt && !in.Confirm(plan) {
		rep.Add(&domain.Error{Code: planner.CodeApprovalRequired, Message: "the plan was not confirmed"})
		return true
	}

	// The target is checked again: time passed while the archive was read.
	if err := checkTarget(in.Target); err != nil {
		rep.Add(err)
		return true
	}
	if err := os.MkdirAll(in.Target, 0o755); err != nil {
		rep.Add(err)
		return true
	}
	lock, j, err := begin(in.Target, rep.OperationID, rep.Command)
	if err != nil {
		rep.Add(err)
		return true
	}
	defer func() { _ = lock.Release() }()
	defer func() { _ = j.Finish() }()

	resources := resources(m)
	var cleanups []planner.Step
	// ran holds the result of each start_app and check step that ran.
	ran := map[planner.Step]reporting.ItemStatus{}
	// results hold the result of each application check that ran, by index.
	results := map[int]error{}
	failed := false
	type pendingImport struct {
		result contracts.RestoreResult
		err    error
	}
	var pending chan pendingImport
	lastProjectStep := -1
	for i, step := range plan.Steps {
		if step.Phase == domain.PhaseImportData {
			if kind := resources[step.Resource].Kind; kind == domain.KindSource || kind == domain.KindSecrets {
				lastProjectStep = i
			}
		}
	}
	for i, s := range plan.Steps {
		if s.Phase == domain.PhaseCleanup {
			cleanups = append(cleanups, s)
			continue
		}
		if (failed && pending == nil) || s.Phase == domain.PhasePreflight {
			continue
		}
		var err error
		var res contracts.RestoreResult
		switch {
		case pending != nil:
			// Join even on database or journal failure, before cleanup. Only
			// the main goroutine updates the report and journal, in plan order.
			done := <-pending
			pending = nil
			res, err = done.result, done.err
		case s.Phase == domain.PhaseCheck:
			err = verifyStep(ctx, reg, g, s.Resource, m.Checks, assigned[s.Resource], results)
		case s.Phase == domain.PhaseImportData:
			var ready func()
			if op == planner.Restore && i+1 < len(plan.Steps) && canOverlap(reg, g, s, plan.Steps[i+1]) {
				next := plan.Steps[i+1].Resource
				ready = func() {
					done := make(chan pendingImport, 1)
					pending = done
					go func() {
						res, err := importData(ctx, reg, g, x.Dir, resources[next], nil)
						done <- pendingImport{res, err}
					}()
				}
			}
			res, err = importData(ctx, reg, g, x.Dir, resources[s.Resource], ready)
		default:
			err = restoreStep(ctx, reg, g, s)
		}
		if res.FileCheck != nil {
			rep.FileChecks = append(rep.FileChecks, *res.FileCheck)
		}
		projectMismatch := false
		if i == lastProjectStep && err == nil {
			err = checkProject(ctx, in.Target, x.Dir, m, rep)
			projectMismatch = err != nil && len(rep.FileChecks) > 0
		}
		for _, w := range res.Warnings {
			rep.Warn(w)
		}
		if rerr := record(j, s, err, nil); err == nil {
			err = rerr
		}
		if checked(s.Phase) {
			ran[s] = reporting.ItemPassed
			if err != nil {
				ran[s] = reporting.ItemFailed
			}
		}
		if err != nil {
			blockers := len(rep.Blockers)
			rep.Add(err)
			if s.Resource != "" {
				status := reporting.ItemFailed
				if len(rep.Blockers) > blockers {
					status = reporting.ItemBlocked
				}
				rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: s.Resource, Status: status})
				if projectMismatch {
					// The check covers all project files, including those
					// written by earlier steps into the same directory.
					markFileResults(rep)
				}
			}
			if op == planner.Restore && !failed {
				rep.ManualActions = append(rep.ManualActions, reporting.ManualAction{Message: fmt.Sprintf(
					"%s holds a partial restore; remove it, and anything the report says was created, before restoring again", in.Target)})
			}
			failed = true
			continue
		}
		if s.Phase == domain.PhaseImportData {
			rep.Resources = append(rep.Resources, reporting.ResourceResult{ID: s.Resource, Status: reporting.ItemPassed})
		}
	}
	for _, s := range plan.Steps {
		if checked(s.Phase) {
			status, ok := ran[s]
			if !ok {
				status = reporting.ItemNotVerified
			}
			name := "start "
			if s.Phase == domain.PhaseCheck {
				name = "check "
			}
			rep.Checks = append(rep.Checks, reporting.CheckResult{ID: name + string(s.Resource), Status: status})
		}
	}
	for i, c := range plan.Checks {
		status := reporting.ItemNotVerified
		if err, ok := results[i]; ok {
			status = reporting.ItemPassed
			if err != nil {
				status = reporting.ItemFailed
				rep.Add(&domain.Error{Code: CodeCheckFailed, Message: fmt.Sprintf("%s: %v", c, err)})
			}
		}
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: c, Status: status})
	}

	rep.Cleanup = reporting.ItemNotApplicable
	if len(cleanups) > 0 {
		rep.Cleanup = reporting.ItemPassed
	}
	// Cleanup runs even if the operation was canceled.
	cctx := context.WithoutCancel(ctx)
	for _, s := range cleanups {
		keep := op == planner.Restore && ran[planner.Step{Phase: domain.PhaseStartApp, Resource: s.Resource}] == reporting.ItemPassed && !failed
		err := cleanup(cctx, reg, g, s.Resource, keep)
		if rerr := record(j, s, err, nil); err == nil {
			err = rerr
		}
		if err != nil {
			rep.Cleanup = reporting.ItemFailed
			rep.Add(err)
		}
	}
	return true
}

// assignChecks gives each application check to the check step that runs
// it: an sql check to its database, the others to the project's runtime.
func assignChecks(checks []domain.Check, plan planner.Plan) (map[domain.ResourceID][]int, error) {
	if len(checks) == 0 {
		return nil, &domain.Error{Code: CodeNoChecks, Message: "the archive has no application checks; " +
			"add checks to .slopack.yaml and take a new snapshot, or verify --level boot"}
	}
	var runtimes []domain.ResourceID
	steps := map[domain.ResourceID]bool{}
	for _, s := range plan.Steps {
		if s.Phase == domain.PhaseCheck {
			steps[s.Resource] = true
			if strings.HasPrefix(string(s.Resource), string(domain.KindRuntime)+":") {
				runtimes = append(runtimes, s.Resource)
			}
		}
	}
	by := map[domain.ResourceID][]int{}
	for i, c := range checks {
		target := c.Resource
		if c.Type != domain.CheckSQL {
			if len(runtimes) != 1 {
				return nil, &domain.Error{Code: CodeCheckUnsupported, Message: fmt.Sprintf(
					"the check %q needs one runtime that runs checks; the plan has %d", c, len(runtimes))}
			}
			target = runtimes[0]
		}
		if !steps[target] {
			return nil, &domain.Error{Code: CodeCheckUnsupported, Resource: target, Message: fmt.Sprintf(
				"the check %q needs %s, which runs no checks here", c, target)}
		}
		by[target] = append(by[target], i)
	}
	return by, nil
}

// verifyStep runs the check step of a resource, with the application checks
// given to it, and records their results by index.
func verifyStep(ctx context.Context, reg *registry.Registry, g *domain.Graph, id domain.ResourceID,
	checks []domain.Check, mine []int, results map[int]error) error {
	r, a, err := adapterFor(reg, g, id)
	if err != nil {
		return err
	}
	in := contracts.VerifyInput{Resource: r, Exec: runtimeFor(r, g, reg)}
	for _, i := range mine {
		in.Checks = append(in.Checks, checks[i])
	}
	res, err := a.(contracts.Verifier).Verify(ctx, in)
	if err != nil {
		return err
	}
	if len(res.Checks) > len(mine) {
		return fmt.Errorf("%s returned %d results for %d checks", id, len(res.Checks), len(mine))
	}
	for j, i := range mine {
		results[i] = fmt.Errorf("%s does not run %s checks", r.AdapterID, checks[i].Type)
		if j < len(res.Checks) {
			results[i] = res.Checks[j]
		}
	}
	return nil
}

// checkSignature reports who signed the archive, and returns false if the
// archive must not be used: its signature does not match, or a required
// signature is missing or not trusted.
func checkSignature(x *archive.Extracted, p trust.Policy, rep *reporting.Report) bool {
	created, _ := time.Parse(time.RFC3339, x.Manifest.CreatedAt)
	res, warning, err := trust.Check(x.ManifestData, x.Signature, created, p)
	rep.Signature = &reporting.Signature{Status: string(res.Status), Principals: res.Principals, Fingerprint: res.Fingerprint}
	if warning != nil {
		rep.Warn(warning)
	}
	if err != nil {
		rep.Add(err)
		return false
	}
	return true
}

// planCommands lists what the runtimes of the plan will run from the archive.
func planCommands(ctx context.Context, reg *registry.Registry, g *domain.Graph, resources map[domain.ResourceID]manifest.Resource,
	plan planner.Plan, start bool) ([]string, error) {
	var out []string
	for _, s := range plan.Steps {
		if s.Phase != domain.PhasePrepareRuntime {
			continue
		}
		r, a, err := adapterFor(reg, g, s.Resource)
		if err != nil {
			return nil, err
		}
		cp, ok := a.(contracts.CommandPlanner)
		if !ok {
			continue
		}
		cmds, err := cp.PlanCommands(ctx, contracts.RestoreInput{Resource: r, DecodeMetadata: resources[s.Resource].AdapterMetadata.Decode}, start)
		if err != nil {
			return nil, err
		}
		for _, c := range cmds {
			out = append(out, string(s.Resource)+": "+c)
		}
	}
	return out, nil
}

// checked are the phases whose results the report lists as checks.
func checked(p domain.Phase) bool { return p == domain.PhaseStartApp || p == domain.PhaseCheck }

func resources(m *manifest.Manifest) map[domain.ResourceID]manifest.Resource {
	out := map[domain.ResourceID]manifest.Resource{}
	for _, r := range m.Resources {
		out[r.ID] = r
	}
	return out
}

// preflight runs the checks adapters make before the target is written, and
// reports whether the restore may go on.
func preflight(ctx context.Context, reg *registry.Registry, g *domain.Graph, resources map[domain.ResourceID]manifest.Resource,
	plan planner.Plan, rep *reporting.Report) bool {
	ok := true
	for _, s := range plan.Steps {
		if s.Phase != domain.PhasePreflight {
			continue
		}
		r, a, err := adapterFor(reg, g, s.Resource)
		var issues []error
		if err == nil {
			issues, err = a.(contracts.RestoreChecker).CheckRestore(ctx, contracts.RestoreInput{
				Resource: r, DecodeMetadata: resources[s.Resource].AdapterMetadata.Decode})
		}
		if err != nil {
			issues = append(issues, err)
		}
		for _, issue := range issues {
			before := len(rep.Errors) + len(rep.Blockers)
			rep.Add(issue)
			ok = ok && len(rep.Errors)+len(rep.Blockers) == before
		}
	}
	return ok
}

// payloadCheck refuses adapters that write an older payload_version than
// the archive holds. An adapter reads every version up to the one it writes.
type payloadCheck struct {
	*registry.Registry
	m *manifest.Manifest
}

func (p payloadCheck) ForResource(r domain.Resource) (contracts.Adapter, error) {
	a, err := p.Registry.ForResource(r)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(p.m.Resources, func(mr manifest.Resource) bool { return mr.ID == r.ID })
	if d := a.Descriptor(); i >= 0 && p.m.Resources[i].PayloadVersion > d.PayloadVersion {
		return nil, &domain.Error{Code: CodeUnsupportedPayload, Resource: r.ID, Message: fmt.Sprintf(
			"the archive holds payload_version %d of %s, and this slopack reads up to %d; restore with a newer slopack",
			p.m.Resources[i].PayloadVersion, d.ID, d.PayloadVersion)}
	}
	return a, nil
}

// Only siblings whose sole dependency is the same runtime can overlap.
// The volume adapter refuses volumes already created during service startup.
func canOverlap(reg *registry.Registry, g *domain.Graph, db, volume planner.Step) bool {
	if db.Phase != domain.PhaseImportData || volume.Phase != domain.PhaseImportData {
		return false
	}
	a, _ := g.Resource(db.Resource)
	b, _ := g.Resource(volume.Resource)
	if a.Kind != domain.KindDatabase || b.Kind != domain.KindStorage ||
		len(a.DependsOn) != 1 || !slices.Equal(a.DependsOn, b.DependsOn) {
		return false
	}
	rt, _ := g.Resource(a.DependsOn[0])
	adapter, err := reg.ForResource(b)
	return rt.Kind == domain.KindRuntime && err == nil && adapter.Descriptor().Capabilities.Has(contracts.FeatureConcurrentImport)
}

func importData(ctx context.Context, reg *registry.Registry, g *domain.Graph, staging string, mr manifest.Resource, ready func()) (contracts.RestoreResult, error) {
	r, a, err := adapterFor(reg, g, mr.ID)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	return a.(contracts.Restorer).Restore(ctx, contracts.RestoreInput{
		Resource: r, Runtime: runtimeFor(r, g, reg), DecodeMetadata: mr.AdapterMetadata.Decode, OnImportReady: ready, PayloadVersion: mr.PayloadVersion,
	}, stagedArtifacts(staging, mr))
}

func restoreStep(ctx context.Context, reg *registry.Registry, g *domain.Graph, s planner.Step) error {
	switch s.Phase {
	case domain.PhaseExtract:
		return nil
	case domain.PhasePrepareRuntime:
		_, a, err := adapterFor(reg, g, s.Resource)
		if err != nil {
			return err
		}
		return a.(contracts.RuntimePreparer).PrepareRuntime(ctx)
	case domain.PhaseStartApp:
		_, a, err := adapterFor(reg, g, s.Resource)
		if err != nil {
			return err
		}
		return a.(contracts.RuntimeController).StartServices(ctx)
	}
	return fmt.Errorf("%s: %w", s.Phase, errUnexpectedPhase)
}

func cleanup(ctx context.Context, reg *registry.Registry, g *domain.Graph, id domain.ResourceID, keepRunning bool) error {
	r, a, err := adapterFor(reg, g, id)
	if err != nil {
		return err
	}
	return a.(contracts.Cleaner).Cleanup(ctx, contracts.CleanupInput{Resource: r, KeepRunning: keepRunning})
}

// checkTarget accepts a missing directory or an empty one. A symbolic link
// is refused even if it points to an empty directory.
func checkTarget(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &domain.Error{Code: CodeTargetNotEmpty, Message: fmt.Sprintf("target %s exists and is not a directory", dir)}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return &domain.Error{Code: CodeTargetNotEmpty, Message: fmt.Sprintf("target %s is not empty; slopack never merges into an existing directory", dir)}
	}
	return nil
}

func readArchive(path string, ids []age.Identity, stagingParent string, lim archive.Limits, checkOnly bool) (*archive.Extracted, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, unreadable("archive", path, err)
	}
	defer func() { _ = f.Close() }()
	if checkOnly {
		return archive.Check(f, ids, stagingParent, lim)
	}
	return archive.Extract(f, ids, stagingParent, lim)
}
