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
			is.ConfigFragment = red.Redact(is.ConfigFragment)
			res[i] = is
		}
		return res
	}
	out.Errors, out.Warnings, out.Blockers = issues(r.Errors), issues(r.Warnings), issues(r.Blockers)
	out.ManualActions = make([]ManualAction, len(r.ManualActions))
	for i, a := range r.ManualActions {
		a.Message = red.Redact(a.Message)
		a.ConfigFragment = red.Redact(a.ConfigFragment)
		out.ManualActions[i] = a
	}
	out.Resources = append([]ResourceResult{}, r.Resources...)
	out.Checks = append([]CheckResult{}, r.Checks...)
	out.Commands = make([]string, len(r.Commands))
	for i, c := range r.Commands {
		out.Commands[i] = red.Redact(c)
	}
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
	if out.Project != "" {
		fmt.Fprintf(&b, "Project: %s\n", out.Project)
	}
	if out.PlanID != "" {
		fmt.Fprintf(&b, "Plan: %s\n", out.PlanID)
	}
	for _, c := range out.Commands {
		fmt.Fprintf(&b, "Runs: %s\n", c)
	}
	if len(out.ContextFiles) > 0 {
		fmt.Fprintf(&b, "Context: %s\n", strings.Join(out.ContextFiles, ", "))
	}
	for _, f := range out.Files {
		fmt.Fprintf(&b, "Wrote: %s\n", f)
	}
	if out.RequestedLevel != "" {
		achieved := out.AchievedLevel
		if achieved == "" {
			achieved = "none"
		}
		fmt.Fprintf(&b, "Level: %s requested, %s achieved\n", out.RequestedLevel, achieved)
	}
	signer := func(status, principals, fingerprint string) {
		b.WriteString(status)
		if principals != "" {
			fmt.Fprintf(&b, " by %s", principals)
		}
		if fingerprint != "" {
			fmt.Fprintf(&b, ", key %s", fingerprint)
		}
		b.WriteString("\n")
	}
	if s := out.Signature; s != nil {
		b.WriteString("Signature: ")
		signer(s.Status, s.Principals, s.Fingerprint)
	}
	if s := out.FileSignature; s != nil {
		b.WriteString("File signature: ")
		signer(s.Status, s.Principals, s.Fingerprint)
	}
	for _, a := range out.Attestations {
		b.WriteString("Attestation")
		if a.New {
			b.WriteString(" (new)")
		}
		if a.Level != "" {
			fmt.Fprintf(&b, " %s at %s", a.Level, a.FinishedAt)
		}
		b.WriteString(": ")
		signer(a.Status, a.Principals, a.Fingerprint)
	}
	for _, res := range out.Resources {
		id := string(res.ID)
		if res.Kind != "" {
			id += fmt.Sprintf(" (%s, %s)", res.Kind, res.Adapter)
		}
		fmt.Fprintf(&b, "Resource %s: %s", id, res.Status)
		if res.Summary != "" {
			fmt.Fprintf(&b, "; %s", res.Summary)
		}
		b.WriteString("\n")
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
			fragment(&b, is.ConfigFragment)
		}
	}
	for _, a := range out.ManualActions {
		fmt.Fprintf(&b, "Manual action%s: %s\n", resource(a.Resource), a.Message)
		fragment(&b, a.ConfigFragment)
	}
	fmt.Fprintf(&b, "Cleanup: %s\n", out.Cleanup)
	_, err := io.WriteString(w, b.String())
	return err
}

func fragment(b *strings.Builder, yaml string) {
	if yaml == "" {
		return
	}
	b.WriteString("  Add to .slopack.yaml:\n")
	for line := range strings.Lines(yaml) {
		b.WriteString("    " + strings.TrimSuffix(line, "\n") + "\n")
	}
}

func resource[T ~string](id T) string {
	if id == "" {
		return ""
	}
	return " (" + string(id) + ")"
}
