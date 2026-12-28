package dockervolume

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/contracts/contracttest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const res domain.ResourceID = "storage:uploads"

// entry is one header of a helper stream, with its data.
type entry struct {
	hdr  tar.Header
	data string
}

func dir(name string) entry {
	return entry{hdr: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}}
}

func file(name, data string) entry {
	return entry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))}, data: data}
}

func stream(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range entries {
		h := e.hdr
		h.Format, h.ModTime = tar.FormatPAX, time.Unix(1700000000, 0)
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// list is the entries of a tar, as "name type mode uid:gid linkname data".
func list(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %c %04o %d:%d %s %s", h.Name, h.Typeflag, h.Mode, h.Uid, h.Gid, h.Linkname, data)))
	}
}

func filter(r io.Reader, w io.Writer, id domain.ResourceID, volume string) ([]error, error) {
	var index volumeIndex
	return index.filter(r, w, id, volume)
}

func TestFilter(t *testing.T) {
	setuid := file("bin/tool", "x")
	setuid.hdr.Mode = 0o6755
	special := entry{hdr: tar.Header{Name: "run/fifo", Typeflag: tar.TypeFifo, Mode: 0o644}}
	sock := entry{hdr: tar.Header{Name: "run/sock", Typeflag: typeSocket, Mode: 0o755}}
	owned := file("a.txt", "hello")
	owned.hdr.Uid, owned.hdr.Gid, owned.hdr.Uname, owned.hdr.Xattrs = 1, 2, "app", map[string]string{"user.k": "v"} //nolint:staticcheck
	in := stream(t, dir("."), owned,
		entry{hdr: tar.Header{Name: "a.txt", Typeflag: typeChanged}},
		entry{hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "a.txt", Mode: 0o644}},
		entry{hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd", Mode: 0o777}},
		dir("bin"), setuid, dir("run"), special, sock)
	var out bytes.Buffer
	warnings, err := filter(bytes.NewReader(in), &out, res, "uploads")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		". 5 0755 0:0", "a.txt 0 0644 1:2  hello", "hard 1 0644 0:0 a.txt", "link 2 0777 0:0 ../../etc/passwd",
		"bin 5 0755 0:0", "bin/tool 0 0755 0:0  x", "run 5 0755 0:0",
	}
	if got := list(t, out.Bytes()); !slices.Equal(got, want) {
		t.Errorf("filtered\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	tr := tar.NewReader(bytes.NewReader(out.Bytes()))
	_, _ = tr.Next()
	if h, _ := tr.Next(); h.Uname != "" || len(h.PAXRecords) != 0 {
		t.Errorf("kept %q, %v", h.Uname, h.PAXRecords)
	}
	var got []string
	for _, w := range warnings {
		var de *domain.Error
		if !errors.As(w, &de) || de.Resource != res {
			t.Fatalf("warning %v", w)
		}
		got = append(got, string(de.Code)+": "+de.Message)
	}
	for i, want := range []string{
		`volume.special_files: volume "uploads": 2 special files, such as pipes, sockets, and devices, are left out of the snapshot (the first is run/fifo)`,
		`volume.setid_removed: volume "uploads": 1 files lose their setuid or setgid bit (the first is bin/tool)`,
		`volume.changed_while_read: volume "uploads": 1 files changed while they were copied (the first is a.txt); their copy`,
	} {
		if i >= len(got) || !strings.HasPrefix(got[i], want) {
			t.Errorf("warnings\n%s\nwant %s", strings.Join(got, "\n"), want)
		}
	}
}

func TestFilterRefuses(t *testing.T) {
	for name, entries := range map[string][]entry{
		"empty":            nil,
		"no root":          {file("a", "")},
		"root later":       {dir("."), dir(".")},
		"parent":           {dir("."), file("../a", "")},
		"absolute":         {dir("."), file("/a", "")},
		"unclean":          {dir("."), dir("a"), file("a//b", "")},
		"duplicate":        {dir("."), file("a", ""), file("a", "")},
		"no parent":        {dir("."), file("a/b", "")},
		"parent is a file": {dir("."), file("a", ""), file("a/b", "")},
		"link to nothing":  {dir("."), {hdr: tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "a"}}},
		"link to a dir":    {dir("."), dir("d"), {hdr: tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "d"}}},
		"stray mark":       {dir("."), dir("d"), {hdr: tar.Header{Name: "d", Typeflag: typeChanged}}},
		"unknown type":     {dir("."), {hdr: tar.Header{Name: "x", Typeflag: 'Z'}}},
	} {
		var b []byte
		if entries == nil {
			b = stream(t)
		} else {
			b = stream(t, entries...)
		}
		_, err := filter(bytes.NewReader(b), io.Discard, res, "uploads")
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != CodeInvalidStream {
			t.Errorf("%s: %v", name, err)
		}
	}
	good := stream(t, dir("."), file("a", "data"))
	if _, err := filter(bytes.NewReader(good[:len(good)-1024-512]), io.Discard, res, "uploads"); err == nil {
		t.Error("accepted a truncated stream")
	}
}

