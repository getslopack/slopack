package cli

import (
	"bufio"
	"context"
	stdjson "encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/application"
	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

const CodeUsage domain.Code = "input.usage"

// Wiring builds adapters. It lives in cmd/slopack, the only package that
// may import them.
type Wiring interface {
	// Snapshot returns the adapters for a project and the resources its
	// config declares, set up for a snapshot taken in mode.
	Snapshot(projectDir string, cfg *config.Config, mode SnapshotMode) (*registry.Registry, []domain.Resource, error)
	// Restore returns the adapters for an archive's resources, restoring into target.
	Restore(m *manifest.Manifest, target string) (*registry.Registry, error)
	// Verify returns the adapters that restore into target as a sandbox,
	// which reaches outside only if allowNetwork is set. onHost runs the
	// runtimes without Compose on this machine instead.
	Verify(m *manifest.Manifest, target string, allowNetwork, onHost bool) (*registry.Registry, error)
}

// SnapshotMode is how a snapshot is taken.
type SnapshotMode struct {
	// Offline puts the project's images into the snapshot.
	Offline bool
	// Quiesce stops the project's writers while the data is captured.
	Quiesce bool
	// ComposeFiles, Profiles, and EnvFiles choose how the Compose project
	// runs, over .slopack.yaml and the running stack.
	ComposeFiles, Profiles, EnvFiles []string
}

type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Interactive is set when stdin and stderr are a terminal.
	Interactive bool
	// ReadPassword shows prompt and reads a line from the terminal without
	// echo. It is nil without a terminal: a passphrase is never read from
	// arguments, the environment, or piped input.
	ReadPassword func(prompt string) (string, error)
	Redactor     *policy.Redactor
}

const usage = `usage:
  slopack inspect [--project-dir DIR] [COMPOSE] [--json]
  slopack snapshot [--output FILE.slopack] [(--recipient R | --recipients-file FILE)... | --passphrase] [--project-dir DIR] [COMPOSE] [--consistency live|quiesced] [--offline] [--require-portable] [--sign] [--sign-key FILE] [--detached-signature] [--verify integrity|boot|application [--identity FILE]] [--dry-run] [--json]
  slopack archive ...    same as snapshot
  slopack checkpoint LABEL [--project-dir DIR] [--consistency live|quiesced] [--json]
  slopack history [--project-dir DIR] [--json]
  slopack show CHECKPOINT [--project-dir DIR] [--json]
  slopack pin|unpin CHECKPOINT [--project-dir DIR] [--json]
  slopack prune (--dry-run | --delete CHECKPOINT) [--project-dir DIR] [--json]
  slopack restore ARCHIVE|CHECKPOINT [--target DIR | --to DIR] [--project-dir DIR] [--identity FILE | --passphrase] [--start] [SIGNERS] [--dry-run] [--approve PLAN_ID] [--json]
  slopack verify ARCHIVE [--identity FILE | --passphrase] [--level integrity|boot|application] [--allow-network] [--on-host] [--attest [--sign-key FILE]] [SIGNERS] [--dry-run] [--approve PLAN_ID] [--json]
  slopack key [--json]
  slopack extract ARCHIVE --target DIR [--identity FILE | --passphrase] [--path PATH]... [SIGNERS] [--json]

COMPOSE: [--compose-file FILE]... [--profile NAME]... [--env-file FILE]...
SIGNERS: [--allowed-signers FILE] [--signer github:USER]... [--require-signature]

Without a key, snapshot encrypts to yours, which it creates in ~/.config/slopack/key.agekey,
and verify, restore, and extract decrypt with it. key shows where it is, and its public key.
`

