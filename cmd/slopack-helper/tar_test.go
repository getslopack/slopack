//go:build unix

package main

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func write(t *testing.T, path, data string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// entries lists a captured stream as "name type mode linkname".
func entries(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(h.Name+" "+string(h.Typeflag)+" "+fs.FileMode(h.Mode).String()+" "+h.Linkname))
	}
}

func TestCaptureRestore(t *testing.T) {
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "dir", "a.txt"), "alpha", 0o640)
	if err := os.Link(filepath.Join(src, "dir", "a.txt"), filepath.Join(src, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir/a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "run.sh"), "#!/bin/sh\n", 0o755|fs.ModeSetgid)
	old := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	if err := os.Chtimes(filepath.Join(src, "dir"), old, old); err != nil {
		t.Fatal(err)
	}

	var b bytes.Buffer
	if err := capture(src, &b); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(entries(t, b.Bytes()), "\n")
	for _, want := range []string{"dir 5 -rwxr-x---", "dir/a.txt 0 -rw-r-----", "hard 1 -rw-r----- dir/a.txt"} {
		if !strings.Contains(got, want) {
			t.Errorf("entries\n%s\nlack %q", got, want)
		}
	}
	if h := header(t, b.Bytes(), "link"); h.Typeflag != tar.TypeSymlink || h.Linkname != "dir/a.txt" {
		t.Errorf("link %+v", h)
	}
	h := header(t, b.Bytes(), "run.sh")
	if h.Mode&0o2000 == 0 || h.Uid != os.Getuid() {
		t.Errorf("run.sh mode %o, uid %d", h.Mode, h.Uid)
	}

	// The host clears set-ID bits before restore; this test keeps them out.
	dst := t.TempDir()
	if err := restore(bytes.NewReader(stripSetID(t, b.Bytes())), dst); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dst, "dir"))
	if err != nil || info.Mode().Perm() != 0o750 || !info.ModTime().Equal(old) {
		t.Errorf("dir: %v, %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "link")); err != nil || string(data) != "alpha" {
		t.Errorf("link: %q, %v", data, err)
	}
	a, _ := os.Stat(filepath.Join(dst, "dir", "a.txt"))
	hard, _ := os.Stat(filepath.Join(dst, "hard"))
	if !os.SameFile(a, hard) || a.Mode().Perm() != 0o640 {
		t.Errorf("hard link: %v, %v", a, hard)
	}
	if info, err := os.Stat(filepath.Join(dst, "run.sh")); err != nil || info.Mode() != 0o755 {
		t.Errorf("run.sh: %v, %v", info, err)
	}
}

func header(t *testing.T, b []byte, name string) *tar.Header {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if h.Name == name {
			return h
		}
	}
}

func stripSetID(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		h.Mode &^= 0o6000
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(tw, tr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestCaptureSpecialFiles(t *testing.T) {
	src, err := os.MkdirTemp("/tmp", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(src) })
	if err := syscall.Mkfifo(filepath.Join(src, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(src, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var b bytes.Buffer
	if err := capture(src, &b); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(entries(t, b.Bytes()), "\n")
	if !strings.Contains(got, "fifo 6 ") || !strings.Contains(got, "s s ") {
		t.Errorf("entries\n%s", got)
	}
}

// TestChangedWhileRead checks that a file that shrank after it was listed
// is padded and marked.
func TestChangedWhileRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	write(t, p, "0123456789", 0o600)
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	write(t, p, "0123", 0o600)
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := copyFile(tw, &tar.Header{Name: "log", Mode: 0o600, Format: tar.FormatPAX}, p, info); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(entries(t, b.Bytes()), "\n"); got != "log 0 -rw-------\nlog C ----------" {
		t.Errorf("entries\n%s", got)
	}
	tr := tar.NewReader(&b)
	if _, err := tr.Next(); err != nil {
		t.Fatal(err)
	}
	if data, _ := io.ReadAll(tr); string(data) != "0123\x00\x00\x00\x00\x00\x00" {
		t.Errorf("data %q", data)
	}
}

func stream(t *testing.T, hdrs ...*tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range hdrs {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, strings.Repeat("x", int(h.Size))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRestoreRefuses(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	for name, c := range map[string]struct {
		hdrs     []*tar.Header
		nonEmpty bool
	}{
		"escape through a link": {hdrs: []*tar.Header{
			{Name: "up", Typeflag: tar.TypeSymlink, Linkname: "..", Uid: uid, Gid: gid},
			{Name: "up/x", Typeflag: tar.TypeReg, Size: 1, Mode: 0o600, Uid: uid, Gid: gid},
		}},
		"parent path":    {hdrs: []*tar.Header{{Name: "../x", Typeflag: tar.TypeReg, Size: 1, Mode: 0o600}}},
		"absolute":       {hdrs: []*tar.Header{{Name: "/x", Typeflag: tar.TypeReg, Size: 1, Mode: 0o600}}},
		"fifo":           {hdrs: []*tar.Header{{Name: "f", Typeflag: tar.TypeFifo, Mode: 0o600}}},
		"not empty":      {nonEmpty: true},
		"duplicate file": {hdrs: []*tar.Header{{Name: "a", Typeflag: tar.TypeReg, Mode: 0o600, Uid: uid, Gid: gid}, {Name: "a", Typeflag: tar.TypeReg, Mode: 0o600, Uid: uid, Gid: gid}}},
	} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dst := filepath.Join(parent, "v")
			if err := os.Mkdir(dst, 0o755); err != nil {
				t.Fatal(err)
			}
			if c.nonEmpty {
				write(t, filepath.Join(dst, "old"), "", 0o600)
			}
			if err := restore(bytes.NewReader(stream(t, c.hdrs...)), dst); err == nil {
				t.Error("restore succeeded")
			}
			if _, err := os.Lstat(filepath.Join(parent, "x")); err == nil {
				t.Error("restore wrote outside the directory")
			}
		})
	}
}

type renamingWriter struct {
	dir   string
	moved bool
}

func (w *renamingWriter) Write(b []byte) (int, error) {
	if !w.moved && bytes.Contains(b, []byte("move-now")) {
		if err := os.Rename(filepath.Join(w.dir, "z.png"), filepath.Join(w.dir, "a.png")); err != nil {
			return 0, err
		}
		w.moved = true
	}
	return len(b), nil
}

func TestCaptureFailsOnRenameToEarlierPath(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "middle"), "move-now", 0o600)
	write(t, filepath.Join(dir, "z.png"), "upload", 0o600)
	w := &renamingWriter{dir: dir}
	if err := capture(dir, w); err == nil || !w.moved {
		t.Fatalf("renamed=%v, capture error=%v", w.moved, err)
	}
}