// docker stands in for the docker CLI: it keeps volumes in memory, answers
// helper captures with stream, and records what helper restores receive.
type docker struct {
	stream []byte
	// fail is returned by a capture after it writes stream.
	fail    error
	volumes map[string][]byte
	cmds    [][]string
}

func (d *docker) Run(ctx context.Context, c platform.Command) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.cmds = append(d.cmds, c.Args)
	switch {
	case slices.Equal(c.Args[:2], []string{"volume", "ls"}):
		for name := range d.volumes {
			_, _ = io.WriteString(c.Stdout, name+"\n")
		}
	case slices.Equal(c.Args[:2], []string{"volume", "create"}):
		d.volumes[c.Args[len(c.Args)-1]] = nil
	case c.Args[0] == "run" && c.Args[len(c.Args)-2] == "capture":
		b := d.stream
		if b == nil {
			name := regexp.MustCompile(`src=([^,]+)`).FindStringSubmatch(strings.Join(c.Args, " "))[1]
			b = d.volumes[name]
		}
		if _, err := c.Stdout.Write(b); err != nil {
			// As the helper does when slopack stops reading.
			return errors.New("exit status 1: broken pipe")
		}
		return d.fail
	case c.Args[0] == "run" && c.Args[len(c.Args)-2] == "restore":
		name := regexp.MustCompile(`src=([^,]+)`).FindStringSubmatch(strings.Join(c.Args, " "))[1]
		b, err := io.ReadAll(c.Stdin)
		d.volumes[name] = b
		return err
	default:
		return errors.New("unexpected docker " + strings.Join(c.Args, " "))
	}
	return nil
}

// runtime names the volume uploads.
type runtime struct{ contracts.RuntimeController }

func (runtime) Volume(_ context.Context, key string) (string, map[string]string, error) {
	return "p_" + key, map[string]string{"com.docker.compose.project": "p", "com.docker.compose.volume": key}, nil
}

func TestContract(t *testing.T) {
	src := stream(t, dir("."), file("a.txt", "hello"))
	var target *docker
	contracttest.Run(t, contracttest.Case{
		New: func(t *testing.T) contracts.Adapter {
			return New(Options{Runner: &docker{stream: src, volumes: map[string][]byte{"p_uploads": nil}}})
		},
		Empty: func(t *testing.T) contracts.Adapter {
			target = &docker{volumes: map[string][]byte{}}
			return New(Options{Runner: target})
		},
		Resource: domain.Resource{ID: res, Kind: domain.KindStorage, AdapterID: ID, Required: true},
		Exec:     runtime{},
		Restored: func(t *testing.T, _ contracts.Adapter, _ domain.Resource) {
			if got := list(t, target.volumes["p_uploads"]); !slices.Equal(got, []string{". 5 0755 0:0", "a.txt 0 0644 0:0  hello"}) {
				t.Errorf("restored %q", got)
			}
			create := target.cmds[1]
			if want := []string{"volume", "create", "--label", "com.docker.compose.project=p", "--label", "com.docker.compose.volume=uploads", "--", "p_uploads"}; !slices.Equal(create, want) {
				t.Errorf("create %q", create)
			}
		},
	})
}

