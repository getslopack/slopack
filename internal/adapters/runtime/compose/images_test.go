package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
)

type fakeImage struct {
	platform string
	digests  []string
}

// engine stands in for docker with images, names, and containers. docker
// save writes "image <id>", which docker load reads back.
type engine struct {
	project    string
	services   map[string]string // service: image in the compose config
	containers map[string]string // service: image ID
	images     map[string]fakeImage
	names      map[string]string // name: image ID
	server     string
	cmds       []string
}

func id(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

func (e *engine) Run(ctx context.Context, c platform.Command) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := c.Args
	if args[0] == "compose" {
		i := slices.IndexFunc(args, func(a string) bool { return a == "config" || a == "ps" })
		args = args[i:]
	}
	e.cmds = append(e.cmds, strings.Join(args, " "))
	out := func(s string) {
		if c.Stdout != nil {
			_, _ = io.WriteString(c.Stdout, s)
		}
	}
	last := args[len(args)-1]
	switch {
	case args[0] == "config":
		services := map[string]map[string]string{}
		for svc, img := range e.services {
			services[svc] = map[string]string{"image": img}
		}
		b, _ := json.Marshal(map[string]any{"name": e.project, "services": services})
		out(string(b))
	case args[0] == "ps":
		for _, svc := range slices.Sorted(maps.Keys(e.containers)) {
			out("c-" + svc + "\n")
		}
	case args[0] == "inspect":
		for _, ctr := range args[3:] {
			svc := strings.TrimPrefix(ctr, "c-")
			out(svc + " " + e.containers[svc] + "\n")
		}
	case args[0] == "version":
		out(e.server)
	case args[0] == "save":
		out("image " + last)
	case args[0] == "load":
		b, _ := io.ReadAll(c.Stdin)
		loaded := strings.TrimPrefix(string(b), "image ")
		e.images[loaded] = fakeImage{platform: e.server}
	case strings.Join(args[:2], " ") == "image tag":
		name := args[3]
		if !strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
			name += ":latest"
		}
		e.names[name] = args[2]
	case strings.Join(args[:3], " ") == "image ls --all":
		for _, i := range slices.Sorted(maps.Keys(e.images)) {
			out(i + "\n")
		}
	case strings.Join(args[:2], " ") == "image ls":
		out(e.names[last])
	case strings.Join(args[:2], " ") == "image inspect" && args[3] == "{{.Id}}":
		if e.names[last] == "" {
			return errors.New("no such image")
		}
		out(e.names[last])
	case strings.Join(args[:2], " ") == "image inspect":
		img := e.images[last]
		d, _ := json.Marshal(img.digests)
		out(img.platform + " " + string(d))
	default:
		return fmt.Errorf("unexpected docker %q", args)
	}
	return nil
}

// machine has postgres from a registry, running for db, and a built image,
// running for web; cache's image is not here.
func machine() *engine {
	return &engine{
		project:    "app",
		services:   map[string]string{"db": "postgres:17", "web": "", "cache": "redis"},
		containers: map[string]string{"db": id('b'), "web": id('a')},
		images: map[string]fakeImage{
			id('a'): {platform: "linux/arm64"},
			id('b'): {platform: "linux/arm64", digests: []string{"postgres@sha256:" + strings.Repeat("9", 64)}},
		},
		names:  map[string]string{"postgres:17": id('b'), "app-web:latest": id('a')},
		server: "linux/arm64",
	}
}

type store map[string]*bytes.Buffer

func (s store) Create(name string, _ bool) (io.WriteCloser, error) {
	s[name] = &bytes.Buffer{}
	return closer{s[name]}, nil
}

type closer struct{ io.Writer }

func (closer) Close() error { return nil }

func (s store) Open(name string) (io.ReadCloser, error) {
	b, ok := s[name]
	if !ok {
		return nil, errors.New("not in the archive")
	}
	return io.NopCloser(bytes.NewReader(b.Bytes())), nil
}