// Run runs one command and returns its exit code.
func Run(ctx context.Context, args []string, io IO, w Wiring, version string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(io.Stderr, usage)
		return reporting.ExitInput
	}
	if slices.ContainsFunc(args[1:], func(a string) bool { return a == "-h" || a == "-help" || a == "--help" }) {
		_, _ = fmt.Fprint(io.Stdout, usage)
		return reporting.ExitOK
	}
	var (
		rep  *reporting.Report
		json bool
		err  error
	)
	switch args[0] {
	case "inspect":
		rep, json, err = inspect(ctx, args[1:], w)
	case "snapshot", "archive":
		rep, json, err = snapshot(ctx, args[1:], io, w, version)
	case "checkpoint", "history", "show", "pin", "unpin", "prune":
		rep, json, err = checkpoints(ctx, args, io, w, version)
	case "restore":
		rep, json, err = restore(ctx, args[1:], io, w)
	case "verify":
		rep, json, err = verify(ctx, args[1:], io, w, version)
	case "extract":
		rep, json, err = extract(ctx, args[1:], io, w)
	case "key":
		rep, json, err = key(args[1:])
	case "version", "--version":
		_, _ = fmt.Fprintln(io.Stdout, "slopack", version)
		return reporting.ExitOK
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(io.Stdout, usage)
		return reporting.ExitOK
	default:
		err = usageError("unknown command %q", args[0])
	}
	if err != nil {
		command := args[0]
		if command == "archive" {
			command = "snapshot"
		}
		rep = reporting.New(application.NewID(), command)
		rep.Add(err)
		// The flags may not have been parsed.
		json = json || slices.Contains(args, "--json")
	}
	exit := rep.Finalize()
	if json {
		err = rep.WriteJSON(io.Stdout, io.Redactor)
	} else {
		err = rep.WriteText(io.Stdout, io.Redactor)
	}
	if err != nil {
		return reporting.ExitFailed
	}
	return exit
}

func usageError(format string, args ...any) error {
	return &domain.Error{Code: CodeUsage, Message: fmt.Sprintf(format, args...)}
}

