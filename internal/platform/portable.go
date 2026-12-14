package platform

import (
	"fmt"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
)

// Reasons of the limits PortabilityLimits finds.
const (
	CodeNameNotPortable domain.Code = "platform.name_not_portable"
	CodeCaseConflict    domain.Code = "platform.case_conflict"
)

// PortabilityLimits returns a limit for each name in paths that some
// systems cannot create: names Windows does not allow, and names that
// differ only in case, which macOS and Windows treat as one by default.
// paths are relative, with forward slashes; their parent directories are
// checked too, once each. host is never excluded: the names exist there.
func PortabilityLimits(paths []string, host string) []domain.PlatformLimit {
	var out []domain.PlatformLimit
	add := func(code domain.Code, excluded []string, format string, args ...any) {
		os := slices.DeleteFunc(slices.Clone(domain.OperatingSystems), func(s string) bool {
			return s != host && slices.Contains(excluded, s)
		})
		if len(os) < len(domain.OperatingSystems) {
			out = append(out, domain.PlatformLimit{OS: os, Code: code, Message: fmt.Sprintf(format, args...)})
		}
	}
	seen := map[string]bool{}
	folded := map[string]string{}
	for _, p := range paths {
		for i := range len(p) + 1 {
			if i < len(p) && p[i] != '/' {
				continue
			}
			prefix := p[:i]
			if seen[prefix] {
				continue
			}
			seen[prefix] = true
			if why := windowsName(prefix[strings.LastIndex(prefix, "/")+1:]); why != "" {
				add(CodeNameNotPortable, []string{"windows"}, "%q: %s on Windows", prefix, why)
			}
			key := strings.ToLower(prefix)
			if other, ok := folded[key]; ok {
				add(CodeCaseConflict, []string{"darwin", "windows"}, "%q and %q differ only in case, which macOS and Windows do not tell apart", other, prefix)
			} else {
				folded[key] = prefix
			}
		}
	}
	return out
}

// windowsName says why Windows cannot create a file named name, or returns "".
func windowsName(name string) string {
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"\|?*`, r) {
			return fmt.Sprintf("%q is not allowed in a name", r)
		}
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return "a name cannot end with a dot or a space"
	}
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch {
	case base == "CON", base == "PRN", base == "AUX", base == "NUL",
		len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9':
		return base + " is a reserved name"
	}
	return ""
}
