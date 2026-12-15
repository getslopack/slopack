package recipe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Origins of a recipe, recorded with the snapshot.
const (
	OriginBuiltin = "builtin"
	OriginUser    = "user"
	OriginProject = "project"
)

// Loaded is a recipe with the bytes it was parsed from.
type Loaded struct {
	*Recipe
	Data   []byte
	Origin string
}

func (l Loaded) sum() string {
	s := sha256.Sum256(l.Data)
	return hex.EncodeToString(s[:])
}

// Library holds the recipes a snapshot can use: each id once, a project's
// recipe over a user's, and a user's over a built-in one.
type Library struct {
	recipes []Loaded
}

// Load reads the built-in recipes, then the *.yaml files of userDir and
// projectDir, each of which may be empty or missing.
func Load(userDir, projectDir string) (*Library, error) {
	entries, err := builtinFS.ReadDir("builtin")
	if err != nil {
		return nil, err
	}
	lib := &Library{}
	for _, e := range entries {
		data, err := builtinFS.ReadFile("builtin/" + e.Name())
		if err != nil {
			return nil, err
		}
		if err := lib.add(data, OriginBuiltin, e.Name()); err != nil {
			return nil, err
		}
	}
	for _, src := range []struct{ dir, origin string }{{userDir, OriginUser}, {projectDir, OriginProject}} {
		if src.dir == "" {
			continue
		}
		files, err := filepath.Glob(filepath.Join(src.dir, "*.yaml"))
		if err != nil {
			return nil, err
		}
		slices.Sort(files)
		for _, f := range files {
			data, err := os.ReadFile(f)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if err := lib.add(data, src.origin, f); err != nil {
				return nil, err
			}
		}
	}
	return lib, nil
}

func (lib *Library) add(data []byte, origin, file string) error {
	if len(data) > MaxSize {
		return invalid("%s is larger than %d bytes", file, MaxSize)
	}
	r, err := Parse(data)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if origin == OriginBuiltin && strings.TrimSuffix(filepath.Base(file), ".yaml") != r.ID {
		return fmt.Errorf("built-in recipe %s has id %q", file, r.ID)
	}
	l := Loaded{Recipe: r, Data: data, Origin: origin}
	if i := slices.IndexFunc(lib.recipes, func(x Loaded) bool { return x.ID == r.ID }); i >= 0 {
		lib.recipes[i] = l
		return nil
	}
	lib.recipes = append(lib.recipes, l)
	return nil
}

// Get returns the recipe with id.
func (lib *Library) Get(id string) (Loaded, bool) {
	i := slices.IndexFunc(lib.recipes, func(x Loaded) bool { return x.ID == id })
	if i < 0 {
		return Loaded{}, false
	}
	return lib.recipes[i], true
}

// IDs lists the recipes, in the order detection tries them.
func (lib *Library) IDs() []string {
	out := make([]string, len(lib.recipes))
	for i, r := range lib.recipes {
		out[i] = r.ID
	}
	return out
}

// Detect returns the recipes whose detect rules match dir.
func (lib *Library) Detect(dir string) ([]Loaded, error) {
	var out []Loaded
	for _, r := range lib.recipes {
		ok, err := r.Detect.matches(dir)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d Detect) matches(dir string) (bool, error) {
	exists := func(name string) (bool, error) {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	for _, f := range d.AllOf {
		if ok, err := exists(f); !ok || err != nil {
			return false, err
		}
	}
	if len(d.AnyOf) > 0 {
		found := false
		for _, f := range d.AnyOf {
			ok, err := exists(f)
			if err != nil {
				return false, err
			}
			found = found || ok
		}
		if !found {
			return false, nil
		}
	}
	for _, f := range d.NoneOf {
		if ok, err := exists(f); ok || err != nil {
			return false, err
		}
	}
	return true, nil
}