// parse parses flags that may come before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usageError("%v", err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func snapshot(ctx context.Context, args []string, io IO, w Wiring, version string) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	dir := fs.String("project-dir", ".", "")
	output := fs.String("output", "", "")
	dryRun := fs.Bool("dry-run", false, "")
	portable := fs.Bool("require-portable", false, "")
	offline := fs.Bool("offline", false, "")
	withImages := fs.Bool("with-images", false, "")
	consistency := fs.String("consistency", manifest.ConsistencyLive, "")
	sign := fs.Bool("sign", false, "")
	signKey := fs.String("sign-key", "", "")
	detached := fs.Bool("detached-signature", false, "")
	verifyLevel := fs.String("verify", "", "")
	cf := addComposeFlags(fs)
	identity := fs.String("identity", "", "")
	passphrase := fs.Bool("passphrase", false, "")
	json := fs.Bool("json", false, "")
	var recipients, recipientFiles list
	fs.Var(&recipients, "recipient", "")
	fs.Var(&recipientFiles, "recipients-file", "")
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) > 0:
		return nil, *json, usageError("snapshot takes no arguments, got %q", positional)
	case *output != "" && filepath.Ext(*output) != ".slopack":
		return nil, *json, usageError("--output must end in .slopack, so that the archive is never captured into itself")
	case *consistency != manifest.ConsistencyLive && *consistency != manifest.ConsistencyQuiesced:
		return nil, *json, usageError("--consistency must be %s or %s", manifest.ConsistencyLive, manifest.ConsistencyQuiesced)
	}
	var rs []age.Recipient
	for _, r := range recipients {
		parsed, err := archive.ParseRecipients(strings.NewReader(r))
		if err != nil {
			return nil, *json, err
		}
		rs = append(rs, parsed...)
	}
	for _, path := range recipientFiles {
		parsed, err := readRecipients(path)
		if err != nil {
			return nil, *json, err
		}
		rs = append(rs, parsed...)
	}
	var ids []age.Identity
	switch {
	case *passphrase && len(rs) > 0:
		return nil, *json, usageError("--passphrase cannot be combined with recipients")
	case *passphrase && !*dryRun:
		pass, err := newPassphrase(io)
		if err != nil {
			return nil, *json, err
		}
		r, err := archive.PassphraseRecipient(pass)
		if err != nil {
			return nil, *json, err
		}
		rs = []age.Recipient{r}
		if *verifyLevel != "" && *identity == "" {
			id, err := archive.PassphraseIdentity(pass)
			if err != nil {
				return nil, *json, err
			}
			ids = []age.Identity{id}
		}
	}
	userKey := len(rs) == 0 && !*passphrase
	var keyCreated *domain.Error
	if userKey && !*dryRun {
		r, created, err := userRecipient()
		if err != nil {
			return nil, *json, err
		}
		rs, keyCreated = []age.Recipient{r}, created
	}
	if *verifyLevel != "" && !*dryRun && ids == nil {
		if *identity == "" && !userKey {
			return nil, *json, usageError("--verify needs --identity, to decrypt the archive it checks")
		}
		if ids, err = identities(io, *identity, false); err != nil {
			return nil, *json, err
		}
	}

	p, err := load(*dir, w, cf.mode(SnapshotMode{Offline: *offline || *withImages, Quiesce: *consistency == manifest.ConsistencyQuiesced}))
	if err != nil {
		return nil, *json, err
	}
	if *output == "" {
		*output = defaultOutput(p, time.Now())
	}
	signFunc, cleanup, err := signer(ctx, platform.Exec{Redactor: io.Redactor}, p.dir, (*sign || *detached) && !*dryRun, *signKey)
	defer cleanup()
	if err != nil {
		return nil, *json, err
	}
	rep := application.Snapshot(ctx, application.SnapshotInput{
		ProjectDir: p.dir, ProjectName: p.name, Output: *output, Recipients: rs,
		Adapters: p.adapters, Declared: p.declared, DryRun: *dryRun, Version: version, Platforms: p.platforms, RequirePortable: *portable, Checks: p.checks,
		Quiesce: *consistency == manifest.ConsistencyQuiesced, Sign: signFunc, DetachedSignature: *detached,
	})
	p.completeFragments(rep)
	if keyCreated != nil {
		rep.Add(keyCreated)
	}
	if !*dryRun && len(rep.Errors) == 0 && len(rep.Blockers) == 0 {
		rep.Archive = short(*output)
		switch {
		case *verifyLevel != "":
		case userKey:
			rep.Next = "slopack verify " + shellQuote(rep.Archive) + " --level boot"
		case *passphrase:
			rep.Next = "slopack verify " + shellQuote(rep.Archive) + " --passphrase --level boot"
		}
	}
	if ids != nil && len(rep.Errors) == 0 && len(rep.Blockers) == 0 {
		trusted, err := (&trustFlags{allowedSigners: new(string), require: new(bool)}).policy(ctx)
		if err != nil {
			return nil, *json, err
		}
		// The sandbox runs what was just captured from the project, so
		// --verify is the approval of its plan.
		rep.Merge(application.Verify(ctx, application.VerifyInput{
			Archive: *output, Identities: ids, Level: reporting.Level(*verifyLevel), Limits: archive.DefaultLimits(),
			Adapters: func(m *manifest.Manifest, target string) (*registry.Registry, error) {
				return w.Verify(m, target, false, false)
			},
			Trust: trusted, Attest: signFunc, Version: version,
			Interactive: true, Confirm: func(planner.Plan) bool { return true },
		}))
	}
	return rep, *json, nil
}

