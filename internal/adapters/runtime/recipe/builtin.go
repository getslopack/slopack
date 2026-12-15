package recipe

import (
	"embed"
	"fmt"
	"path"
	"strings"
)

//go:embed builtin/*.yaml
var builtinFS embed.FS

// Builtin returns the recipes compiled into slopack, each named after its id.
func Builtin() ([]*Recipe, error) {
	entries, err := builtinFS.ReadDir("builtin")
	if err != nil {
		return nil, err
	}
	out := make([]*Recipe, 0, len(entries))
	for _, e := range entries {
		data, err := builtinFS.ReadFile(path.Join("builtin", e.Name()))
		if err != nil {
			return nil, err
		}
		r, err := Parse(data)
		if err != nil {
			return nil, fmt.Errorf("built-in recipe %s: %w", e.Name(), err)
		}
		if want := strings.TrimSuffix(e.Name(), ".yaml"); r.ID != want {
			return nil, fmt.Errorf("built-in recipe %s has id %q", e.Name(), r.ID)
		}
		out = append(out, r)
	}
	return out, nil
}
