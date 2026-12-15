package application

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/reporting"
)

func limit(msg string, os ...string) domain.PlatformLimit {
	return domain.PlatformLimit{OS: os, Code: "test.limit", Message: msg}
}

func (e *env) snapshotLimited(limits ...domain.PlatformLimit) *reporting.Report {
	e.t.Helper()
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(e.t, source()...), Version: "0.0.0-test", Platforms: limits,
	})
}

func hasWarning(rep *reporting.Report, code domain.Code) bool {
	return slices.ContainsFunc(rep.Warnings, func(is reporting.Issue) bool { return is.Code == code })
}

// TestPlatformBoundArchive checks that an archive limited to some systems
// says so, and cannot be restored on the others.
func TestPlatformBoundArchive(t *testing.T) {
	t.Cleanup(func(old string) func() { return func() { hostOS = old } }(hostOS))
	hostOS = "windows"
	e := newEnv(t)
	rep := e.snapshotLimited(limit("it runs Windows containers", "windows"))
	status(t, rep, reporting.StatusPassed)
	if !hasWarning(rep, CodePlatformBound) {
		t.Errorf("warnings = %+v", rep.Warnings)
	}

	f, err := os.Open(e.output)
	if err != nil {
		t.Fatal(err)
	}
	x, err := archive.Extract(f, []age.Identity{e.identity}, t.TempDir(), archive.DefaultLimits())
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if rp := x.Manifest.Project.RestorePlatforms; rp == nil || !slices.Equal(rp.OS, []string{"windows"}) {
		t.Errorf("restore_platforms = %+v", rp)
	}
	doc, _ := os.ReadFile(filepath.Join(x.Dir, "RESTORE.md"))
	_ = x.Remove()
	if !strings.Contains(string(doc), "restored only on windows") || !strings.Contains(string(doc), "it runs Windows containers") {
		t.Errorf("RESTORE.md:\n%s", doc)
	}

	hostOS = "linux"
	for _, dryRun := range []bool{true, false} {
		dir := filepath.Join(t.TempDir(), "restored")
		res := e.restore(newTarget(), dir, func(in *RestoreInput) {
			in.DryRun, in.Interactive, in.Confirm = dryRun, true, func(planner.Plan) bool { return true }
		})
		status(t, res, reporting.StatusBlocked, CodePlatformUnsupported)
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dry run %v: a blocked restore created the target", dryRun)
		}
	}
	v := Verify(context.Background(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelIntegrity,
		StagingParent: t.TempDir(), Limits: archive.DefaultLimits()})
	status(t, v, reporting.StatusPassed)
	if !hasWarning(v, CodePlatformUnsupported) {
		t.Errorf("verify warnings = %+v", v.Warnings)
	}

	hostOS = "windows"
	tg := newTarget()
	res := e.restore(tg, filepath.Join(t.TempDir(), "restored"), func(in *RestoreInput) {
		in.Interactive, in.Confirm = true, func(planner.Plan) bool { return true }
	})
	status(t, res, reporting.StatusPassed)
	if data, _ := tg.db.Data("database:main"); string(data) != "rows" {
		t.Errorf("restored %q", data)
	}
}

func TestSnapshotExcludingItsSystem(t *testing.T) {
	t.Cleanup(func(old string) func() { return func() { hostOS = old } }(hostOS))
	hostOS = "linux"
	e := newEnv(t)
	rep := e.snapshotLimited(limit("it runs Windows containers", "windows"))
	status(t, rep, reporting.StatusFailed, CodePlatformExcluded)
	if _, err := os.Lstat(e.output); !errors.Is(err, os.ErrNotExist) {
		t.Error("an archive was written")
	}
}

func TestRestorePlatforms(t *testing.T) {
	t.Cleanup(func(old string) func() { return func() { hostOS = old } }(hostOS))
	hostOS = "linux"
	many := []domain.PlatformLimit{limit("any", domain.OperatingSystems...)}
	for i := range manifest.MaxReasons + 2 {
		many = append(many, limit(fmt.Sprint(i), "darwin", "linux"))
	}
	for name, tc := range map[string]struct {
		limits  []domain.PlatformLimit
		os      []string
		reasons []string
		omitted int
	}{
		"none":         {nil, nil, nil, 0},
		"any system":   {[]domain.PlatformLimit{limit("any", domain.OperatingSystems...)}, nil, nil, 0},
		"intersection": {[]domain.PlatformLimit{limit("a", "linux", "windows"), limit("b", "darwin", "linux")}, []string{"linux"}, []string{"a", "b"}, 0},
		"many reasons": {many, []string{"darwin", "linux"}, nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			rp, err := restorePlatforms(tc.limits)
			if err != nil {
				t.Fatal(err)
			}
			if tc.os == nil {
				if rp != nil {
					t.Errorf("restore_platforms = %+v, want none", rp)
				}
				return
			}
			var reasons []string
			for _, r := range rp.Reasons {
				reasons = append(reasons, r.Message)
			}
			if !slices.Equal(rp.OS, tc.os) || rp.Omitted != tc.omitted || len(rp.Reasons) > manifest.MaxReasons ||
				tc.reasons != nil && !slices.Equal(reasons, tc.reasons) {
				t.Errorf("restore_platforms = %+v", rp)
			}
			if rp.Reasons[0].Message == "any" {
				t.Error("a limit that excludes nothing is listed as a reason")
			}
		})
	}
}

func TestRequirePortable(t *testing.T) {
	for name, tc := range map[string]struct {
		dryRun bool
		limits []domain.PlatformLimit
		want   reporting.Status
		codes  []domain.Code
	}{
		"portable":        {false, nil, reporting.StatusPassed, nil},
		"declared":        {false, []domain.PlatformLimit{limit("declared", hostOS)}, reporting.StatusBlocked, []domain.Code{CodeNotPortable}},
		"declared, dry":   {true, []domain.PlatformLimit{limit("declared", hostOS)}, reporting.StatusBlocked, []domain.Code{CodeNotPortable}},
		"excludes no one": {false, []domain.PlatformLimit{limit("any", domain.OperatingSystems...)}, reporting.StatusPassed, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if err := os.MkdirAll(e.project, 0o755); err != nil {
				t.Fatal(err)
			}
			rep := Snapshot(context.Background(), SnapshotInput{
				ProjectDir: e.project, ProjectName: "app", Output: e.output,
				Recipients: []age.Recipient{e.identity.Recipient()}, Adapters: register(t, source()...),
				Version: "0.0.0-test", Platforms: tc.limits, RequirePortable: true, DryRun: tc.dryRun,
			})
			status(t, rep, tc.want, tc.codes...)
			if _, err := os.Lstat(e.output); (err == nil) != (tc.want == reporting.StatusPassed && !tc.dryRun) {
				t.Errorf("archive written: %v", err == nil)
			}
		})
	}
}
