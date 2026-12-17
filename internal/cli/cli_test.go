package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

func (wiring) Snapshot(string, *config.Config, SnapshotMode) (*registry.Registry, []domain.Resource, error) {
	reg, err := register(
		fake.NewDatabase("db.fake", map[domain.ResourceID][]byte{"database:main": []byte("rows")}),
		fake.NewRuntime([]byte(`{}`), "database:main"))
	return reg, nil, err
}

func (w wiring) Verify(m *manifest.Manifest, target string, _, _ bool) (*registry.Registry, error) {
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
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--recipient", "age1notpq"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--no-such-flag"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--dry-run", "--with-images=maybe"},
		{"snapshot", "--output", filepath.Join(dir, "app.slopack"), "--dry-run", "--consistency", "frozen"},
		{"restore", "app.slopack", "--identity", "key.txt"},
		{"verify", "--identity", "key.txt"},
		{"verify", "app.slopack", "--identity", "key.txt", "--level", "boot", "--attest", "--on-host"},
		{"inspect", "extra"},
		{"extract", "app.slopack", "--identity", "key.txt"},
		{"extract", "--target", filepath.Join(dir, "out"), "--identity", "key.txt"},
		{"extract", "app.slopack", "--target", filepath.Join(dir, "out"), "--identity", "key.txt", "--path", "../etc"},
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
	if r.exit != reporting.ExitOK || !strings.HasPrefix(r.out, filepath.Base(dir)+" can be packed.\n") ||
		!strings.Contains(r.out, "  - database (database:main)\n") || !strings.HasSuffix(r.out, "Next: slopack snapshot --project-dir "+dir+"\n") {
		t.Errorf("exit %d, %s", r.exit, r.out)
	}
	if r := cli(t, "", false, "inspect", "--project-dir", dir, "--profile", "debug"); !strings.HasSuffix(r.out, " --profile debug\n") {
		t.Errorf("next without the Compose flags: %s", r.out)
	}
	if r := cli(t, "", false, "inspect", "--project-dir", dir, "--json"); r.exit != reporting.ExitOK || r.report.PlanID != "" ||
		!strings.Contains(r.out, `"next": "slopack snapshot --project-dir `) {
		t.Errorf("json: exit %d, %s", r.exit, r.out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("inspect wrote %d files", len(entries))
	}
}

// ambiguous fails like a project with two compose files.
type ambiguous struct{ wiring }

func (ambiguous) Snapshot(string, *config.Config, SnapshotMode) (*registry.Registry, []domain.Resource, error) {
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
	// The archive holds no project files, so there is nothing to extract.
	if r := cli(t, "", false, "extract", archive, "--target", filepath.Join(t.TempDir(), "x"), "--identity", k.identity, "--json"); r.exit != 0 ||
		len(r.report.Warnings) != 1 || r.report.Warnings[0].Code != "extract.not_found" {
		t.Fatalf("extract: exit %d, %s", r.exit, r.out)
	}
}

// TestUserKey takes a project from snapshot to restore with no key and no
// paths: snapshot creates the user's key once and writes the archive beside
// the project, and verify and restore find both.
func TestUserKey(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	parent := t.TempDir()
	dir := filepath.Join(parent, "my app")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	if r := cli(t, "", false, "verify", "x.slopack", "--json"); r.code() != string(CodeUsage) {
		t.Errorf("verify without a key: %s", r.out)
	}

	if r := cli(t, "", false, "inspect", "--project-dir", "my app"); !strings.HasSuffix(r.out, "Next: slopack snapshot --project-dir '"+dir+"'\n") {
		t.Errorf("inspect of a relative directory: %s", r.out)
	}

	r := cli(t, "", false, "snapshot", "--project-dir", dir, "--json")
	if r.exit != reporting.ExitOK || len(r.report.Warnings) != 1 || r.report.Warnings[0].Code != string(CodeKeyCreated) {
		t.Fatalf("snapshot: exit %d, %s", r.exit, r.out)
	}
	key, err := DefaultKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	// Windows keeps no Unix permissions.
	if info, err := os.Stat(key); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("key: %v, %v", info, err)
	}
	archives, _ := filepath.Glob(filepath.Join(parent, "my-app-*.slopack"))
	if len(archives) != 1 || !strings.Contains(r.out, `"next": "slopack verify my-app-`) {
		t.Fatalf("archives %q, %s", archives, r.out)
	}
	if r := cli(t, "", false, "snapshot", "--project-dir", dir, "--output", filepath.Join(parent, "again.slopack"), "--json"); r.exit != reporting.ExitOK || len(r.report.Warnings) != 0 {
		t.Errorf("second snapshot: exit %d, %s", r.exit, r.out)
	}

	if r := cli(t, "", false, "verify", archives[0]); r.exit != reporting.ExitOK {
		t.Errorf("verify: exit %d, %s", r.exit, r.out)
	}
	dry := cli(t, "", false, "restore", archives[0], "--dry-run", "--json")
	if dry.exit != reporting.ExitOK {
		t.Fatalf("restore --dry-run: exit %d, %s", dry.exit, dry.out)
	}
	if r := cli(t, "", false, "restore", archives[0], "--approve", dry.report.PlanID, "--json"); r.exit != reporting.ExitOK {
		t.Fatalf("restore: exit %d, %s", r.exit, r.out)
	}
	if _, err := os.Stat(filepath.Join(parent, "my-app")); err != nil {
		t.Errorf("restore without --target: %v", err)
	}
}

