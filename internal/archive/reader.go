package archive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
)

// Extracted is an archive that passed integrity checks (L1). Extract stages
// artifacts under Dir; Check returns only metadata and leaves Dir empty.
type Extracted struct {
	Dir      string
	Manifest *manifest.Manifest
	// ManifestData are the bytes of the manifest, which Signature signs.
	ManifestData []byte
	// Signature is the armored signature of the manifest; nil if unsigned.
	// Extract does not check it.
	Signature []byte
}

// Remove deletes the staging directory.
func (e *Extracted) Remove() error { return os.RemoveAll(e.Dir) }

var partName = regexp.MustCompile(`^(.+)\.part-([0-9]{6})$`)

// trailingZeros bounds the zero padding accepted after the tar end marker;
// tar writers may pad to a 10 KiB record.
const trailingZeros = 10240

// Extract decrypts and unpacks src into a new directory under stagingParent
// and checks it against the manifest. Nothing in the result may be trusted
// unless Extract returns without error; on error the directory is removed.
func Extract(src io.Reader, identities []age.Identity, stagingParent string, lim Limits) (*Extracted, error) {
	return readArchive(src, identities, stagingParent, lim, false)
}

// Check authenticates and hashes all artifacts without writing their contents.
// Keep empty files during validation to enforce the same filesystem naming
// rules as Extract. Only the manifest and signature are returned.
func Check(src io.Reader, identities []age.Identity, stagingParent string, lim Limits) (*Extracted, error) {
	x, err := readArchive(src, identities, stagingParent, lim, true)
	if err != nil {
		return nil, err
	}
	if err := x.Remove(); err != nil {
		return nil, err
	}
	x.Dir = ""
	return x, nil
}

func readArchive(src io.Reader, identities []age.Identity, stagingParent string, lim Limits, checkOnly bool) (*Extracted, error) {
	dir, err := os.MkdirTemp(stagingParent, "slopack-extract-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	if err := platform.MakePrivate(dir); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	x := &extractor{lim: lim, dir: dir, checkOnly: checkOnly, inventories: map[string]string{}, files: map[string]manifest.Artifact{}, folded: map[string]bool{}}
	m, err := x.run(src, identities)
	if err != nil {
		x.closeCurrent()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &Extracted{Dir: dir, Manifest: m, ManifestData: x.manifestData, Signature: x.signature}, nil
}

type extractor struct {
	// manifestData and signature are what the archive holds after its artifacts.
	manifestData, signature []byte
	lim                     Limits
	dir                     string
	root                    *os.Root
	checkOnly               bool
	tree                    *treeStream
	inventories             map[string]string

	compressed countingReader
	entries    int
	total      int64

	files  map[string]manifest.Artifact
	folded map[string]bool

	// the artifact being assembled
	cur      string
	curFile  *os.File
	curHash  hash.Hash
	curSize  int64
	curParts int
	lastPart int64
}

func (x *extractor) run(src io.Reader, identities []age.Identity) (*manifest.Manifest, error) {
	root, err := os.OpenRoot(x.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	x.root = root

	x.compressed.r = src
	plain, err := age.Decrypt(&x.compressed, identities...)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if errors.As(err, &noMatch) {
			return nil, errorf(CodeDecryptFailed, "no given identity opens this archive: it was encrypted to other keys, or its header is damaged")
		}
		return nil, errorf(CodeCorrupt, "not a readable age file: %v", err)
	}
	zr, err := zstd.NewReader(plain, zstd.WithDecoderMaxWindow(WindowSize), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	var manifestData []byte
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, streamError(err)
		}
		if manifestData != nil {
			if hdr.Name != manifest.SignatureName || x.signature != nil || hdr.Typeflag != tar.TypeReg || hdr.Size > maxSignature {
				return nil, errorf(CodeInvalid, "entry %q follows the manifest", hdr.Name)
			}
			if x.signature, err = io.ReadAll(tr); err != nil {
				return nil, streamError(err)
			}
			continue
		}
		if x.entries++; x.entries > x.lim.Entries {
			return nil, errorf(CodeLimit, "more than %d entries", x.lim.Entries)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, errorf(CodeInvalid, "entry %q is not a regular file", hdr.Name)
		}
		if hdr.Name == manifest.FileName {
			if hdr.Size > x.lim.Manifest {
				return nil, errorf(CodeLimit, "manifest is larger than %d bytes", x.lim.Manifest)
			}
			if err := x.finishCurrent(); err != nil {
				return nil, err
			}
			if manifestData, err = io.ReadAll(tr); err != nil {
				return nil, streamError(err)
			}
			continue
		}
		if err := x.part(hdr, tr); err != nil {
			return nil, err
		}
	}
	if manifestData == nil {
		return nil, errorf(CodeInvalid, "archive has no manifest")
	}
	if err := x.drain(zr, plain); err != nil {
		return nil, err
	}
	m, err := manifest.Parse(manifestData)
	if err != nil {
		return nil, err
	}
	if x.signature != nil && m.FormatVersion < 2 {
		return nil, errorf(CodeInvalid, "format_version %d has no signature", m.FormatVersion)
	}
	x.manifestData = manifestData
	listed := m.Artifacts()
	if len(listed) != len(x.files) {
		return nil, errorf(CodeInvalid, "manifest lists %d artifacts, the archive holds %d", len(listed), len(x.files))
	}
	for _, a := range listed {
		got, ok := x.files[a.Path]
		if !ok || got.SizeBytes != a.SizeBytes || got.SHA256 != a.SHA256 {
			return nil, errorf(CodeInvalid, "artifact %q does not match the manifest", a.Path)
		}
	}
	return m, x.checkInventories(m)
}

// drain requires a clean end of every layer. age detects truncation and
// tampering only here, at its last chunk.
func (x *extractor) drain(zr *zstd.Decoder, plain io.Reader) error {
	var b [4096]byte
	extra := 0
	for {
		n, err := zr.Read(b[:])
		for _, c := range b[:n] {
			if c != 0 {
				return errorf(CodeInvalid, "data after the end of the tar archive")
			}
		}
		if extra += n; extra > trailingZeros {
			return errorf(CodeInvalid, "too much padding after the tar archive")
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return streamError(err)
		}
	}
	n, err := io.Copy(io.Discard, plain)
	if err != nil {
		return streamError(err)
	}
	if n > 0 {
		return errorf(CodeInvalid, "data after the end of the zstd stream")
	}
	return nil
}

func streamError(err error) error {
	if errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return errorf(CodeLimit, "zstd window is larger than %d bytes", WindowSize)
	}
	return errorf(CodeCorrupt, "archive is damaged or truncated: %v", err)
}

