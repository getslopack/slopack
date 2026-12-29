package compose

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

func TestSandboxConfig(t *testing.T) {
	cfg := []byte(`{"name":"app","services":{
		"web":{"image":"web","ports":[{"target":80,"published":"8080"}],"container_name":"web","networks":{"default":null}},
		"db":{"image":"postgres:17","pids_limit":100},
		"big":{"image":"big","pids_limit":-1}},
		"networks":{"default":{"name":"app_default"},"back":{"name":"app_back","internal":false}}}`)
	var got struct {
		Services map[string]map[string]any
		Networks map[string]map[string]any
	}
	out, err := sandboxConfig(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	web := got.Services["web"]
	if _, ok := web["ports"]; ok {
		t.Error("ports kept")
	}
	if _, ok := web["container_name"]; ok {
		t.Error("container_name kept")
	}
	for svc, want := range map[string]float64{"web": sandboxPids, "db": 100, "big": sandboxPids} {
		if got.Services[svc]["pids_limit"] != want {
			t.Errorf("%s pids_limit = %v, want %v", svc, got.Services[svc]["pids_limit"], want)
		}
	}
	for n, net := range got.Networks {
		if net["internal"] != true {
			t.Errorf("network %s is not internal: %v", n, net)
		}
	}

	out, err = sandboxConfig(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Networks["default"]["internal"] != nil || got.Networks["back"]["internal"] != false {
		t.Errorf("networks changed with the network allowed: %v", got.Networks)
	}
}

// sandboxEngine answers the docker commands of a sandbox.
type sandboxEngine struct {
	config   string
	inspect  string
	internal string
	// status is what the helper answers to an http check.
	status string
	cmds   []string
}

func (e *sandboxEngine) Run(_ context.Context, c platform.Command) error {
	cmd := strings.Join(c.Args, " ")
	e.cmds = append(e.cmds, cmd)
	out := func(s string) {
		if c.Stdout != nil {
			_, _ = io.WriteString(c.Stdout, s)
		}
	}
	switch {
	case strings.Contains(cmd, " config ") && strings.Contains(cmd, sandboxFile):
		b, err := os.ReadFile(c.Args[slices.Index(c.Args, "-f")+1])
		if err != nil {
			return err
		}
		out(string(b))
	case cmd == "network ls --format {{.Name}}":
	case strings.Contains(cmd, " config "):
		out(e.config)
	case strings.HasSuffix(cmd, " ps --all --quiet"):
		out("c1\n")
	case strings.HasPrefix(cmd, "container inspect --format"):
		out(`{"p_default":{}}`)
	case strings.HasPrefix(cmd, "container inspect"):
		out(e.inspect)
	case strings.HasSuffix(cmd, " ps --quiet web"):
		out("c1\n")
	case strings.HasPrefix(cmd, "run --rm"):
		out(e.status + "\n")
	case strings.Contains(cmd, " exec -T web true"):
	case strings.Contains(cmd, " exec -T web false"):
		return errors.New("exited with 1")
	case strings.HasPrefix(cmd, "network inspect"):
		out(e.internal + "\n")
	case strings.Contains(cmd, "--quiet --filter label="), strings.Contains(cmd, " down "):
	default:
		return errors.New("unexpected docker " + cmd)
	}
	return nil
}

func sandbox(t *testing.T, e *sandboxEngine, allowNetwork bool) *Compose {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ForVerify(dir, e, func(v any) error { return nil }, Sandbox{ProjectName: "slopack-verify-1", AllowNetwork: allowNetwork, Helper: "helper"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSandboxRefusesUnsafeProjects(t *testing.T) {
	for name, svc := range map[string]string{
		"privileged":     `{"image":"x","privileged":true}`,
		"docker socket":  `{"image":"x","volumes":[{"type":"bind","source":"/var/run/docker.sock","target":"/var/run/docker.sock"}]}`,
		"outside bind":   `{"image":"x","volumes":[{"type":"bind","source":"/etc","target":"/host"}]}`,
		"host network":   `{"image":"x","network_mode":"host"}`,
		"host pid space": `{"image":"x","pid":"host"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := &sandboxEngine{config: `{"name":"app","services":{"app":` + svc + `}}`}
			c := sandbox(t, e, false)
			err := c.PrepareRuntime(context.Background())
			var de *domain.Error
			if !errors.As(err, &de) || de.Code != CodeSandboxRefused {
				t.Fatalf("err = %v, want %s", err, CodeSandboxRefused)
			}
			if _, err := os.Stat(filepath.Join(c.opt.ProjectDir, sandboxFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("sandbox file written: %v", err)
			}
			if err := c.Cleanup(context.Background(), contracts.CleanupInput{}); err != nil || len(e.cmds) != 1 {
				t.Errorf("cleanup of a refused sandbox: %v, %v", err, e.cmds)
			}
		})
	}
}

func TestSandboxPrepareAndCleanup(t *testing.T) {
	e := &sandboxEngine{config: `{"name":"app","services":{"app":{"image":"x","ports":[{"target":80,"published":"8080"}]}},` +
		`"networks":{"default":{"name":"app_default"}}}`}
	c := sandbox(t, e, false)
	if err := c.PrepareRuntime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if private, err := platform.IsPrivate(filepath.Join(c.opt.ProjectDir, sandboxFile)); err != nil || !private {
		t.Fatalf("sandbox file private %v, %v", private, err)
	}
	if !slices.ContainsFunc(e.cmds, func(cmd string) bool {
		return strings.Contains(cmd, "-f "+filepath.Join(c.opt.ProjectDir, sandboxFile)+" -p slopack-verify-1 config")
	}) {
		t.Errorf("later commands do not use the sandbox: %v", e.cmds)
	}
	if err := c.Cleanup(context.Background(), contracts.CleanupInput{KeepRunning: true}); err != nil {
		t.Fatal(err)
	}
	if last := e.cmds[len(e.cmds)-1]; !strings.HasSuffix(last, "down --volumes --remove-orphans --timeout 10") {
		t.Errorf("cleanup ran %s", last)
	}
}

func TestSandboxIsolation(t *testing.T) {
	isolated := `[{"Name":"/a","HostConfig":{"NetworkMode":"p_default"},"NetworkSettings":{"Ports":{"80/tcp":null},"Networks":{"p_default":{}}}}]`
	cases := map[string]struct {
		inspect, internal string
		allowNetwork      bool
		problem           string
	}{
		"isolated":        {inspect: isolated, internal: "true"},
		"outside network": {inspect: isolated, internal: "false", problem: "network p_default can reach outside"},
		"network allowed": {inspect: isolated, internal: "false", allowNetwork: true},
		"published": {internal: "true", problem: "a publishes 80/tcp",
			inspect: `[{"Name":"/a","NetworkSettings":{"Ports":{"80/tcp":[{"HostPort":"8080"}]},"Networks":{"p_default":{}}}}]`},
		"privileged": {internal: "true", problem: "a is privileged",
			inspect: `[{"Name":"/a","HostConfig":{"Privileged":true},"NetworkSettings":{"Networks":{"p_default":{}}}}]`},
		"host network": {internal: "true", problem: "a uses network mode host",
			inspect: `[{"Name":"/a","HostConfig":{"NetworkMode":"host"},"NetworkSettings":{"Networks":{"host":{}}}}]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := &sandboxEngine{inspect: tc.inspect, internal: tc.internal}
			c := sandbox(t, e, tc.allowNetwork)
			_, err := c.Verify(context.Background(), contracts.VerifyInput{})
			if tc.problem == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var de *domain.Error
			if !errors.As(err, &de) || de.Code != CodeNotIsolated || !strings.Contains(de.Message, tc.problem) {
				t.Fatalf("err = %v, want %s with %q", err, CodeNotIsolated, tc.problem)
			}
		})
	}
}

func TestSandboxChecks(t *testing.T) {
	isolated := `[{"Name":"/a","NetworkSettings":{"Networks":{"p_default":{}}}}]`
	e := &sandboxEngine{inspect: isolated, internal: "true", status: "200"}
	c := sandbox(t, e, false)
	checks := []domain.Check{
		{Type: domain.CheckHTTP, Service: "web", Port: 8080, Path: "/health", ExpectedStatus: 200},
		{Type: domain.CheckHTTP, Service: "web", Port: 8080, Path: "/", ExpectedStatus: 302},
		{Type: domain.CheckExec, Service: "web", Command: []string{"true"}},
		{Type: domain.CheckExec, Service: "web", Command: []string{"false"}},
		{Type: domain.CheckSQL, Resource: "database:main", Query: "select 1"},
	}
	res, err := c.Verify(context.Background(), contracts.VerifyInput{Checks: checks})
	if err != nil {
		t.Fatal(err)
	}
	passed := []bool{true, false, true, false, false}
	if len(res.Checks) != len(checks) {
		t.Fatalf("results %v", res.Checks)
	}
	for i, err := range res.Checks {
		if (err == nil) != passed[i] {
			t.Errorf("%s: %v", checks[i], err)
		}
	}
	i := slices.IndexFunc(e.cmds, func(cmd string) bool { return strings.HasPrefix(cmd, "run --rm") })
	if i < 0 || !strings.Contains(e.cmds[i], "--network p_default") || !strings.Contains(e.cmds[i], "--cap-drop ALL") ||
		!strings.HasSuffix(e.cmds[i], "helper http http://web:8080/health") {
		t.Errorf("helper ran %v", e.cmds)
	}

	restored, err := ForRestore(c.opt.ProjectDir, e, func(any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Verify(context.Background(), contracts.VerifyInput{Checks: checks[:1]}); err == nil {
		t.Error("a restored project ran application checks")
	}
}
