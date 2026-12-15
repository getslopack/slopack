package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Entry types beyond the tar standard; docs/archive-format.md describes them.
const (
	// typeSocket is a socket, which tar cannot hold.
	typeSocket = 's'
	// typeChanged follows a file that changed while it was read. Its copy
	// may mix old and new data, and if it shrank it is padded with zeros.
	typeChanged = 'C'
)

// capture writes the tree at dir to w. Files removed while it runs are left
// out, because the volume may be in use.
func capture(dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	links := map[fileID]string{}
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			if p != dir && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		st := statOf(info)
		hdr := &tar.Header{Name: filepath.ToSlash(rel), Mode: tarMode(info.Mode()), Uid: st.uid, Gid: st.gid,
			ModTime: info.ModTime(), Format: tar.FormatPAX}
		switch m := info.Mode(); {
		case m.IsDir():
			hdr.Typeflag = tar.TypeDir
		case m.IsRegular():
			if first, ok := links[st.id]; ok && st.nlink > 1 {
				hdr.Typeflag, hdr.Linkname = tar.TypeLink, first
				return tw.WriteHeader(hdr)
			}
			copied, err := copyFile(tw, hdr, p, info)
			if copied && st.nlink > 1 {
				links[st.id] = hdr.Name
			}
			return err
		case m&fs.ModeSymlink != 0:
			if hdr.Linkname, err = os.Readlink(p); err != nil {
				return err
			}
			hdr.Typeflag = tar.TypeSymlink
		case m&fs.ModeNamedPipe != 0:
			hdr.Typeflag = tar.TypeFifo
		case m&fs.ModeSocket != 0:
			hdr.Typeflag = typeSocket
		case m&fs.ModeCharDevice != 0:
			hdr.Typeflag = tar.TypeChar
		case m&fs.ModeDevice != 0:
			hdr.Typeflag = tar.TypeBlock
		default:
			return fmt.Errorf("%s: unsupported file type %v", hdr.Name, m.Type())
		}
		return tw.WriteHeader(hdr)
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// copyFile writes the regular file p, and reports whether it did: a file
// removed since it was found is left out.
func copyFile(tw *tar.Writer, hdr *tar.Header, p string, info fs.FileInfo) (bool, error) {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	hdr.Typeflag, hdr.Size = tar.TypeReg, info.Size()
	if err := tw.WriteHeader(hdr); err != nil {
		return true, err
	}
	n, err := io.CopyN(tw, f, hdr.Size)
	changed := errors.Is(err, io.EOF)
	if err != nil && !changed {
		return true, err
	}
	if changed {
		if _, err := io.CopyN(tw, zeros{}, hdr.Size-n); err != nil {
			return true, err
		}
	} else if after, err := f.Stat(); err != nil {
		return true, err
	} else {
		changed = after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime())
	}
	if changed {
		return true, tw.WriteHeader(&tar.Header{Name: hdr.Name, Typeflag: typeChanged, Format: tar.FormatPAX})
	}
	return true, nil
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// tarMode is the permission and set-ID bits of m in tar's encoding.
func tarMode(m fs.FileMode) int64 {
	mode := int64(m.Perm())
	for bit, flag := range map[int64]fs.FileMode{0o4000: fs.ModeSetuid, 0o2000: fs.ModeSetgid, 0o1000: fs.ModeSticky} {
		if m&flag != 0 {
			mode |= bit
		}
	}
	return mode
}

// restore extracts r into dir, which must be empty. Every path stays inside
// dir: a symbolic link in the stream cannot redirect a later entry outside.
func restore(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(1)
	_ = d.Close()
	if len(names) > 0 {
		return fmt.Errorf("%s is not empty", dir)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	tr := tar.NewReader(r)
	// Directories get their times last, after their entries are created.
	var dirs []*tar.Header
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if hdr.Name != "." {
				if err := root.Mkdir(hdr.Name, 0o700); err != nil {
					return err
				}
			}
			dirs = append(dirs, hdr)
			continue
		case tar.TypeReg:
			f, err := root.OpenFile(hdr.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
			if err := root.Symlink(hdr.Linkname, hdr.Name); err != nil {
				return err
			}
		case tar.TypeLink:
			// A hard link shares the attributes of its first name.
			if err := root.Link(hdr.Linkname, hdr.Name); err != nil {
				return err
			}
			continue
		default:
			return fmt.Errorf("%s: unsupported entry type %q", hdr.Name, hdr.Typeflag)
		}
		if err := attributes(root, hdr); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := attributes(root, dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

// attributes sets the owner, mode, and modification time of an entry. A
// symbolic link keeps the time of its creation.
func attributes(root *os.Root, hdr *tar.Header) error {
	if err := root.Lchown(hdr.Name, hdr.Uid, hdr.Gid); err != nil {
		return err
	}
	if hdr.Typeflag == tar.TypeSymlink {
		return nil
	}
	mode := fs.FileMode(hdr.Mode).Perm()
	if hdr.Mode&0o1000 != 0 {
		mode |= fs.ModeSticky
	}
	if err := root.Chmod(hdr.Name, mode); err != nil {
		return err
	}
	return root.Chtimes(hdr.Name, hdr.ModTime, hdr.ModTime)
}
