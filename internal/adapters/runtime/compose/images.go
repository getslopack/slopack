package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeImageConflict domain.Code = "compose.image_conflict"
	CodeImageLoaded   domain.Code = "compose.image_loaded"
	CodeImageDiffers  domain.Code = "compose.image_differs"
	CodeImageMissing  domain.Code = "compose.image_missing"
	CodeImagePlatform domain.Code = "compose.image_platform"
	CodeImageUnpinned domain.Code = "compose.image_unpinned"
)

var (
	imageID       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imageRef      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`)
	imagePlatform = regexp.MustCompile(`^[a-z0-9_]+/[a-z0-9_]+$`)
)

// Image is the image of a service at capture.
type Image struct {
	Service string `yaml:"service"`
	// Ref is the service's image in the compose configuration; empty if the
	// service only builds one, which Compose names after the project.
	Ref string `yaml:"ref,omitempty"`
	// ID is the image the service's container ran, or else the one Ref
	// names; empty if neither was on the machine.
	ID string `yaml:"id,omitempty"`
	// Digests are the registry references the engine knew for the image.
	Digests []string `yaml:"digests,omitempty"`
	// Platform is the image's os/architecture.
	Platform string `yaml:"platform,omitempty"`
	// Artifact is the image as docker save wrote it, if the snapshot saved images.
	Artifact string `yaml:"artifact,omitempty"`
}

func artifactName(id string) string {
	return "images/" + strings.TrimPrefix(id, "sha256:") + ".tar"
}

func (img Image) validate() error {
	ok := serviceName.MatchString(img.Service) &&
		(img.Ref == "" || imageRef.MatchString(img.Ref)) &&
		(img.ID == "" || imageID.MatchString(img.ID)) &&
		(img.Platform == "" || imagePlatform.MatchString(img.Platform)) &&
		(img.Artifact == "" || img.ID != "" && img.Artifact == artifactName(img.ID)) &&
		!slices.ContainsFunc(img.Digests, func(d string) bool { return !imageRef.MatchString(d) })
	if !ok {
		return invalid("the image of service %q is not valid", img.Service)
	}
	return nil
}

// tagged is the name Compose looks the image up by.
func (img Image) tagged(project string) string {
	if img.Ref != "" {
		return img.Ref
	}
	return project + "-" + img.Service
}

func (c *Compose) docker(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	return c.opt.Runner.Run(ctx, platform.Command{Path: "docker", Args: args, Stdin: stdin, Stdout: stdout})
}

func (c *Compose) dockerOutput(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	err := c.docker(ctx, nil, &out, args...)
	return strings.TrimSpace(out.String()), err
}

// serviceImages returns the project name and the image of each service, empty
// for a service that only builds one.
func (c *Compose) serviceImages(ctx context.Context) (string, map[string]string, error) {
	var cfg bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &cfg}, "config", "--format", "json"); err != nil {
		return "", nil, err
	}
	var parsed struct {
		Name     string `json:"name"`
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.Unmarshal(cfg.Bytes(), &parsed); err != nil || !projectName.MatchString(parsed.Name) {
		return "", nil, invalid("cannot read the project name from the compose configuration")
	}
	images := map[string]string{}
	for svc, s := range parsed.Services {
		if !serviceName.MatchString(svc) || s.Image != "" && !imageRef.MatchString(s.Image) {
			return "", nil, invalid("service %q or its image is not valid", svc)
		}
		images[svc] = s.Image
	}
	return parsed.Name, images, nil
}

// running returns the image of each service's container, running or not.
func (c *Compose) running(ctx context.Context) (map[string]string, error) {
	var ids bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &ids}, "ps", "--all", "--quiet"); err != nil {
		return nil, err
	}
	out := map[string]string{}
	if len(strings.Fields(ids.String())) == 0 {
		return out, nil
	}
	list, err := c.dockerOutput(ctx, append([]string{"inspect", "--format",
		`{{index .Config.Labels "com.docker.compose.service"}} {{.Image}}`}, strings.Fields(ids.String())...)...)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(list, "\n") {
		if svc, id, ok := strings.Cut(l, " "); ok && imageID.MatchString(id) && out[svc] == "" {
			out[svc] = id
		}
	}
	return out, nil
}

// lookup returns the image ref names, or "" if there is none.
func (c *Compose) lookup(ctx context.Context, ref string) (string, error) {
	if strings.Contains(ref, "@") {
		// docker image ls cannot filter by digest; an error means no such image.
		id, err := c.dockerOutput(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
		if err != nil {
			return "", nil
		}
		return id, nil
	}
	if !strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") {
		ref += ":latest"
	}
	list, err := c.dockerOutput(ctx, "image", "ls", "--no-trunc", "--format", "{{.ID}}", ref)
	id, _, _ := strings.Cut(list, "\n")
	return id, err
}

// present returns the IDs of the images on the machine.
func (c *Compose) present(ctx context.Context) (map[string]bool, error) {
	list, err := c.dockerOutput(ctx, "image", "ls", "--all", "--quiet", "--no-trunc")
	out := map[string]bool{}
	for _, id := range strings.Fields(list) {
		out[id] = true
	}
	return out, err
}

func (c *Compose) inspectImage(ctx context.Context, id string) (string, []string, error) {
	out, err := c.dockerOutput(ctx, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}} {{json .RepoDigests}}", id)
	if err != nil {
		return "", nil, err
	}
	plat, digests, _ := strings.Cut(out, " ")
	var list []string
	if err := json.Unmarshal([]byte(digests), &list); err != nil || !imagePlatform.MatchString(plat) {
		return "", nil, fmt.Errorf("unexpected docker image inspect output %q", out)
	}
	return plat, list, nil
}

// captureImages records the image of every service, and saves each image
// once if the snapshot saves images.
func (c *Compose) captureImages(ctx context.Context, out contracts.ArtifactWriter) ([]Image, []error, error) {
	project, refs, err := c.serviceImages(ctx)
	if err != nil {
		return nil, nil, err
	}
	ran, err := c.running(ctx)
	if err != nil {
		return nil, nil, err
	}
	var images []Image
	var warnings []error
	saved := map[string]bool{}
	for _, svc := range slices.Sorted(maps.Keys(refs)) {
		img := Image{Service: svc, Ref: refs[svc], ID: ran[svc]}
		if img.ID == "" {
			if img.ID, err = c.lookup(ctx, img.tagged(project)); err != nil {
				return nil, nil, err
			}
		}
		if img.ID == "" {
			if c.opt.SaveImages {
				return nil, nil, &domain.Error{Code: CodeImageMissing, Resource: resourceID, Message: fmt.Sprintf(
					"the image of service %q is not on this machine; pull or build it before the snapshot", svc)}
			}
			warnings = append(warnings, &domain.Error{Code: CodeImageUnpinned, Resource: resourceID, Message: fmt.Sprintf(
				"the image of service %q is not on this machine, so the snapshot records only its name", svc)})
			images = append(images, img)
			continue
		}
		if img.Platform, img.Digests, err = c.inspectImage(ctx, img.ID); err != nil {
			return nil, nil, err
		}
		switch {
		case c.opt.SaveImages:
			img.Artifact = artifactName(img.ID)
			if !saved[img.ID] {
				if err := c.save(ctx, img.ID, out); err != nil {
					return nil, nil, err
				}
				saved[img.ID] = true
			}
		case len(img.Digests) == 0:
			warnings = append(warnings, &domain.Error{Code: CodeImageUnpinned, Resource: resourceID, Message: fmt.Sprintf(
				"the image of service %q was built or loaded on this machine and is in no registry; "+
					"to restore it elsewhere, take the snapshot with --with-images", svc)})
		}
		images = append(images, img)
	}
	return images, warnings, nil
}

func (c *Compose) save(ctx context.Context, id string, out contracts.ArtifactWriter) error {
	w, err := out.Create(artifactName(id), true)
	if err != nil {
		return err
	}
	if err := c.docker(ctx, nil, w, "save", id); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// CheckRestore reports, before anything is written, images the restore
// cannot provide: missing ones, ones of another platform, and names that
// already stand for another image.
func (c *Compose) CheckRestore(ctx context.Context, in contracts.RestoreInput) ([]error, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	meta, err := decode(in.DecodeMetadata)
	if err != nil || len(meta.Images) == 0 {
		return nil, err
	}
	server, err := c.dockerOutput(ctx, "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")
	if err != nil {
		return nil, err
	}
	have, err := c.present(ctx)
	if err != nil {
		return nil, err
	}
	var issues []error
	issue := func(code domain.Code, format string, args ...any) {
		issues = append(issues, &domain.Error{Code: code, Resource: resourceID, Message: fmt.Sprintf(format, args...)})
	}
	for _, img := range meta.Images {
		if img.Platform != "" && img.Platform != server {
			issue(CodeImagePlatform, "the image of service %q is for %s, and Docker here runs %s", img.Service, img.Platform, server)
			continue
		}
		// docker load gives no image its digest name back.
		available := have[img.ID] || img.Artifact != "" && !strings.Contains(img.Ref, "@")
		if img.Ref == "" {
			if !available {
				issue(CodeImageMissing, "the image of service %q was built on the machine of the snapshot and is not here; "+
					"build it with docker compose build after restoring, or restore a snapshot taken with --with-images", img.Service)
			}
			continue
		}
		id, err := c.lookup(ctx, img.Ref)
		if err != nil {
			return nil, err
		}
		switch {
		case id != "" && img.ID != "" && id != img.ID && img.Artifact != "":
			issue(CodeImageConflict, "%s here is another image than the archive holds for service %q; "+
				"remove or rename it with docker image rm or docker image tag, then restore again", img.Ref, img.Service)
		case id != "" && img.ID != "" && id != img.ID:
			issue(CodeImageDiffers, "%s here is another image than service %q ran at the snapshot; the restore uses the one here", img.Ref, img.Service)
		case id == "" && !available:
			pull := img.Ref
			if len(img.Digests) > 0 {
				pull = img.Digests[0]
			}
			issue(CodeImageMissing, "the image of service %q is not here, and restore does not pull; run docker pull %s", img.Service, pull)
		}
	}
	return issues, nil
}

// restoreImages loads the saved images that are not here yet, and gives each
// service's image the name the restored project looks it up by. It never
// replaces a name that stands for another image. Each image it loads is
// reported, since it stays in Docker.
func (c *Compose) restoreImages(ctx context.Context, images []Image, artifacts contracts.ArtifactReader) ([]error, error) {
	if len(images) == 0 {
		return nil, nil
	}
	project, _, err := c.serviceImages(ctx)
	if err != nil {
		return nil, err
	}
	have, err := c.present(ctx)
	if err != nil {
		return nil, err
	}
	var loaded []error
	for _, img := range images {
		if img.ID == "" {
			continue
		}
		if !have[img.ID] && img.Artifact != "" {
			if err := c.load(ctx, img, artifacts); err != nil {
				return loaded, err
			}
			if have, err = c.present(ctx); err != nil {
				return loaded, err
			}
			if !have[img.ID] {
				return loaded, invalid("docker load did not give the image of service %q its ID %s", img.Service, img.ID)
			}
			loaded = append(loaded, &domain.Error{Code: CodeImageLoaded, Resource: resourceID, Message: fmt.Sprintf(
				"loaded the image of service %q, %s, from the archive; it stays in Docker", img.Service, img.ID)})
		}
		if !have[img.ID] {
			continue
		}
		name := img.tagged(project)
		if strings.Contains(name, "@") {
			continue
		}
		id, err := c.lookup(ctx, name)
		switch {
		case err != nil:
			return loaded, err
		case id == "":
			if err := c.docker(ctx, nil, nil, "image", "tag", img.ID, name); err != nil {
				return loaded, err
			}
		case id != img.ID && img.Artifact != "":
			return loaded, &domain.Error{Code: CodeImageConflict, Resource: resourceID, Message: fmt.Sprintf(
				"%s here is another image than the archive holds for service %q; "+
					"remove or rename it with docker image rm or docker image tag, then restore again", name, img.Service)}
		}
	}
	return loaded, nil
}

func (c *Compose) load(ctx context.Context, img Image, artifacts contracts.ArtifactReader) error {
	r, err := artifacts.Open(img.Artifact)
	if err != nil {
		return invalid("the image of service %q is missing: %v", img.Service, err)
	}
	defer func() { _ = r.Close() }()
	return c.docker(ctx, r, io.Discard, "load", "--quiet")
}

// environment is what the manifest records of the images for every adapter.
func (c *Compose) environment(images []Image) *domain.Environment {
	env := &domain.Environment{Dependencies: domain.DependenciesLockfile}
	if c.opt.SaveImages {
		env.Dependencies = domain.DependenciesOffline
	}
	for _, img := range images {
		e := domain.Image{Service: img.Service, Reference: img.Ref, Included: img.Artifact != ""}
		if len(img.Digests) > 0 {
			e.Digest = img.Digests[0]
		}
		env.Images = append(env.Images, e)
	}
	return env
}