func inspect(ctx context.Context, args []string, w Wiring) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	dir := fs.String("project-dir", ".", "")
	json := fs.Bool("json", false, "")
	cf := addComposeFlags(fs)
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) > 0:
		return nil, *json, usageError("inspect takes no arguments, got %q", positional)
	}
	p, err := load(*dir, w, cf.mode(SnapshotMode{}))
	if err != nil {
		return nil, *json, err
	}
	rep := application.Inspect(ctx, application.InspectInput{
		ProjectDir: p.dir, ProjectName: p.name, Adapters: p.adapters, Declared: p.declared, Platforms: p.platforms,
	})
	p.completeFragments(rep)
	if rep.Project == "" {
		rep.Project = p.name
	}
	if len(rep.Errors) == 0 && len(rep.Blockers) == 0 {
		rep.Next = "slopack snapshot"
		if *dir != "." {
			rep.Next += " --project-dir " + shellQuote(p.dir)
		}
		rep.Next += cf.args()
	}
	return rep, *json, nil
}

// composeFlags choose how a Compose project runs, over .slopack.yaml and
// the running stack.
type composeFlags struct{ files, profiles, envFiles list }

func addComposeFlags(fs *flag.FlagSet) *composeFlags {
	c := &composeFlags{}
	fs.Var(&c.files, "compose-file", "")
	fs.Var(&c.profiles, "profile", "")
	fs.Var(&c.envFiles, "env-file", "")
	return c
}

func (c *composeFlags) mode(m SnapshotMode) SnapshotMode {
	m.ComposeFiles, m.Profiles, m.EnvFiles = c.files, c.profiles, c.envFiles
	return m
}

// args are the flags again, for the next command.
func (c *composeFlags) args() string {
	var b strings.Builder
	for _, f := range []struct {
		name   string
		values list
	}{{"compose-file", c.files}, {"profile", c.profiles}, {"env-file", c.envFiles}} {
		for _, v := range f.values {
			b.WriteString(" --" + f.name + " " + shellQuote(v))
		}
	}
	return b.String()
}

// defaultOutput is the archive of a snapshot given no --output: beside the
// project, so the next snapshot does not capture it, named after the
// project and the time.
func defaultOutput(p project, now time.Time) string {
	name := strings.Map(func(r rune) rune {
		if plain(r) {
			return r
		}
		return '-'
	}, p.name)
	return filepath.Join(filepath.Dir(p.dir), name+"-"+now.Format("20060102-150405")+".slopack")
}

// archiveTime is the time defaultOutput adds to the name of an archive.
var archiveTime = regexp.MustCompile(`-\d{8}-\d{6}$`)

// defaultTarget is where restore writes an archive given no --target: a
// directory in the current one named after the archive, without the time
// defaultOutput adds, such as ./app for app-20261216-120000.slopack.
func defaultTarget(archive string) string {
	name := archiveTime.ReplaceAllString(strings.TrimSuffix(filepath.Base(archive), ".slopack"), "")
	if name == "" || name == "." || name == ".." {
		name = "restored"
	}
	return name
}

// short is path relative to the current directory, if that is shorter.
func short(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	if rel, err := filepath.Rel(wd, path); err == nil && len(rel) < len(path) {
		return rel
	}
	return path
}

