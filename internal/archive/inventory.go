package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"strings"

	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
)

// A manifest comes last. For a tree artifact, reconstruct its inventory
// as its parts pass through the reader. Compare the digest only once the
// manifest has established the payload version and authenticated both files.
type treeStream struct {
	*io.PipeWriter
	done <-chan string
}

func startTree(volume bool) *treeStream {
	r, w := io.Pipe()
	done := make(chan string, 1)
	go func() {
		sum := sha256.New()
		var digest string
		if err := platform.TarInventory(r, sum, volume); err == nil {
			digest = hex.EncodeToString(sum.Sum(nil))
		} else {
			// A legacy or unrelated artifact of this name may not have an
			// inventory. Consume it so the outer reader can reach the manifest.
			_, _ = io.Copy(io.Discard, r)
		}
		_ = r.Close()
		done <- digest
	}()
	return &treeStream{w, done}
}

func (x *extractor) finishTree() {
	if x.tree == nil {
		return
	}
	_ = x.tree.Close()
	x.inventories[x.cur] = <-x.tree.done
	x.tree = nil
}

func (x *extractor) checkInventories(m *manifest.Manifest) error {
	for _, r := range m.Resources {
		name := r.TreeName()
		if name == "" || r.PayloadVersion != 2 {
			continue
		}
		var tree string
		for _, a := range r.Artifacts {
			if strings.Count(a.Path, "/") == 2 && path.Base(a.Path) == name {
				tree = a.Path
			}
		}
		index := path.Join(path.Dir(tree), platform.InventoryName)
		digest := x.inventories[tree]
		if len(r.Artifacts) != 2 || digest == "" || digest != x.files[index].SHA256 {
			return errorf(CodeInvalid, "%s: missing or mismatched file inventory", r.ID)
		}
	}
	return nil
}
