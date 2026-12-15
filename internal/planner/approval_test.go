package planner

import (
	"errors"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

func samplePlan() Plan {
	return Plan{
		Operation: Snapshot,
		Steps: []Step{
			{Phase: domain.PhasePreflight},
			{Phase: domain.PhaseCapture, Resource: "database:main"},
			{Phase: domain.PhasePack},
		},
		Skipped: []*domain.Error{{Code: CodeMissingFeature, Resource: "volume:cache", Message: "a"}},
	}
}

// A changed ID for an unchanged plan invalidates every --approve that users
// and agents have saved. Change this value only together with the identity version.
func TestPlanIDIsStable(t *testing.T) {
	const want = "77feffb1946b66ace8de5dc54d4b153c8742c2f211864b5fab49baddf4f746f8"
	if got := samplePlan().ID(); got != want {
		t.Fatalf("ID() = %s, want %s", got, want)
	}
}

func TestPlanIDIgnoresMessages(t *testing.T) {
	p := samplePlan()
	p.Skipped = []*domain.Error{{Code: CodeMissingFeature, Resource: "volume:cache", Message: "reworded"}}
	if p.ID() != samplePlan().ID() {
		t.Fatal("rewording a message changed the plan ID")
	}
}

func TestPlanIDChangesWithPlan(t *testing.T) {
	base := samplePlan().ID()
	changes := map[string]func(*Plan){
		"operation": func(p *Plan) { p.Operation = Restore },
		"step":      func(p *Plan) { p.Steps[1].Resource = "database:other" },
		"order":     func(p *Plan) { p.Steps[0], p.Steps[2] = p.Steps[2], p.Steps[0] },
		"skipped":   func(p *Plan) { p.Skipped = nil },
		"commands":  func(p *Plan) { p.Commands = []string{"runtime:main: npm ci"} },
		"blocker": func(p *Plan) {
			p.Blockers = []*domain.Error{{Code: CodeMissingFeature, Resource: "volume:cache"}}
			p.Skipped = nil
		},
	}
	for name, change := range changes {
		p := samplePlan()
		change(&p)
		if p.ID() == base {
			t.Errorf("%s: plan ID did not change", name)
		}
	}
}

func TestApprove(t *testing.T) {
	p := samplePlan()
	tests := []struct {
		name        string
		approved    string
		interactive bool
		want        Approval
		code        domain.Code
	}{
		{"matching id", p.ID(), false, Approved, ""},
		{"matching id on a terminal", p.ID(), true, Approved, ""},
		{"stale id", "0123", false, 0, CodeStale},
		{"stale id on a terminal", "0123", true, 0, CodeStale},
		{"terminal without id", "", true, Prompt, ""},
		{"no terminal, no id", "", false, 0, CodeApprovalRequired},
	}
	for _, tt := range tests {
		got, err := Approve(p, tt.approved, tt.interactive)
		if tt.code == "" {
			if err != nil || got != tt.want {
				t.Errorf("%s: Approve() = %v, %v; want %v", tt.name, got, err, tt.want)
			}
			continue
		}
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != tt.code {
			t.Errorf("%s: error = %v, want code %s", tt.name, err, tt.code)
		}
	}
}
