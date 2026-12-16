package recipe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

// Process starts long-running commands: platform.Exec, or a fake in tests.
type Process interface {
	platform.Runner
	platform.Spawner
}

type RestoreOptions struct {
	// Dir is the restored project; State is slopack's directory in it,
	// for the dependencies, logs, and process IDs.
	Dir, State string
	Runner     Process
	// Metadata decodes the metadata of each runtime.
	Metadata map[domain.ResourceID]func(any) error
	// Verify runs each application for a check, and stops it: in Sandbox,
	// or, without one, on this machine on a free port.
	Verify  bool
	Sandbox *Sandbox
}

type restoreState struct {
	opt     RestoreOptions
	meta    map[domain.ResourceID]*metadata
	running map[domain.ResourceID]*app
	sandbox sandboxState
}

// app is an application a restore started.
type app struct {
	pid  int
	port int
	log  string
}

// HealthTimeout bounds how long an application has to answer its health
// check after it starts.
var HealthTimeout = 2 * time.Minute

// ForRestore returns the adapter that restores the runtimes into opt.Dir.
func ForRestore(opt RestoreOptions) (*Adapter, error) {
	rs := &restoreState{opt: opt, meta: map[domain.ResourceID]*metadata{}, running: map[domain.ResourceID]*app{}}
	for id, decode := range opt.Metadata {
		var m metadata
		if err := decode(&m); err != nil {
			return nil, invalidArg(id, "metadata: %v", err)
		}
		if err := m.validate(); err != nil {
			return nil, invalidArg(id, "metadata: %v", err)
		}
		rs.meta[id] = &m
	}
	return &Adapter{rs: rs}, nil
}

func (a *Adapter) restoring(id domain.ResourceID) (*metadata, error) {
	if a.rs == nil {
		return nil, invalidArg(id, "the adapter was not set up for a restore")
	}
	m, ok := a.rs.meta[id]
	if !ok {
		return nil, invalidArg(id, "no runtime %s in the archive", id)
	}
	return m, nil
}

func (a *Adapter) dir(m *metadata) string {
	return filepath.Join(a.rs.opt.Dir, filepath.FromSlash(m.Dir))
}

func cacheDir(state string, id domain.ResourceID) string {
	return filepath.Join(state, "dependencies", strings.ReplaceAll(string(id), ":", "-"))
}

// CheckRestore blocks a restore without mise when the runtime needs tools,
// and warns that a verify runs the application on this machine.
func (a *Adapter) CheckRestore(ctx context.Context, in contracts.RestoreInput) ([]error, error) {
	m, err := a.restoring(in.Resource.ID)
	if err != nil {
		return nil, err
	}
	if a.rs.opt.Sandbox != nil {
		return a.checkSandbox(ctx, in.Resource.ID, m), nil
	}
	var issues []error
	if len(m.Tools) > 0 && a.rs.opt.Runner.Run(ctx, platform.Command{Path: "mise", Args: []string{"--version"}}) != nil {
		issues = append(issues, &domain.Error{Code: CodeMiseMissing, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"the runtime needs %s, which slopack installs with mise, and mise is not installed; "+
				"install it from https://mise.jdx.dev, then restore again", strings.Join(m.Tools, ", "))})
	}
	if here := runtime.GOOS + "/" + runtime.GOARCH; m.Platform != "" && m.Platform != here {
		issues = append(issues, &domain.Error{Code: CodeOtherPlatform, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"the dependencies in the archive were fetched for %s and may hold native code that does not run on %s; "+
				"restore it on %s, or take a snapshot without --offline", m.Platform, here, m.Platform)})
	}
	if a.rs.opt.Verify {
		issues = append(issues, &domain.Error{Code: CodeNotIsolated, Resource: in.Resource.ID, Message: fmt.Sprintf(
			"verify runs the %s runtime on this machine, not in a sandbox: its install, build, and start commands "+
				"can reach the network and every file your user can", m.Recipe)})
	}
	return issues, nil
}

