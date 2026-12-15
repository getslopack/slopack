package archive

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
)

// Writer writes an archive to a temporary file next to the target and
// publishes it only when Close succeeds. Artifacts are written one at a time.
type Writer struct {
	// Sign, if set, signs the manifest's bytes when Close writes it.
	Sign   func(manifest []byte) ([]byte, error)
	target string
	f      *os.File
	// sum hashes the encrypted bytes as written, to check the file read back.
	sum hash.Hash
	enc io.WriteCloser
	zw  *zstd.Encoder
	tw  *tar.Writer

	buf     []byte
	written map[string]manifest.Artifact
	folded  map[string]bool
	busy    bool
	err     error
}

// Create starts an archive that will be published at target. It never
// overwrites: an existing target is an error now and at publication.
func Create(target string, recipients []age.Recipient) (*Writer, error) {
	if err := checkRecipients(recipients); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(target); err == nil {
		return nil, errorf(CodeExists, "%s already exists", target)
	}
	f, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return nil, err
	}
	w := &Writer{target: target, f: f, sum: sha256.New(), written: map[string]manifest.Artifact{}, folded: map[string]bool{}}
	if w.enc, err = age.Encrypt(io.MultiWriter(f, w.sum), recipients...); err != nil {
		w.Abort()
		return nil, err
	}
	if w.zw, err = zstd.NewWriter(w.enc, zstd.WithWindowSize(WindowSize)); err != nil {
		w.Abort()
		return nil, err
	}
	w.tw = tar.NewWriter(w.zw)
	return w, nil
}

// Create starts the artifact at path. Close the returned writer before
// starting the next artifact.
func (w *Writer) Create(path string, sensitive bool) (io.WriteCloser, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.busy {
		return nil, errors.New("archive: previous artifact is still open")
	}
	if err := manifest.ValidPath(path); err != nil {
		return nil, err
	}
	key := strings.ToLower(path)
	if w.folded[key] {
		return nil, errorf(CodeInvalid, "artifact %q is written twice", path)
	}
	w.folded[key] = true
	if w.buf == nil {
		w.buf = make([]byte, 0, PartSize)
	}
	w.busy = true
	return &entry{w: w, path: path, sensitive: sensitive, h: sha256.New()}, nil
}

// Written returns the artifacts written so far, for building the manifest.
func (w *Writer) Written() map[string]manifest.Artifact {
	return maps.Clone(w.written)
}

func (w *Writer) writePart(path string, n int, data []byte) error {
	hdr := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     fmt.Sprintf("%s.part-%06d", path, n),
		Size:     int64(len(data)),
		Mode:     0o600,
		ModTime:  time.Unix(0, 0),
		Format:   tar.FormatPAX,
	}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := w.tw.Write(data)
	return err
}

type entry struct {
	w         *Writer
	path      string
	sensitive bool
	h         hash.Hash
	size      int64
	parts     int
	closed    bool
}

func (e *entry) Write(p []byte) (int, error) {
	if e.closed {
		return 0, os.ErrClosed
	}
	if e.w.err != nil {
		return 0, e.w.err
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), PartSize-len(e.w.buf))
		e.w.buf = append(e.w.buf, p[:n]...)
		p = p[n:]
		written += n
		if len(e.w.buf) == PartSize {
			if err := e.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (e *entry) flush() error {
	data := e.w.buf
	e.h.Write(data)
	e.size += int64(len(data))
	if err := e.w.writePart(e.path, e.parts, data); err != nil {
		e.w.err = err
		return err
	}
	e.parts++
	e.w.buf = e.w.buf[:0]
	return nil
}

// Close writes the last part. An empty artifact is one empty part.
func (e *entry) Close() error {
	if e.closed {
		return os.ErrClosed
	}
	e.closed = true
	e.w.busy = false
	if e.w.err != nil {
		return e.w.err
	}
	if len(e.w.buf) > 0 || e.parts == 0 {
		if err := e.flush(); err != nil {
			return err
		}
	}
	e.w.written[e.path] = manifest.Artifact{
		Path: e.path, SizeBytes: e.size, SHA256: hex.EncodeToString(e.h.Sum(nil)), Sensitive: e.sensitive,
	}
	return nil
}

// Close writes the manifest as the last entry, followed by its signature
// if Sign is set, finishes every layer, syncs,
// and publishes the archive. The manifest must list exactly the written
// artifacts. On error the temporary file is removed.
func (w *Writer) Close(m *manifest.Manifest) (err error) {
	defer func() {
		if err != nil {
			w.Abort()
		}
	}()
	if w.err != nil {
		return w.err
	}
	if w.busy {
		return errors.New("archive: an artifact is still open")
	}
	if err := sameArtifacts(m.Artifacts(), w.written); err != nil {
		return err
	}
	data, err := m.Encode()
	if err != nil {
		return err
	}
	hdr := &tar.Header{
		Typeflag: tar.TypeReg, Name: manifest.FileName, Size: int64(len(data)),
		Mode: 0o600, ModTime: time.Unix(0, 0), Format: tar.FormatPAX,
	}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := w.tw.Write(data); err != nil {
		return err
	}
	if w.Sign != nil {
		sig, err := w.Sign(data)
		if err != nil {
			return err
		}
		if len(sig) > maxSignature {
			return fmt.Errorf("archive: the signature is larger than %d bytes", maxSignature)
		}
		hdr.Name, hdr.Size = manifest.SignatureName, int64(len(sig))
		if err := w.tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := w.tw.Write(sig); err != nil {
			return err
		}
	}
	for _, c := range []io.Closer{w.tw, w.zw, w.enc} {
		if err := c.Close(); err != nil {
			return err
		}
	}
	if err := w.f.Sync(); err != nil {
		return err
	}
	if err := w.checkWritten(); err != nil {
		return err
	}
	tmp := w.f.Name()
	if err := w.f.Close(); err != nil {
		return err
	}
	w.f = nil
	// A hard link publishes without replacing an existing file, which rename would do.
	if err := os.Link(tmp, w.target); err != nil {
		_ = os.Remove(tmp)
		if errors.Is(err, os.ErrExist) {
			return errorf(CodeExists, "%s already exists", w.target)
		}
		return err
	}
	if err := os.Remove(tmp); err != nil {
		return err
	}
	return platform.SyncDir(filepath.Dir(w.target))
}

// checkWritten reads the file back and compares it with what was written.
// Without an identity the archive cannot be decrypted here, so this catches
// storage errors, not encryption errors.
func (w *Writer) checkWritten() error {
	if _, err := w.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, w.f); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), w.sum.Sum(nil)) {
		return errorf(CodeCorrupt, "%s differs from what was written; check the disk", w.f.Name())
	}
	return nil
}

// Abort removes the temporary file. It is safe to call more than once.
func (w *Writer) Abort() {
	if w.err == nil {
		w.err = errors.New("archive: writer is closed")
	}
	if w.f != nil {
		_ = w.f.Close()
		_ = os.Remove(w.f.Name())
		w.f = nil
	}
}

func sameArtifacts(listed []manifest.Artifact, written map[string]manifest.Artifact) error {
	if len(listed) != len(written) {
		return errorf(CodeInvalid, "manifest lists %d artifacts, %d were written", len(listed), len(written))
	}
	for _, a := range listed {
		if got, ok := written[a.Path]; !ok || got != a {
			return errorf(CodeInvalid, "manifest entry for %q does not match what was written", a.Path)
		}
	}
	return nil
}