func TestCapture(t *testing.T) {
	d := &docker{stream: stream(t, dir("."), file("a", "x")), volumes: map[string][]byte{"p_uploads_old": nil}}
	v := New(Options{Runner: d})
	r := domain.Resource{ID: res, Kind: domain.KindStorage, AdapterID: ID}
	// The name filter of docker volume ls matches substrings.
	_, err := v.Capture(context.Background(), contracts.CaptureInput{Resource: r, Exec: runtime{}}, volumeArtifacts{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeMissing {
		t.Fatalf("missing volume: %v", err)
	}
	d.volumes["p_uploads"] = nil
	out := volumeArtifacts{}
	if _, err := v.Capture(context.Background(), contracts.CaptureInput{Resource: r, Exec: runtime{}}, out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[artifact] == nil || out[platform.InventoryName] == nil {
		t.Error("volume capture requires a sensitive tar and inventory")
	}
	want := []string{"run", "--rm", "--pull", "missing", "--log-driver", "none", "--network", "none", "--read-only",
		"--security-opt", "no-new-privileges", "--user", "0:0", "--cap-drop", "ALL", "--cap-add", "DAC_READ_SEARCH",
		"--mount", "type=volume,src=p_uploads,dst=/data,readonly", Image, "capture", "/data"}
	if got := d.cmds[len(d.cmds)-1]; !slices.Equal(got, want) {
		t.Errorf("helper\n%q\nwant\n%q", got, want)
	}

	full := stream(t, dir("."), file("a", strings.Repeat("x", 4096)))
	d.stream, d.fail = full[:1024], errors.New("helper failed")
	if _, err := v.Capture(context.Background(), contracts.CaptureInput{Resource: r, Exec: runtime{}}, volumeArtifacts{}); !errors.Is(err, d.fail) {
		t.Errorf("failed helper: %v", err)
	}
	d.fail = nil

	d.stream = stream(t, dir("."), file("../x", ""))
	if _, err := v.Capture(context.Background(), contracts.CaptureInput{Resource: r, Exec: runtime{}}, volumeArtifacts{}); !errors.As(err, &de) || de.Code != CodeInvalidStream {
		t.Errorf("bad stream: %v", err)
	}
	for _, in := range []contracts.CaptureInput{{Resource: r}, {Resource: domain.Resource{ID: "storage:../x"}, Exec: runtime{}}} {
		if _, err := v.Capture(context.Background(), in, volumeArtifacts{}); !errors.As(err, &de) || de.Code != CodeInvalidArgument {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

func TestRestoreRefusesExisting(t *testing.T) {
	d := &docker{volumes: map[string][]byte{"p_uploads": []byte("kept")}}
	r := domain.Resource{ID: res, Kind: domain.KindStorage, AdapterID: ID}
	decode := func(v any) error { v.(*Metadata).Volume = "uploads"; return nil }
	_, err := New(Options{Runner: d}).Restore(context.Background(), contracts.RestoreInput{Resource: r, Runtime: runtime{}, DecodeMetadata: decode}, volumeArtifacts{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != CodeExists || string(d.volumes["p_uploads"]) != "kept" || len(d.cmds) != 1 {
		t.Errorf("%v; volume %q; commands %q", err, d.volumes["p_uploads"], d.cmds)
	}
}

func TestCodesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../../docs/error-codes.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []domain.Code{CodeChangedInCopy, CodeExists, CodeInvalidArgument, CodeInvalidStream, CodeMissing, CodeSetIDRemoved, CodeSpecialFiles} {
		if !regexp.MustCompile("(?m)^\\| `" + regexp.QuoteMeta(string(c)) + "` \\|").Match(b) {
			t.Errorf("%s is not in docs/error-codes.md", c)
		}
	}
}

type volumeArtifacts map[string]*bytes.Buffer
type volumeWriter struct{ io.Writer }

func (volumeWriter) Close() error { return nil }
func (a volumeArtifacts) Create(name string, sensitive bool) (io.WriteCloser, error) {
	if !sensitive {
		return nil, errors.New("volume data must be sensitive")
	}
	b := &bytes.Buffer{}
	a[name] = b
	return volumeWriter{b}, nil
}
func (a volumeArtifacts) Open(name string) (io.ReadCloser, error) {
	if b := a[name]; b != nil {
		return io.NopCloser(bytes.NewReader(b.Bytes())), nil
	}
	return nil, os.ErrNotExist
}

func TestReadbackVolume(t *testing.T) {
	link := func(target string) entry {
		return entry{hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: target}}
	}
	original := stream(t, dir("."), file("upload", "abc"), link("upload"))
	artifacts := volumeArtifacts{}
	r := domain.Resource{ID: res, Kind: domain.KindStorage, AdapterID: ID}
	src := New(Options{Runner: &docker{stream: original, volumes: map[string][]byte{"p_uploads": nil}}})
	if _, err := src.Capture(t.Context(), contracts.CaptureInput{Resource: r, Exec: runtime{}}, artifacts); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                    string
		actual                  []byte
		missing, changed, extra int
	}{
		{"correct", original, 0, 0, 0},
		{"missing", stream(t, dir("."), link("upload")), 1, 0, 0},
		{"hash mismatch", stream(t, dir("."), file("upload", "abd"), link("upload")), 0, 1, 0},
		{"changed link", stream(t, dir("."), file("upload", "abc"), link("/etc/other")), 0, 1, 0},
		{"extra", stream(t, dir("."), file("upload", "abc"), link("upload"), file("extra", "")), 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &docker{stream: tc.actual, volumes: map[string][]byte{}}
			dst := New(Options{Runner: d})
			got, err := dst.Restore(t.Context(), contracts.RestoreInput{Resource: r, Runtime: runtime{}, PayloadVersion: 2, DecodeMetadata: func(v any) error { v.(*Metadata).Volume = "uploads"; return nil }}, artifacts)
			if tc.name == "correct" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var de *domain.Error
				if !errors.As(err, &de) || de.Code != platform.CodeInventoryMismatch {
					t.Fatal(err)
				}
			}
			if c := got.FileCheck; c == nil || c.Missing != tc.missing || c.Changed != tc.changed || c.Extra != tc.extra || c.Expected != 3 {
				t.Fatalf("%+v", c)
			}
			if args := strings.Join(d.cmds[len(d.cmds)-1], " "); !strings.Contains(args, ",readonly") || !strings.HasSuffix(args, "capture /data") {
				t.Fatal(args)
			}
		})
	}
}

func TestCaptureRejectsIncompleteVolumeStream(t *testing.T) {
	all := stream(t, dir("."), file("upload", "abc"), file("important", "other"))
	for name, data := range map[string][]byte{
		"between entries":    all[:512+1024],
		"after PAX metadata": stream(t, dir("."), file(strings.Repeat("x", 130), "abc"))[:512+1024],
		"missing terminator": all[:len(all)-1024],
		"one block":          all[:len(all)-512],
		"trailing bytes":     append(bytes.Clone(all), 1),
	} {
		t.Run(name, func(t *testing.T) {
			artifacts := volumeArtifacts{}
			resource := domain.Resource{ID: res, Kind: domain.KindStorage, AdapterID: ID}
			src := New(Options{Runner: &docker{stream: data, volumes: map[string][]byte{"p_uploads": nil}}})
			_, err := src.Capture(t.Context(), contracts.CaptureInput{Resource: resource, Exec: runtime{}}, artifacts)
			var de *domain.Error
			if !errors.As(err, &de) || de.Code != CodeInvalidStream || artifacts[platform.InventoryName] != nil {
				t.Fatalf("capture error=%v, unexpected inventory=%v", err, artifacts[platform.InventoryName] != nil)
			}
		})
	}
}
