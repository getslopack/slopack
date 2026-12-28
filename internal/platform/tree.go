package platform

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeUnsupportedFile domain.Code = "platform.unsupported_file"
	CodeFileChanged     domain.Code = "platform.file_changed"
	CodeFileExists      domain.Code = "platform.file_exists"
	CodeInvalidTree     domain.Code = "platform.invalid_tree"
)

// WriteTree writes the named entries of dir to w as a tar stream. paths are
// relative to dir; a directory entry does not include its contents. Only
// regular files and directories are supported, and nothing outside dir is
// read. Permission bits and file modification times are kept; ownership,
// setuid, setgid and sticky bits are not. On Windows the bits are derived
// from what it keeps, see captureMode, and the files in executable, with
// forward slashes, get an executable bit for each read bit.
//
// It returns the files whose size or modification time changed while they
// were read: their content may mix old and new data.
func WriteTree(ctx context.Context, dir string, paths []string, executable []string, w io.Writer) (changed []string, err error) {
	return WriteIndexedTree(ctx, dir, paths, executable, w, false, nil)
}

// WritePrivateTree is WriteTree for secrets: where the bits are derived, on
// Windows, entries are recorded without group and other bits.
func WritePrivateTree(ctx context.Context, dir string, paths []string, w io.Writer) error {
	_, err := WriteIndexedTree(ctx, dir, paths, nil, w, true, nil)
	return err
}

// derivedModes reports whether the system keeps no permission bits, so
// that captureMode derives them; tests change it.
var derivedModes = runtime.GOOS == "windows"

// WriteIndexedTree also builds the per-file inventory while writing.
func WriteIndexedTree(ctx context.Context, dir string, paths, executable []string, w io.Writer, private bool, inv Inventory) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	exec := make(map[string]bool, len(executable))
	for _, p := range executable {
		exec[p] = derivedModes
	}
	tw := tar.NewWriter(w)
	var changed []string
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if name := filepath.ToSlash(p); !projectPath(name) || !LocalPath(name) {
			return nil, invalidTree("entry name %q is not a clean relative path", p)
		}
		same, err := writeEntry(root, p, tw, private, exec[filepath.ToSlash(p)], inv)
		if err != nil {
			return nil, err
		}
		if !same {
			changed = append(changed, filepath.ToSlash(p))
		}
	}
	return changed, tw.Close()
}

// afterRead runs after a file is copied; tests change the file in it.
var afterRead = func(string) {}

// writeEntry writes one entry, and reports whether a file is still as it
// was when it was opened.
func writeEntry(root *os.Root, p string, tw *tar.Writer, private, executable bool, inv Inventory) (same bool, err error) {
	info, err := root.Lstat(p)
	if err != nil {
		return false, err
	}
	mode, err := captureMode(filepath.Join(root.Name(), p), info, private)
	if err != nil {
		return false, err
	}
	if executable {
		mode |= mode & 0o444 >> 2
	}
	hdr := &tar.Header{
		Name:    filepath.ToSlash(p),
		Mode:    int64(mode),
		ModTime: info.ModTime(),
		Format:  tar.FormatPAX,
	}
	switch {
	case info.IsDir():
		hdr.Typeflag = tar.TypeDir
		hdr.Name += "/"
		if err := tw.WriteHeader(hdr); err != nil {
			return false, err
		}
		return true, inv.Record(hdr, tw, nil)
	case !info.Mode().IsRegular():
		return false, &domain.Error{Code: CodeUnsupportedFile, Message: fmt.Sprintf(
			"%s is a %s; only regular files and directories are supported", p, kind(info.Mode()))}
	}
	f, err := root.Open(p)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, opened) {
		return false, changed(p)
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = opened.Size()
	if err := tw.WriteHeader(hdr); err != nil {
		return false, err
	}
	if err := inv.Record(hdr, tw, f); errors.Is(err, io.EOF) {
		return false, changed(p)
	} else if err != nil {
		return false, err
	}
	if n, _ := f.Read(make([]byte, 1)); n > 0 {
		return false, changed(p)
	}
	afterRead(p)
	after, err := f.Stat()
	if err != nil {
		return false, err
	}
	return after.Size() == opened.Size() && after.ModTime().Equal(opened.ModTime()), nil
}

func changed(p string) error {
	return &domain.Error{Code: CodeFileChanged, Message: fmt.Sprintf("%s changed while it was read", p)}
}

