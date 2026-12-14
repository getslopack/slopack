// Package kvdir is an example database adapter: a key-value store kept as a
// directory with one file per key. It shows that a database with its own
// payload format goes through the same workflow as PostgreSQL without changes
// to the core. It is used by tests and docs/adapters.md and is not registered
// in the binary.
package kvdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	ID = "db.kvdir"

	CodeInvalidArgument domain.Code = "kvdir.invalid_argument"
	CodeTargetNotEmpty  domain.Code = "kvdir.target_not_empty"
)

const indexName = "index.json"

// keyName also keeps keys valid as file and artifact names.
var keyName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Options struct {
	// Resource is the database's ID, for example database:cache.
	Resource domain.ResourceID
	// Dir holds the data, one file per key.
	Dir string
}

type KVDir struct {
	opt Options
}

func New(opt Options) (*KVDir, error) {
	r := domain.Resource{ID: opt.Resource, Kind: domain.KindDatabase, AdapterID: ID}
	if r.Validate() != nil || !filepath.IsAbs(opt.Dir) {
		return nil, invalid("a database resource ID and an absolute directory are required")
	}
	return &KVDir{opt: opt}, nil
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidArgument, Message: fmt.Sprintf(format, args...)}
}

// Metadata is stored in the manifest and checked against the index at restore.
type Metadata struct {
	Keys int `yaml:"keys"`
}

type index struct {
	Keys []string `json:"keys"`
}

func (k *KVDir) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindDatabase, PayloadVersion: 2, Capabilities: caps}
}

func (k *KVDir) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	if info, err := os.Stat(k.opt.Dir); err != nil || !info.IsDir() {
		return contracts.DiscoveryResult{}, nil
	}
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: k.opt.Resource, Kind: domain.KindDatabase, AdapterID: ID, Required: true},
	}}, nil
}

func (k *KVDir) keys() ([]string, error) {
	entries, err := os.ReadDir(k.opt.Dir)
	if err != nil {
		return nil, err
	}
	keys := []string{}
	for _, e := range entries {
		if !e.Type().IsRegular() || !keyName.MatchString(e.Name()) {
			return nil, invalid("%s holds %q, which is not a key file", k.opt.Dir, e.Name())
		}
		keys = append(keys, e.Name())
	}
	return keys, nil
}

func (k *KVDir) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	keys, err := k.keys()
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	for _, key := range keys {
		if err := copyTo(out, "values/"+key, filepath.Join(k.opt.Dir, key)); err != nil {
			return contracts.CaptureResult{}, err
		}
	}
	b, err := json.Marshal(index{Keys: keys})
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := write(out, indexName, b); err != nil {
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{Metadata: Metadata{Keys: len(keys)}}, nil
}

func copyTo(out contracts.ArtifactWriter, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w, err := out.Create(name, true)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, f); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func write(out contracts.ArtifactWriter, name string, b []byte) error {
	w, err := out.Create(name, false)
	if err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// Restore writes the keys into Dir, which must be missing or empty.
func (k *KVDir) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	var meta Metadata
	if in.DecodeMetadata != nil {
		if err := in.DecodeMetadata(&meta); err != nil {
			return contracts.RestoreResult{}, invalid("adapter metadata: %v", err)
		}
	}
	idx, err := readIndex(artifacts)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if in.DecodeMetadata != nil && len(idx.Keys) != meta.Keys {
		return contracts.RestoreResult{}, invalid("the index lists %d keys, the manifest %d", len(idx.Keys), meta.Keys)
	}
	// The archive may come from someone else: keys become file names.
	if i := slices.IndexFunc(idx.Keys, func(key string) bool { return !keyName.MatchString(key) }); i >= 0 {
		return contracts.RestoreResult{}, invalid("the index holds the invalid key %q", idx.Keys[i])
	}
	if err := os.MkdirAll(k.opt.Dir, 0o700); err != nil {
		return contracts.RestoreResult{}, err
	}
	if entries, err := os.ReadDir(k.opt.Dir); err != nil || len(entries) > 0 {
		return contracts.RestoreResult{}, &domain.Error{Code: CodeTargetNotEmpty, Resource: in.Resource.ID,
			Message: fmt.Sprintf("%s is not an empty directory; restore never merges keys", k.opt.Dir)}
	}
	for _, key := range idx.Keys {
		if err := restoreKey(artifacts, key, filepath.Join(k.opt.Dir, key)); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	return contracts.RestoreResult{}, nil
}

func readIndex(artifacts contracts.ArtifactReader) (index, error) {
	r, err := artifacts.Open(indexName)
	if err != nil {
		return index{}, invalid("the index is missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	var idx index
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&idx); err != nil {
		return index{}, invalid("the index is not valid: %v", err)
	}
	return idx, nil
}

func restoreKey(artifacts contracts.ArtifactReader, key, path string) error {
	r, err := artifacts.Open("values/" + key)
	if err != nil {
		return invalid("the value of %q is missing: %v", key, err)
	}
	defer func() { _ = r.Close() }()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Verify checks that every key file is readable.
func (k *KVDir) Verify(ctx context.Context, _ contracts.VerifyInput) (contracts.CheckResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CheckResult{}, err
	}
	_, err := k.keys()
	if errors.Is(err, fs.ErrNotExist) {
		return contracts.CheckResult{}, invalid("%s does not exist", k.opt.Dir)
	}
	return contracts.CheckResult{}, err
}