// shellQuote quotes s for a shell if it needs it.
func shellQuote(s string) string {
	// A backslash separates a Windows path, and escapes in a POSIX shell.
	safe := func(r rune) bool {
		return plain(r) || r == '/' || r == '~' || r == ':' || r == '\\' && runtime.GOOS == "windows"
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safe(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// plain reports whether r needs no quoting in a shell or a file name.
func plain(r rune) bool {
	return r == '-' || r == '_' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// project is a project directory with its config applied.
type project struct {
	dir       string
	name      string
	adapters  *registry.Registry
	declared  []domain.Resource
	platforms []domain.PlatformLimit
	checks    []domain.Check
	// unconfigured is set when the project has no config file.
	unconfigured bool
}

// completeFragments turns the config fragments of rep into whole files when
// the project has no config file to add them to.
func (p project) completeFragments(rep *reporting.Report) {
	if !p.unconfigured {
		return
	}
	for _, list := range [][]reporting.Issue{rep.Errors, rep.Warnings, rep.Blockers} {
		for i := range list {
			list[i].ConfigFragment = p.complete(list[i].ConfigFragment)
		}
	}
	for i := range rep.ManualActions {
		rep.ManualActions[i].ConfigFragment = p.complete(rep.ManualActions[i].ConfigFragment)
	}
}

func (p project) complete(fragment string) string {
	if fragment == "" {
		return ""
	}
	// JSON strings are YAML strings.
	name, _ := stdjson.Marshal(p.name)
	return fmt.Sprintf("config_version: %d\nproject: %s\n%s", config.Version, name, fragment)
}

func load(dir string, w Wiring, mode SnapshotMode) (project, error) {
	abs, err := filepath.Abs(dir)
	if err == nil {
		// WalkDir does not descend into a symlink at the root. Preserve
		// conventional parent aliases such as /var for displayed paths.
		if info, e := os.Lstat(abs); e == nil && info.Mode()&os.ModeSymlink != 0 {
			abs, err = filepath.EvalSymlinks(abs)
		}
	}
	if err != nil {
		return project{}, usageError("%v", err)
	}
	cfg, err := config.Load(abs)
	if err != nil {
		return project{}, err
	}
	p := project{dir: abs, name: filepath.Base(abs), unconfigured: cfg == nil}
	reg, declared, err := w.Snapshot(abs, cfg, mode)
	var de *domain.Error
	if errors.As(err, &de) && p.unconfigured {
		de.ConfigFragment = p.complete(de.ConfigFragment)
	}
	if err != nil {
		return project{}, err
	}
	p.adapters, p.declared = reg, declared
	if cfg != nil {
		p.name, p.checks = cfg.Project, cfg.Checks
		if cfg.Platforms != nil {
			p.platforms = append(p.platforms, domain.PlatformLimit{OS: cfg.Platforms,
				Code: application.ReasonDeclared, Message: config.FileName + " lists platforms " + strings.Join(cfg.Platforms, ", ")})
		}
	}
	return p, nil
}

func restore(ctx context.Context, args []string, io IO, w Wiring) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	target := fs.String("target", "", "")
	to := fs.String("to", "", "")
	dir := fs.String("project-dir", ".", "")
	identity := fs.String("identity", "", "")
	passphrase := fs.Bool("passphrase", false, "")
	dryRun := fs.Bool("dry-run", false, "")
	start := fs.Bool("start", false, "")
	approve := fs.String("approve", "", "")
	signers := addTrustFlags(fs)
	json := fs.Bool("json", false, "")
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) != 1:
		return nil, *json, usageError("restore takes one archive or checkpoint ID")
	case *to != "" && *target != "":
		return nil, *json, usageError("pass either --to or --target")
	case *to != "":
		*target = *to
	}
	adapters := w.Restore
	var savedWarnings []reporting.Issue
	if checkpointID.MatchString(positional[0]) {
		if *target == "" {
			return nil, *json, usageError("restore a checkpoint with --to DIR")
		}
		store, err := checkpointDir(*dir)
		if err != nil {
			return nil, *json, err
		}
		saved, err := readCheckpoint(store, positional[0])
		if err != nil {
			return nil, *json, err
		}
		positional[0] = saved.Archive
		adapters = func(m *manifest.Manifest, target string) (*registry.Registry, error) {
			if m.SnapshotID != saved.SnapshotID {
				return nil, usageError("the archive does not match the selected checkpoint")
			}
			savedWarnings = saved.Warnings
			return w.Restore(m, target)
		}
	} else if *target == "" {
		*target = defaultTarget(positional[0])
	}
	ids, err := identities(io, *identity, *passphrase)
	if err != nil {
		return nil, *json, err
	}
	abs, err := filepath.Abs(*target)
	if err != nil {
		return nil, *json, usageError("%v", err)
	}
	trusted, err := signers.policy(ctx)
	if err != nil {
		return nil, *json, err
	}
	rep := application.Restore(ctx, application.RestoreInput{
		Archive: positional[0], Identities: ids, Target: abs, Adapters: adapters,
		DryRun: *dryRun, Start: *start, Approve: *approve, Interactive: io.Interactive,
		Confirm: func(p planner.Plan) bool { return confirm(io, p) },
		Limits:  archive.DefaultLimits(), Trust: trusted,
	})
	// Legacy checkpoints kept some omissions only in the saved report.
	for _, warning := range savedWarnings {
		if reporting.PartialWarning(warning) && !slices.ContainsFunc(rep.ManualActions, func(a reporting.ManualAction) bool {
			return a.Resource == warning.Resource && a.Code == warning.Code
		}) {
			rep.Warnings = append(rep.Warnings, warning)
		}
	}
	return rep, *json, nil
}

func extract(ctx context.Context, args []string, io IO, w Wiring) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("extract", flag.ContinueOnError)
	target := fs.String("target", "", "")
	identity := fs.String("identity", "", "")
	passphrase := fs.Bool("passphrase", false, "")
	var paths list
	fs.Var(&paths, "path", "")
	signers := addTrustFlags(fs)
	json := fs.Bool("json", false, "")
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) != 1:
		return nil, *json, usageError("extract takes one archive")
	case *target == "":
		return nil, *json, usageError("--target is required")
	}
	for _, p := range paths {
		if !platform.LocalPath(p) {
			return nil, *json, usageError("--path %q must be a path inside the project, with forward slashes", p)
		}
	}
	ids, err := identities(io, *identity, *passphrase)
	if err != nil {
		return nil, *json, err
	}
	abs, err := filepath.Abs(*target)
	if err != nil {
		return nil, *json, usageError("%v", err)
	}
	trusted, err := signers.policy(ctx)
	if err != nil {
		return nil, *json, err
	}
	rep := application.Extract(ctx, application.ExtractInput{
		Archive: positional[0], Identities: ids, Target: abs, Paths: paths, Adapters: w.Restore,
		Limits: archive.DefaultLimits(), Trust: trusted,
	})
	return rep, *json, nil
}