func TestKey(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var shown [2]struct {
		Warnings []struct {
			Code string `json:"code"`
		} `json:"warnings"`
		KeyFile   string `json:"key_file"`
		Recipient string `json:"recipient"`
	}
	for i := range shown {
		r := cli(t, "", false, "key", "--json")
		if r.exit != reporting.ExitOK {
			t.Fatalf("key: exit %d, %s", r.exit, r.out)
		}
		if err := json.Unmarshal([]byte(r.out), &shown[i]); err != nil {
			t.Fatal(err)
		}
	}
	path, _ := DefaultKeyPath()
	if len(shown[0].Warnings) != 1 || shown[0].Warnings[0].Code != string(CodeKeyCreated) || len(shown[1].Warnings) != 0 {
		t.Errorf("warnings %+v, %+v", shown[0].Warnings, shown[1].Warnings)
	}
	if shown[0].KeyFile != path || shown[1].Recipient != shown[0].Recipient {
		t.Errorf("key %+v, then %+v", shown[0], shown[1])
	}
	if _, err := age.ParseHybridRecipient(shown[0].Recipient); err != nil {
		t.Errorf("public key: %v", err)
	}
	if r := cli(t, "", false, "key", "extra", "--json"); r.code() != string(CodeUsage) {
		t.Errorf("key with an argument: %s", r.out)
	}
}

func TestDefaultTarget(t *testing.T) {
	for archive, want := range map[string]string{
		"../app-20261216-120000.slopack": "app",
		"/x/app.slopack":                 "app",
		"backup-2026.slopack":            "backup-2026",
		".slopack":                       "restored",
	} {
		if got := defaultTarget(archive); got != want {
			t.Errorf("defaultTarget(%q) = %q, want %q", archive, got, want)
		}
	}
}

