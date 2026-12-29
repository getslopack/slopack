package dockervolume

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeSpecialFiles  domain.Code = "volume.special_files"
	CodeSetIDRemoved  domain.Code = "volume.setid_removed"
	CodeChangedInCopy domain.Code = "volume.changed_while_read"
	CodeInvalidStream domain.Code = "volume.invalid_stream"
)

// The helper's entry types beyond the tar standard; see docs/archive-format.md.
const (
	typeSocket  = 's'
	typeChanged = 'C'
)

// skipped counts the entries of one kind of warning, naming the first.
type skipped struct {
	n     int
	first string
}

func (s *skipped) add(name string) {
	if s.n == 0 {
		s.first = name
	}
	s.n++
}

type volumeIndex struct {
	entries platform.Inventory
	order   []string
}

// filter copies the helper's stream to w as a plain tar, holding only what
// the helper can restore: directories, regular files, and links. It trusts
// nothing in the stream, which a process in the volume could shape. What it
// drops or changes becomes a warning.
func (index *volumeIndex) filter(r io.Reader, w io.Writer, id domain.ResourceID, volume string) ([]error, error) {
	index.entries = platform.Inventory{}
	broken := func(format string, args ...any) error {
		return &domain.Error{Code: CodeInvalidStream, Resource: id, Message: fmt.Sprintf(
			"the helper's copy of volume %q is not valid: "+format, append([]any{volume}, args...)...)}
	}
	// A read error that is not about the format is the helper's, through the pipe.
	read := func(err error) error {
		if errors.Is(err, tar.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF) {
			return broken("%v", err)
		}
		return err
	}
	tr := platform.NewTreeReader(r)
	tw := tar.NewWriter(w)
	seen := map[string]byte{}
	var last string
	var special, setID, changed skipped
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, read(err)
		}
		name := hdr.Name
		if !fs.ValidPath(name) || path.Clean(name) != name {
			return nil, broken("entry %q is not a path inside the volume", name)
		}
		if hdr.Typeflag == typeChanged {
			if name != last {
				return nil, broken("change mark %q does not follow its file", name)
			}
			changed.add(name)
			continue
		}
		last = ""
		if _, dup := seen[name]; dup {
			return nil, broken("entry %q appears twice", name)
		}
		if (name == ".") != (hdr.Typeflag == tar.TypeDir && len(seen) == 0) {
			return nil, broken("entry %q is out of order", name)
		}
		out := &tar.Header{Name: name, Typeflag: hdr.Typeflag, Mode: hdr.Mode & 0o7777, Uid: hdr.Uid, Gid: hdr.Gid,
			ModTime: hdr.ModTime, Format: tar.FormatPAX}
		switch hdr.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			out.Size = hdr.Size
			last = name
		case tar.TypeSymlink:
			out.Linkname = hdr.Linkname
		case tar.TypeLink:
			if seen[hdr.Linkname] != tar.TypeReg {
				return nil, broken("hard link %q points to %q, which is not a file before it", name, hdr.Linkname)
			}
			out.Linkname = hdr.Linkname
		case tar.TypeFifo, tar.TypeChar, tar.TypeBlock, typeSocket:
			special.add(name)
			continue
		default:
			return nil, broken("entry %q has the unknown type %q", name, hdr.Typeflag)
		}
		if parent := path.Dir(name); name != "." && seen[parent] != tar.TypeDir {
			return nil, broken("entry %q is not inside a directory before it", name)
		}
		seen[name] = hdr.Typeflag
		if out.Mode&0o6000 != 0 {
			setID.add(name)
			out.Mode &^= 0o6000
		}
		if err := tw.WriteHeader(out); err != nil {
			return nil, err
		}
		if err := index.entries.Record(out, tw, tr); err != nil {
			return nil, read(err)
		}
		index.order = append(index.order, name)
	}
	if len(seen) == 0 {
		return nil, broken("it is empty")
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	var warnings []error
	warn := func(s skipped, code domain.Code, what, advice string) {
		if s.n > 0 {
			warnings = append(warnings, &domain.Error{Code: code, Resource: id, Message: fmt.Sprintf(
				"volume %q: %d %s (the first is %s)%s", volume, s.n, what, s.first, advice)})
		}
	}
	warn(special, CodeSpecialFiles, "special files, such as pipes, sockets, and devices, are left out of the snapshot", "")
	warn(setID, CodeSetIDRemoved, "files lose their setuid or setgid bit", "")
	warn(changed, CodeChangedInCopy, "files changed while they were copied", "; their copy may mix old and new data, "+
		"and that of a file that shrank ends in zero bytes; stop the services that write them and snapshot again")
	return warnings, nil
}
