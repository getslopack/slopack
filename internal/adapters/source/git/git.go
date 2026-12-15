// Package git is the Git source adapter. It keeps the committed history,
// HEAD, the index and safe remote URLs; source.filesystem keeps the worktree.
// It drives the git CLI of the host; see docs/compatibility.md.
package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	ID = "source.git"

	CodeInvalidArgument  domain.Code = "git.invalid_argument"
	CodeNotInstalled     domain.Code = "git.not_installed"
	CodeNotRoot          domain.Code = "git.not_root"
	CodeRemoteDropped    domain.Code = "git.remote_dropped"
	CodeUnsupportedState domain.Code = "git.unsupported_state"
)

const resourceID domain.ResourceID = "source:git"

const (
	bundleName = "repo.bundle"
	stagedName = "staged.patch"
)

// inProgress are files of .git that an unfinished operation leaves.
var inProgress = map[string]string{
	"MERGE_HEAD":       "a merge is in progress",
	"CHERRY_PICK_HEAD": "a cherry-pick is in progress",
	"REVERT_HEAD":      "a revert is in progress",
	"BISECT_LOG":       "a bisect is in progress",
	"rebase-merge":     "a rebase is in progress",
	"rebase-apply":     "a rebase or am is in progress",
	"shallow":          "the repository is shallow",
}

// refPrefixes are the refs kept: local branches, tags and the stash.
var refPrefixes = []string{"refs/heads/", "refs/tags/", "refs/stash"}

