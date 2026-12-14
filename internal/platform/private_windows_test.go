package platform

import (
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
