package application

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

type VerifyInput struct {
	Archive       string
	Identities    []age.Identity
	Level         reporting.Level
	StagingParent string
	Limits        archive.Limits

	// The boot level restores the archive into a sandbox, starts it, and
	// removes it. Adapters returns the adapters set up for that sandbox.
	Adapters func(m *manifest.Manifest, target string) (*registry.Registry, error)
	// Trust is whom the signature check trusts.
	Trust trust.Policy
	// AllowNetwork lets the sandbox reach outside.
	AllowNetwork bool
	DryRun       bool
	Approve      string
	Interactive  bool
	Confirm      func(planner.Plan) bool
}

// Verify checks an archive. The integrity level (L1) is a full authenticated
// decryption and a check of every artifact against the manifest; nothing in
// the archive is run. The boot level also restores the archive into a
// sandbox, starts it, checks that it is healthy and isolated, and removes it.
// The application level also runs the application checks of the manifest
// in the sandbox.
func Verify(ctx context.Context, in VerifyInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "verify")
	defer finish(rep, start)
	rep.RequestedLevel = in.Level
	switch in.Level {
	case reporting.LevelIntegrity:
		verifyIntegrity(in, rep)
	case reporting.LevelBoot, reporting.LevelApplication:
		verifyBoot(ctx, in, rep)
	default:
		rep.Add(&domain.Error{Code: CodeUnsupportedLevel, Message: fmt.Sprintf(
			"verify level %q is not available; use --level %s, %s or %s",
			in.Level, reporting.LevelIntegrity, reporting.LevelBoot, reporting.LevelApplication)})
	}
	return rep
}

func verifyIntegrity(in VerifyInput, rep *reporting.Report) {
	x, err := extract(in.Archive, in.Identities, in.StagingParent, in.Limits)
	if err != nil {
		rep.Add(err)
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemFailed})
		return
	}
	defer func() { _ = x.Remove() }()
	rep.SnapshotID = x.Manifest.SnapshotID
	if !checkSignature(x, in.Trust, rep) {
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemBlocked})
		return
	}
	if err := platformCheck(x.Manifest); err != nil {
		rep.Warn(err)
	}
	rep.AchievedLevel = reporting.LevelIntegrity
	rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemPassed})
}

func verifyBoot(ctx context.Context, in VerifyInput, rep *reporting.Report) {
	parent, err := os.MkdirTemp(in.StagingParent, "slopack-verify-")
	if err != nil {
		rep.Add(err)
		return
	}
	defer func() {
		if err := os.RemoveAll(parent); err != nil {
			rep.ManualActions = append(rep.ManualActions, reporting.ManualAction{Message: fmt.Sprintf(
				"the sandbox directory %s could not be removed: %v; remove it by hand", parent, err)})
		}
	}()
	if in.AllowNetwork {
		rep.Warn(&domain.Error{Code: CodeNetworkAllowed, Message: "--allow-network was given: the sandbox could reach outside"})
	}
	extracted := run(ctx, RestoreInput{
		Archive: in.Archive, Identities: in.Identities, Target: filepath.Join(parent, "project"), Adapters: in.Adapters,
		DryRun: in.DryRun, Approve: in.Approve, Interactive: in.Interactive, Confirm: in.Confirm,
		StagingParent: in.StagingParent, Limits: in.Limits, AppChecks: in.Level == reporting.LevelApplication, Trust: in.Trust,
	}, planner.Verify, rep)
	if !extracted {
		integrity := reporting.ItemFailed
		// A signature is checked only in an intact archive.
		if rep.Signature != nil {
			integrity = reporting.ItemBlocked
		}
		rep.Checks = append([]reporting.CheckResult{{ID: "integrity", Status: integrity}}, rep.Checks...)
		return
	}
	rep.Checks = append([]reporting.CheckResult{{ID: "integrity", Status: reporting.ItemPassed}}, rep.Checks...)
	rep.AchievedLevel = reporting.LevelIntegrity
	if in.DryRun || len(rep.Blockers) > 0 || rep.Cleanup == reporting.ItemFailed ||
		slices.ContainsFunc(rep.Errors, func(e reporting.Issue) bool { return e.Code != CodeCheckFailed }) {
		return
	}
	booted, passed := true, true
	for _, c := range rep.Checks {
		app := !slices.ContainsFunc([]string{"integrity", "start ", "check "}, func(p string) bool { return strings.HasPrefix(c.ID, p) })
		if c.Status != reporting.ItemPassed {
			passed = false
			booted = booted && app
		}
	}
	if booted {
		rep.AchievedLevel = reporting.LevelBoot
	}
	if passed && in.Level == reporting.LevelApplication {
		rep.AchievedLevel = reporting.LevelApplication
	}
}