// PlanCommands lists what the restore runs. ${port} and ${cache} stay as
// they are: they depend on where and how the archive is restored.
func (a *Adapter) PlanCommands(_ context.Context, in contracts.RestoreInput, start bool) ([]string, error) {
	m, err := a.restoring(in.Resource.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	if sb := a.rs.opt.Sandbox; sb != nil {
		network := "the network only for mise install and install"
		switch {
		case sb.AllowNetwork:
			network = "the network"
		case m.Offline:
			network = "the network only for mise install"
		}
		out = append(out, fmt.Sprintf("sandbox: a Docker container of %s, with %s", sb.Image, network))
	}
	if len(m.Tools) > 0 {
		out = append(out, "mise install "+strings.Join(m.Tools, " "))
	}
	line := func(c command) string {
		var b strings.Builder
		if m.Dir != "" {
			fmt.Fprintf(&b, "(in %s) ", m.Dir)
		}
		for _, k := range sortedKeys(c.Env) {
			fmt.Fprintf(&b, "%s=%s ", k, shellWords([]string{c.Env[k]}))
		}
		b.WriteString(shellWords(c.Run))
		return b.String()
	}
	for _, c := range slices.Concat(m.Install, m.Build) {
		out = append(out, line(c))
	}
	if start && m.Start != nil {
		c := *m.Start
		if m.Health.PortEnv != "" {
			c.Env = map[string]string{m.Health.PortEnv: "${port}"}
			for k, v := range m.Start.Env {
				c.Env[k] = v
			}
		}
		out = append(out, "start: "+line(c))
	}
	return out, nil
}

func (a *Adapter) PrepareRuntime(ctx context.Context) error { return ctx.Err() }

// Restore installs the tools and the dependencies, from the archive in
// offline mode, then builds.
func (a *Adapter) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	m, err := a.restoring(in.Resource.ID)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	vars := map[string]string{"port": strconv.Itoa(a.defaultPort(m))}
	sandboxed := a.rs.opt.Sandbox != nil
	if sandboxed {
		if err := a.startSandbox(ctx); err != nil {
			return contracts.RestoreResult{}, err
		}
		if err := a.setOnline(ctx, true); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	if m.Offline {
		cache := cacheDir(a.rs.opt.State, in.Resource.ID)
		if m.Cache != "" {
			root, err := os.OpenRoot(a.dir(m))
			if err != nil {
				return contracts.RestoreResult{}, err
			}
			err = root.MkdirAll(filepath.FromSlash(m.Cache), 0o700)
			_ = root.Close()
			if err != nil {
				return contracts.RestoreResult{}, err
			}
			cache = filepath.Join(a.dir(m), filepath.FromSlash(m.Cache))
		} else if err := os.MkdirAll(cache, 0o700); err != nil {
			return contracts.RestoreResult{}, err
		}
		r, err := artifacts.Open(dependenciesArtifact)
		if err != nil {
			return contracts.RestoreResult{}, invalidArg(in.Resource.ID, "the dependencies are missing from the archive: %v", err)
		}
		err = extractCache(ctx, cache, r)
		_ = r.Close()
		if err != nil {
			return contracts.RestoreResult{}, err
		}
		// Package managers that record where the cache is, as Plug'n'Play
		// does, get lost between two names of one directory, such as /tmp
		// and /private/tmp on macOS.
		if sandboxed {
			cache, err = a.sandboxPath(cache)
		} else {
			cache, err = filepath.EvalSymlinks(cache)
		}
		if err != nil {
			return contracts.RestoreResult{}, err
		}
		vars["cache"] = cache
	}
	if len(m.Tools) > 0 {
		if err := a.run(ctx, platform.Command{Path: "mise", Args: append([]string{"install"}, m.Tools...),
			Settings: miseSettings(), Dir: a.dir(m)}); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	// An archive with its dependencies installs without the network.
	if sandboxed && m.Offline {
		if err := a.setOnline(ctx, false); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	for _, c := range m.Install {
		if err := a.run(ctx, a.command(m, c, vars, nil)); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	if sandboxed {
		if err := a.setOnline(ctx, false); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	for _, c := range m.Build {
		if err := a.run(ctx, a.command(m, c, vars, nil)); err != nil {
			return contracts.RestoreResult{}, err
		}
	}
	return contracts.RestoreResult{}, nil
}

func miseSettings() map[string]string { return map[string]string{"MISE_YES": "1"} }

// command runs c through mise with the recorded tools, in the runtime's
// directory. extra adds variables, such as the port.
func (a *Adapter) command(m *metadata, c command, vars, extra map[string]string) platform.Command {
	args := expandAll(c.Run, vars)
	settings := miseSettings()
	for k, v := range c.Env {
		settings[k] = expand(v, vars)
	}
	for k, v := range extra {
		settings[k] = v
	}
	cmd := platform.Command{Path: args[0], Args: args[1:], Settings: settings, Dir: a.dir(m)}
	if len(m.Tools) > 0 {
		cmd.Path = "mise"
		cmd.Args = slices.Concat([]string{"exec"}, m.Tools, []string{"--"}, args)
	}
	return cmd
}

func (a *Adapter) defaultPort(m *metadata) int {
	if m.Health == nil {
		return 0
	}
	return m.Health.Port
}

// StartServices starts every runtime of the archive that is not running
// yet, and waits until each answers its health check. A static site has
// nothing to start: its files must be there.
func (a *Adapter) StartServices(ctx context.Context, _ ...string) error {
	if a.rs == nil {
		return errors.New("the adapter was not set up for a restore")
	}
	for _, id := range slices.Sorted(maps.Keys(a.rs.meta)) {
		if _, ok := a.rs.running[id]; ok {
			continue
		}
		m := a.rs.meta[id]
		if m.Start == nil {
			if m.Static != "" {
				if _, err := os.Stat(filepath.Join(a.dir(m), filepath.FromSlash(m.Static), "index.html")); err != nil {
					return &domain.Error{Code: CodeNotHealthy, Resource: id, Message: fmt.Sprintf(
						"the static site has no index.html in %s", m.Static)}
				}
			}
			a.rs.running[id] = &app{}
			continue
		}
		p, err := a.start(ctx, id, m)
		if err != nil {
			return err
		}
		a.rs.running[id] = p
	}
	return nil
}

func (a *Adapter) start(ctx context.Context, id domain.ResourceID, m *metadata) (*app, error) {
	port := m.Health.Port
	switch {
	case a.rs.opt.Sandbox != nil:
		// The port of the sandbox is its own.
	case a.rs.opt.Verify:
		var err error
		if port, err = freePort(); err != nil {
			return nil, err
		}
	case !portFree(port):
		return nil, &domain.Error{Code: CodePortInUse, Resource: id, Message: fmt.Sprintf(
			"port %d is in use, and the application listens on it; stop what uses it, then start the restored project", port)}
	}
	ns := strings.ReplaceAll(string(id), ":", "-")
	for _, d := range []string{"logs", "run"} {
		if err := os.MkdirAll(filepath.Join(a.rs.opt.State, d), 0o700); err != nil {
			return nil, err
		}
	}
	p := &app{port: port, log: filepath.Join(a.rs.opt.State, "logs", ns+".log")}
	extra := map[string]string{}
	if m.Health.PortEnv != "" {
		extra[m.Health.PortEnv] = strconv.Itoa(port)
	}
	vars := map[string]string{"port": strconv.Itoa(port), "cache": cacheDir(a.rs.opt.State, id)}
	var err error
	if a.rs.opt.Sandbox != nil {
		if vars["cache"], err = a.sandboxPath(vars["cache"]); err != nil {
			return nil, err
		}
	}
	cmd := a.command(m, *m.Start, vars, extra)
	if a.rs.opt.Sandbox != nil {
		if cmd, err = a.inSandbox(cmd); err != nil {
			return nil, err
		}
	}
	if p.pid, err = a.rs.opt.Runner.Spawn(cmd, p.log); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(a.rs.opt.State, "run", ns+".pid"), []byte(strconv.Itoa(p.pid)+"\n"), 0o600); err != nil {
		_ = platform.Terminate(p.pid, true)
		return nil, err
	}
	if err := a.waitHealthy(ctx, id, m, p, vars); err != nil {
		a.stop(p)
		return nil, err
	}
	return p, nil
}

func (a *Adapter) waitHealthy(ctx context.Context, id domain.ResourceID, m *metadata, p *app, vars map[string]string) error {
	deadline := time.Now().Add(HealthTimeout)
	for {
		if !platform.Alive(p.pid) {
			return &domain.Error{Code: CodeNotHealthy, Resource: id, Message: fmt.Sprintf(
				"the application exited after it started; its output is in %s", p.log)}
		}
		var err error
		if m.Health.HTTP != "" {
			err = a.httpCheck(ctx, p.port, m.Health.HTTP, 0)
		} else {
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = a.run(cctx, a.command(m, *m.Health.Command, vars, nil))
			cancel()
		}
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return &domain.Error{Code: CodeNotHealthy, Resource: id, Message: fmt.Sprintf(
				"the application did not answer its health check within %s: %v; its output is in %s", HealthTimeout, err, p.log)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// httpCheck sends GET to the application, in the sandbox if there is one.
// With want 0, any answer below 500 passes: the application is up even if
// / is not found.
func (a *Adapter) httpCheck(ctx context.Context, port int, path string, want int) error {
	if a.rs.opt.Sandbox != nil {
		return a.sandboxHTTP(ctx, port, path, want)
	}
	return httpCheck(ctx, port, path, want)
}

// httpCheck sends GET to the application on this machine.
func httpCheck(ctx context.Context, port int, path string, want int) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	switch {
	case want == 0 && resp.StatusCode >= 500, want != 0 && resp.StatusCode != want:
		return fmt.Errorf("GET %s answered %d", path, resp.StatusCode)
	}
	return nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// stop ends an application: SIGTERM, then SIGKILL if it is still there
// after ten seconds.
func (a *Adapter) stop(p *app) {
	if p.pid == 0 {
		return
	}
	_ = platform.Terminate(p.pid, false)
	for range 20 {
		if !platform.Alive(p.pid) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	_ = platform.Terminate(p.pid, true)
}

func (a *Adapter) StopServices(_ context.Context, _ ...string) error {
	if a.rs == nil {
		return nil
	}
	for id, p := range a.rs.running {
		a.stop(p)
		delete(a.rs.running, id)
	}
	return nil
}

// Exec runs a command in the first runtime's directory, with its tools.
func (a *Adapter) Exec(ctx context.Context, cmd contracts.ServiceCommand) error {
	if a.rs == nil || len(a.rs.meta) == 0 {
		return errors.New("the adapter was not set up for a restore")
	}
	if len(cmd.Args) == 0 {
		return errors.New("no command")
	}
	m := a.rs.meta[slices.Sorted(maps.Keys(a.rs.meta))[0]]
	c := a.command(m, command{Run: cmd.Args}, nil, nil)
	c.Env, c.Stdin, c.Stdout = cmd.Env, cmd.Stdin, cmd.Stdout
	return a.run(ctx, c)
}

// Verify runs the application checks against the running application: an
// http check on this machine, an exec check in the runtime's directory.
func (a *Adapter) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	m, err := a.restoring(in.Resource.ID)
	if err != nil {
		return contracts.CheckResult{}, err
	}
	p := a.rs.running[in.Resource.ID]
	var res contracts.CheckResult
	for _, ch := range in.Checks {
		var err error
		switch {
		case ch.Service != "":
			err = fmt.Errorf("the %s runtime has no services; leave service out of the check", m.Recipe)
		case ch.Type == domain.CheckHTTP && (p == nil || p.pid == 0):
			err = fmt.Errorf("the %s runtime runs no server to check", m.Recipe)
		case ch.Type == domain.CheckHTTP:
			port := ch.Port
			if m.Health != nil && ch.Port == m.Health.Port {
				port = p.port
			}
			err = a.httpCheck(ctx, port, ch.Path, ch.ExpectedStatus)
		case ch.Type == domain.CheckExec:
			cctx, cancel := context.WithTimeout(ctx, time.Minute)
			err = a.run(cctx, a.command(m, command{Run: ch.Command}, nil, nil))
			cancel()
		default:
			err = fmt.Errorf("the %s runtime does not run %s checks", m.Recipe, ch.Type)
		}
		res.Checks = append(res.Checks, err)
	}
	return res, nil
}

// Cleanup stops the application, unless the restore leaves it running, and
// removes the sandbox.
func (a *Adapter) Cleanup(ctx context.Context, in contracts.CleanupInput) error {
	if a.rs == nil {
		return nil
	}
	if a.rs.opt.Sandbox != nil {
		if p, ok := a.rs.running[in.Resource.ID]; ok {
			a.stop(p)
			delete(a.rs.running, in.Resource.ID)
		}
		return a.removeSandbox(ctx)
	}
	p, ok := a.rs.running[in.Resource.ID]
	if !ok || in.KeepRunning {
		return nil
	}
	a.stop(p)
	delete(a.rs.running, in.Resource.ID)
	ns := strings.ReplaceAll(string(in.Resource.ID), ":", "-")
	err := os.Remove(filepath.Join(a.rs.opt.State, "run", ns+".pid"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
