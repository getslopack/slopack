package application

import (
	"fmt"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/reporting"
)

const (
	CodePlatformBound       domain.Code = "snapshot.platform_bound"
	CodePlatformExcluded    domain.Code = "snapshot.platform_excluded"
	CodePlatformUnsupported domain.Code = "restore.platform_unsupported"
	CodeNotPortable         domain.Code = "snapshot.not_portable"

	// ReasonDeclared is the reason of a limit the project config declares.
	ReasonDeclared domain.Code = "snapshot.declared_platform"
)

// restorePlatforms returns the systems every limit allows, and the reasons
// of those that exclude any. Nil if they exclude none. The system the
// snapshot is taken on must remain.
func restorePlatforms(limits []domain.PlatformLimit) (*manifest.RestorePlatforms, error) {
	os := domain.OperatingSystems
	var reasons []manifest.PlatformReason
	for _, l := range limits {
		if !slices.Contains(l.OS, hostOS) {
			return nil, &domain.Error{Code: CodePlatformExcluded, Message: fmt.Sprintf(
				"the snapshot could not be restored on %s, where it is taken: %s", hostOS, l.Message)}
		}
		excludes := func(s string) bool { return !slices.Contains(l.OS, s) }
		if slices.ContainsFunc(domain.OperatingSystems, excludes) {
			reasons = append(reasons, manifest.PlatformReason{Code: l.Code, Message: l.Message})
			os = slices.DeleteFunc(slices.Clone(os), excludes)
		}
	}
	if len(reasons) == 0 {
		return nil, nil
	}
	kept := reasons[:min(len(reasons), manifest.MaxReasons)]
	return &manifest.RestorePlatforms{OS: os, Reasons: kept, Omitted: len(reasons) - len(kept)}, nil
}

// bound warns that the archive can be restored only where rp allows.
func bound(rep *reporting.Report, rp *manifest.RestorePlatforms) {
	if rp != nil {
		rep.Add(&domain.Error{Code: CodePlatformBound, Message: "the archive can be restored " + because(rp)})
	}
}

func notPortable(rp *manifest.RestorePlatforms) error {
	return &domain.Error{Code: CodeNotPortable, Message: "--require-portable: the archive could be restored " + because(rp)}
}

// because names the systems rp allows and its first reason.
func because(rp *manifest.RestorePlatforms) string {
	s := fmt.Sprintf("only on %s, because %s", strings.Join(rp.OS, ", "), rp.Reasons[0].Message)
	if more := len(rp.Reasons) - 1 + rp.Omitted; more > 0 {
		s += fmt.Sprintf(", and for %d more reasons", more)
	}
	return s
}

// platformCheck refuses an archive that cannot be restored on this system.
func platformCheck(m *manifest.Manifest) error {
	rp := m.Project.RestorePlatforms
	if rp == nil || slices.Contains(rp.OS, hostOS) {
		return nil
	}
	return &domain.Error{Code: CodePlatformUnsupported, Message: fmt.Sprintf(
		"this archive can be restored %s; this system is %s", because(rp), hostOS)}
}
