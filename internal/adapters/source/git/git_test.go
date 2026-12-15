package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

var runner = platform.Exec{Redactor: &policy.Redactor{}}

// testEnv gives git a fixed identity and none of the user's config.
var testEnv = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
	"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}

// run runs git for the test.
func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), testEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimRight(string(out), "\n")
}

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	run(t, dir, "init", "-q", "-b", "main")
	return dir
}

// project is a repository with history, a stash, staged changes of every
// kind, unstaged and untracked files, and remotes.
func project(t *testing.T) string {
	dir := newRepo(t)
	write(t, dir, "a.txt", "one\n")
	write(t, dir, "gone.txt", "deleted later\n")
	write(t, dir, "old.bin", "\x00\x01old")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "first")
	run(t, dir, "tag", "v1")
	run(t, dir, "branch", "feature")
	write(t, dir, "a.txt", "stash 1\n")
	run(t, dir, "stash", "-q")
	write(t, dir, "a.txt", "stash 2\n")
	run(t, dir, "stash", "push", "-q", "-m", "second try")
	write(t, dir, "a.txt", "stash 3\n")
	run(t, dir, "stash", "-q")
	write(t, dir, "a.txt", "two\n")
	run(t, dir, "commit", "-q", "-am", "second")

	write(t, dir, "a.txt", "staged\n")
	write(t, dir, "new.bin", "\x00\x02new")
	write(t, dir, "old.bin", "\x00\x03changed")
	run(t, dir, "rm", "-q", "--cached", "gone.txt")
	run(t, dir, "add", "a.txt", "new.bin", "old.bin")
	write(t, dir, "a.txt", "unstaged\n")
	write(t, dir, "untracked.txt", "")

	run(t, dir, "remote", "add", "origin", "https://user:token@example.com/org/app.git?x=1")
	run(t, dir, "remote", "add", "mirror", "git@example.com:org/app.git")
	run(t, dir, "remote", "add", "local", "../elsewhere")
	run(t, dir, "config", "core.editor", "do-not-copy")
	return dir
}

// state lists what a restore must reproduce.
func state(t *testing.T, dir string) string {
	t.Helper()
	return strings.Join([]string{
		run(t, dir, "symbolic-ref", "-q", "HEAD"),
		run(t, dir, "rev-parse", "HEAD"),
		run(t, dir, "for-each-ref", "--format=%(refname) %(objectname)"),
		run(t, dir, "ls-files", "--stage"),
	}, "\n")
}

func capture(t *testing.T, dir string) (*memory, contracts.CaptureResult, manifest.Metadata) {
	t.Helper()
	store := memory{}
	res, err := New(Options{ProjectDir: dir, Runner: runner}).Capture(context.Background(), contracts.CaptureInput{}, store)
	if err != nil {
		t.Fatal(err)
	}
	var meta manifest.Metadata
	if err := meta.Set(res.Metadata); err != nil {
		t.Fatal(err)
	}
	return &store, res, meta
}

func restore(t *testing.T, store *memory, meta manifest.Metadata) (string, error) {
	t.Helper()
	dst := t.TempDir()
	_, err := New(Options{ProjectDir: dst, Runner: runner}).Restore(context.Background(),
		contracts.RestoreInput{DecodeMetadata: meta.Decode}, *store)
	return dst, err
}

func codes(errs []error) []domain.Code {
	var out []domain.Code
	for _, err := range errs {
		var de *domain.Error
		if errors.As(err, &de) {
			out = append(out, de.Code)
		}
	}
	return out
}

func TestContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{
		New:   func(t *testing.T) contracts.Adapter { return New(Options{ProjectDir: project(t), Runner: runner}) },
		Empty: func(t *testing.T) contracts.Adapter { return New(Options{ProjectDir: t.TempDir(), Runner: runner}) },
	})
}

