package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/adapters/fake"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/policy"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

type wiring struct{}

func register(adapters ...contracts.Adapter) (*registry.Registry, error) {
	reg := registry.New()
	for _, a := range adapters {
		if err := reg.Register(a); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

func (wiring) Snapshot(string, *config.Config, bool) (*registry.Registry, []domain.Resource, error) {
	reg, err := register(
		fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}),
		fake.NewRuntime([]byte(`{}`), "database:main"))
	return reg, nil, err
}

func (w wiring) Verify(m *manifest.Manifest, target string, _ bool) (*registry.Registry, error) {
	return w.Restore(m, target)
}

func (wiring) Restore(*manifest.Manifest, string) (*registry.Registry, error) {
	return register(fake.NewDatabase("db.fake", nil), fake.NewRuntime(nil, "database:main"))
}

type run struct {
	exit   int
	out    string
	stderr string
	report struct {
		Status string `json:"status"`
		PlanID string `json:"plan_id"`
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
		Blockers []struct {
			Code string `json:"code"`
		} `json:"blockers"`
		Warnings []struct {
			Code string `json:"code"`
		} `json:"warnings"`
	}
}

func cli(t *testing.T, stdin string, interactive bool, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	r := run{exit: Run(context.Background(), args, IO{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut,
		Interactive: interactive, Redactor: &policy.Redactor{},
	}, wiring{}, "0.0.0-test")}
	r.out, r.stderr = out.String(), errOut.String()
	if strings.HasPrefix(r.out, "{") {
		if err := json.Unmarshal(out.Bytes(), &r.report); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r run) code() string {
	for _, list := range [][]struct {
		Code string `json:"code"`
	}{r.report.Errors, r.report.Blockers} {
		if len(list) > 0 {
			return list[0].Code
		}
	}
	return ""
}

func TestUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"frobnicate"},
		{"snapshot", "--output", filepath.Join(dir, "app.tar")},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack")},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--recipient", "age1notpq"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--no-such-flag"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--dry-run", "--with-images=maybe"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--dry-run", "--consistency", "frozen"},
		{"restore", "app.slopack", "--identity", "key.txt"},
		{"verify", "--identity", "key.txt"},
		{"inspect", "extra"},
	} {
		r := cli(t, "", false, append(args, "--json")...)
		if r.exit != reporting.ExitInput || r.report.Status != string(reporting.StatusFailed) {
			t.Errorf("%q: exit %d, %s", args, r.exit, r.out)
		}
	}
	if r := cli(t, "", false); r.exit != reporting.ExitInput || !strings.Contains(r.stderr, "usage:") {
		t.Errorf("no arguments: exit %d, %q", r.exit, r.stderr)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("usage errors wrote %d files", len(entries))
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"restore", "--help"}, {"snapshot", "-h"}, {"verify", "app.slopack", "-help"}} {
		r := cli(t, "", false, args...)
		if r.exit != reporting.ExitOK || !strings.HasPrefix(r.out, "usage:") {
			t.Errorf("%q: exit %d, %q", args, r.exit, r.out)
		}
	}
}

func TestFlagsAfterArguments(t *testing.T) {
	r := cli(t, "", false, "verify", "--json", "app.slopack", "--identity", filepath.Join(t.TempDir(), "missing"))
	if r.code() != "input.unreadable" {
		t.Errorf("verify: %s", r.out)
	}
}

