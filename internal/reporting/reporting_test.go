package reporting

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

var docRow = regexp.MustCompile("^\\| `([a-z_]+\\.[a-z_]+)` \\| (error|blocker|warning) \\| ([0-9]) \\|")

func TestCodesMatchDocs(t *testing.T) {
	b, err := os.ReadFile("../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[domain.Code]codeInfo{}
	for line := range strings.SplitSeq(string(b), "\n") {
		m := docRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		exit, _ := strconv.Atoi(m[3])
		documented[domain.Code(m[1])] = codeInfo{Severity(m[2]), exit}
	}
	for c, info := range codes {
		if got, ok := documented[c]; !ok {
			t.Errorf("%s is not documented", c)
		} else if got != info {
			t.Errorf("%s: docs say %v, code says %v", c, got, info)
		}
	}
	for c := range documented {
		if _, ok := codes[c]; !ok {
			t.Errorf("%s is documented but unknown to reporting", c)
		}
	}
}

func coded(c domain.Code) error { return &domain.Error{Code: c, Message: "m"} }

func TestFinalize(t *testing.T) {
	tests := []struct {
		name   string
		build  func(*Report)
		exit   int
		status Status
	}{
		{"empty", func(*Report) {}, ExitOK, StatusPassed},
		{"skipped database", func(r *Report) { r.Warn(coded("postgresql.database_skipped")) }, ExitPartial, StatusPartial},
		{"changed source", func(r *Report) { r.Warn(coded("source.changed_while_read")) }, ExitPartial, StatusPartial},
		{"changed volume", func(r *Report) { r.Warn(coded("volume.changed_while_read")) }, ExitPartial, StatusPartial},
		{"missing password", func(r *Report) { r.Warn(coded("postgresql.password_not_captured")) }, ExitPartial, StatusPartial},
		{"warning only", func(r *Report) { r.Warn(coded("plan.missing_feature")) }, ExitOK, StatusPassed},
		{"input wins over everything", func(r *Report) {
			r.Add(coded("journal.corrupt"))
			r.Add(coded("config.invalid"))
			r.Add(coded("operation.locked"))
		}, ExitInput, StatusFailed},
		{"failure wins over blocker", func(r *Report) {
			r.Add(coded("operation.locked"))
			r.Add(coded("journal.corrupt"))
		}, ExitFailed, StatusFailed},
		{"failed check", func(r *Report) {
			r.Checks = []CheckResult{{ID: "web", Status: ItemFailed}}
			r.Add(coded("operation.locked"))
		}, ExitFailed, StatusFailed},
		{"failed cleanup", func(r *Report) { r.Cleanup = ItemFailed }, ExitFailed, StatusFailed},
		{"blocker wins over partial", func(r *Report) {
			r.Add(coded("plan.stale"))
			r.ManualActions = []ManualAction{{Message: "m"}}
		}, ExitBlocked, StatusBlocked},
		{"not verified resource", func(r *Report) {
			r.Resources = []ResourceResult{{ID: "external:stripe", Status: ItemNotVerified}}
		}, ExitPartial, StatusPartial},
		{"manual action", func(r *Report) { r.ManualActions = []ManualAction{{Message: "m"}} }, ExitPartial, StatusPartial},
		{"level not reached", func(r *Report) {
			r.RequestedLevel, r.AchievedLevel = LevelApplication, LevelBoot
		}, ExitPartial, StatusPartial},
		{"no level reached", func(r *Report) { r.RequestedLevel = LevelIntegrity }, ExitPartial, StatusPartial},
		{"level reached", func(r *Report) {
			r.RequestedLevel, r.AchievedLevel = LevelBoot, LevelBoot
			r.Resources = []ResourceResult{{ID: "database:main", Status: ItemPassed}}
			r.Cleanup = ItemPassed
		}, ExitOK, StatusPassed},
	}
	for _, tt := range tests {
		r := New("op", "verify")
		tt.build(r)
		if exit := r.Finalize(); exit != tt.exit || r.Status != tt.status {
			t.Errorf("%s: Finalize() = %d, status %s; want %d, %s", tt.name, exit, r.Status, tt.exit, tt.status)
		}
	}
}

func TestAddRoutesBySeverity(t *testing.T) {
	r := New("op", "snapshot")
	r.Add(coded("plan.missing_feature"))
	r.Add(coded("journal.corrupt"))
	r.Add(errors.New("boom"))
	if len(r.Blockers) != 1 || len(r.Errors) != 2 {
		t.Fatalf("blockers %v, errors %v", r.Blockers, r.Errors)
	}
	if r.Errors[1].Code != CodeUnexpected || r.Errors[1].Message != "boom" {
		t.Fatalf("uncoded error = %+v", r.Errors[1])
	}
}

func TestJSONSkeleton(t *testing.T) {
	var buf bytes.Buffer
	if err := New("op-1", "inspect").WriteJSON(&buf, &policy.Redactor{}); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"resources", "checks", "errors", "warnings", "blockers", "manual_actions"} {
		if v, ok := got[key].([]any); !ok || len(v) != 0 {
			t.Errorf("%s = %#v, want []", key, got[key])
		}
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"blockers", "checks", "cleanup", "command", "duration_ms", "errors", "manual_actions",
		"operation_id", "resources", "schema_version", "status", "warnings"}
	if !slices.Equal(keys, want) {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	if got["cleanup"] != "not_applicable" || got["schema_version"] != float64(SchemaVersion) {
		t.Errorf("cleanup %v, schema_version %v", got["cleanup"], got["schema_version"])
	}
}

func TestOutputIsRedacted(t *testing.T) {
	red := &policy.Redactor{}
	red.Add("hunter2")
	r := New("op", "restore")
	r.Add(&domain.Error{Code: "journal.corrupt", Message: "password hunter2 rejected"})
	r.Warn(&domain.Error{Code: "plan.missing_feature", Message: "postgres://app:pw@db/app"})
	r.ManualActions = []ManualAction{{Resource: "external:stripe", Message: "set hunter2", ConfigFragment: "user: hunter2\n"}}
	r.Add(&domain.Error{Code: "compose.ambiguous_files", Message: "m", ConfigFragment: "files: [hunter2]\n"})
	r.Finalize()

	for name, write := range map[string]func(*bytes.Buffer) error{
		"json": func(b *bytes.Buffer) error { return r.WriteJSON(b, red) },
		"text": func(b *bytes.Buffer) error { return r.WriteText(b, red) },
	} {
		var buf bytes.Buffer
		if err := write(&buf); err != nil {
			t.Fatal(err)
		}
		if s := buf.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "app:pw") {
			t.Errorf("%s output leaks a secret:\n%s", name, s)
		}
	}
	if r.Errors[0].Message != "password hunter2 rejected" {
		t.Error("rendering changed the report")
	}
}

