package recipe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/yamlstrict"
	"go.yaml.in/yaml/v4"
)

// docker plays the Docker CLI: it records every command, which must all be
// docker, and keeps the networks of the one container.
type docker struct {
	platform string
	internal map[string]bool
	attached map[string]bool
	ran      []string
}

func (d *docker) Run(_ context.Context, c platform.Command) error {
	if c.Path != "docker" {
		return fmt.Errorf("%s ran on the host", c.Path)
	}
	d.ran = append(d.ran, strings.Join(c.Args, " "))
	switch {
	case c.Args[0] == "version":
		if d.platform == "" {
			return errors.New("cannot connect to the Docker daemon")
		}
		_, _ = io.WriteString(c.Stdout, d.platform+"\n")
	case c.Args[0] == "run":
		d.attached[c.Args[slices.Index(c.Args, "--network")+1]] = true
	case c.Args[0] == "network" && c.Args[1] == "create":
		d.internal[c.Args[len(c.Args)-1]] = c.Args[2] == "--internal"
	case c.Args[0] == "network" && c.Args[1] == "connect":
		d.attached[c.Args[2]] = true
	case c.Args[0] == "network" && c.Args[1] == "disconnect":
		delete(d.attached, c.Args[2])
	case c.Args[0] == "network" && c.Args[1] == "inspect":
		_, _ = fmt.Fprintln(c.Stdout, d.internal[c.Args[len(c.Args)-1]])
	case c.Args[0] == "container":
		networks := map[string]any{}
		for n := range d.attached {
			networks[n] = map[string]any{}
		}
		return json.NewEncoder(c.Stdout).Encode(networks)
	case slices.Contains(c.Args, "curl"):
		_, _ = io.WriteString(c.Stdout, "204")
	}
	return nil
}

func (d *docker) Spawn(platform.Command, string) (int, error) {
	return 0, errors.New("not in unit tests")
}

