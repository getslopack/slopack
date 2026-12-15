package platform

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/getslopack/slopack/internal/domain"
)

func wantCode(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func write(t *testing.T, path, data string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestTreeRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(src, "conf", "app.conf"), "a=1\n", 0o640)
	write(t, filepath.Join(src, "conf", "empty"), "", 0o644)
	write(t, filepath.Join(src, "ro", "kept"), "x", 0o444)
	if err := os.Mkdir(filepath.Join(src, "ro", "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(src, "ro"), 0o755) })
	old := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	if err := os.Chtimes(filepath.Join(src, "run.sh"), old, old); err != nil {
		t.Fatal(err)
	}

	paths := []string{"conf", "conf/app.conf", "conf/empty", "ro", "ro/kept", "ro/nested", "run.sh"}
	var buf bytes.Buffer
	if _, err := WriteTree(context.Background(), src, paths, nil, &buf); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if err := ExtractTree(context.Background(), dst, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dst, "ro"), 0o755) })
	for _, p := range paths {
		a, err := os.Lstat(filepath.Join(src, p))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.Lstat(filepath.Join(dst, p))
		if err != nil {
			t.Fatal(err)
		}
		if a.Mode() != b.Mode() {
			t.Errorf("%s: mode %v, want %v", p, b.Mode(), a.Mode())
		}
		if !a.IsDir() {
			x, _ := os.ReadFile(filepath.Join(src, p))
			y, _ := os.ReadFile(filepath.Join(dst, p))
			if !bytes.Equal(x, y) || !a.ModTime().Equal(b.ModTime()) {
				t.Errorf("%s: content or mtime differ: %v vs %v", p, b.ModTime(), a.ModTime())
			}
		}
	}

	// A second tree may share directories but never replaces a file.
	write(t, filepath.Join(dst, "conf", "app.conf.new"), "", 0o600)
	err := ExtractTree(context.Background(), dst, bytes.NewReader(buf.Bytes()))
	wantCode(t, err, CodeFileExists)
	if got, _ := os.ReadFile(filepath.Join(dst, "conf", "app.conf")); string(got) != "a=1\n" {
		t.Errorf("existing file was changed to %q", got)
	}
}

func TestWriteTreeReportsChangedFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"log", "calm"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A writer rewrites log in place, with the same length, while it is read.
	afterRead = func(p string) {
		if p == "log" {
			later := time.Now().Add(time.Minute)
			if err := os.WriteFile(filepath.Join(dir, p), []byte("new"), 0o644); err != nil {
				t.Error(err)
			}
			if err := os.Chtimes(filepath.Join(dir, p), later, later); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { afterRead = func(string) {} })
	var buf bytes.Buffer
	changed, err := WriteTree(context.Background(), dir, []string{"calm", "log"}, nil, &buf)
	if err != nil || !slices.Equal(changed, []string{"log"}) {
		t.Errorf("changed = %q, %v", changed, err)
	}
}

func TestWriteTreeRejectsSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	special := specialFiles(t, dir)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(special, "link") {
		var buf bytes.Buffer
		_, err := WriteTree(context.Background(), dir, []string{p}, nil, &buf)
		wantCode(t, err, CodeUnsupportedFile)
	}
	var buf bytes.Buffer
	if _, err := WriteTree(context.Background(), dir, []string{"../outside"}, nil, &buf); err == nil {
		t.Error("a path outside the directory was read")
	}
}

func TestExtractTreeRejectsHostileEntries(t *testing.T) {
	file := func(name string) tar.Header {
		return tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}
	}
	cases := map[string]tar.Header{
		"parent":     file("../escape"),
		"absolute":   file("/tmp/escape"),
		"unclean":    file("a/../escape"),
		"backslash":  file(`a\..\escape`),
		"empty name": file(""),
		"symlink":    {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
		"hardlink":   {Name: "hard", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
		"device":     {Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3},
		"block":      {Name: "blk", Typeflag: tar.TypeBlock, Devmajor: 8},
		"fifo":       {Name: "fifo", Typeflag: tar.TypeFifo},
	}
	for name, hdr := range cases {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dst := filepath.Join(parent, "target")
			if err := os.Mkdir(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			if err := tw.WriteHeader(&hdr); err != nil {
				t.Fatal(err)
			}
			if hdr.Size > 0 {
				_, _ = tw.Write([]byte("x"))
			}
			_ = tw.Close()
			wantCode(t, ExtractTree(context.Background(), dst, &buf), CodeInvalidTree)
			for _, d := range []string{parent, dst} {
				if entries, _ := os.ReadDir(d); len(entries) != map[bool]int{true: 1, false: 0}[d == parent] {
					t.Errorf("%s holds %d entries", d, len(entries))
				}
			}
		})
	}
}

func TestExtractTreeDoesNotFollowTargetSymlinks(t *testing.T) {
	outside := t.TempDir()
	dst := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dst, "link")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "link/x", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	if err := ExtractTree(context.Background(), dst, &buf); err == nil {
		t.Error("extracted through a symbolic link")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote %d entries outside the target", len(entries))
	}
}

