package kvdir

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
)

func adapter(t *testing.T, dir string) *KVDir {
	t.Helper()
	k, err := New(Options{Resource: "database:cache", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func fill(t *testing.T, dir string, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestContract(t *testing.T) {
	src := t.TempDir()
	fill(t, src, map[string]string{"greeting": "hello", "empty": ""})
	var restored string
	contracttest.Run(t, contracttest.Case{
		New: func(t *testing.T) contracts.Adapter { return adapter(t, src) },
		Empty: func(t *testing.T) contracts.Adapter {
			restored = filepath.Join(t.TempDir(), "kv")
			return adapter(t, restored)
		},
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			for k, want := range map[string]string{"greeting": "hello", "empty": ""} {
				if b, err := os.ReadFile(filepath.Join(restored, k)); err != nil || string(b) != want {
					t.Errorf("%s = %q, %v", k, b, err)
				}
			}
		},
	})
}

// memory is an archive namespace.
type memory map[string]*bytes.Buffer

type closer struct{ io.Writer }

func (closer) Close() error { return nil }

func (m memory) Create(name string, _ bool) (io.WriteCloser, error) {
	m[name] = &bytes.Buffer{}
	return closer{m[name]}, nil
}

func (m memory) Open(name string) (io.ReadCloser, error) {
	b, ok := m[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

func decoder(keys int) func(any) error {
	return func(v any) error {
		*v.(*Metadata) = Metadata{Keys: keys}
		return nil
	}
}

func TestRestoreRefusesUnsafeInput(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	fill(t, src, map[string]string{"a": "1"})
	store := memory{}
	if _, err := adapter(t, src).Capture(ctx, contracts.CaptureInput{}, store); err != nil {
		t.Fatal(err)
	}

	used := t.TempDir()
	fill(t, used, map[string]string{"other": "x"})
	_, err := adapter(t, used).Restore(ctx, contracts.RestoreInput{DecodeMetadata: decoder(1)}, store)
	code(t, err, CodeTargetNotEmpty)

	_, err = adapter(t, t.TempDir()).Restore(ctx, contracts.RestoreInput{DecodeMetadata: decoder(2)}, store)
	code(t, err, CodeInvalidArgument)

	parent := t.TempDir()
	hostile := memory{indexName: bytes.NewBufferString(`{"keys":["../escaped"]}`), "values/../escaped": bytes.NewBufferString("x")}
	_, err = adapter(t, filepath.Join(parent, "kv")).Restore(ctx, contracts.RestoreInput{DecodeMetadata: decoder(1)}, hostile)
	code(t, err, CodeInvalidArgument)
	if _, err := os.Stat(filepath.Join(parent, "escaped")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a key outside the directory was written: %v", err)
	}
}

func TestCaptureRefusesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	fill(t, dir, map[string]string{"Not A Key": "x"})
	_, err := adapter(t, dir).Capture(context.Background(), contracts.CaptureInput{}, memory{})
	code(t, err, CodeInvalidArgument)
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeTargetNotEmpty} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}