func verify(ctx context.Context, args []string, io IO, w Wiring, version string) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	identity := fs.String("identity", "", "")
	passphrase := fs.Bool("passphrase", false, "")
	level := fs.String("level", string(reporting.LevelIntegrity), "")
	allowNetwork := fs.Bool("allow-network", false, "")
	onHost := fs.Bool("on-host", false, "")
	dryRun := fs.Bool("dry-run", false, "")
	approve := fs.String("approve", "", "")
	attest := fs.Bool("attest", false, "")
	signKey := fs.String("sign-key", "", "")
	signers := addTrustFlags(fs)
	json := fs.Bool("json", false, "")
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) != 1:
		return nil, *json, usageError("verify takes one archive")
	case *signKey != "" && !*attest:
		return nil, *json, usageError("--sign-key signs an attestation; add --attest")
	case *attest && reporting.Level(*level) != reporting.LevelBoot && reporting.Level(*level) != reporting.LevelApplication:
		return nil, *json, usageError("--attest needs --level boot or application: an attestation says the archive ran")
	case *attest && *onHost:
		return nil, *json, usageError("--attest cannot be used with --on-host: an attestation says the archive ran in a sandbox")
	}
	attestFunc, cleanup, err := signer(ctx, platform.Exec{Redactor: io.Redactor}, ".", *attest && !*dryRun, *signKey)
	defer cleanup()
	if err != nil {
		return nil, *json, err
	}
	ids, err := identities(io, *identity, *passphrase)
	if err != nil {
		return nil, *json, err
	}
	trusted, err := signers.policy(ctx)
	if err != nil {
		return nil, *json, err
	}
	rep := application.Verify(ctx, application.VerifyInput{
		Archive: positional[0], Identities: ids, Level: reporting.Level(*level), Limits: archive.DefaultLimits(),
		Adapters: func(m *manifest.Manifest, target string) (*registry.Registry, error) {
			return w.Verify(m, target, *allowNetwork, *onHost)
		},
		AllowNetwork: *allowNetwork, DryRun: *dryRun, Approve: *approve, Interactive: io.Interactive,
		Confirm: func(p planner.Plan) bool { return confirm(io, p) }, Trust: trusted, Attest: attestFunc, Version: version,
	})
	return rep, *json, nil
}

