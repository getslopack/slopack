package recipe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeSandboxUnavailable domain.Code = "recipe.sandbox_unavailable"
	CodeSandboxNotIsolated domain.Code = "recipe.sandbox_not_isolated"
)

// SandboxImage is the image verify runs recipe runtimes in, built from
// tools/recipesandbox and published by recipe-sandbox.yml.
const SandboxImage = "ghcr.io/getslopack/recipe-sandbox@sha256:7ac1db3a10e57819fa530321b99897f456a2efdbb08de1766e12bd742eebee65"

const (
	// sandboxRoot is where the restored project is in the container.
	sandboxRoot = "/project"
	// sandboxHome is the home of the container, in slopack's state
	// directory, so the toolchains and caches go with the sandbox.
	sandboxHome = "sandbox-home"
	// sandboxPids bounds the processes of the container.
	sandboxPids = 1024
)

// proxies are passed to the container while it may reach the network.
var proxies = []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "all_proxy", "no_proxy"}

// Sandbox runs the runtimes of a verify in one Docker container, which
// reaches the network only to install, unless AllowNetwork is set.
type Sandbox struct {
	// Name names the container and its networks.
	Name string
	// Image has mise and the tools that build native packages.
	Image        string
	AllowNetwork bool
}

// sandboxState is a running sandbox.
type sandboxState struct {
	started bool
	online  bool
}

// out is the network of the sandbox with a way out.
func (s *Sandbox) out() string { return s.Name + "-out" }

// sandboxPlatform returns the system Docker runs containers for, such as
// linux/arm64.
func (a *Adapter) sandboxPlatform(ctx context.Context) (string, error) {
	var out bytes.Buffer
	if err := a.rs.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: []string{"version", "--format", "{{.Server.Os}}/{{.Server.Arch}}"},
		Stdout: &out}); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// checkSandbox returns the issues that keep the runtime from running in
// the sandbox.
func (a *Adapter) checkSandbox(ctx context.Context, id domain.ResourceID, m *metadata) []error {
	unavailable := func(why string) error {
		return &domain.Error{Code: CodeSandboxUnavailable, Resource: id, Message: fmt.Sprintf(
			"verify runs the %s runtime in a Docker container, and %s; fix that, or verify with --on-host, "+
				"which runs it on this machine, where it can reach the network and every file your user can", m.Recipe, why)}
	}
	sb := a.rs.opt.Sandbox
	if sb.Image == "" {
		return []error{unavailable("this slopack pins no image for it")}
	}
	here, err := a.sandboxPlatform(ctx)
	if err != nil {
		return []error{unavailable(fmt.Sprintf("Docker is not available: %v", err))}
	}
	if m.Platform != "" && m.Platform != here {
		return []error{&domain.Error{Code: CodeOtherPlatform, Resource: id, Message: fmt.Sprintf(
			"the dependencies in the archive were fetched for %s and may hold native code that does not run in the sandbox, which is %s; "+
				"verify it on %s with --on-host, or take a snapshot without --offline", m.Platform, here, m.Platform)}}
	}
	return nil
}

// sandboxPath is where path p of the restored project is in the container.
func (a *Adapter) sandboxPath(p string) (string, error) {
	rel, err := filepath.Rel(a.rs.opt.Dir, p)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return "", fmt.Errorf("%s is not in the restored project", p)
	}
	return path.Join(sandboxRoot, filepath.ToSlash(rel)), nil
}

func (a *Adapter) docker(ctx context.Context, args ...string) error {
	return a.rs.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: args})
}

// startSandbox starts the container, on the network with a way out.
func (a *Adapter) startSandbox(ctx context.Context) error {
	if a.rs.sandbox.started {
		return nil
	}
	sb := a.rs.opt.Sandbox
	home := filepath.Join(a.rs.opt.State, sandboxHome)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	containerHome, err := a.sandboxPath(home)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(a.rs.opt.Dir)
	if err != nil {
		return err
	}
	a.rs.sandbox.started = true
	if err := a.docker(ctx, "network", "create", sb.out()); err != nil {
		return err
	}
	if err := a.docker(ctx, "network", "create", "--internal", sb.Name); err != nil {
		return err
	}
	args := []string{"run", "--detach", "--pull", "missing", "--name", sb.Name, "--network", sb.out(),
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", strconv.Itoa(sandboxPids),
		"--env", "HOME=" + containerHome, "--volume", dir + ":" + sandboxRoot}
	if uid, gid := os.Getuid(), os.Getgid(); uid >= 0 {
		args = append(args, "--user", fmt.Sprintf("%d:%d", uid, gid))
	}
	if err := a.docker(ctx, append(args, sb.Image, "sleep", "infinity")...); err != nil {
		return err
	}
	a.rs.sandbox.online = true
	return nil
}

// setOnline moves the container to the network with a way out, or to the
// internal one, which it then checks it is the only one on.
func (a *Adapter) setOnline(ctx context.Context, online bool) error {
	sb := a.rs.opt.Sandbox
	if sb.AllowNetwork || a.rs.sandbox.online == online {
		return nil
	}
	from, to := sb.out(), sb.Name
	if online {
		from, to = to, from
	}
	if err := a.docker(ctx, "network", "connect", to, sb.Name); err != nil {
		return err
	}
	if err := a.docker(ctx, "network", "disconnect", from, sb.Name); err != nil {
		return err
	}
	a.rs.sandbox.online = online
	if online {
		return nil
	}
	return a.checkOffline(ctx)
}

