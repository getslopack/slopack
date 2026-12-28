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
	// Trust is whom the signature checks trust, for the archive, its
	// detached signature, and its attestations.
	Trust trust.Policy
	// Attest, if set, signs an attestation of a boot or application check
	// and appends it to the archive's attestations.
	Attest trust.SignFunc
	// Version is the slopack version an attestation names.
	Version string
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
	var manifestData []byte
	switch in.Level {
	case reporting.LevelIntegrity, reporting.LevelBoot, reporting.LevelApplication:
	default:
		rep.Add(&domain.Error{Code: CodeUnsupportedLevel, Message: fmt.Sprintf(
			"verify level %q is not available; use --level %s, %s or %s",
			in.Level, reporting.LevelIntegrity, reporting.LevelBoot, reporting.LevelApplication)})
		return rep
	}
	if !checkFileSignature(in.Archive, in.Trust, rep) {
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemBlocked})
		return rep
	}
	if in.Level == reporting.LevelIntegrity {
		if x := verifyIntegrity(in, rep); x != nil {
			manifestData = x.ManifestData
		}
	} else {
		manifestData = verifyBoot(ctx, in, rep)
	}
	if manifestData != nil {
		attestations(ctx, in, start, manifestData, rep)
	}
	return rep
}

// verifyIntegrity returns the manifest of an archive that passed.
func verifyIntegrity(in VerifyInput, rep *reporting.Report) *archive.Extracted {
	x, err := readArchive(in.Archive, in.Identities, in.StagingParent, in.Limits, true)
	if err != nil {
		rep.Add(err)
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemFailed})
		return nil
	}
	rep.SnapshotID = x.Manifest.SnapshotID
	if !checkSignature(x, in.Trust, rep) {
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemBlocked})
		return nil
	}
	reportCoverage(x.Manifest, rep)
	if err := platformCheck(x.Manifest); err != nil {
		rep.Warn(err)
	}
	rep.AchievedLevel = reporting.LevelIntegrity
	rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemPassed})
	return x
}

// CanRetainCheckpoint checks whether this build can plan a complete restore
// of the authenticated checkpoint. Do not execute adapters, run preflight,
// create a destination or consult the live project during retention.
func CanRetainCheckpoint(in VerifyInput, snapshotID string) bool {
	rep := reporting.New(NewID(), "verify")
	if !checkFileSignature(in.Archive, in.Trust, rep) {
		return false
	}
	x := verifyIntegrity(in, rep)
	if x == nil || rep.Finalize() != reporting.ExitOK || rep.SnapshotID != snapshotID || in.Adapters == nil {
		return false
	}
	m := x.Manifest
	if platformCheck(m) != nil || len(m.Resources) == 0 {
		return false
	}
	for _, r := range m.Resources {
		if r.TreeName() != "" && r.PayloadVersion != 2 {
			return false
		}
	}
	reg, err := in.Adapters(m, filepath.Join(filepath.Dir(in.Archive), "restore"))
	if err != nil {
		return false
	}
	g, err := graphOf(m)
	if err != nil {
		return false
	}
	plan, err := planner.Build(planner.Input{Operation: planner.Restore, Graph: g, Adapters: payloadCheck{reg, m}})
	return err == nil && plan.Executable() && len(plan.Skipped) == 0
}

// verifyBoot returns the manifest of an archive that passed its integrity
// and signature checks, whatever happened in the sandbox.
func verifyBoot(ctx context.Context, in VerifyInput, rep *reporting.Report) (manifestData []byte) {
	parent, err := os.MkdirTemp(in.StagingParent, "slopack-verify-")
	if err != nil {
		rep.Add(err)
		return nil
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
		manifestData: &manifestData,
	}, planner.Verify, rep)
	if !extracted {
		integrity := reporting.ItemFailed
		// A signature is checked only in an intact archive.
		if rep.Signature != nil {
			integrity = reporting.ItemBlocked
		}
		rep.Checks = append([]reporting.CheckResult{{ID: "integrity", Status: integrity}}, rep.Checks...)
		return nil
	}
	rep.Checks = append([]reporting.CheckResult{{ID: "integrity", Status: reporting.ItemPassed}}, rep.Checks...)
	rep.AchievedLevel = reporting.LevelIntegrity
	if in.DryRun || len(rep.Blockers) > 0 || rep.Cleanup == reporting.ItemFailed ||
		slices.ContainsFunc(rep.Errors, func(e reporting.Issue) bool { return e.Code != CodeCheckFailed }) {
		return manifestData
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
	return manifestData
}