func readRecipients(path string) ([]age.Recipient, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &domain.Error{Code: application.CodeUnreadable, Message: fmt.Sprintf("cannot read recipients file: %v", err)}
	}
	defer func() { _ = f.Close() }()
	return archive.ParseRecipients(f)
}

// identities are what decrypts the archive: the identity file, or the
// passphrase asked on the terminal.
func identities(io IO, path string, passphrase bool) ([]age.Identity, error) {
	switch {
	case passphrase && path != "":
		return nil, usageError("pass --identity or --passphrase, not both")
	case !passphrase && path == "":
		return userIdentities()
	case !passphrase:
		return readIdentities(path)
	}
	pass, err := readPassphrase(io, "Passphrase: ")
	if err != nil {
		return nil, err
	}
	id, err := archive.PassphraseIdentity(pass)
	if err != nil {
		return nil, err
	}
	return []age.Identity{id}, nil
}

// newPassphrase asks for the passphrase of a new archive twice, since an
// archive with a mistyped one cannot be opened.
func newPassphrase(io IO) (string, error) {
	pass, err := readPassphrase(io, "Passphrase for the archive: ")
	if err != nil {
		return "", err
	}
	again, err := readPassphrase(io, "Repeat the passphrase: ")
	if err != nil {
		return "", err
	}
	if pass != again {
		return "", usageError("the passphrases do not match")
	}
	return pass, nil
}

func readPassphrase(io IO, prompt string) (string, error) {
	if io.ReadPassword == nil {
		return "", usageError("--passphrase reads the passphrase from a terminal; " +
			"without one, use --recipient and --identity with age key files")
	}
	pass, err := io.ReadPassword(prompt)
	if err != nil {
		return "", usageError("cannot read the passphrase: %v", err)
	}
	if pass == "" {
		return "", usageError("the passphrase is empty")
	}
	if io.Redactor != nil {
		io.Redactor.Add(pass)
	}
	return pass, nil
}

func readIdentities(path string) ([]age.Identity, error) {
	if path == "" {
		return nil, usageError("pass --identity or --passphrase")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &domain.Error{Code: application.CodeUnreadable, Message: fmt.Sprintf("cannot read identity file: %v", err)}
	}
	defer func() { _ = f.Close() }()
	ids, err := age.ParseIdentities(f)
	if err != nil {
		// The parser's message may quote the file, which holds a private key.
		return nil, usageError("%s is not an age identity file", path)
	}
	return ids, nil
}

// confirm shows the plan on stderr and asks on stdin.
func confirm(io IO, p planner.Plan) bool {
	_, _ = fmt.Fprintf(io.Stderr, "Plan %s (%s):\n", p.ID(), p.Operation)
	for _, s := range p.Steps {
		if s.Resource == "" {
			continue
		}
		_, _ = fmt.Fprintf(io.Stderr, "  %s %s\n", s.Phase, s.Resource)
	}
	for _, c := range p.Checks {
		_, _ = fmt.Fprintf(io.Stderr, "  check: %s\n", c)
	}
	for _, c := range p.Commands {
		_, _ = fmt.Fprintf(io.Stderr, "  runs: %s\n", c)
	}
	_, _ = fmt.Fprint(io.Stderr, "Proceed? [y/N] ")
	line, _ := bufio.NewReader(io.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}
