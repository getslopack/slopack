package recipe

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	"github.com/getslopack/slopack/internal/platform"
)

var (
	// exactVersion has three numeric parts, and maybe a pre-release, such as
	// 20.11.1 or 3.13.0rc1.
	exactVersion = regexp.MustCompile(`^\d+\.\d+\.\d+([.-]?[0-9A-Za-z][0-9A-Za-z.-]*)?$`)
	// partialVersion names a line of releases, such as 20 or 3.12.
	partialVersion = regexp.MustCompile(`^\d+(\.\d+)?$`)
	versionInText  = regexp.MustCompile(`\d+\.\d+(\.\d+)?`)
)

// pinned reports whether v names one release.
func pinned(v string) bool { return exactVersion.MatchString(v) }

// within reports whether the installed version is in a partial one.
func within(installed, partial string) bool {
	return installed == partial || strings.HasPrefix(installed, partial+".")
}

// probes are how the version of a tool is asked for, where it is not
// "<tool> --version".
var probes = map[string][]string{
	"python": {"python3", "--version"},
	"go":     {"go", "version"},
}

// probe returns the version of tool that runs in dir, or "" if it does not
// run. Version managers that pick a version per directory, as mise and
// asdf do, answer for the project.
func probe(ctx context.Context, runner platform.Runner, dir, tool string) string {
	args, ok := probes[tool]
	if !ok {
		args = []string{tool, "--version"}
	}
	var out bytes.Buffer
	if runner.Run(ctx, platform.Command{Path: args[0], Args: args[1:], Dir: dir, Stdout: &out}) != nil {
		return ""
	}
	return versionInText.FindString(out.String())
}
