package platform

import (
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

func TestPortabilityLimits(t *testing.T) {
	unix := []string{"darwin", "linux"}
	for name, tc := range map[string]struct {
		paths []string
		host  string
		want  []domain.PlatformLimit
	}{
		"portable": {[]string{"src", "src/main.go", "console", "COM10", "LPT0", ".env", "a b"}, "linux", nil},
		"reserved": {[]string{"aux.c"}, "linux", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"reserved in any case": {[]string{"src/Nul"}, "linux",
			[]domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"reserved with spaces": {[]string{"com1 .txt"}, "linux", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"colon":                {[]string{"a:b"}, "darwin", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"control character":    {[]string{"a\x1bb"}, "linux", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"trailing dot":         {[]string{"notes."}, "linux", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"trailing space":       {[]string{"notes "}, "linux", []domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"directory once": {[]string{"con/a", "con/b"}, "linux",
			[]domain.PlatformLimit{{OS: unix, Code: CodeNameNotPortable}}},
		"case": {[]string{"README.md", "readme.md"}, "linux",
			[]domain.PlatformLimit{{OS: []string{"linux"}, Code: CodeCaseConflict}}},
		"case of a directory": {[]string{"Src/a", "src/b"}, "linux",
			[]domain.PlatformLimit{{OS: []string{"linux"}, Code: CodeCaseConflict}}},
		"case on a case-sensitive mac": {[]string{"A", "a"}, "darwin",
			[]domain.PlatformLimit{{OS: unix, Code: CodeCaseConflict}}},
	} {
		t.Run(name, func(t *testing.T) {
			got := PortabilityLimits(tc.paths, tc.host)
			if len(got) != len(tc.want) {
				t.Fatalf("limits = %+v, want %+v", got, tc.want)
			}
			for i, l := range got {
				if !slices.Equal(l.OS, tc.want[i].OS) || l.Code != tc.want[i].Code || l.Message == "" {
					t.Errorf("limit %+v, want %+v", l, tc.want[i])
				}
				if strings.ContainsFunc(l.Message, func(r rune) bool { return r < 0x20 }) {
					t.Errorf("message %q holds a control character", l.Message)
				}
			}
		})
	}
}