func captureWith(t *testing.T, e *engine, save bool) (store, Metadata, []error, error) {
	t.Helper()
	c, err := New(Options{ProjectDir: project(t, "compose.yaml"), Runner: e, SaveImages: save})
	if err != nil {
		t.Fatal(err)
	}
	s := store{}
	res, err := c.Capture(context.Background(), contracts.CaptureInput{}, s)
	meta, _ := res.Metadata.(Metadata)
	return s, meta, res.Warnings, err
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

func TestCaptureStandardRecordsImages(t *testing.T) {
	s, meta, warnings, err := captureWith(t, machine(), false)
	if err != nil {
		t.Fatal(err)
	}
	want := []Image{
		{Service: "cache", Ref: "redis"},
		{Service: "db", Ref: "postgres:17", ID: id('b'), Platform: "linux/arm64", Digests: []string{"postgres@sha256:" + strings.Repeat("9", 64)}},
		{Service: "web", ID: id('a'), Platform: "linux/arm64"},
	}
	if fmt.Sprint(meta.Images) != fmt.Sprint(want) {
		t.Errorf("images = %+v\nwant %+v", meta.Images, want)
	}
	if got := codes(warnings); !slices.Equal(got, []domain.Code{CodeImageUnpinned, CodeImageUnpinned}) {
		t.Errorf("warnings = %v", warnings)
	}
	if len(s) != 1 {
		t.Errorf("a snapshot without images saved %v", slices.Sorted(maps.Keys(s)))
	}
}

func TestCapturePortableSavesEachImageOnce(t *testing.T) {
	e := machine()
	_, _, _, err := captureWith(t, e, true)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeImageMissing || !strings.Contains(de.Message, `"cache"`) {
		t.Fatalf("error = %v", err)
	}

	e.names["redis:latest"] = id('b')
	s, meta, warnings, err := captureWith(t, e, true)
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}
	if got := slices.Sorted(maps.Keys(s)); !slices.Equal(got, []string{configName, artifactName(id('a')), artifactName(id('b'))}) {
		t.Errorf("artifacts = %v", got)
	}
	if meta.Images[0].Artifact != artifactName(id('b')) || meta.Images[2].Artifact != artifactName(id('a')) {
		t.Errorf("images = %+v", meta.Images)
	}
	if n := slices.Index(e.cmds, "save "+id('b')); n < 0 || slices.Index(e.cmds[n+1:], "save "+id('b')) >= 0 {
		t.Errorf("commands = %q", e.cmds)
	}
}