func TestRoundTrip(t *testing.T) {
	src := project(t)
	store, res, meta := capture(t, src)
	if got := codes(res.Warnings); len(got) != 1 || got[0] != CodeRemoteDropped {
		t.Errorf("warnings = %v", res.Warnings)
	}
	dst, err := restore(t, store, meta)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := state(t, dst), state(t, src); got != want {
		t.Errorf("restored\n%s\nwant\n%s", got, want)
	}
	if got, want := run(t, dst, "stash", "list", "--format=%gs %H"), run(t, src, "stash", "list", "--format=%gs %H"); got != want {
		t.Errorf("stash\n%s\nwant\n%s", got, want)
	}
	if got := run(t, dst, "stash", "show", "-p", "stash@{2}"); !strings.Contains(got, "+stash 1") {
		t.Errorf("oldest stash entry:\n%s", got)
	}
	if got := run(t, dst, "remote", "-v"); got != strings.Join([]string{
		"mirror\tgit@example.com:org/app.git (fetch)", "mirror\tgit@example.com:org/app.git (push)",
		"origin\thttps://example.com/org/app.git (fetch)", "origin\thttps://example.com/org/app.git (push)",
	}, "\n") {
		t.Errorf("remotes:\n%s", got)
	}
	config, err := os.ReadFile(filepath.Join(dst, ".git", "config"))
	if err != nil || bytes.Contains(config, []byte("do-not-copy")) {
		t.Errorf("config copied: %s, %v", config, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, ".git", "hooks")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("hooks directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "a.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the worktree is source.filesystem's: %v", err)
	}
	// The worktree source.filesystem restores shows the same changes.
	for _, f := range []string{"a.txt", "gone.txt", "new.bin", "old.bin", "untracked.txt"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dst, f, string(b))
	}
	if got, want := run(t, dst, "status", "--porcelain"), run(t, src, "status", "--porcelain"); got != want {
		t.Errorf("status\n%s\nwant\n%s", got, want)
	}
}

// TestStashPayloadVersion1 restores metadata that lists no stash entries,
// which keeps only refs/stash.
func TestStashPayloadVersion1(t *testing.T) {
	src := project(t)
	store, res, _ := capture(t, src)
	m := res.Metadata.(Metadata)
	m.Stashes = nil
	var meta manifest.Metadata
	if err := meta.Set(m); err != nil {
		t.Fatal(err)
	}
	dst, err := restore(t, store, meta)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := run(t, dst, "stash", "list", "--format=%H"), run(t, src, "rev-parse", "refs/stash"); got != want {
		t.Errorf("stash %q, want %q", got, want)
	}
}

