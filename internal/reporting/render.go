package reporting

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/getslopack/slopack/internal/policy"
)

// redacted returns a copy of r with every message redacted and every list
// non-nil, so JSON clients always see the same keys.
func (r *Report) redacted(red *policy.Redactor) Report {
	out := *r
	issues := func(in []Issue) []Issue {
		res := make([]Issue, len(in))
		for i, is := range in {
			is.Message = red.Redact(is.Message)
			res[i] = is
		}
		return res
	}
	out.Errors, out.Warnings, out.Blockers = issues(r.Errors), issues(r.Warnings), issues(r.Blockers)
	out.ManualActions = make([]ManualAction, len(r.ManualActions))
	for i, a := range r.ManualActions {
		a.Message = red.Redact(a.Message)
		out.ManualActions[i] = a
	}
	out.Resources = append([]ResourceResult{}, r.Resources...)
	out.Checks = append([]CheckResult{}, r.Checks...)
	if out.Cleanup == "" {
		out.Cleanup = ItemNotApplicable
	}
	return out
}

// WriteJSON writes the report for --json. It is the only thing on stdout.
func (r *Report) WriteJSON(w io.Writer, red *policy.Redactor) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r.redacted(red))
}

func (r *Report) WriteText(w io.Writer, red *policy.Redactor) error {
	out := r.redacted(red)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", out.Command, strings.ToUpper(string(out.Status)))
	if out.PlanID != "" {
		fmt.Fprintf(&b, "Plan: %s\n", out.PlanID)
	}
	if out.RequestedLevel != "" {
		achieved := out.AchievedLevel
		if achieved == "" {
			achieved = "none"
		}
		fmt.Fprintf(&b, "Level: %s requested, %s achieved\n", out.RequestedLevel, achieved)
	}
	for _, res := range out.Resources {
		fmt.Fprintf(&b, "Resource %s: %s\n", res.ID, res.Status)
	}
	for _, c := range out.Checks {
		fmt.Fprintf(&b, "Check %s: %s\n", c.ID, c.Status)
	}
	for _, group := range []struct {
		label  string
		issues []Issue
	}{{"Error", out.Errors}, {"Blocker", out.Blockers}, {"Warning", out.Warnings}} {
		for _, is := range group.issues {
			fmt.Fprintf(&b, "%s %s%s: %s\n", group.label, is.Code, resource(is.Resource), is.Message)
		}
	}
	for _, a := range out.ManualActions {
		fmt.Fprintf(&b, "Manual action%s: %s\n", resource(a.Resource), a.Message)
	}
	fmt.Fprintf(&b, "Cleanup: %s\n", out.Cleanup)
	_, err := io.WriteString(w, b.String())
	return err
}

func resource[T ~string](id T) string {
	if id == "" {
		return ""
	}
	return " (" + string(id) + ")"
}
