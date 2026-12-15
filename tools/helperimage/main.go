// Command helperimage builds the slopack helper image as an OCI image layout,
// without Docker. The build is reproducible: the same source and Go toolchain
// give the same digest, which slopack pins.
//
//	go run ./tools/helperimage -out DIR [-check]
//
// -check fails unless the digest is the one the storage.docker-volume
// adapter pins. Changing the helper, or the toolchain below, changes it.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/adapters/storage/dockervolume"
)

// toolchain builds the helper whatever Go runs this command.
const toolchain = "go1.27.5"

const (
	pkg    = "github.com/getslopack/slopack/cmd/slopack-helper"
	binary = "slopack-helper"
	source = "https://github.com/getslopack/slopack"

	mediaIndex    = "application/vnd.oci.image.index.v1+json"
	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaConfig   = "application/vnd.oci.image.config.v1+json"
	mediaLayer    = "application/vnd.oci.image.layer.v1.tar"
)

var architectures = []string{"amd64", "arm64"}

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int               `json:"size"`
	Platform    *platform         `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

func main() {
	out := flag.String("out", "", "directory of the OCI image layout to create")
	check := flag.Bool("check", false, "fail unless the digest is the one slopack pins")
	flag.Parse()
	if *out == "" {
		fmt.Fprintln(os.Stderr, "usage: helperimage -out DIR [-check]")
		os.Exit(2)
	}
	digest, err := build(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helperimage:", err)
		os.Exit(1)
	}
	fmt.Println(digest)
	if _, pinned, _ := strings.Cut(dockervolume.Image, "@"); *check && digest != pinned {
		fmt.Fprintf(os.Stderr, "helperimage: built %s, but slopack pins %s; update dockervolume.Image\n", digest, pinned)
		os.Exit(1)
	}
}

// build writes the layout to dir, which must not exist, and returns the
// digest of the image index.
func build(dir string) (string, error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err
	}
	l := layout{dir: dir}
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		return "", err
	}
	var manifests []descriptor
	for _, arch := range architectures {
		bin, err := compile(arch)
		if err != nil {
			return "", err
		}
		layer, err := l.blob(mediaLayer, layerOf(bin))
		if err != nil {
			return "", err
		}
		config, err := l.json(mediaConfig, map[string]any{
			"architecture": arch,
			"os":           "linux",
			"config": map[string]any{
				"Entrypoint": []string{"/" + binary},
				"Labels":     map[string]string{"org.opencontainers.image.source": source},
			},
			"rootfs": map[string]any{"type": "layers", "diff_ids": []string{layer.Digest}},
		})
		if err != nil {
			return "", err
		}
		m, err := l.json(mediaManifest, map[string]any{
			"schemaVersion": 2,
			"mediaType":     mediaManifest,
			"config":        config,
			"layers":        []descriptor{layer},
		})
		if err != nil {
			return "", err
		}
		m.Platform = &platform{Architecture: arch, OS: "linux"}
		manifests = append(manifests, m)
	}
	index, err := l.json(mediaIndex, map[string]any{
		"schemaVersion": 2,
		"mediaType":     mediaIndex,
		"manifests":     manifests,
		"annotations":   map[string]string{"org.opencontainers.image.source": source},
	})
	if err != nil {
		return "", err
	}
	index.Annotations = map[string]string{"org.opencontainers.image.ref.name": "latest"}
	top, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaIndex, "manifests": []descriptor{index}})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), top, 0o644); err != nil {
		return "", err
	}
	return index.Digest, os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
}

func compile(arch string) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "helperimage-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	bin := filepath.Join(tmp, binary)
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", bin, pkg)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+toolchain, "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0",
		"GOFLAGS=", "GOAMD64=v1", "GOARM64=v8.0", "GOEXPERIMENT=")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go build for %s: %w", arch, err)
	}
	return os.ReadFile(bin)
}

// layerOf is a tar holding only the binary, with fixed metadata.
func layerOf(bin []byte) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	err := tw.WriteHeader(&tar.Header{Name: binary, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(bin)),
		ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR})
	if err == nil {
		_, err = tw.Write(bin)
	}
	if err == nil {
		err = tw.Close()
	}
	if err != nil {
		panic(err) // writes to memory
	}
	return b.Bytes()
}

type layout struct{ dir string }

func (l layout) blob(mediaType string, data []byte) (descriptor, error) {
	sum := sha256.Sum256(data)
	d := descriptor{MediaType: mediaType, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(data)}
	path := filepath.Join(l.dir, "blobs", "sha256", hex.EncodeToString(sum[:]))
	if err := os.WriteFile(path, data, 0o644); err != nil && !errors.Is(err, os.ErrExist) {
		return d, err
	}
	return d, nil
}

func (l layout) json(mediaType string, v any) (descriptor, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return descriptor{}, err
	}
	return l.blob(mediaType, data)
}
