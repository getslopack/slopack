package planner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeApprovalRequired domain.Code = "plan.approval_required"
	CodeStale            domain.Code = "plan.stale"
)

// identity is the encoding hashed into plan_id. Its keys are fixed so that
// renaming a Go field does not change the ID of an unchanged plan.
type identity struct {
	Version      int        `json:"v"`
	Operation    Operation  `json:"operation"`
	Steps        []stepKey  `json:"steps"`
	Skipped      []issueKey `json:"skipped"`
	Blockers     []issueKey `json:"blockers"`
	Checks       []string   `json:"checks,omitempty"`
	Commands     []string   `json:"commands,omitempty"`
	RestoreScope string     `json:"restore_scope,omitempty"`
}

type stepKey struct {
	Phase    domain.Phase      `json:"phase"`
	Resource domain.ResourceID `json:"resource"`
}

// issueKey leaves out the message, which is not part of the API.
type issueKey struct {
	Code     domain.Code       `json:"code"`
	Resource domain.ResourceID `json:"resource"`
}

func keys(issues []*domain.Error) []issueKey {
	out := make([]issueKey, 0, len(issues))
	for _, e := range issues {
		out = append(out, issueKey{Code: e.Code, Resource: e.Resource})
	}
	return out
}

// BindRestore ties approval to the verified manifest (including artifact
// hashes) and the physical destination. Hash path bytes before JSON encoding.
func (p *Plan) BindRestore(manifest []byte, target string) {
	sum := sha256.Sum256(manifest)
	scope := sha256.Sum256(append(sum[:], target...))
	p.restoreScope = hex.EncodeToString(scope[:])
}

// ID is the plan_id: a SHA-256 over the plan in a fixed encoding. Two plans
// have the same ID only if they would run the same steps and report the same
// skipped resources and blockers.
func (p Plan) ID() string {
	steps := make([]stepKey, 0, len(p.Steps))
	for _, s := range p.Steps {
		steps = append(steps, stepKey(s))
	}
	b, err := json.Marshal(identity{
		Version:      1,
		Operation:    p.Operation,
		Steps:        steps,
		Skipped:      keys(p.Skipped),
		Blockers:     keys(p.Blockers),
		Checks:       p.Checks,
		Commands:     p.Commands,
		RestoreScope: p.restoreScope,
	})
	if err != nil {
		panic(err) // the identity holds only strings
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Approval is how a mutating run was approved.
type Approval int

const (
	// Approved means --approve named the current plan.
	Approved Approval = iota + 1
	// Prompt means the user must confirm the plan on the terminal.
	Prompt
)

// Approve checks the plan_id given with --approve against the plan computed
// for this run. Without a terminal, a mutating run needs --approve; --json
// alone is not approval.
func Approve(p Plan, approved string, interactive bool) (Approval, error) {
	switch {
	case approved != "" && approved == p.ID():
		return Approved, nil
	case approved != "":
		return 0, &domain.Error{Code: CodeStale, Message: "the plan changed since it was approved; run --dry-run again and approve the new plan_id"}
	case interactive:
		return Prompt, nil
	}
	return 0, &domain.Error{Code: CodeApprovalRequired, Message: "without a terminal, pass --approve <plan_id> from --dry-run --json"}
}