func TestExtractTreeRejectsTruncatedStream(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "big"), string(bytes.Repeat([]byte("x"), 10000)), 0o644)
	var buf bytes.Buffer
	if _, err := WriteTree(context.Background(), src, []string{"big"}, nil, &buf); err != nil {
		t.Fatal(err)
	}
	wantCode(t, ExtractTree(context.Background(), t.TempDir(), bytes.NewReader(buf.Bytes()[:5000])), CodeInvalidTree)
}

func tarOf(t *testing.T, entries ...tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, hdr := range entries {
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			_, _ = tw.Write(bytes.Repeat([]byte("x"), int(hdr.Size)))
		}
	}
	_ = tw.Close()
	return &buf
}

func TestExtractTreeRejectsConflictingEntries(t *testing.T) {
	file := func(name string) tar.Header {
		return tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}
	}
	for name, tc := range map[string]struct {
		entries []tar.Header
		want    domain.Code
	}{
		"duplicate file":      {[]tar.Header{file("a"), file("a")}, CodeFileExists},
		"file under a file":   {[]tar.Header{file("a"), file("a/b")}, CodeInvalidTree},
		"directory as a file": {[]tar.Header{file("a"), {Name: "a/", Typeflag: tar.TypeDir, Mode: 0o755}}, CodeInvalidTree},
	} {
		t.Run(name, func(t *testing.T) {
			wantCode(t, ExtractTree(context.Background(), t.TempDir(), tarOf(t, tc.entries...)), tc.want)
		})
	}
}

func TestExtractTreeDropsSpecialModeBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no permission bits besides read-only")
	}
	dst := t.TempDir()
	err := ExtractTree(context.Background(), dst, tarOf(t,
		tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o1777},
		tar.Header{Name: "d/run", Typeflag: tar.TypeReg, Mode: 0o6755, Size: 1}))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{"d": fs.ModeDir | 0o777, "d/run": 0o755} {
		if info, err := os.Stat(filepath.Join(dst, name)); err != nil || info.Mode() != want {
			t.Errorf("%s: %v, %v; want %v", name, info.Mode(), err, want)
		}
	}
}

func TestLocalPath(t *testing.T) {
	cases := map[string]bool{
		".env": true, "secrets/api_key": true, "a/b/c": true,
		"": false, ".": true, "../x": false, "a/../x": false, "/etc": false, "a//b": false, "a/": false, `a\b`: false,
	}
	if runtime.GOOS == "windows" {
		cases["NUL"], cases["c:x"], cases["C:/x"] = false, false, false
	}
	for p, want := range cases {
		if got := LocalPath(p); got != want {
			t.Errorf("LocalPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestPrivateFiles(t *testing.T) {
	dst := t.TempDir()
	err := ExtractTree(context.Background(), dst, tarOf(t,
		tar.Header{Name: ".env", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1},
		tar.Header{Name: "secret.d/", Typeflag: tar.TypeDir, Mode: 0o700}))
	if err != nil {
		t.Fatal(err)
	}
	private := func(p string) bool {
		t.Helper()
		ok, err := IsPrivate(filepath.Join(dst, p))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !private(".env") || !private("secret.d") {
		t.Error("a 0600 file or 0700 directory was not restored private")
	}

	dir := filepath.Join(dst, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := MakePrivate(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "journal"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !private("state") || !private("state/journal") {
		t.Error("a file in a private directory is not private")
	}

	var buf bytes.Buffer
	if _, err := WriteTree(context.Background(), dst, []string{".env", "state", "state/journal"}, nil, &buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if fs.FileMode(hdr.Mode)&0o077 != 0 {
			t.Errorf("%s was captured with mode %o", hdr.Name, hdr.Mode)
		}
	}
}

func TestWriteTreeExecutable(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o644)
	write(t, filepath.Join(src, "bin", "tool"), "#!/bin/sh\n", 0o600)
	write(t, filepath.Join(src, "notes"), "", 0o644)
	paths := []string{"bin", "bin/tool", "notes", "run.sh"}
	executable := []string{"bin/tool", "run.sh"}
	modes := func(executable []string) map[string]int64 {
		t.Helper()
		var buf bytes.Buffer
		if _, err := WriteTree(context.Background(), src, paths, executable, &buf); err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		tr := tar.NewReader(&buf)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			got[h.Name] = h.Mode
		}
		return got
	}
	base := modes(nil)

	for _, derived := range []bool{false, true} {
		old := derivedModes
		derivedModes = derived
		got := modes(executable)
		derivedModes = old
		for _, p := range paths {
			want := base[p]
			if derived && (p == "run.sh" || p == "bin/tool") {
				want |= want & 0o444 >> 2
			}
			if got[p] != want {
				t.Errorf("derived %v: %s mode %o, want %o", derived, p, got[p], want)
			}
		}
	}
}