func TestText(t *testing.T) {
	r := New("op", "verify")
	r.PlanID = "abc"
	r.RequestedLevel, r.AchievedLevel = LevelApplication, LevelBoot
	r.Resources = []ResourceResult{{ID: "database:main", Status: ItemPassed}}
	r.Checks = []CheckResult{{ID: "web-health", Status: ItemNotVerified}}
	r.Add(&domain.Error{Code: "plan.missing_feature", Resource: "volume:cache", Message: "no offline restore"})
	r.Cleanup = ItemPassed
	r.Finalize()

	var buf bytes.Buffer
	if err := r.WriteText(&buf, &policy.Redactor{}); err != nil {
		t.Fatal(err)
	}
	want := `verify: BLOCKED
Plan: abc
Level: application requested, boot achieved
Resource database:main: passed
Check web-health: not_verified
Blocker plan.missing_feature (volume:cache): no offline restore
Cleanup: passed
`
	if buf.String() != want {
		t.Errorf("text =\n%s\nwant\n%s", buf.String(), want)
	}
}

func TestInspectText(t *testing.T) {
	r := New("op", "inspect")
	r.Project = "app"
	r.Resources = []ResourceResult{
		{ID: "runtime:main", Status: ItemPlanned, Kind: domain.KindRuntime, Adapter: "runtime.compose", Summary: "1 service: web"},
		{ID: "source:files", Status: ItemPlanned, Kind: domain.KindSource, Adapter: "source.filesystem"},
	}
	r.ManualActions = []ManualAction{{Resource: "runtime:main", Code: "compose.undeclared_database", Message: "declare db",
		ConfigFragment: "resources:\n  - id: database:db\n"}}
	r.Warnings = []Issue{{Code: "recipe.no_lockfile", Message: "no lock file"}}
	r.Next = "slopack snapshot"
	r.Finalize()

	var buf bytes.Buffer
	if err := r.WriteText(&buf, &policy.Redactor{}); err != nil {
		t.Fatal(err)
	}
	want := `app can be packed, but not all of it.

The archive will hold, encrypted:
  - application: 1 service: web (runtime:main)
  - project files (source:files)

Not in the archive until you do it:
  - declare db (compose.undeclared_database)
    Add to .slopack.yaml:
      resources:
        - id: database:db

Worth fixing, though a snapshot works without:
  - no lock file (recipe.no_lockfile)

Next: slopack snapshot
`
	if buf.String() != want {
		t.Errorf("text =\n%s\nwant\n%s", buf.String(), want)
	}
}
