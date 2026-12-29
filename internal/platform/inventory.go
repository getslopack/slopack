package platform

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	InventoryName                     = "inventory-v1.jsonl"
	CodeInventoryMismatch domain.Code = "restore.files_mismatch"
	maxInventoryBytes                 = 128 << 20
	maxInventoryEntries               = 1_000_000
	maxRecordBytes                    = 256 << 10
)

// TreeEntry is the canonical JSON line for one tar entry. The owning
// resource provides the namespace. Never dereference a link to hash it.
type TreeEntry struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
}

type Inventory map[string]TreeEntry

// Record hashes exactly the bytes passed to the tar writer. It also
// handles directories and links, which have no payload.
func (inv Inventory) Record(h *tar.Header, dst io.Writer, src io.Reader) error {
	if inv == nil {
		if h.Size == 0 {
			return nil
		}
		_, err := io.CopyN(dst, src, h.Size)
		return err
	}
	entry, err := treeEntry(h, dst, src)
	if err != nil {
		return err
	}
	if _, dup := inv[entry.Path]; dup || len(inv) >= maxInventoryEntries {
		return invalidTree("duplicate entry or too many entries")
	}
	inv[entry.Path] = entry
	return nil
}

func treeEntry(h *tar.Header, dst io.Writer, src io.Reader) (TreeEntry, error) {
	e := TreeEntry{Path: h.Name, Size: h.Size}
	if h.Typeflag == tar.TypeDir {
		e.Path = strings.TrimSuffix(e.Path, "/")
	}
	if !fs.ValidPath(e.Path) || !utf8.ValidString(h.Linkname) || h.Size < 0 || (h.Typeflag != tar.TypeReg && h.Size != 0) {
		return e, invalidTree("invalid inventory entry")
	}
	switch h.Typeflag {
	case tar.TypeDir:
		e.Type = "directory"
	case tar.TypeSymlink:
		e.Type, e.Link = "symlink", h.Linkname
	case tar.TypeLink:
		e.Type, e.Link = "hardlink", h.Linkname
	case tar.TypeReg:
		e.Type = "file"
		sum := sha256.New()
		if _, err := io.CopyN(io.MultiWriter(dst, sum), src, h.Size); err != nil {
			return e, err
		}
		e.SHA256 = hex.EncodeToString(sum.Sum(nil))
	default:
		return e, invalidTree("unsupported inventory entry type")
	}
	return e, nil
}

func writeRecord(w io.Writer, e TreeEntry, total *int) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	*total += len(b) + 1
	if len(b) >= maxRecordBytes || *total > maxInventoryBytes {
		return invalidTree("inventory exceeds size limit")
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// Save writes in tar order. This lets a streaming archive check regenerate
// the exact sidecar digest without staging or buffering the file bodies.
func (inv Inventory) Save(out contracts.ArtifactWriter, paths []string, sensitive bool) error {
	if len(paths) != len(inv) {
		return invalidTree("captured entry count differs from the plan")
	}
	w, err := out.Create(InventoryName, sensitive)
	if err != nil {
		return err
	}
	total := 0
	for _, p := range paths {
		e, ok := inv[p]
		if !ok {
			// Worktree walks use the host separator. Volume paths are
			// already slash-separated and may contain literal backslashes.
			e, ok = inv[filepath.ToSlash(p)]
		}
		if !ok {
			err = invalidTree("a planned entry was not captured")
			break
		}
		if err = writeRecord(w, e, &total); err != nil {
			break
		}
	}
	return errors.Join(err, w.Close())
}

// TreeReader requires an exact tar terminator. archive/tar alone accepts
// EOF between entries or after just one zero block. Callers must consume
// each file before Next and supply a reader bounded to this single tar.
type TreeReader struct {
	*tar.Reader
	input   *treeInput
	padding int64
}

// Next can consume an entire PAX record and return EOF without ever
// seeing a file header. That record can be exactly two blocks long.
// Check the actual bytes of the final read as well as their count.
type treeInput struct {
	io.Reader
	n     int64
	zeros bool
}

func (in *treeInput) Read(p []byte) (int, error) {
	n, err := in.Reader.Read(p)
	in.n += int64(n)
	if in.zeros && len(bytes.Trim(p[:n], "\x00")) != 0 {
		in.zeros = false
	}
	return n, err
}

func NewTreeReader(r io.Reader) *TreeReader {
	in := &treeInput{Reader: r}
	return &TreeReader{Reader: tar.NewReader(in), input: in}
}

func (tr *TreeReader) Next() (*tar.Header, error) {
	tr.input.n, tr.input.zeros = 0, true
	h, err := tr.Reader.Next()
	if err == nil {
		tr.padding = (512 - h.Size%512) % 512
		return h, nil
	}
	if !errors.Is(err, io.EOF) {
		return nil, err
	}
	if !tr.input.zeros || tr.input.n != tr.padding+1024 {
		return nil, io.ErrUnexpectedEOF
	}
	var trailing [1]byte
	if n, err := io.ReadFull(tr.input.Reader, trailing[:]); n != 0 {
		return nil, tar.ErrHeader
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return nil, io.EOF
}

// TarInventory replays an inner tar into its canonical index. Only the
// supported tar types are accepted. Sparse data must never expand here.
func TarInventory(r io.Reader, w io.Writer, volume bool) error {
	tr := NewTreeReader(r)
	seen := map[string]byte{}
	total := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		for k := range h.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse.") {
				return invalidTree("sparse file")
			}
		}
		if len(seen) >= maxInventoryEntries {
			return invalidTree("too many entries")
		}
		if !volume && (h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg || !projectPath(strings.TrimSuffix(h.Name, "/"))) {
			return invalidTree("invalid project entry")
		}
		if volume && (h.Name == "." && h.Typeflag != tar.TypeDir || h.Name != "." && seen[path.Dir(h.Name)] != tar.TypeDir ||
			h.Typeflag == tar.TypeLink && seen[h.Linkname] != tar.TypeReg) {
			return invalidTree("invalid volume hierarchy")
		}
		e, err := treeEntry(h, io.Discard, tr)
		if err != nil {
			return err
		}
		if _, dup := seen[e.Path]; dup {
			return invalidTree("duplicate entry")
		}
		seen[e.Path] = h.Typeflag
		if err := writeRecord(w, e, &total); err != nil {
			return err
		}
	}
	if volume && len(seen) == 0 {
		return invalidTree("missing volume root")
	}
	return nil
}

