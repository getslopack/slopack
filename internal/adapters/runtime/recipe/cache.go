package recipe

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

	"github.com/getslopack/slopack/internal/platform"
)

// Package caches, such as uv's, link inside themselves, so the dependencies
// travel as a tar stream of directories, regular files, and symbolic links
// that stay inside the cache. Nothing else is written or read.

// inside reports whether a link at name, both slash-separated and relative
// to the cache, points inside it.
func inside(name, target string) bool {
	if target == "" || path.IsAbs(target) || filepath.IsAbs(target) {
		return false
	}
	return platform.LocalPath(path.Join(path.Dir(name), target))
}

func writeCache(ctx context.Context, dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Format: tar.FormatPAX}
		switch {
		case info.IsDir():
			hdr.Typeflag, hdr.Name = tar.TypeDir, name+"/"
		case info.Mode().IsRegular():
			hdr.Typeflag, hdr.Size = tar.TypeReg, info.Size()
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			target = filepath.ToSlash(target)
			if !inside(name, target) {
				return fmt.Errorf("%s links outside the dependency cache, to %s", name, target)
			}
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, target
		default:
			return fmt.Errorf("%s is not a file, a directory, or a link", name)
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.CopyN(tw, f, info.Size())
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

func extractCache(ctx context.Context, dir string, r io.Reader) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("the dependency cache: %w", err)
		}
		name := path.Clean(hdr.Name)
		if !platform.LocalPath(name) {
			return fmt.Errorf("the dependency cache holds %q, which is not a path inside it", hdr.Name)
		}
		native := filepath.FromSlash(name)
		if parent := filepath.Dir(native); parent != "." {
			if err := root.MkdirAll(parent, 0o700); err != nil {
				return err
			}
		}
		mode := fs.FileMode(hdr.Mode).Perm() | 0o600
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(native, mode|0o100); err != nil {
				return err
			}
		case tar.TypeReg:
			f, err := root.OpenFile(native, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			// A cache in the project may already hold files, as Yarn's does
			// with zero-installs; its names are their checksums.
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			if !inside(name, hdr.Linkname) {
				return fmt.Errorf("the dependency cache links %s outside it, to %s", name, hdr.Linkname)
			}
			if err := root.Symlink(filepath.FromSlash(hdr.Linkname), native); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the dependency cache holds %s of an unsupported type", name)
		}
	}
}