func TestStashMismatch(t *testing.T) {
	other := []Stash{{Commit: strings.Repeat("a", 40), Message: "x"}}
	wantInvalid := func(name string, store *memory, m Metadata) {
		t.Helper()
		var meta manifest.Metadata
		if err := meta.Set(m); err != nil {
			t.Fatal(err)
		}
		_, err := restore(t, store, meta)
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != CodeInvalidArgument {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	src := project(t)
	store, res, _ := capture(t, src)
	m := res.Metadata.(Metadata)
	m.Stashes = other
	wantInvalid("another latest entry", store, m)

	run(t, src, "stash", "clear")
	store, res, _ = capture(t, src)
	m = res.Metadata.(Metadata)
	m.Stashes = other
	wantInvalid("no stash in the bundle", store, m)
}

func TestExecutables(t *testing.T) {
	src := newRepo(t)
	write(t, src, "run.sh", "#!/bin/sh\n")
	write(t, src, "bin/tool", "#!/bin/sh\n")
	write(t, src, "notes", "")
	run(t, src, "add", ".")
	run(t, src, "update-index", "--chmod=+x", "run.sh", "bin/tool")
	g := New(Options{ProjectDir: src, Runner: runner})
	got, err := g.Executables(context.Background())
	if err != nil || strings.Join(got, ",") != "bin/tool,run.sh" {
		t.Errorf("executables = %q, %v", got, err)
	}
	if got, err := New(Options{ProjectDir: t.TempDir(), Runner: runner}).Executables(context.Background()); err != nil || got != nil {
		t.Errorf("without a repository: %q, %v", got, err)
	}
}

func TestDetachedHead(t *testing.T) {
	src := newRepo(t)
	write(t, src, "a.txt", "one\n")
	run(t, src, "add", ".")
	run(t, src, "commit", "-q", "-m", "first")
	write(t, src, "a.txt", "two\n")
	run(t, src, "commit", "-q", "-am", "second")
	run(t, src, "checkout", "-q", "--detach", "HEAD~1")
	run(t, src, "branch", "-q", "-D", "main") // only HEAD names a commit now
	store, _, meta := capture(t, src)
	dst, err := restore(t, store, meta)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := run(t, dst, "rev-parse", "HEAD"), run(t, src, "rev-parse", "HEAD"); got != want {
		t.Errorf("HEAD = %s, want %s", got, want)
	}
	if got := run(t, dst, "rev-parse", "--symbolic-full-name", "HEAD"); got != "HEAD" {
		t.Errorf("HEAD is not detached: %s", got)
	}
}

func TestNoCommits(t *testing.T) {
	src := newRepo(t)
	write(t, src, "a.txt", "staged\n")
	run(t, src, "add", ".")
	store, _, meta := capture(t, src)
	if _, ok := (*store)[bundleName]; ok {
		t.Error("a bundle without refs")
	}
	dst, err := restore(t, store, meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, dst, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
		t.Errorf("HEAD = %s", got)
	}
	if got, want := run(t, dst, "ls-files", "--stage"), run(t, src, "ls-files", "--stage"); got != want {
		t.Errorf("index %q, want %q", got, want)
	}
}

func TestExecutableBitStaged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test sets the bit through the filesystem")
	}
	src := newRepo(t)
	write(t, src, "run.sh", "#!/bin/sh\n")
	run(t, src, "add", ".")
	run(t, src, "commit", "-q", "-m", "first")
	if err := os.Chmod(filepath.Join(src, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, src, "add", ".")
	store, _, meta := capture(t, src)
	dst, err := restore(t, store, meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, dst, "ls-files", "--stage"); !strings.HasPrefix(got, "100755 ") {
		t.Errorf("index %q", got)
	}
}

// TestReadOnly checks that discovery and capture change nothing in .git.
func TestReadOnly(t *testing.T) {
	dir := project(t)
	before := listing(t, filepath.Join(dir, ".git"))
	g := New(Options{ProjectDir: dir, Runner: runner})
	if _, err := g.Discover(context.Background(), contracts.DiscoveryInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Capture(context.Background(), contracts.CaptureInput{}, memory{}); err != nil {
		t.Fatal(err)
	}
	if after := listing(t, filepath.Join(dir, ".git")); after != before {
		t.Errorf(".git changed:\n%s\nwas\n%s", after, before)
	}
}

func listing(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		data := []byte(nil)
		if d.Type().IsRegular() {
			if data, err = os.ReadFile(p); err != nil {
				return err
			}
		}
		b.WriteString(p + " " + info.ModTime().String() + " " + string(data) + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestUnsupportedStates(t *testing.T) {
	committed := func(t *testing.T) string {
		dir := newRepo(t)
		write(t, dir, "a.txt", "one\n")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-q", "-m", "first")
		return dir
	}
	for name, setup := range map[string]func(t *testing.T, dir string){
		"merge in progress": func(t *testing.T, dir string) { write(t, dir, ".git/MERGE_HEAD", run(t, dir, "rev-parse", "HEAD")) },
		"rebase":            func(t *testing.T, dir string) { write(t, dir, ".git/rebase-merge/head-name", "") },
		"shallow":           func(t *testing.T, dir string) { write(t, dir, ".git/shallow", run(t, dir, "rev-parse", "HEAD")) },
		"conflict": func(t *testing.T, dir string) {
			run(t, dir, "checkout", "-q", "-b", "other")
			write(t, dir, "a.txt", "other\n")
			run(t, dir, "commit", "-q", "-am", "other")
			run(t, dir, "checkout", "-q", "main")
			write(t, dir, "a.txt", "main\n")
			run(t, dir, "commit", "-q", "-am", "main")
			cmd := exec.Command("git", "merge", "-q", "other")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), testEnv...)
			_ = cmd.Run() // fails: the merge conflicts
			if run(t, dir, "ls-files", "--unmerged") == "" {
				t.Fatal("the merge left no conflict")
			}
			if err := os.Remove(filepath.Join(dir, ".git", "MERGE_HEAD")); err != nil {
				t.Fatal(err)
			}
		},
		"submodule": func(t *testing.T, dir string) {
			run(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+run(t, dir, "rev-parse", "HEAD")+",sub")
		},
		"assume-unchanged": func(t *testing.T, dir string) { run(t, dir, "update-index", "--assume-unchanged", "a.txt") },
		"skip-worktree":    func(t *testing.T, dir string) { run(t, dir, "update-index", "--skip-worktree", "a.txt") },
		"lfs":              func(t *testing.T, dir string) { write(t, dir, ".gitattributes", "*.txt filter=lfs\n") },
		"partial clone":    func(t *testing.T, dir string) { run(t, dir, "config", "remote.origin.promisor", "true") },
		"linked worktree": func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
			write(t, dir, ".git", "gitdir: /elsewhere\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := committed(t)
			setup(t, dir)
			g := New(Options{ProjectDir: dir, Runner: runner})
			_, err := g.Discover(context.Background(), contracts.DiscoveryInput{})
			var de *domain.Error
			if !errors.As(err, &de) || de.Code != CodeUnsupportedState || de.Resource != resourceID {
				t.Errorf("Discover: %v", err)
			}
			if name == "linked worktree" {
				return
			}
			_, err = g.Capture(context.Background(), contracts.CaptureInput{}, memory{})
			if !errors.As(err, &de) || de.Code != CodeUnsupportedState {
				t.Errorf("Capture: %v", err)
			}
		})
	}
}

type missing struct{}

func (missing) Run(context.Context, platform.Command) error {
	return &domain.Error{Code: platform.CodeCommandNotFound, Message: "git is not installed or not in PATH"}
}

func TestDiscoverWithoutHistory(t *testing.T) {
	dir := newRepo(t)
	sub := filepath.Join(dir, "app")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir    string
		runner platform.Runner
		want   []domain.Code
	}{
		"no repository":       {t.TempDir(), runner, nil},
		"inside a repository": {sub, runner, []domain.Code{CodeNotRoot}},
		"git not installed":   {dir, missing{}, []domain.Code{CodeNotInstalled}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := New(Options{ProjectDir: c.dir, Runner: c.runner}).Discover(context.Background(), contracts.DiscoveryInput{})
			if err != nil || len(res.Resources) != 0 {
				t.Fatalf("Discover: %+v, %v", res, err)
			}
			if got := codes(res.Warnings); len(got) != len(c.want) || len(got) > 0 && got[0] != c.want[0] {
				t.Errorf("warnings = %v, want %v", res.Warnings, c.want)
			}
		})
	}
}

func TestSafeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/a.git":                "https://example.com/a.git",
		"https://user:token@example.com/a.git?t=1": "https://example.com/a.git",
		"http://token@example.com/a.git#x":         "http://example.com/a.git",
		"ssh://git:secret@example.com/a.git":       "ssh://git@example.com/a.git",
		"git@example.com:org/a.git":                "git@example.com:org/a.git",
		"git://example.com/a.git":                  "git://example.com/a.git",
		"../a":                                     "",
		"file:///srv/a.git":                        "",
		"ext::sh -c touch% /tmp/x":                 "",
		"-uhttps://example.com":                    "",
		"https://example.com/a\n":                  "",
	} {
		got, ok := safeURL(in)
		if got != want || ok != (want != "") {
			t.Errorf("safeURL(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestRestoreRejectsBadMetadata(t *testing.T) {
	good := Metadata{ObjectFormat: "sha1", Branch: "refs/heads/main"}
	for name, m := range map[string]Metadata{
		"object format": {ObjectFormat: "md5", Branch: "refs/heads/main"},
		"branch":        {ObjectFormat: "sha1", Branch: "refs/tags/v1"},
		"option branch": {ObjectFormat: "sha1", Branch: "refs/heads/../x"},
		"commit":        {ObjectFormat: "sha1", Commit: "HEAD~1", Bundle: true},
		"no HEAD":       {ObjectFormat: "sha1"},
		"no bundle":     {ObjectFormat: "sha1", Commit: strings.Repeat("a", 40)},
		"remote url":    {ObjectFormat: "sha1", Branch: "refs/heads/main", Remotes: []Remote{{"origin", "ext::sh"}}},
		"credentials":   {ObjectFormat: "sha1", Branch: "refs/heads/main", Remotes: []Remote{{"origin", "https://u:p@example.com/a"}}},
		"remote name":   {ObjectFormat: "sha1", Branch: "refs/heads/main", Remotes: []Remote{{"-o", "https://example.com/a"}}},
		"stash commit":  {ObjectFormat: "sha1", Branch: "refs/heads/main", Stashes: []Stash{{"stash@{1}", "x"}}},
		"stash message": {ObjectFormat: "sha1", Branch: "refs/heads/main", Stashes: []Stash{{strings.Repeat("a", 40), "x\ny"}}},
	} {
		var de *domain.Error
		if err := m.validate(); !errors.As(err, &de) || de.Code != CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := good.validate(); err != nil {
		t.Error(err)
	}
}

func TestRestoreRefusesExistingRepository(t *testing.T) {
	src := newRepo(t)
	store, _, meta := capture(t, src)
	dst := newRepo(t)
	_, err := New(Options{ProjectDir: dst, Runner: runner}).Restore(context.Background(),
		contracts.RestoreInput{DecodeMetadata: meta.Decode}, *store)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != platform.CodeFileExists {
		t.Errorf("error = %v", err)
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeInvalidArgument, CodeNotInstalled, CodeNotRoot, CodeRemoteDropped, CodeUnsupportedState} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

type memory map[string]*bytes.Buffer

type closer struct{ io.Writer }

func (closer) Close() error { return nil }

func (m memory) Create(name string, sensitive bool) (io.WriteCloser, error) {
	if sensitive {
		return nil, errors.New("nothing of the repository is marked sensitive")
	}
	m[name] = &bytes.Buffer{}
	return closer{m[name]}, nil
}

func (m memory) Open(name string) (io.ReadCloser, error) {
	b, ok := m[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}
