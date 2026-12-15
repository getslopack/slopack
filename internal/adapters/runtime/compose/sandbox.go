package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeSandboxRefused domain.Code = "compose.sandbox_refused"
	CodeNotIsolated    domain.Code = "compose.not_isolated"
)

const (
	// sandboxFile is the compose file of a sandbox, relative to the project.
	// It is in the state directory, which a restore creates and never fills
	// from the archive.
	sandboxFile = ".slopack/compose.sandbox.json"
	// sandboxPids bounds the processes of each service.
	sandboxPids = 1024
	// sandboxWait bounds, in seconds, how long a sandbox may take to become healthy.
	sandboxWait = 300
)

// Sandbox runs a restored project apart from the host: under its own
// project name, without published ports or fixed container names, and,
// unless AllowNetwork is set, on internal networks only.
type Sandbox struct {
	ProjectName  string
	AllowNetwork bool
}

// ForVerify returns the adapter for a project restored into dir to be run
// in a sandbox and removed.
func ForVerify(dir string, runner platform.Runner, decodeMetadata func(v any) error, sb Sandbox) (*Compose, error) {
	if !projectName.MatchString(sb.ProjectName) {
		return nil, invalid("sandbox project name %q must be lowercase letters, digits, - and _", sb.ProjectName)
	}
	c, err := ForRestore(dir, runner, decodeMetadata)
	if err != nil {
		return nil, err
	}
	c.opt.ProjectName = sb.ProjectName
	c.sandbox = &sb
	return c, nil
}

// isolate refuses a project that could reach the host from a sandbox, and
// writes the sandbox's compose file, which later commands use.
func (c *Compose) isolate(ctx context.Context) error {
	root, err := filepath.Abs(c.opt.ProjectDir)
	if err != nil {
		return err
	}
	var cfg bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--no-env-resolution", "--format", "json"); err != nil {
		return err
	}
	f, err := classify(cfg.Bytes(), root)
	if err != nil {
		return err
	}
	if refused := slices.Concat(f.unsafe, f.notCaptured, f.unsupported); len(refused) > 0 {
		n := min(len(refused), maxUnsupported)
		return &domain.Error{Code: CodeSandboxRefused, Resource: resourceID, Message: fmt.Sprintf(
			"the project cannot run in a sandbox: %s", strings.Join(refused[:n], "; "))}
	}
	out, err := sandboxConfig(cfg.Bytes(), c.sandbox.AllowNetwork)
	if err != nil {
		return err
	}
	// The configuration holds interpolated values, so the file is private.
	dir := filepath.Join(root, filepath.Dir(sandboxFile))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := platform.MakePrivate(dir); err != nil {
		return err
	}
	w, err := os.OpenFile(filepath.Join(root, sandboxFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := w.Write(out); err != nil {
		_ = w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	c.opt.Files = []string{sandboxFile}
	return nil
}

// sandboxConfig rewrites a compose configuration for a sandbox: no
// published ports or container names, a bound number of processes, and
// internal networks unless the network is allowed.
func sandboxConfig(cfg []byte, allowNetwork bool) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cfg))
	dec.UseNumber()
	var top map[string]any
	if err := dec.Decode(&top); err != nil {
		return nil, invalid("cannot read the compose configuration: %v", err)
	}
	services, _ := top["services"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(services)) {
		svc, ok := services[name].(map[string]any)
		if !ok {
			return nil, invalid("service %q is not an object in the compose configuration", name)
		}
		delete(svc, "ports")
		delete(svc, "container_name")
		if n, err := strconv.Atoi(fmt.Sprint(svc["pids_limit"])); err != nil || n <= 0 || n > sandboxPids {
			svc["pids_limit"] = sandboxPids
		}
	}
	if !allowNetwork {
		networks, _ := top["networks"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(networks)) {
			n, ok := networks[name].(map[string]any)
			if !ok {
				n = map[string]any{}
				networks[name] = n
			}
			n["internal"] = true
		}
	}
	return json.Marshal(top)
}

// checkIsolation reports a container of the sandbox that publishes a port,
// runs privileged or in another network namespace, or, unless the network
// is allowed, is on a network that is not internal.
func (c *Compose) checkIsolation(ctx context.Context) error {
	var ids bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &ids}, "ps", "--all", "--quiet"); err != nil {
		return err
	}
	containers := strings.Fields(ids.String())
	if len(containers) == 0 {
		return &domain.Error{Code: CodeNotIsolated, Resource: resourceID, Message: "the sandbox has no containers to check"}
	}
	var out bytes.Buffer
	if err := c.docker(ctx, nil, &out, append([]string{"container", "inspect"}, containers...)...); err != nil {
		return err
	}
	var inspected []struct {
		Name       string
		HostConfig struct {
			NetworkMode string
			Privileged  bool
		}
		NetworkSettings struct {
			Ports    map[string][]struct{ HostPort string }
			Networks map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal(out.Bytes(), &inspected); err != nil {
		return invalid("cannot read docker container inspect: %v", err)
	}
	var problems []string
	networks := map[string]bool{}
	for _, ct := range inspected {
		name := strings.TrimPrefix(ct.Name, "/")
		if ct.HostConfig.Privileged {
			problems = append(problems, name+" is privileged")
		}
		if m := ct.HostConfig.NetworkMode; m == "host" || strings.HasPrefix(m, "container:") {
			problems = append(problems, fmt.Sprintf("%s uses network mode %s", name, m))
		}
		for port, bindings := range ct.NetworkSettings.Ports {
			if len(bindings) > 0 {
				problems = append(problems, fmt.Sprintf("%s publishes %s", name, port))
			}
		}
		for n := range ct.NetworkSettings.Networks {
			networks[n] = true
		}
	}
	if !c.sandbox.AllowNetwork {
		for _, n := range slices.Sorted(maps.Keys(networks)) {
			if n == "none" {
				continue
			}
			var internal bytes.Buffer
			if err := c.docker(ctx, nil, &internal, "network", "inspect", "--format", "{{.Internal}}", n); err != nil {
				return err
			}
			if strings.TrimSpace(internal.String()) != "true" {
				problems = append(problems, fmt.Sprintf("network %s can reach outside", n))
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return &domain.Error{Code: CodeNotIsolated, Resource: resourceID, Message: "the sandbox is not isolated: " + strings.Join(problems, "; ")}
	}
	return nil
}
