package files

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

// Read only captured dotenv files. Do not source shell code, expand
// substitutions or inspect the host's process environment.
func externalDatabases(ctx context.Context, dir string, files []string) ([]error, error) {
	var issues []error
	for _, name := range files {
		base := strings.ToLower(path.Base(name))
		if !strings.HasSuffix(base, ".env") && !strings.HasPrefix(base, ".env.") {
			continue
		}
		f, err := os.OpenInRoot(dir, filepath.FromSlash(name))
		if err != nil {
			return nil, err
		}
		keys, err := connectionKeys(ctx, f)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			issues = append(issues, &domain.Error{Code: CodeExternalDatabase, Resource: resourceID,
				Message: fmt.Sprintf("%s sets %s. Slopack captures the file. Check the connection and back up any external database separately", name, k)})
		}
	}
	return issues, nil
}

func connectionKeys(ctx context.Context, f *os.File) ([]string, error) {
	var keys []string
	seen := map[string]bool{}
	r := bufio.NewReader(f)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Cap the retained prefix even for long, unrelated inline keys.
		line, more, err := r.ReadLine()
		if err != nil {
			if err == io.EOF {
				return keys, nil
			}
			return nil, err
		}
		s := strings.TrimSpace(strings.TrimPrefix(string(line), "\ufeff"))
		for more {
			_, more, err = r.ReadLine()
			if err != nil && err != io.EOF {
				return nil, err
			}
		}
		if strings.HasPrefix(s, "export ") || strings.HasPrefix(s, "export\t") {
			s = strings.TrimSpace(s[len("export"):])
		}
		key, value, ok := strings.Cut(s, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || seen[key] || strings.HasPrefix(value, "#") {
			continue
		}
		if len(value) > 0 && (value[0] == '"' || value[0] == '\'') {
			value, _, _ = strings.Cut(value[1:], value[:1])
		} else if v, _, ok := strings.Cut(value, " #"); ok {
			value = v
		}
		if _, _, dep := policy.DatabaseEndpoint(key, value); dep {
			seen[key] = true
			keys = append(keys, key)
		}
	}
}