func TestShellQuote(t *testing.T) {
	windows := `'C:\app\a.slopack'`
	if runtime.GOOS == "windows" {
		windows = `C:\app\a.slopack`
	}
	for s, want := range map[string]string{
		"../app-20261216-120000.slopack": "../app-20261216-120000.slopack",
		"my app.slopack":                 "'my app.slopack'",
		"it's.slopack":                   `'it'\''s.slopack'`,
		`C:\app\a.slopack`:               windows,
	} {
		if got := shellQuote(s); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", s, got, want)
		}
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

// modes records the mode each snapshot is set up for.
type modes struct {
	wiring
	got *[]SnapshotMode
}

func (m modes) Snapshot(dir string, cfg *config.Config, mode SnapshotMode) (*registry.Registry, []domain.Resource, error) {
	*m.got = append(*m.got, mode)
	return m.wiring.Snapshot(dir, cfg, mode)
}

// TestSnapshotMode checks that --offline, its old name --with-images,
// --consistency, and the Compose flags reach the adapters.
func TestSnapshotMode(t *testing.T) {
	k := newKeys(t)
	var got []SnapshotMode
	compose := []string{"--compose-file", "compose.yaml", "--compose-file", "compose.prod.yaml", "--profile", "debug", "--env-file", ".env.prod"}
	for _, flags := range [][]string{{}, {"--offline"}, {"--with-images"}, {"--consistency", "quiesced"}, compose} {
		args := append([]string{"snapshot", "--dry-run", "--project-dir", t.TempDir(), "--output", filepath.Join(t.TempDir(), "app.slopack"),
			"--recipient", k.recipient}, flags...)
		if exit := Run(context.Background(), args, IO{Stdout: io.Discard, Stderr: io.Discard, Redactor: &policy.Redactor{}},
			modes{got: &got}, "0.0.0-test"); exit != reporting.ExitOK {
			t.Fatalf("%q: exit %d", flags, exit)
		}
	}
	want := []SnapshotMode{{}, {Offline: true}, {Offline: true}, {Quiesce: true},
		{ComposeFiles: []string{"compose.yaml", "compose.prod.yaml"}, Profiles: []string{"debug"}, EnvFiles: []string{".env.prod"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("modes %+v, want %+v", got, want)
	}
}

// TestPassphrase checks that an archive encrypted to a passphrase asked on
// the terminal opens only with it, and that without a terminal none is read.
func TestPassphrase(t *testing.T) {
	answers := func(lines ...string) func(string) (string, error) {
		return func(string) (string, error) {
			if len(lines) == 0 {
				return "", errors.New("no more input")
			}
			line := lines[0]
			lines = lines[1:]
			return line, nil
		}
	}
	run := func(read func(string) (string, error), args ...string) (int, string) {
		var out bytes.Buffer
		red := &policy.Redactor{}
		exit := Run(context.Background(), append(args, "--json"), IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: io.Discard,
			Interactive: read != nil, ReadPassword: read, Redactor: red}, wiring{}, "0.0.0-test")
		return exit, out.String()
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "app.slopack")
	snapshot := []string{"snapshot", "--project-dir", t.TempDir(), "--output", archive, "--passphrase"}
	if exit, out := run(answers("correct horse", "correct horse"), append(snapshot, "--verify", "integrity")...); exit != reporting.ExitOK {
		t.Fatalf("snapshot: exit %d, %s", exit, out)
	}
	if exit, out := run(answers("correct horse"), "verify", archive, "--passphrase"); exit != reporting.ExitOK {
		t.Errorf("verify: exit %d, %s", exit, out)
	}
	if exit, out := run(answers("wrong"), "verify", archive, "--passphrase"); exit == reporting.ExitOK || !strings.Contains(out, "archive.decrypt_failed") {
		t.Errorf("verify with a wrong passphrase: exit %d, %s", exit, out)
	}
	target := filepath.Join(dir, "restored")
	if exit, out := run(answers("correct horse"), "restore", archive, "--target", target, "--passphrase", "--dry-run"); exit != reporting.ExitOK {
		t.Errorf("restore: exit %d, %s", exit, out)
	}

	other := filepath.Join(dir, "other.slopack")
	k := newKeys(t)
	for name, tc := range map[string]struct {
		read func(string) (string, error)
		args []string
	}{
		"mismatch":             {answers("one", "two"), []string{"snapshot", "--project-dir", t.TempDir(), "--output", other, "--passphrase"}},
		"empty":                {answers("", ""), []string{"snapshot", "--project-dir", t.TempDir(), "--output", other, "--passphrase"}},
		"no terminal":          {nil, []string{"snapshot", "--project-dir", t.TempDir(), "--output", other, "--passphrase"}},
		"with a recipient":     {answers("p", "p"), []string{"snapshot", "--project-dir", t.TempDir(), "--output", other, "--passphrase", "--recipient", k.recipient}},
		"verify, no terminal":  {nil, []string{"verify", archive, "--passphrase"}},
		"verify with identity": {answers("correct horse"), []string{"verify", archive, "--passphrase", "--identity", k.identity}},
	} {
		if exit, out := run(tc.read, tc.args...); exit != reporting.ExitInput {
			t.Errorf("%s: exit %d, %s", name, exit, out)
		}
	}
	if _, err := os.Stat(other); err == nil {
		t.Error("a refused snapshot wrote an archive")
	}
}