func TestInspect(t *testing.T) {
	dir := t.TempDir()
	r := cli(t, "", false, "inspect", "--project-dir", dir)
	if r.exit != reporting.ExitOK || !strings.Contains(r.out, "inspect: PASSED\nProject: "+filepath.Base(dir)+"\n") ||
		!strings.Contains(r.out, "Resource database:main (database, db.fake): planned") {
		t.Errorf("exit %d, %s", r.exit, r.out)
	}
	if r := cli(t, "", false, "inspect", "--project-dir", dir, "--json"); r.exit != reporting.ExitOK || r.report.PlanID != "" {
		t.Errorf("json: exit %d, %s", r.exit, r.out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("inspect wrote %d files", len(entries))
	}
}

// ambiguous fails like a project with two compose files.
type ambiguous struct{ wiring }

func (ambiguous) Snapshot(string, *config.Config, bool) (*registry.Registry, []domain.Resource, error) {
	return nil, nil, &domain.Error{Code: "compose.ambiguous_files", Message: "m",
		ConfigFragment: "runtime:\n  adapter: runtime.compose\n  config:\n    files: [compose.yaml]\n"}
}

// TestFragmentsOfANewConfig checks that a project without a config file is
// shown a whole file, and one with a file only what to add.
func TestFragmentsOfANewConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my app")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fragment := func() string {
		var out bytes.Buffer
		Run(context.Background(), []string{"inspect", "--project-dir", dir, "--json"},
			IO{Stdout: &out, Stderr: io.Discard, Redactor: &policy.Redactor{}}, ambiguous{}, "0.0.0-test")
		var rep struct {
			Blockers []struct {
				ConfigFragment string `json:"config_fragment"`
			} `json:"blockers"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Blockers) != 1 {
			t.Fatalf("%s: %v", out.String(), err)
		}
		return rep.Blockers[0].ConfigFragment
	}
	whole := fragment()
	if cfg, err := config.Parse([]byte(whole)); err != nil || cfg.Project != "my app" || cfg.Runtime == nil {
		t.Errorf("new config %q: %v", whole, err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte("config_version: 1\nproject: app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fragment(); !strings.HasPrefix(got, "runtime:") {
		t.Errorf("fragment for an existing config %q", got)
	}

	p := project{name: "app", unconfigured: true}
	rep := reporting.New("op", "inspect")
	rep.ManualActions = []reporting.ManualAction{{Message: "m", ConfigFragment: "resources: []\n"}, {Message: "n"}}
	p.completeFragments(rep)
	if rep.ManualActions[0].ConfigFragment != "config_version: 1\nproject: \"app\"\nresources: []\n" || rep.ManualActions[1].ConfigFragment != "" {
		t.Errorf("manual actions %+v", rep.ManualActions)
	}
}

type keys struct{ identity, recipient string }

func newKeys(t *testing.T) keys {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	k := keys{identity: filepath.Join(t.TempDir(), "key.txt"), recipient: id.Recipient().String()}
	if err := os.WriteFile(k.identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSnapshotThenRestore(t *testing.T) {
	k := newKeys(t)
	archive := filepath.Join(t.TempDir(), "app.slopack")
	if r := cli(t, "", false, "archive", "--project-dir", t.TempDir(), "--output", archive, "--recipient", k.recipient); r.exit != 0 {
		t.Fatalf("snapshot: exit %d, %s", r.exit, r.out)
	}
	if r := cli(t, "", false, "verify", archive, "--identity", k.identity); r.exit != 0 || !strings.Contains(r.out, "verify: PASSED") {
		t.Fatalf("verify: exit %d, %s", r.exit, r.out)
	}

	target := filepath.Join(t.TempDir(), "restored")
	if r := cli(t, "", false, "restore", archive, "--target", target, "--identity", k.identity, "--json"); r.code() != "plan.approval_required" {
		t.Fatalf("restore without approval: %s", r.out)
	}
	dry := cli(t, "", false, "restore", archive, "--target", target, "--identity", k.identity, "--dry-run", "--json")
	if dry.exit != 0 || dry.report.PlanID == "" {
		t.Fatalf("dry run: exit %d, %s", dry.exit, dry.out)
	}
	if r := cli(t, "", false, "restore", archive, "--target", target, "--identity", k.identity, "--approve", dry.report.PlanID, "--json"); r.exit != 0 {
		t.Fatalf("restore: exit %d, %s", r.exit, r.out)
	}
}

func TestRestoreAsksOnATerminal(t *testing.T) {
	k := newKeys(t)
	archive := filepath.Join(t.TempDir(), "app.slopack")
	if r := cli(t, "", false, "snapshot", "--output", archive, "--recipient", k.recipient, "--project-dir", t.TempDir()); r.exit != 0 {
		t.Fatalf("snapshot: exit %d, %s", r.exit, r.out)
	}
	for answer, want := range map[string]int{"y\n": reporting.ExitOK, "\n": reporting.ExitBlocked, "no\n": reporting.ExitBlocked, "": reporting.ExitBlocked} {
		r := cli(t, answer, true, "restore", archive, "--target", filepath.Join(t.TempDir(), "restored"), "--identity", k.identity)
		if r.exit != want || !strings.Contains(r.stderr, "Proceed? [y/N]") {
			t.Errorf("answer %q: exit %d, stderr %q", answer, r.exit, r.stderr)
		}
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n| `"+string(CodeUsage)+"` |") {
		t.Errorf("%s is not in docs/error-codes.md", CodeUsage)
	}
}

func TestDeclaredPlatforms(t *testing.T) {
	k := newKeys(t)
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	for _, tc := range []struct {
		platforms string
		flags     []string
		exit      int
		code      string
	}{
		{runtime.GOOS, nil, reporting.ExitOK, "snapshot.platform_bound"},
		{runtime.GOOS, []string{"--require-portable"}, reporting.ExitBlocked, "snapshot.not_portable"},
		{other, nil, reporting.ExitInput, "snapshot.platform_excluded"},
	} {
		dir := t.TempDir()
		cfg := "config_version: 1\nproject: app\nplatforms: [" + tc.platforms + "]\n"
		if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(t.TempDir(), "app.slopack")
		r := cli(t, "", false, append([]string{"snapshot", "--project-dir", dir, "--output", archive, "--recipient", k.recipient, "--json"}, tc.flags...)...)
		code := r.code()
		if len(r.report.Warnings) > 0 && code == "" {
			code = r.report.Warnings[0].Code
		}
		if r.exit != tc.exit || code != tc.code {
			t.Errorf("platforms [%s]: exit %d, %s", tc.platforms, r.exit, r.out)
		}
	}
}
