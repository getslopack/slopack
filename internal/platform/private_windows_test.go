package platform

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestMakePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if others, err := othersWithAccess(dir); err != nil || len(others) == 0 {
		t.Fatalf("a new directory in temp is private to begin with (%v, %v): the test proves nothing", others, err)
	}
	if err := MakePrivate(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, file} {
		if others, err := othersWithAccess(p); err != nil || len(others) != 0 {
			t.Errorf("%s: others have access: %v, %v", p, others, err)
		}
	}
}

func TestWritePrivateTree(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		write func(context.Context, string, []string, io.Writer) error
		want  fs.FileMode
	}{
		"WriteTree": {func(ctx context.Context, dir string, paths []string, w io.Writer) error {
			_, err := WriteTree(ctx, dir, paths, nil, w)
			return err
		}, 0o644},
		"WritePrivateTree": {WritePrivateTree, 0o600},
	} {
		var buf bytes.Buffer
		if err := tc.write(context.Background(), dir, []string{".env"}, &buf); err != nil {
			t.Fatal(err)
		}
		hdr, err := tar.NewReader(&buf).Next()
		if err != nil || fs.FileMode(hdr.Mode) != tc.want {
			t.Errorf("%s recorded %v, %v; want %v", name, hdr, err, tc.want)
		}
	}
}
