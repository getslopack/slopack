package reporting

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

// redacted returns a copy of r with every message redacted and every list
// non-nil, so JSON clients always see the same keys.
func (r *Report) redacted(red *policy.Redactor) Report {
	out := *r
	out.Checkpoints = slices.Clone(r.Checkpoints)
	for i := range out.Checkpoints {
		out.Checkpoints[i].Label = red.Redact(out.Checkpoints[i].Label)
	}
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
	// A command line that is not valid is not about the project.
	if out.Command == "inspect" && !slices.ContainsFunc(out.Errors, func(i Issue) bool { return i.Code == "input.usage" }) {
		out.writeInspect(&b)
		_, err := io.WriteString(w, b.String())
		return err
	}
	fmt.Fprintf(&b, "%s: %s\n", out.Command, strings.ToUpper(string(out.Status)))
	if out.Command == "history" && out.Status == StatusPassed && len(out.Checkpoints) == 0 {
		b.WriteString("No checkpoints for this project.\n")
	}
	if p := out.Prune; p != nil {
		action := "Deleted"
		if p.DryRun {
			action = "Would delete"
		}
		fmt.Fprintf(&b, "%s %d checkpoint(s), %d archive bytes\n", action, len(out.Checkpoints), p.Bytes)
		if p.KeptID != "" {
			fmt.Fprintf(&b, "Protected (integrity checked): %s\n", p.KeptID)
		}
	}
	for _, cp := range out.Checkpoints {
		if cp.Pinned {
			b.WriteString("[pinned] ")
		}
		fmt.Fprintf(&b, "%s  %s  %s  %s  %d bytes  %q\n", cp.ID, cp.CreatedAt, cp.Status, cp.Consistency, cp.SizeBytes, cp.Label)
	}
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
	for _, c := range out.FileChecks {
		fmt.Fprintf(&b, "Files %s: %d/%d entries matched, %d missing, %d changed, %d extra\n", c.Resource, c.Matched, c.Expected, c.Missing, c.Changed, c.Extra)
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
	if out.Archive != "" {
		fmt.Fprintf(&b, "Archive: %s\n", out.Archive)
	}
	if out.KeyFile != "" {
		fmt.Fprintf(&b, "Key: %s\nPublic key: %s\n", out.KeyFile, out.Recipient)
	}
	fmt.Fprintf(&b, "Cleanup: %s\n", out.Cleanup)
	if out.Next != "" {
		fmt.Fprintf(&b, "Next: %s\n", out.Next)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// kinds name what each kind of resource keeps, for writeInspect.
var kinds = map[domain.Kind]string{
	domain.KindSource:   "project files",
	domain.KindSecrets:  "secret files",
	domain.KindDatabase: "database",
	domain.KindRuntime:  "application",
	domain.KindStorage:  "volume",
	domain.KindExternal: "external service",
}

// writeInspect answers whether the project can be packed, what the archive
// would hold, and what to do next.
func (r *Report) writeInspect(b *strings.Builder) {
	project := r.Project
	if project == "" {
		project = "The project"
	}
	switch r.Status {
	case StatusPassed:
		fmt.Fprintf(b, "%s can be packed.\n", project)
	case StatusPartial:
		fmt.Fprintf(b, "%s can be packed, but not all of it.\n", project)
	default:
		fmt.Fprintf(b, "%s cannot be packed yet.\n", project)
	}
	describe := func(res ResourceResult) string {
		what := kinds[res.Kind]
		if what == "" {
			what = string(res.Kind)
		}
		if res.Summary != "" {
			what += ": " + res.Summary
		}
		return what + " (" + string(res.ID) + ")"
	}
	var kept, left []string
	for _, res := range r.Resources {
		if res.Status == ItemPlanned {
			kept = append(kept, describe(res))
		} else {
			left = append(left, describe(res)+", "+string(res.Status))
		}
	}
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(b, "\n%s\n", title)
		for _, it := range items {
			fmt.Fprintf(b, "  - %s\n", it)
		}
	}
	list("The archive will hold, encrypted:", kept)
	list("Left out:", left)
	issues := func(title string, groups ...[]Issue) {
		var all []Issue
		for _, g := range groups {
			all = append(all, g...)
		}
		if len(all) == 0 {
			return
		}
		fmt.Fprintf(b, "\n%s\n", title)
		for _, is := range all {
			if is.Code != "" {
				fmt.Fprintf(b, "  - %s (%s)\n", is.Message, is.Code)
			} else {
				fmt.Fprintf(b, "  - %s\n", is.Message)
			}
			if is.ConfigFragment != "" {
				b.WriteString("    Add to .slopack.yaml:\n")
				for line := range strings.Lines(is.ConfigFragment) {
					b.WriteString("      " + strings.TrimSuffix(line, "\n") + "\n")
				}
			}
		}
	}
	issues("Fix first:", r.Errors, r.Blockers)
	var manual []Issue
	for _, a := range r.ManualActions {
		manual = append(manual, Issue{Code: a.Code, Message: a.Message, ConfigFragment: a.ConfigFragment})
	}
	issues("Not in the archive until you do it:", manual)
	issues("Worth fixing, though a snapshot works without:", r.Warnings)
	if r.Next != "" {
		fmt.Fprintf(b, "\nNext: %s\n", r.Next)
	} else if r.Status != StatusPassed {
		b.WriteString("\nThen run slopack inspect again.\n")
	}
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