var (
	objectID   = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	scpLike    = regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9.-]+:[^:]`)
)

type Options struct {
	// ProjectDir holds .git at capture and receives it at restore.
	ProjectDir string
	Runner     platform.Runner
}

type Git struct {
	opt Options
}

func New(opt Options) *Git { return &Git{opt: opt} }

// Metadata is the adapter metadata of the repository.
type Metadata struct {
	ObjectFormat string `yaml:"object_format"`
	// Branch is the ref HEAD points to; empty if HEAD is detached.
	Branch string `yaml:"branch,omitempty"`
	// Commit is the commit of HEAD; empty on a branch without commits.
	Commit string `yaml:"commit,omitempty"`
	// Bundle reports whether repo.bundle holds refs; a repository without
	// commits has none.
	Bundle  bool     `yaml:"bundle"`
	Remotes []Remote `yaml:"remotes,omitempty"`
	// Stashes are the stash entries, oldest first, so the last is
	// refs/stash. Payload version 1 keeps none, only refs/stash.
	Stashes []Stash `yaml:"stashes,omitempty"`
}

// Stash is an entry of the stash: its commit and the message git stash
// list shows.
type Stash struct {
	Commit  string `yaml:"commit"`
	Message string `yaml:"message"`
}

// Remote is a remote URL without credentials.
type Remote struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
}

func (g *Git) Descriptor() contracts.AdapterDescriptor {
	caps, err := domain.NewCapabilities([]domain.Phase{
		domain.PhaseDiscover, domain.PhaseCapture, domain.PhaseImportData,
	}, nil)
	if err != nil {
		panic(err)
	}
	return contracts.AdapterDescriptor{ID: ID, Version: "0.1.0", Kind: domain.KindSource, PayloadVersion: 2, Capabilities: caps}
}

func errorf(code domain.Code, format string, args ...any) error {
	return &domain.Error{Code: code, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

// git runs git in dir without hooks, fsmonitor, or system and global config,
// and without taking optional locks, so reading the repository changes nothing.
func (g *Git) git(ctx context.Context, dir string, stdin io.Reader, stdout io.Writer, args ...string) error {
	err := g.opt.Runner.Run(ctx, platform.Command{
		Path: "git",
		Args: append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...),
		Settings: map[string]string{
			"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull,
			"GIT_TERMINAL_PROMPT": "0", "GIT_OPTIONAL_LOCKS": "0",
		},
		Dir: dir, Stdin: stdin, Stdout: stdout,
	})
	var de *domain.Error
	if errors.As(err, &de) && de.Resource == "" {
		de.Resource = resourceID
	}
	return err
}

func (g *Git) output(ctx context.Context, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	err := g.git(ctx, dir, nil, &out, args...)
	return strings.TrimRight(out.String(), "\n"), err
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Discover finds a repository whose root is the project. A project inside
// another repository, or a machine without git, is captured as files only.
func (g *Git) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	info, err := os.Lstat(filepath.Join(g.opt.ProjectDir, ".git"))
	if errors.Is(err, fs.ErrNotExist) {
		if above := enclosing(g.opt.ProjectDir); above != "" {
			return contracts.DiscoveryResult{Warnings: []error{errorf(CodeNotRoot,
				"the project is inside the Git repository %s; its history is not captured, only its files", above)}}, nil
		}
		return contracts.DiscoveryResult{}, nil
	}
	if err != nil {
		return contracts.DiscoveryResult{}, err
	}
	if err := g.git(ctx, g.opt.ProjectDir, nil, io.Discard, "--version"); err != nil {
		var de *domain.Error
		if errors.As(err, &de) && de.Code == platform.CodeCommandNotFound {
			return contracts.DiscoveryResult{Warnings: []error{errorf(CodeNotInstalled,
				"git is not installed; the history, branches and index are not captured, only the files")}}, nil
		}
		return contracts.DiscoveryResult{}, err
	}
	if !info.IsDir() {
		return contracts.DiscoveryResult{}, errorf(CodeUnsupportedState,
			".git is a file: linked worktrees and submodules are not supported")
	}
	if err := g.supported(ctx); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	return contracts.DiscoveryResult{Resources: []domain.Resource{
		{ID: resourceID, Kind: domain.KindSource, AdapterID: ID, Required: true},
	}}, nil
}

// enclosing returns the nearest directory above dir that holds .git.
func enclosing(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for p := filepath.Dir(abs); p != abs; abs, p = p, filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p
		}
	}
	return ""
}

// supported refuses states a restore could not reproduce.
func (g *Git) supported(ctx context.Context) error {
	dir := g.opt.ProjectDir
	for _, name := range slices.Sorted(maps.Keys(inProgress)) {
		if _, err := os.Lstat(filepath.Join(dir, ".git", name)); err == nil {
			return errorf(CodeUnsupportedState, "%s; finish it before the snapshot", inProgress[name])
		}
	}
	config, err := g.output(ctx, dir, "config", "--list", "-z")
	if err != nil {
		return err
	}
	for _, kv := range strings.Split(config, "\x00") {
		k, v, _ := strings.Cut(kv, "\n")
		if k == "extensions.partialclone" || strings.HasPrefix(k, "remote.") && strings.HasSuffix(k, ".promisor") && v == "true" {
			return errorf(CodeUnsupportedState, "the repository is a partial clone, so some objects are not local")
		}
	}
	index, err := g.output(ctx, dir, "ls-files", "-z", "-v", "--stage")
	if err != nil {
		return err
	}
	var paths bytes.Buffer
	for _, e := range strings.Split(index, "\x00") {
		if e == "" {
			continue
		}
		// "<tag> <mode> <object> <stage>\t<path>"
		meta, name, _ := strings.Cut(e, "\t")
		f := strings.Fields(meta)
		if len(f) != 4 {
			return fmt.Errorf("unexpected git ls-files entry %q", e)
		}
		switch {
		case f[3] != "0":
			return errorf(CodeUnsupportedState, "%q has unresolved merge conflicts", name)
		case f[1] == "160000":
			return errorf(CodeUnsupportedState, "%q is a submodule; submodules are not supported", name)
		case f[0] == "S":
			return errorf(CodeUnsupportedState, "%q is outside a sparse checkout (skip-worktree); sparse checkouts are not supported", name)
		case f[0] != strings.ToUpper(f[0]):
			return errorf(CodeUnsupportedState, "%q is marked assume-unchanged; run git update-index --no-assume-unchanged on it", name)
		}
		paths.WriteString(name + "\x00")
	}
	if paths.Len() == 0 {
		return nil
	}
	var attrs bytes.Buffer
	if err := g.git(ctx, dir, &paths, &attrs, "check-attr", "-z", "--stdin", "filter"); err != nil {
		return err
	}
	// "<path>\0filter\0<value>\0" per path.
	f := strings.Split(attrs.String(), "\x00")
	for i := 0; i+2 < len(f); i += 3 {
		if f[i+2] == "lfs" {
			return errorf(CodeUnsupportedState, "%q is stored in Git LFS; LFS is not supported", f[i])
		}
	}
	return nil
}

func (g *Git) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	if err := g.supported(ctx); err != nil {
		return contracts.CaptureResult{}, err
	}
	dir := g.opt.ProjectDir
	var meta Metadata
	var res contracts.CaptureResult
	var err error
	if meta.ObjectFormat, err = g.output(ctx, dir, "rev-parse", "--show-object-format"); err != nil {
		return res, err
	}
	if meta.Branch, err = g.output(ctx, dir, "symbolic-ref", "-q", "HEAD"); err != nil {
		meta.Branch = ""
		if meta.Commit, err = g.output(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			return res, err
		}
	} else if meta.Commit, err = g.output(ctx, dir, "for-each-ref", "--format=%(objectname)", meta.Branch); err != nil {
		return res, err
	}
	list, err := g.output(ctx, dir, append([]string{"for-each-ref", "--format=%(refname)"}, refPrefixes...)...)
	if err != nil {
		return res, err
	}
	refs := lines(list)
	// The older stash entries are revisions, not refs: the bundle carries
	// their objects, and the metadata the reflog that lists them.
	var revs []string
	if slices.Contains(refs, "refs/stash") {
		stashes, err := g.output(ctx, dir, "reflog", "show", "--format=%H %gs", "refs/stash", "--")
		if err != nil {
			return res, err
		}
		for i, l := range lines(stashes) {
			id, message, _ := strings.Cut(l, " ")
			meta.Stashes = append(meta.Stashes, Stash{Commit: id, Message: message})
			if i > 0 {
				revs = append(revs, fmt.Sprintf("stash@{%d}", i))
			}
		}
		slices.Reverse(meta.Stashes)
	}
	if meta.Commit != "" {
		refs = append(refs, "HEAD")
	}
	if len(refs) > 0 {
		if err := g.bundle(ctx, append(refs, revs...), out); err != nil {
			return res, err
		}
		meta.Bundle = true
	}

	w, err := out.Create(stagedName, false)
	if err != nil {
		return res, err
	}
	err = g.git(ctx, dir, nil, w, "diff", "--cached", "--binary", "--full-index", "--no-color", "--no-ext-diff",
		"--no-textconv", "--no-renames", "--no-relative", "--src-prefix=a/", "--dst-prefix=b/")
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return res, err
	}

	config, err := g.output(ctx, dir, "config", "--list", "-z")
	if err != nil {
		return res, err
	}
	for _, kv := range strings.Split(config, "\x00") {
		k, v, _ := strings.Cut(kv, "\n")
		rest, isRemote := strings.CutPrefix(k, "remote.")
		name, isURL := strings.CutSuffix(rest, ".url")
		// Only the first URL of a remote is kept.
		if !isRemote || !isURL || slices.ContainsFunc(meta.Remotes, func(r Remote) bool { return r.Name == name }) {
			continue
		}
		u, ok := safeURL(v)
		if !ok || !remoteName.MatchString(name) {
			res.Warnings = append(res.Warnings, errorf(CodeRemoteDropped,
				"remote %q is not kept: only http, https, ssh and git URLs are", name))
			continue
		}
		meta.Remotes = append(meta.Remotes, Remote{Name: name, URL: u})
	}
	res.Metadata = meta
	return res, nil
}

// bundle writes the refs, and everything they and the other revisions reach,
// to repo.bundle.
func (g *Git) bundle(ctx context.Context, refs []string, out contracts.ArtifactWriter) error {
	tmp, err := os.MkdirTemp("", "slopack-git-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	file := filepath.Join(tmp, bundleName)
	if err := g.git(ctx, g.opt.ProjectDir, nil, io.Discard, append([]string{"bundle", "create", file}, refs...)...); err != nil {
		return err
	}
	return copyTo(out, file)
}

func copyTo(out contracts.ArtifactWriter, file string) error {
	r, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	w, err := out.Create(bundleName, false)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// safeURL returns u without credentials, or false if it is not a URL a
// restored remote should hold. The user of an ssh URL is kept: it is not a
// secret, and ssh needs it.
func safeURL(u string) (string, bool) {
	if strings.ContainsFunc(u, func(r rune) bool { return r < ' ' || r == 0x7f }) || strings.HasPrefix(u, "-") {
		return "", false
	}
	if scpLike.MatchString(u) {
		return u, true
	}
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return "", false
	}
	switch p.Scheme {
	case "http", "https":
		p.User, p.RawQuery, p.Fragment = nil, "", ""
	case "ssh", "git":
		if p.User != nil {
			p.User = url.User(p.User.Username())
		}
	default:
		return "", false
	}
	return p.String(), true
}

func (g *Git) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	var meta Metadata
	if err := in.DecodeMetadata(&meta); err != nil {
		return contracts.RestoreResult{}, errorf(CodeInvalidArgument, "adapter metadata: %v", err)
	}
	if err := meta.validate(); err != nil {
		return contracts.RestoreResult{}, err
	}
	dir := g.opt.ProjectDir
	if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
		return contracts.RestoreResult{}, &domain.Error{Code: platform.CodeFileExists, Resource: resourceID,
			Message: ".git already exists in the target"}
	}
	if err := g.git(ctx, dir, nil, io.Discard, "init", "-q", "--template=", "--object-format="+meta.ObjectFormat); err != nil {
		return contracts.RestoreResult{}, err
	}
	if meta.Bundle {
		if err := g.unbundle(ctx, artifacts, meta.Stashes); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	var err error
	if meta.Branch != "" {
		err = g.git(ctx, dir, nil, io.Discard, "symbolic-ref", "HEAD", meta.Branch)
	} else {
		err = g.git(ctx, dir, nil, io.Discard, "update-ref", "--no-deref", "HEAD", meta.Commit)
	}
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	if meta.Commit != "" {
		if err := g.git(ctx, dir, nil, io.Discard, "read-tree", "HEAD"); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	if err := g.applyStaged(ctx, artifacts); err != nil {
		return contracts.RestoreResult{}, err
	}
	for _, r := range meta.Remotes {
		if err := g.git(ctx, dir, nil, io.Discard, "remote", "add", "--", r.Name, r.URL); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	return contracts.RestoreResult{}, nil
}

// validRef reports whether ref starts with one of prefixes and has no
// characters Git forbids in ref names; git checks the rest.
func validRef(ref string, prefixes ...string) bool {
	kept := slices.ContainsFunc(prefixes, func(p string) bool {
		if strings.HasSuffix(p, "/") {
			return strings.HasPrefix(ref, p) && len(ref) > len(p)
		}
		return ref == p
	})
	return kept &&
		!strings.ContainsFunc(ref, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) }) &&
		!strings.Contains(ref, "..")
}

func (m Metadata) validate() error {
	switch {
	case m.ObjectFormat != "sha1" && m.ObjectFormat != "sha256":
		return errorf(CodeInvalidArgument, "object format %q is not sha1 or sha256", m.ObjectFormat)
	case m.Branch != "" && !validRef(m.Branch, "refs/heads/"):
		return errorf(CodeInvalidArgument, "branch %q is not a local branch", m.Branch)
	case m.Commit != "" && !objectID.MatchString(m.Commit):
		return errorf(CodeInvalidArgument, "commit %q is not an object name", m.Commit)
	case m.Branch == "" && m.Commit == "":
		return errorf(CodeInvalidArgument, "HEAD has neither a branch nor a commit")
	case m.Commit != "" && !m.Bundle:
		return errorf(CodeInvalidArgument, "HEAD has a commit, but there is no bundle")
	}
	for _, r := range m.Remotes {
		if u, ok := safeURL(r.URL); !remoteName.MatchString(r.Name) || !ok || u != r.URL {
			return errorf(CodeInvalidArgument, "remote %q is not valid", r.Name)
		}
	}
	for _, st := range m.Stashes {
		if !objectID.MatchString(st.Commit) || strings.ContainsFunc(st.Message, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return errorf(CodeInvalidArgument, "stash entry %q is not valid", st.Commit)
		}
	}
	return nil
}

// unbundle adds the objects of repo.bundle and creates its refs, without
// fetch, so no remote and no configured transport is involved.
func (g *Git) unbundle(ctx context.Context, artifacts contracts.ArtifactReader, stashes []Stash) error {
	dir := g.opt.ProjectDir
	file := filepath.Join(dir, ".git", bundleName)
	if err := copyFrom(artifacts, file); err != nil {
		return err
	}
	defer func() { _ = os.Remove(file) }()
	list, err := g.output(ctx, dir, "bundle", "unbundle", file)
	if err != nil {
		return err
	}
	var updates bytes.Buffer
	var stash string
	for _, l := range lines(list) {
		id, ref, ok := strings.Cut(l, " ")
		if !ok || !objectID.MatchString(id) {
			return errorf(CodeInvalidArgument, "unexpected bundle ref %q", l)
		}
		if ref == "HEAD" {
			continue
		}
		if !validRef(ref, refPrefixes...) {
			return errorf(CodeInvalidArgument, "the bundle holds ref %q, which is not kept", ref)
		}
		if ref == "refs/stash" {
			stash = id
			continue
		}
		fmt.Fprintf(&updates, "create %s %s\n", ref, id)
	}
	if updates.Len() > 0 {
		if err := g.git(ctx, dir, &updates, io.Discard, "update-ref", "--stdin"); err != nil {
			return err
		}
	}
	if stash == "" {
		if len(stashes) > 0 {
			return errorf(CodeInvalidArgument, "the metadata lists stash entries, but the bundle has no stash")
		}
		return nil
	}
	if len(stashes) == 0 {
		subject, err := g.output(ctx, dir, "show", "-s", "--format=%s", stash)
		if err != nil {
			return err
		}
		stashes = []Stash{{Commit: stash, Message: subject}}
	}
	if stashes[len(stashes)-1].Commit != stash {
		return errorf(CodeInvalidArgument, "the latest stash entry is not the stash of the bundle")
	}
	// git stash list reads the reflog, which the bundle does not carry.
	for _, st := range stashes {
		if err := g.git(ctx, dir, nil, io.Discard, "update-ref", "--create-reflog", "-m", st.Message, "refs/stash", st.Commit); err != nil {
			return err
		}
	}
	return nil
}

// Executables lists the files the index records as executable, relative to
// the project with forward slashes, for systems that keep no such bit. It
// lists none if the project holds no repository or git is not installed.
func (g *Git) Executables(ctx context.Context) ([]string, error) {
	if info, err := os.Lstat(filepath.Join(g.opt.ProjectDir, ".git")); err != nil || !info.IsDir() {
		return nil, nil
	}
	index, err := g.output(ctx, g.opt.ProjectDir, "ls-files", "-z", "--stage")
	var de *domain.Error
	if errors.As(err, &de) && de.Code == platform.CodeCommandNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range strings.Split(index, "\x00") {
		// "<mode> <object> <stage>\t<path>"
		if meta, name, _ := strings.Cut(e, "\t"); strings.HasPrefix(meta, "100755 ") {
			out = append(out, name)
		}
	}
	return out, nil
}

func copyFrom(artifacts contracts.ArtifactReader, file string) error {
	r, err := artifacts.Open(bundleName)
	if err != nil {
		return errorf(CodeInvalidArgument, "the bundle is missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	w, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// applyStaged applies the staged changes to the index only; the worktree
// comes from source.filesystem.
func (g *Git) applyStaged(ctx context.Context, artifacts contracts.ArtifactReader) error {
	r, err := artifacts.Open(stagedName)
	if err != nil {
		return errorf(CodeInvalidArgument, "the staged changes are missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	br := bufio.NewReader(r)
	if _, err := br.Peek(1); errors.Is(err, io.EOF) {
		return nil
	}
	return g.git(ctx, g.opt.ProjectDir, br, io.Discard, "apply", "--cached", "--binary", "-")
}