// ReadInventory reads only staged, authenticated sidecars. Do not include
// JSON errors in reports: they could contain paths from a secret tree.
func ReadInventory(artifacts contracts.ArtifactReader) (Inventory, error) {
	r, err := artifacts.Open(InventoryName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	inv := Inventory{}
	scanner := bufio.NewScanner(io.LimitReader(r, maxInventoryBytes+1))
	scanner.Buffer(nil, maxRecordBytes)
	total := 0
	for scanner.Scan() {
		var e TreeEntry
		total += len(scanner.Bytes()) + 1
		if total > maxInventoryBytes || len(inv) >= maxInventoryEntries || json.Unmarshal(scanner.Bytes(), &e) != nil || !fs.ValidPath(e.Path) || inv[e.Path].Path != "" {
			return nil, invalidTree("invalid inventory")
		}
		inv[e.Path] = e
	}
	return inv, scanner.Err()
}

func (inv Inventory) Compare(id domain.ResourceID, actual Inventory) (domain.FileCheck, error) {
	c := domain.FileCheck{Resource: id, Expected: len(inv)}
	for p, want := range inv {
		switch got, ok := actual[p]; {
		case !ok:
			c.Missing++
		case got != want:
			c.Changed++
		default:
			c.Matched++
		}
	}
	c.Extra = len(actual) - c.Matched - c.Changed
	if c.Matched != c.Expected || c.Extra != 0 {
		return c, &domain.Error{Code: CodeInventoryMismatch, Resource: id, Message: fmt.Sprintf("restored tree differs from the inventory (%d missing, %d changed, %d extra)", c.Missing, c.Changed, c.Extra)}
	}
	return c, nil
}

// ProjectInventory reads the restored files from disk before any runtime
// can modify them. The worktree and secret files share a destination.
// The lock and the Git adapter's repository are separate resources.
func ProjectInventory(ctx context.Context, dir string, skip []string) (Inventory, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	out := Inventory{}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		for _, s := range skip {
			if p == s && d.IsDir() {
				return fs.SkipDir
			}
		}
		e := TreeEntry{Path: p, Type: "directory"}
		switch {
		case d.IsDir():
		case d.Type().IsRegular():
			f, err := root.Open(filepath.FromSlash(p))
			if err != nil {
				return err
			}
			sum := sha256.New()
			n, err := io.Copy(sum, f)
			if err = errors.Join(err, f.Close()); err != nil {
				return err
			}
			e.Type, e.Size, e.SHA256 = "file", n, hex.EncodeToString(sum.Sum(nil))
		default:
			e.Type = "unexpected"
		}
		if len(out) >= maxInventoryEntries {
			return invalidTree("too many entries")
		}
		out[p] = e
		return nil
	})
	return out, err
}