func (x *extractor) part(hdr *tar.Header, r io.Reader) error {
	m := partName.FindStringSubmatch(hdr.Name)
	if m == nil {
		return errorf(CodeInvalid, "unexpected entry %q", hdr.Name)
	}
	p, n := m[1], m[2]
	num, _ := strconv.Atoi(n)
	if err := manifest.ValidPath(p); err != nil {
		return errorf(CodeInvalid, "entry %q breaks the naming rules", hdr.Name)
	}
	if hdr.Size > PartSize {
		return errorf(CodeInvalid, "entry %q is larger than a part", hdr.Name)
	}
	if p != x.cur {
		if err := x.finishCurrent(); err != nil {
			return err
		}
		if num != 0 {
			return errorf(CodeInvalid, "entry %q does not start at part 0", hdr.Name)
		}
		if err := x.start(p); err != nil {
			return err
		}
	} else if num != x.curParts || x.lastPart != PartSize {
		return errorf(CodeInvalid, "entry %q is out of sequence", hdr.Name)
	}

	if x.total += hdr.Size; x.total > x.lim.TotalSize {
		return errorf(CodeLimit, "archive unpacks to more than %d bytes", x.lim.TotalSize)
	}
	if documents[p] && x.curSize+hdr.Size > x.lim.Document {
		return errorf(CodeLimit, "%s is larger than %d bytes", p, x.lim.Document)
	}
	next := hdr.Size
	var dst io.Writer = x.curHash
	if x.checkOnly {
		// Account for earlier parts that would already occupy disk on restore.
		next = x.total
	} else {
		dst = io.MultiWriter(x.curFile, x.curHash)
	}
	if err := x.checkSpace(next); err != nil {
		return err
	}
	if x.tree != nil {
		dst = io.MultiWriter(dst, x.tree)
	}
	written, err := io.Copy(dst, r)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return err
		}
		return streamError(err)
	}
	if x.total > x.lim.RatioAfter && x.total > x.lim.Ratio*x.compressed.n {
		return errorf(CodeLimit, "archive expands more than %d:1", x.lim.Ratio)
	}
	x.curSize += written
	x.curParts++
	x.lastPart = written
	return nil
}

func (x *extractor) start(p string) error {
	key := strings.ToLower(p)
	if x.folded[key] {
		return errorf(CodeInvalid, "artifact %q appears twice", p)
	}
	x.folded[key] = true
	if dir := path.Dir(p); dir != "." {
		if err := x.root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	f, err := x.root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if path.Base(p) == "files.tar" || path.Base(p) == "volume.tar" {
		x.tree = startTree(path.Base(p) == "volume.tar")
	}
	x.cur, x.curFile, x.curHash, x.curSize, x.curParts, x.lastPart = p, f, sha256.New(), 0, 0, 0
	return nil
}

// finishCurrent closes the artifact being assembled. Only a lone part may be
// empty: every other last part holds at least one byte.
func (x *extractor) finishCurrent() error {
	if x.curFile == nil {
		return nil
	}
	if x.curParts > 1 && x.lastPart == 0 {
		return errorf(CodeInvalid, "artifact %q ends with an empty part", x.cur)
	}
	x.finishTree()
	err := x.curFile.Close()
	x.curFile = nil
	if err != nil {
		return err
	}
	x.files[x.cur] = manifest.Artifact{Path: x.cur, SizeBytes: x.curSize, SHA256: hex.EncodeToString(x.curHash.Sum(nil))}
	return nil
}

func (x *extractor) closeCurrent() {
	x.finishTree()
	if x.curFile != nil {
		_ = x.curFile.Close()
		x.curFile = nil
	}
}

func (x *extractor) checkSpace(next int64) error {
	free, err := freeSpace(x.dir)
	if err != nil {
		return err
	}
	if free-next < x.lim.FreeSpace {
		return errorf(CodeNoSpace, "unpacking would leave less than %d bytes free for staging", x.lim.FreeSpace)
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
