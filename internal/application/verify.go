package application

import (
	"fmt"
	"time"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/reporting"
)

type VerifyInput struct {
	Archive       string
	Identities    []age.Identity
	Level         reporting.Level
	StagingParent string
	Limits        archive.Limits
}

// Verify checks an archive. Only the integrity level (L1) exists so far: a
// full authenticated decryption and a check of every artifact against the
// manifest. Nothing in the archive is run.
func Verify(in VerifyInput) *reporting.Report {
	start := time.Now()
	rep := reporting.New(NewID(), "verify")
	defer finish(rep, start)
	rep.RequestedLevel = in.Level
	if in.Level != reporting.LevelIntegrity {
		rep.Add(&domain.Error{Code: CodeUnsupportedLevel, Message: fmt.Sprintf(
			"verify level %q is not available yet; use --level %s", in.Level, reporting.LevelIntegrity)})
		return rep
	}
	x, err := extract(in.Archive, in.Identities, in.StagingParent, in.Limits)
	if err != nil {
		rep.Add(err)
		rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemFailed})
		return rep
	}
	defer func() { _ = x.Remove() }()
	rep.SnapshotID = x.Manifest.SnapshotID
	if err := platformCheck(x.Manifest); err != nil {
		rep.Warn(err)
	}
	rep.AchievedLevel = reporting.LevelIntegrity
	rep.Checks = append(rep.Checks, reporting.CheckResult{ID: "integrity", Status: reporting.ItemPassed})
	return rep
}
