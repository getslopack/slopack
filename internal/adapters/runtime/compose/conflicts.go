package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const CodeResourceConflict domain.Code = "compose.resource_conflict"

type restoreConfig struct {
	Name     string
	Networks map[string]external
	Volumes  map[string]external
	Services map[string]struct {
		ContainerName string `json:"container_name"`
		Volumes       []mount
		Ports         []struct {
			HostIP              string `json:"host_ip"`
			Published, Protocol string
		}
	}
}

func conflict(format string, args ...any) error {
	return &domain.Error{Code: CodeResourceConflict, Resource: resourceID, Message: fmt.Sprintf(format, args...)}
}

// Explicit names can refer to another project even when no label matches.
// Check the resolved config before any service (including PostgreSQL) starts.
func (c *Compose) checkConflicts(ctx context.Context, cfg restoreConfig) error {
	containers := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		svc := cfg.Services[name]
		if svc.ContainerName != "" {
			containers[svc.ContainerName] = name
		}
		for _, m := range svc.Volumes {
			if m.Type == "bind" && !localBind(c.opt.ProjectDir, m.Source) {
				return conflict("service %q needs a bind mount outside the restored project; use a project-relative source", name)
			}
		}
		for _, port := range svc.Ports {
			p := port.Published
			if p == "" || p == "0" || strings.Contains(p, "-") {
				continue // Docker chooses a port.
			}
			if !canPublish(port.Protocol, port.HostIP, p) {
				return conflict("service %q cannot publish local port %s/%s; free it or change the mapping", name, p, port.Protocol)
			}
		}
	}
	if err := c.freeNames(ctx, "container", containers, "ps", "--all", "--format", "{{.Names}}"); err != nil {
		return err
	}
	for _, group := range []struct {
		kind  string
		items map[string]external
	}{{"volume", cfg.Volumes}, {"network", cfg.Networks}} {
		names := map[string]string{}
		for _, key := range slices.Sorted(maps.Keys(group.items)) {
			obj := group.items[key]
			if obj.External || group.kind == "volume" && (len(obj.DriverOpts) != 0 || obj.Driver != "" && obj.Driver != "local") {
				return conflict("%s %q may share external state; use a project-local %s", group.kind, key, group.kind)
			}
			names[obj.Name] = key
		}
		if err := c.freeNames(ctx, group.kind, names, group.kind, "ls", "--format", "{{.Name}}"); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compose) freeNames(ctx context.Context, kind string, names map[string]string, args ...string) error {
	if len(names) == 0 {
		return nil
	}
	var out bytes.Buffer
	if err := c.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: args, Stdout: &out}); err != nil {
		return err
	}
	for line := range strings.Lines(out.String()) {
		if key, ok := names[strings.TrimSpace(line)]; ok {
			return conflict("the Docker %s name for %q is already in use; choose a distinct name", kind, key)
		}
	}
	return nil
}

func localBind(dir, source string) bool {
	root, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, source)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	// A missing local directory can be created by Compose. A symlink
	// escaping the project must not redirect writes to the original.
	r, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	_, err = r.Stat(rel)
	return err == nil || errors.Is(err, os.ErrNotExist)
}

func canPublish(proto, host, port string) bool {
	addr := net.JoinHostPort(host, port)
	switch proto {
	case "tcp", "":
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		return l.Close() == nil
	case "udp":
		l, err := net.ListenPacket("udp", addr)
		if err != nil {
			return false
		}
		return l.Close() == nil
	default:
		return false
	}
}
