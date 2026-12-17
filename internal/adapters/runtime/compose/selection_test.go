package compose

import (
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

	"github.com/getslopack/slopack/internal/config"
	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

// docker stands in for docker with running containers: it lists them,
// prints their labels, and prints config for docker compose config.
type docker struct {
	containers []map[string]string
	config     string
	cmds       [][]string
}

func (d *docker) Run(_ context.Context, c platform.Command) error {
	d.cmds = append(d.cmds, c.Args)
	switch {
	case c.Args[0] == "ps":
		for i := range d.containers {
			_, _ = fmt.Fprintf(c.Stdout, "c%d\n", i)
		}
	case c.Args[0] == "inspect":
		for _, l := range d.containers {
			b, _ := json.Marshal(l)
			_, _ = fmt.Fprintf(c.Stdout, "%s\n", b)
		}
	case slices.Contains(c.Args, "config"):
		_, _ = io.WriteString(c.Stdout, d.config)
	}
	return nil
}

// container is a container of Compose project name, run from dir.
func container(dir, name, service, files, envFile string) map[string]string {
	l := map[string]string{
		"com.docker.compose.project": name, "com.docker.compose.service": service,
		"com.docker.compose.project.working_dir": dir, "com.docker.compose.project.config_files": files,
	}
	if envFile != "" {
		l["com.docker.compose.project.environment_file"] = envFile
	}
	return l
}

func selectionOf(t *testing.T, opt Options, d *docker) (Selection, []error, error) {
	t.Helper()
	opt.Runner = d
	c, err := New(opt)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := c.selection()
	return sel, c.selWarnings, err
}

func TestComposeRules(t *testing.T) {
	t.Setenv("COMPOSE_FILE", "")
	t.Setenv("COMPOSE_PROFILES", "")
	_ = os.Unsetenv("COMPOSE_FILE")
	_ = os.Unsetenv("COMPOSE_PROFILES")
	detect := func(dir string) (Selection, error) {
		sel, _, err := selectionOf(t, Options{ProjectDir: dir, Detect: true}, &docker{})
		return sel, err
	}

	dir := project(t, "compose.yaml", "compose.override.yml", "docker-compose.override.yaml")
	if sel, err := detect(dir); err != nil || !slices.Equal(sel.Files, []string{"compose.yaml", "compose.override.yml"}) || sel.From != "" {
		t.Errorf("default and override: %+v, %v", sel, err)
	}

	dir = project(t, "docker-compose.dev.yml", "docker-compose.prod.yml")
	_, err := detect(dir)
	code(t, err, CodeAmbiguousFiles)
	var de *domain.Error
	errors.As(err, &de)
	if !strings.Contains(de.Message, "--compose-file docker-compose.prod.yml") {
		t.Errorf("message %q", de.Message)
	}
	if cfg, perr := config.Parse([]byte("config_version: 1\nproject: p\n" + de.ConfigFragment)); perr != nil || cfg.Runtime == nil {
		t.Errorf("fragment %q: %v", de.ConfigFragment, perr)
	}

	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("# stage\nCOMPOSE_FILE=\"docker-compose.dev.yml;docker-compose.prod.yml\"\nCOMPOSE_PATH_SEPARATOR=;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sel, err := detect(dir); err != nil || !slices.Equal(sel.Files, []string{"docker-compose.dev.yml", "docker-compose.prod.yml"}) || sel.From != "COMPOSE_FILE" {
		t.Errorf("COMPOSE_FILE in .env: %+v, %v", sel, err)
	}
	t.Setenv("COMPOSE_FILE", "docker-compose.prod.yml")
	t.Setenv("COMPOSE_PROFILES", "debug, tools")
	if sel, err := detect(dir); err != nil || !slices.Equal(sel.Files, []string{"docker-compose.prod.yml"}) || !slices.Equal(sel.Profiles, []string{"debug", "tools"}) {
		t.Errorf("the environment wins: %+v, %v", sel, err)
	}
	t.Setenv("COMPOSE_FILE", filepath.Join(t.TempDir(), "compose.yaml"))
	_, err = detect(dir)
	code(t, err, CodeOutside)
}

func TestRunningStack(t *testing.T) {
	dir := project(t, "compose.yaml", "compose.prod.yaml", "compose.dev.yaml", ".env.prod")
	prod := filepath.Join(dir, "compose.yaml") + "," + filepath.Join(dir, "compose.prod.yaml")
	d := &docker{
		containers: []map[string]string{
			container(dir, "shop-prod", "web", prod, filepath.Join(dir, ".env.prod")),
			container(dir, "shop-prod", "dbg", prod, filepath.Join(dir, ".env.prod")),
			container(t.TempDir(), "other", "web", "/elsewhere/compose.yaml", ""),
		},
		config: `{"services":{"web":{},"dbg":{"profiles":["debug","tools"]}}}`,
	}
	sel, warnings, err := selectionOf(t, Options{ProjectDir: dir, Detect: true}, d)
	want := Selection{Files: []string{"compose.yaml", "compose.prod.yaml"}, EnvFiles: []string{".env.prod"}, Profiles: []string{"debug"},
		ProjectName: "shop-prod", From: "the running stack"}
	if err != nil || len(warnings) != 0 || fmt.Sprint(sel) != fmt.Sprint(want) {
		t.Errorf("selection %+v, %v, %v\nwant %+v", sel, warnings, err, want)
	}
	if got := strings.Join(d.cmds[len(d.cmds)-1], " "); !strings.Contains(got, "--env-file "+filepath.Join(dir, ".env.prod")+" --profile * -p shop-prod config") {
		t.Errorf("profiles read with %s", got)
	}
	if s := sel.String(); s != "compose.yaml + compose.prod.yaml, env file .env.prod, profile debug, from the running stack" {
		t.Errorf("String() = %q", s)
	}

	// Chosen files that run take the rest from the stack; others warn.
	sel, warnings, err = selectionOf(t, Options{ProjectDir: dir, Detect: true, Files: []string{"compose.yaml", "compose.prod.yaml"}, From: ".slopack.yaml"}, d)
	if err != nil || len(warnings) != 0 || sel.ProjectName != "shop-prod" || sel.From != ".slopack.yaml" || !slices.Equal(sel.EnvFiles, []string{".env.prod"}) {
		t.Errorf("chosen files that run: %+v, %v, %v", sel, warnings, err)
	}
	sel, warnings, err = selectionOf(t, Options{ProjectDir: dir, Detect: true, Files: []string{"compose.yaml", "compose.dev.yaml"}}, d)
	if err != nil || len(warnings) != 1 || sel.ProjectName != "" || !strings.Contains(warnings[0].Error(), "--compose-file compose.yaml --compose-file compose.prod.yaml --env-file .env.prod") {
		t.Errorf("chosen files that do not run: %+v, %v, %v", sel, warnings, err)
	}
	code(t, warnings[0], CodeStackMismatch)

	d.containers = append(d.containers, container(dir, "shop-dev", "web", filepath.Join(dir, "compose.dev.yaml"), ""))
	_, _, err = selectionOf(t, Options{ProjectDir: dir, Detect: true}, d)
	code(t, err, CodeAmbiguousFiles)
	if !strings.Contains(err.Error(), "--compose-file compose.dev.yaml (shop-dev)") {
		t.Errorf("several stacks: %v", err)
	}

	d.containers = []map[string]string{container(dir, "shop", "web", filepath.Join(t.TempDir(), "compose.yaml"), "")}
	_, _, err = selectionOf(t, Options{ProjectDir: dir, Detect: true}, d)
	code(t, err, CodeOutside)
}

func TestSelectionCommands(t *testing.T) {
	dir := project(t, "compose.yaml", ".env.prod")
	c, rec := newCompose(t, Options{ProjectDir: dir, EnvFiles: []string{".env.prod"}, Profiles: []string{"debug"}})
	if err := c.StopServices(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "compose --project-directory " + dir + " -f " + filepath.Join(dir, "compose.yaml") +
		" --env-file " + filepath.Join(dir, ".env.prod") + " --profile debug stop"
	if got := strings.Join(rec.cmds[0].Args, " "); got != want {
		t.Errorf("command %s\nwant %s", got, want)
	}
	if _, err := New(Options{ProjectDir: dir, Profiles: []string{"-x"}}); err == nil {
		t.Error("a profile that is a flag was accepted")
	}
	if _, err := New(Options{ProjectDir: dir, EnvFiles: []string{"../.env"}}); err == nil {
		t.Error("an env file outside the project was accepted")
	}
}

func TestStartCommand(t *testing.T) {
	dir := project(t, "compose.yaml", "compose.prod.yaml")
	c, _ := newCompose(t, Options{ProjectDir: dir})
	if w := c.startCommand(Metadata{Files: []string{"compose.yaml"}}); w != nil {
		t.Errorf("default files: %v", w)
	}
	w := c.startCommand(Metadata{Files: []string{"compose.yaml", "compose.prod.yaml"}, Profiles: []string{"debug"}})
	code(t, w, CodeStartCommand)
	if !strings.HasSuffix(w.Error(), "docker compose -f compose.yaml -f compose.prod.yaml --profile debug up --detach") {
		t.Errorf("warning %v", w)
	}
}

func TestDiscoverNamesTheSelection(t *testing.T) {
	dir := project(t, "compose.yaml", "compose.dev.yaml")
	d := &docker{containers: []map[string]string{container(dir, "shop", "web", filepath.Join(dir, "compose.yaml"), "")},
		config: `{"name":"shop","services":{"web":{"image":"nginx"}}}`}
	c, err := New(Options{ProjectDir: dir, Detect: true, Files: []string{"compose.dev.yaml"}, From: "--compose-file", Runner: d})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil || len(res.Warnings) != 1 || !strings.HasPrefix(res.Resources[0].Summary, "Compose, compose.dev.yaml, from --compose-file; ") {
		t.Fatalf("%+v, %v", res, err)
	}
	code(t, res.Warnings[0], CodeStackMismatch)
}