func TestSandbox(t *testing.T) {
	meta := metadata{Recipe: "node", Revision: 1, Origin: OriginBuiltin, SHA256: strings.Repeat("0", 64), Dir: "web",
		Tools:   []string{"node@20.11.1"},
		Install: []command{{Run: []string{"npm", "ci"}}},
		Build:   []command{{Run: []string{"npm", "run", "build"}}},
		Start:   &command{Run: []string{"npm", "start"}},
		Health:  &health{Port: 3000, PortEnv: "PORT", HTTP: "/"},
	}
	decode := func(v any) error {
		b, err := yaml.Marshal(meta)
		if err != nil {
			return err
		}
		return yamlstrict.Decode(b, 1<<20, v)
	}
	target := t.TempDir()
	in := contracts.RestoreInput{Resource: domain.Resource{ID: MainID}}
	adapter := func(d *docker, sb Sandbox) *Adapter {
		a, err := ForRestore(RestoreOptions{Dir: target, State: filepath.Join(target, ".slopack"), Runner: d,
			Metadata: map[domain.ResourceID]func(any) error{MainID: decode}, Verify: true, Sandbox: &sb})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	sb := Sandbox{Name: "slopack-verify-1", Image: "sandbox:test"}
	newDocker := func() *docker {
		return &docker{platform: "linux/arm64", internal: map[string]bool{}, attached: map[string]bool{}}
	}

	for name, c := range map[string]struct {
		platform, image, archive string
		want                     []domain.Code
	}{
		"ready":          {platform: "linux/arm64", image: "sandbox:test"},
		"same platform":  {platform: "linux/arm64", image: "sandbox:test", archive: "linux/arm64"},
		"no docker":      {image: "sandbox:test", want: []domain.Code{CodeSandboxUnavailable}},
		"no image":       {platform: "linux/arm64", want: []domain.Code{CodeSandboxUnavailable}},
		"other platform": {platform: "linux/arm64", image: "sandbox:test", archive: "darwin/arm64", want: []domain.Code{CodeOtherPlatform}},
	} {
		meta.Platform, meta.Offline = c.archive, c.archive != ""
		d := newDocker()
		d.platform = c.platform
		issues, err := adapter(d, Sandbox{Name: sb.Name, Image: c.image}).CheckRestore(context.Background(), in)
		if err != nil || !slices.Equal(codes(issues), c.want) {
			t.Errorf("%s: CheckRestore = %v, %v", name, issues, err)
		}
	}
	meta.Platform, meta.Offline = "", false

	d := newDocker()
	a := adapter(d, sb)
	if cmds, _ := a.PlanCommands(context.Background(), in, true); len(cmds) == 0 ||
		cmds[0] != "sandbox: a Docker container of sandbox:test, with the network only for mise install and install" {
		t.Errorf("PlanCommands = %q", cmds)
	}
	if _, err := a.Restore(context.Background(), in, memory{}); err != nil {
		t.Fatal(err)
	}
	// The dependencies install with the network, the build runs without.
	at := func(prefix string) int {
		t.Helper()
		i := slices.IndexFunc(d.ran, func(l string) bool { return strings.HasPrefix(l, prefix) })
		if i < 0 {
			t.Fatalf("no %q in %q", prefix, d.ran)
		}
		return i
	}
	run := d.ran[at("run ")]
	for _, want := range []string{"--network slopack-verify-1-out", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--volume " + target + ":/project", "--env HOME=/project/.slopack/sandbox-home", "sandbox:test sleep infinity"} {
		if !strings.Contains(run, want) {
			t.Errorf("docker %s: no %q", run, want)
		}
	}
	ending := func(suffix string) int {
		return slices.IndexFunc(d.ran, func(l string) bool { return strings.HasSuffix(l, suffix) })
	}
	tools, install, build := ending("slopack-verify-1 mise install node@20.11.1"), ending("mise exec node@20.11.1 -- npm ci"), ending("npm run build")
	if tools < 0 || install < tools || !strings.HasPrefix(d.ran[install], "exec --workdir /project/web --env MISE_YES=1 --env HTTPS_PROXY") {
		t.Errorf("install: %q", d.ran)
	}
	if offline, checked := at("network disconnect slopack-verify-1-out"), at("container inspect"); offline < install || checked < offline || build < checked {
		t.Errorf("the build ran with the network: %q", d.ran)
	}
	if strings.Contains(d.ran[build], "PROXY") {
		t.Errorf("the build got the proxies: %s", d.ran[build])
	}

	res, err := a.Verify(context.Background(), contracts.VerifyInput{Resource: in.Resource, Checks: []domain.Check{
		{Type: domain.CheckExec, Command: []string{"npm", "test"}},
	}})
	if err != nil || len(res.Checks) != 1 || res.Checks[0] != nil {
		t.Errorf("Verify = %+v, %v", res, err)
	}
	if !strings.HasSuffix(d.ran[len(d.ran)-1], "slopack-verify-1 mise exec node@20.11.1 -- npm test") {
		t.Errorf("exec check: %s", d.ran[len(d.ran)-1])
	}
	if err := a.sandboxHTTP(context.Background(), 3000, "/", 204); err != nil {
		t.Errorf("http check: %v", err)
	}
	if err := a.sandboxHTTP(context.Background(), 3000, "/", 200); err == nil {
		t.Error("http check passed with 204, want 200")
	}

	// virtualenv leaves directories that cannot be written in its cache.
	cache := filepath.Join(target, ".slopack", sandboxHome, ".cache", "virtualenv")
	write(t, cache, map[string]string{"pip/__init__.py": ""})
	if err := os.Chmod(filepath.Join(cache, "pip"), 0o500); err != nil {
		t.Fatal(err)
	}
	d.ran = nil
	if err := a.Cleanup(context.Background(), contracts.CleanupInput{Resource: in.Resource}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(target, ".slopack")); err != nil {
		t.Errorf("the sandbox's home cannot be removed: %v", err)
	}
	want := []string{"rm --force --volumes slopack-verify-1", "network rm slopack-verify-1", "network rm slopack-verify-1-out"}
	if !slices.Equal(d.ran, want) {
		t.Errorf("cleanup ran %q, want %q", d.ran, want)
	}

	// An archive with its dependencies installs without the network.
	meta.Offline = true
	var deps bytes.Buffer
	if err := writeCache(context.Background(), project(t, map[string]string{"_cacache/index": "x"}), &deps); err != nil {
		t.Fatal(err)
	}
	d = newDocker()
	a = adapter(d, sb)
	if _, err := a.Restore(context.Background(), in, memory{dependenciesArtifact: &deps}); err != nil {
		t.Fatal(err)
	}
	install = ending("npm ci")
	if offline := at("network disconnect slopack-verify-1-out"); offline > install || strings.Contains(d.ran[install], "PROXY") {
		t.Errorf("an --offline archive installed with the network: %q", d.ran)
	}
}
