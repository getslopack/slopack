package recipe

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxValueFile bounds a project file a value is read from.
const maxValueFile = 1 << 20

// read returns the value v names in dir, normalized, and whether its file
// exists. A file that exists but holds no such value yields "".
func (v Value) read(dir string) (string, bool, error) {
	data, err := readProjectFile(dir, v.File)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var raw string
	switch v.Format {
	case "":
		raw, _, _ = strings.Cut(string(data), "\n")
	case "tool-versions":
		raw = toolVersions(data, v.Key)
	case "line":
		raw = line(data, v.Key)
	case "json":
		raw = jsonValue(data, v.Key)
	case "toml":
		raw = tomlValue(data, v.Key)
	}
	return normalize(raw, v.Prefix), true, nil
}

// holds reports whether a when condition holds: its value is present and
// not empty, or, without a format, its file exists.
func (v Value) holds(dir string) (bool, error) {
	val, exists, err := v.read(dir)
	if v.Format == "" {
		return exists, err
	}
	return val != "", err
}

func readProjectFile(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxValueFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxValueFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, maxValueFile)
	}
	return data, nil
}

// normalize trims a value, removes prefix, which must start it, a leading
// v before a digit, and a +build suffix.
func normalize(s, prefix string) string {
	s = strings.TrimSpace(s)
	if prefix != "" {
		var ok bool
		if s, ok = strings.CutPrefix(s, prefix); !ok {
			return ""
		}
	}
	if len(s) > 1 && s[0] == 'v' && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}
	s, _, _ = strings.Cut(s, "+")
	return strings.TrimSpace(s)
}

// toolVersions returns the first version of tool in an asdf .tool-versions file.
func toolVersions(data []byte, tool string) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		text, _, _ := strings.Cut(sc.Text(), "#")
		if f := strings.Fields(text); len(f) >= 2 && f[0] == tool {
			return f[1]
		}
	}
	return ""
}

// line returns what follows key on the first line that starts with it, as
// in go.mod (go 1.22.3) or a Gemfile (ruby "3.3.0"): up to a comma or a
// comment, without quotes.
func line(data []byte, key string) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || f[0] != key {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), key))
		rest, _, _ = strings.Cut(rest, ",")
		rest, _, _ = strings.Cut(rest, "#")
		return strings.Trim(strings.TrimSpace(rest), `"'`)
	}
	return ""
}

// jsonValue returns the scalar at a dotted path, or "".
func jsonValue(data []byte, key string) string {
	var v any
	if json.Unmarshal(data, &v) != nil {
		return ""
	}
	for _, k := range strings.Split(key, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

// tomlValue returns the string or number at a dotted path. It reads the
// subset of TOML that tool versions use: [tables], and key = value lines
// with bare, quoted, or dotted keys. Inline tables and arrays yield "".
func tomlValue(data []byte, key string) string {
	table := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		text := strings.TrimSpace(sc.Text())
		switch {
		case text == "" || strings.HasPrefix(text, "#"):
			continue
		case strings.HasPrefix(text, "[["):
			table = "\x00" // arrays of tables hold nothing we read
			continue
		case strings.HasPrefix(text, "["):
			name, _, _ := strings.Cut(strings.TrimPrefix(text, "["), "]")
			table = tomlKey(name)
			continue
		}
		k, val, ok := strings.Cut(text, "=")
		if !ok {
			continue
		}
		full := tomlKey(k)
		if table != "" {
			full = table + "." + full
		}
		if full == key {
			return tomlScalar(strings.TrimSpace(val))
		}
	}
	return ""
}

func tomlKey(k string) string {
	parts := strings.Split(strings.TrimSpace(k), ".")
	for i, p := range parts {
		parts[i] = strings.Trim(strings.TrimSpace(p), `"'`)
	}
	return strings.Join(parts, ".")
}

func tomlScalar(v string) string {
	if v == "" {
		return ""
	}
	switch q := v[0]; q {
	case '"', '\'':
		if end := strings.IndexByte(v[1:], q); end >= 0 {
			return v[1 : end+1]
		}
		return ""
	case '{', '[':
		return ""
	}
	v, _, _ = strings.Cut(v, "#")
	return strings.TrimSpace(v)
}