func check(t *testing.T, e *engine, images ...Image) []error {
	t.Helper()
	c, err := New(Options{ProjectDir: t.TempDir(), Runner: e})
	if err != nil {
		t.Fatal(err)
	}
	var meta manifest.Metadata
	if err := meta.Set(Metadata{Files: []string{"compose.yaml"}, Images: images}); err != nil {
		t.Fatal(err)
	}
	issues, err := c.CheckRestore(context.Background(), contracts.RestoreInput{DecodeMetadata: meta.Decode})
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func TestCheckRestore(t *testing.T) {
	saved := func(img Image) Image { img.Artifact = artifactName(img.ID); return img }
	pg := Image{Service: "db", Ref: "postgres:17", ID: id('b'), Platform: "linux/arm64", Digests: []string{"postgres@sha256:" + strings.Repeat("9", 64)}}
	web := Image{Service: "web", ID: id('a'), Platform: "linux/arm64"}
	empty := func() *engine {
		return &engine{images: map[string]fakeImage{}, names: map[string]string{}, server: "linux/arm64"}
	}
	other := func() *engine {
		e := empty()
		e.images[id('c')] = fakeImage{}
		e.names["postgres:17"] = id('c')
		return e
	}
	amd := pg
	amd.Platform = "linux/amd64"
	pinned := saved(pg)
	pinned.Ref = "postgres@sha256:" + strings.Repeat("9", 64)
	for name, tc := range map[string]struct {
		e      *engine
		images []Image
		want   []domain.Code
	}{
		"all here":               {machine(), []Image{pg, web}, nil},
		"saved, none here":       {empty(), []Image{saved(pg), saved(web)}, nil},
		"standard, none here":    {empty(), []Image{pg, web}, []domain.Code{CodeImageMissing, CodeImageMissing}},
		"another platform":       {empty(), []Image{saved(amd)}, []domain.Code{CodeImagePlatform}},
		"standard, name differs": {other(), []Image{pg}, []domain.Code{CodeImageDiffers}},
		"saved, name conflicts":  {other(), []Image{saved(pg)}, []domain.Code{CodeImageConflict}},
		"pinned by digest":       {empty(), []Image{pinned}, []domain.Code{CodeImageMissing}},
		"only the name recorded": {empty(), []Image{{Service: "cache", Ref: "redis"}}, []domain.Code{CodeImageMissing}},
	} {
		if got := codes(check(t, tc.e, tc.images...)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: issues %v, want %v", name, got, tc.want)
		}
	}
	issues := check(t, empty(), pg)
	if !strings.Contains(issues[0].Error(), "docker pull postgres@sha256:") {
		t.Errorf("the message names no digest to pull: %v", issues[0])
	}
}

func TestRestoreLoadsAndNames(t *testing.T) {
	src := machine()
	src.names["redis:latest"] = id('b')
	s, meta, _, err := captureWith(t, src, true)
	if err != nil {
		t.Fatal(err)
	}
	dst := &engine{project: "restored", services: src.services, images: map[string]fakeImage{}, names: map[string]string{}, server: "linux/arm64"}
	restore := func() error {
		c, err := New(Options{ProjectDir: project(t, "compose.yaml"), Runner: dst})
		if err != nil {
			t.Fatal(err)
		}
		var m manifest.Metadata
		if err := m.Set(meta); err != nil {
			t.Fatal(err)
		}
		_, err = c.Restore(context.Background(), contracts.RestoreInput{DecodeMetadata: m.Decode}, s)
		return err
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"postgres:17": id('b'), "redis:latest": id('b'), "restored-web:latest": id('a')}
	if !maps.Equal(dst.names, want) {
		t.Errorf("names = %v, want %v", dst.names, want)
	}
	loads := slices.DeleteFunc(slices.Clone(dst.cmds), func(c string) bool { return !strings.HasPrefix(c, "load") })
	if len(loads) != 2 {
		t.Errorf("commands = %q", dst.cmds)
	}

	// A second restore finds everything and changes nothing; a built image's
	// name taken by another image stops it.
	dst.cmds = nil
	if err := restore(); err != nil || slices.ContainsFunc(dst.cmds, func(c string) bool {
		return strings.HasPrefix(c, "load") || strings.HasPrefix(c, "image tag")
	}) {
		t.Errorf("second restore: %v, %q", err, dst.cmds)
	}
	dst.names["restored-web:latest"] = id('c')
	var de *domain.Error
	if err := restore(); !errors.As(err, &de) || de.Code != CodeImageConflict {
		t.Errorf("conflict: %v", err)
	}
}

func TestRestoreRejectsBadImages(t *testing.T) {
	for name, img := range map[string]Image{
		"id":       {Service: "db", ID: "latest"},
		"ref":      {Service: "db", Ref: "-o x"},
		"artifact": {Service: "db", ID: id('a'), Artifact: "../../etc/passwd"},
		"service":  {Service: "-db", ID: id('a')},
		"platform": {Service: "db", ID: id('a'), Platform: "linux"},
	} {
		var m manifest.Metadata
		if err := m.Set(Metadata{Files: []string{"compose.yaml"}, Images: []Image{img}}); err != nil {
			t.Fatal(err)
		}
		if _, err := ForRestore(t.TempDir(), &engine{}, m.Decode); err == nil {
			t.Errorf("%s: accepted %+v", name, img)
		}
	}
}

func TestCaptureRecordsEnvironment(t *testing.T) {
	for _, save := range []bool{false, true} {
		e := machine()
		e.names["redis:latest"] = id('b')
		c, err := New(Options{ProjectDir: project(t, "compose.yaml"), Runner: e, SaveImages: save})
		if err != nil {
			t.Fatal(err)
		}
		res, err := c.Capture(context.Background(), contracts.CaptureInput{}, store{})
		if err != nil {
			t.Fatal(err)
		}
		mode := map[bool]domain.Dependencies{false: domain.DependenciesLockfile, true: domain.DependenciesOffline}[save]
		env := res.Environment
		if env == nil || env.Dependencies != mode || len(env.Images) != 3 {
			t.Fatalf("save %t: environment = %+v", save, env)
		}
		db := env.Images[1]
		if db.Service != "db" || db.Reference != "postgres:17" || db.Digest != "postgres@sha256:"+strings.Repeat("9", 64) || db.Included != save {
			t.Errorf("save %t: db image = %+v", save, db)
		}
	}
}