// checkOffline reports a container that is on a network with a way out.
func (a *Adapter) checkOffline(ctx context.Context) error {
	name := a.rs.opt.Sandbox.Name
	var out bytes.Buffer
	if err := a.rs.opt.Runner.Run(ctx, platform.Command{Path: "docker",
		Args: []string{"container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", name}, Stdout: &out}); err != nil {
		return err
	}
	var networks map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &networks); err != nil {
		return &domain.Error{Code: CodeSandboxNotIsolated, Message: fmt.Sprintf("cannot read the networks of the sandbox: %v", err)}
	}
	var open []string
	for _, n := range slices.Sorted(maps.Keys(networks)) {
		var internal bytes.Buffer
		if err := a.rs.opt.Runner.Run(ctx, platform.Command{Path: "docker",
			Args: []string{"network", "inspect", "--format", "{{.Internal}}", n}, Stdout: &internal}); err != nil {
			return err
		}
		if strings.TrimSpace(internal.String()) != "true" {
			open = append(open, n)
		}
	}
	if len(open) > 0 || len(networks) == 0 {
		return &domain.Error{Code: CodeSandboxNotIsolated, Message: fmt.Sprintf(
			"the sandbox should reach no network outside, and is on %q", open)}
	}
	return nil
}

// inSandbox runs c in the container instead of on the host.
func (a *Adapter) inSandbox(c platform.Command) (platform.Command, error) {
	dir := sandboxRoot
	if c.Dir != "" {
		var err error
		if dir, err = a.sandboxPath(c.Dir); err != nil {
			return platform.Command{}, err
		}
	}
	args := []string{"exec", "--workdir", dir}
	if c.Stdin != nil {
		args = append(args, "--interactive")
	}
	for _, k := range sortedKeys(c.Settings) {
		args = append(args, "--env", k+"="+c.Settings[k])
	}
	// Values that may be secrets reach docker through its environment.
	for _, k := range sortedKeys(c.Env) {
		args = append(args, "--env", k)
	}
	if a.rs.sandbox.online {
		for _, k := range proxies {
			args = append(args, "--env", k)
		}
	}
	args = append(append(args, a.rs.opt.Sandbox.Name, c.Path), c.Args...)
	return platform.Command{Path: "docker", Args: args, Env: c.Env, Stdin: c.Stdin, Stdout: c.Stdout}, nil
}

// run runs c on the host, or in the sandbox if there is one.
func (a *Adapter) run(ctx context.Context, c platform.Command) error {
	if a.rs.opt.Sandbox == nil {
		return a.rs.opt.Runner.Run(ctx, c)
	}
	c, err := a.inSandbox(c)
	if err != nil {
		return err
	}
	return a.rs.opt.Runner.Run(ctx, c)
}

// sandboxHTTP sends GET to the application from inside the sandbox, as
// httpCheck does on the host.
func (a *Adapter) sandboxHTTP(ctx context.Context, port int, p string, want int) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	c, err := a.inSandbox(platform.Command{Path: "curl", Args: []string{"--silent", "--output", "/dev/null", "--max-time", "5",
		"--write-out", "%{http_code}", fmt.Sprintf("http://127.0.0.1:%d%s", port, p)}, Stdout: &out})
	if err != nil {
		return err
	}
	if err := a.rs.opt.Runner.Run(cctx, c); err != nil {
		return fmt.Errorf("GET %s: %w", p, err)
	}
	status, err := strconv.Atoi(strings.TrimSpace(out.String()))
	switch {
	case err != nil:
		return fmt.Errorf("GET %s: curl wrote %q", p, out.String())
	case want == 0 && status >= 500, want != 0 && status != want:
		return fmt.Errorf("GET %s answered %d", p, status)
	}
	return nil
}

// removeSandbox removes the container and its networks.
func (a *Adapter) removeSandbox(ctx context.Context) error {
	if a.rs.opt.Sandbox == nil || !a.rs.sandbox.started {
		return nil
	}
	sb := a.rs.opt.Sandbox
	// Cleanup runs even after the operation was cancelled.
	ctx = context.WithoutCancel(ctx)
	var errs []error
	if err := a.docker(ctx, "rm", "--force", "--volumes", sb.Name); err != nil {
		errs = append(errs, err)
	}
	for _, n := range []string{sb.Name, sb.out()} {
		if err := a.docker(ctx, "network", "rm", n); err != nil {
			errs = append(errs, err)
		}
	}
	// Tools leave directories that cannot be written in the home, such as
	// virtualenv in its cache, which would keep the restore from being removed.
	_ = filepath.WalkDir(filepath.Join(a.rs.opt.State, sandboxHome), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	a.rs.sandbox = sandboxState{}
	if len(errs) > 0 {
		return fmt.Errorf("remove the sandbox %s: %v", sb.Name, errs)
	}
	return nil
}
