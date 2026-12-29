package application

import (
	"context"
	"path"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/reporting"
)

const CodeNoInventory domain.Code = "verify.no_file_inventory"

func reportCoverage(m *manifest.Manifest, rep *reporting.Report) {
	for _, a := range m.ManualActions {
		rep.ManualActions = append(rep.ManualActions, reporting.ManualAction{Resource: a.Resource, Code: a.Code, Message: a.Message})
	}
	for _, r := range m.Resources {
		if r.TreeName() != "" && r.PayloadVersion == 1 {
			rep.Warn(&domain.Error{Code: CodeNoInventory, Resource: r.ID, Message: "legacy tree has no per-file inventory, only its artifact hash was checked"})
		}
	}
}

// checkProject runs at the barrier between restoring files and preparing
// runtimes. Some installers write into the worktree, so checking later
// would misidentify their output as unexpected files.
func checkProject(ctx context.Context, target, staging string, m *manifest.Manifest, rep *reporting.Report) error {
	type tree struct {
		id        domain.ResourceID
		want, got platform.Inventory
	}
	var trees []*tree
	var worktree *tree
	owners := map[string]*tree{}
	parents := map[string]bool{}
	for _, r := range m.Resources {
		if r.TreeName() == "" || (r.Kind != domain.KindSource && r.Kind != domain.KindSecrets) || r.PayloadVersion != 2 {
			continue
		}
		inv, err := platform.ReadInventory(stagedArtifacts(staging, r))
		if err != nil {
			return err
		}
		t := &tree{r.ID, inv, platform.Inventory{}}
		if r.Kind == domain.KindSource {
			worktree = t
		}
		for p := range inv {
			if owners[p] != nil {
				return &domain.Error{Code: platform.CodeInventoryMismatch, Resource: r.ID, Message: "two resources claim the same project path"}
			}
			owners[p] = t
			// A nested secret may create an otherwise excluded parent.
			if r.Kind == domain.KindSecrets {
				for d := path.Dir(p); d != "."; d = path.Dir(d) {
					parents[d] = true
				}
			}
		}
		trees = append(trees, t)
	}
	if len(trees) == 0 {
		return nil
	}
	actual, err := platform.ProjectInventory(ctx, target, []string{StateDir, ".git"})
	if err != nil {
		return err
	}
	for p, e := range actual {
		t := owners[p]
		if t == nil {
			if parents[p] && e.Type == "directory" {
				continue
			}
			t = worktree
			if t == nil {
				continue
			} // Only named secrets have an inventory.
		}
		t.got[p] = e
	}
	var first error
	for _, t := range trees {
		check, err := t.want.Compare(t.id, t.got)
		rep.FileChecks = append(rep.FileChecks, check)
		if first == nil {
			first = err
		}
	}
	return first
}

func markFileResults(rep *reporting.Report) {
	for _, check := range rep.FileChecks {
		for i, r := range rep.Resources {
			if r.ID == check.Resource {
				rep.Resources[i].Status = reporting.ItemPassed
				if check.Missing+check.Changed+check.Extra != 0 {
					rep.Resources[i].Status = reporting.ItemFailed
				}
			}
		}
	}
}