func kind(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "symbolic link"
	case m&fs.ModeNamedPipe != 0:
		return "named pipe"
	case m&fs.ModeSocket != 0:
		return "socket"
	case m&fs.ModeDevice != 0:
		return "device"
	}
	return "special file"
}

// ExtractTree writes the tar stream of WriteTree into dir, which must exist.
// It never replaces an existing file, and nothing is written outside dir.
// Directories may already exist, so that several trees can share them.
func ExtractTree(ctx context.Context, dir string, r io.Reader) error {
	_, err := extractTree(ctx, dir, r, nil)
	return err
}

// ExtractPaths writes only the entries of the tar stream of WriteTree that
// are one of paths or inside one, as ExtractTree does, and returns the
// files it wrote. Directories above them are created private.
func ExtractPaths(ctx context.Context, dir string, r io.Reader, paths []string, secrets map[string]bool) ([]string, error) {
	return extractTree(ctx, dir, r, func(name string) bool {
		return !secrets[strings.ToLower(name)] && slices.ContainsFunc(paths, func(p string) bool { return name == p || strings.HasPrefix(name, p+"/") })
	})
}

func extractTree(ctx context.Context, dir string, r io.Reader, keep func(string) bool) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	type dirMode struct {
		name string
		mode fs.FileMode
	}
	var dirs []dirMode
	var files []string
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalidTree("%v", err)
		}
		name := strings.TrimSuffix(hdr.Name, "/")
		if !projectPath(name) || !LocalPath(name) {
			return nil, invalidTree("entry name %q is not a clean relative path", hdr.Name)
		}
		if keep != nil && !keep(name) {
			continue
		}
		native := filepath.FromSlash(name)
		mode := fs.FileMode(hdr.Mode).Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := mkdirAll(root, native, hdr.Name); err != nil {
				return nil, err
			}
			dirs = append(dirs, dirMode{native, mode})
		case tar.TypeReg:
			if err := extractFile(root, dir, native, mode, hdr, tr); err != nil {
				return nil, err
			}
			files = append(files, name)
		default:
			return nil, invalidTree("entry %q has unsupported type %q", hdr.Name, hdr.Typeflag)
		}
	}
	// Last, and deepest first, so that a read-only directory is filled before it is closed.
	for _, d := range slices.Backward(dirs) {
		if err := root.Chmod(d.name, d.mode); err != nil {
			return nil, err
		}
		if d.mode&0o077 == 0 {
			if err := MakePrivate(filepath.Join(dir, d.name)); err != nil {
				return nil, err
			}
		}
	}
	return files, nil
}

func extractFile(root *os.Root, dir, name string, mode fs.FileMode, hdr *tar.Header, r io.Reader) error {
	if parent := filepath.Dir(name); parent != "." {
		if err := mkdirAll(root, parent, hdr.Name); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return &domain.Error{Code: CodeFileExists, Message: fmt.Sprintf("%s already exists in the target", hdr.Name)}
	}
	if err != nil {
		return err
	}
	// A file only its owner may read, such as a secret, is made private
	// before it holds anything.
	if mode&0o077 == 0 {
		if err := MakePrivate(filepath.Join(dir, name)); err != nil {
			_ = f.Close()
			return err
		}
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return invalidTree("%s: %v", hdr.Name, err)
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Chtimes(name, hdr.ModTime, hdr.ModTime)
}

func mkdirAll(root *os.Root, dir, entry string) error {
	err := root.MkdirAll(dir, 0o700)
	if errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTDIR) {
		return invalidTree("entry %q needs the directory %s, which is a file", entry, filepath.ToSlash(dir))
	}
	return err
}

func invalidTree(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalidTree, Message: "file tree: " + fmt.Sprintf(format, args...)}
}

// Integrity checks are independent of the reader OS. Writing and
// extraction additionally check the local filesystem's restrictions.
func projectPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.Contains(name, `\`)
}

// LocalPath reports whether p is a clean relative path with forward
// slashes, as in .slopack.yaml and the archive, that stays inside its root
// on this system. On Windows that also rules out names such as NUL.
func LocalPath(p string) bool {
	return p != "" && path.Clean(p) == p && !strings.Contains(p, `\`) && filepath.IsLocal(filepath.FromSlash(p))
}
