package archive

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/platform"
)

func newIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func baseManifest() *manifest.Manifest {
	return &manifest.Manifest{
		FormatVersion: manifest.FormatVersion,
		SnapshotID:    "f322df5e-1111-4444-8888-6f047323e07b",
		CreatedAt:     "2026-12-14T00:00:00Z",
		Producer:      manifest.Producer{Name: "slopack", Version: "0.0.0"},
		Project:       manifest.Project{Name: "app", Platform: manifest.Platform{OS: "linux", Architecture: "arm64"}},
	}
}

// fill places written artifacts: files under resources/ go to database:main.
func fill(m *manifest.Manifest, written map[string]manifest.Artifact) {
	db := manifest.Resource{ID: "database:main", Kind: domain.KindDatabase, AdapterID: "db.fake",
		AdapterVersion: "0.0.0", PayloadVersion: 1, Required: true}
	for _, p := range sortedKeys(written) {
		if strings.HasPrefix(p, "resources/") {
			db.Artifacts = append(db.Artifacts, written[p])
		} else {
			m.Files = append(m.Files, written[p])
		}
	}
	if len(db.Artifacts) > 0 {
		m.Resources = append(m.Resources, db)
	}
}

func sortedKeys(m map[string]manifest.Artifact) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return b
}

func writeArchive(t *testing.T, target string, recipients []age.Recipient, files map[string][]byte) {
	t.Helper()
	w, err := Create(target, recipients)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range sortedKeysBytes(files) {
		e, err := w.Create(p, strings.HasPrefix(p, "resources/"))
		if err != nil {
			t.Fatal(err)
		}
		// Uneven writes cross part boundaries.
		data := files[p]
		for len(data) > 0 {
			n := min(len(data), 1<<20+3)
			if _, err := e.Write(data[:n]); err != nil {
				t.Fatal(err)
			}
			data = data[n:]
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
	}
	m := baseManifest()
	fill(m, w.Written())
	if err := w.Close(m); err != nil {
		t.Fatal(err)
	}
}

func sortedKeysBytes(m map[string][]byte) []string {
	conv := map[string]manifest.Artifact{}
	for k := range m {
		conv[k] = manifest.Artifact{}
	}
	return sortedKeys(conv)
}

func code(t *testing.T, err error, want domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func extract(t *testing.T, data []byte, ids []age.Identity, lim Limits) (*Extracted, string, error) {
	t.Helper()
	staging := t.TempDir()
	x, err := Extract(bytes.NewReader(data), ids, staging, lim)
	return x, staging, err
}

func TestRoundTrip(t *testing.T) {
	id := newIdentity(t)
	files := map[string][]byte{
		"RESTORE.md":                       []byte("# Restore\n"),
		"resources/database-main/dump.bin": pattern(2*PartSize + 5),
		"resources/database-main/full.bin": pattern(PartSize),
		"resources/database-main/empty":    {},
	}
	target := filepath.Join(t.TempDir(), "app.slopack")
	writeArchive(t, target, []age.Recipient{id.Recipient()}, files)

	if entries, _ := os.ReadDir(filepath.Dir(target)); len(entries) != 1 {
		t.Fatalf("output directory holds %d files, want only the archive", len(entries))
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	x, _, err := extract(t, data, []age.Identity{id}, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = x.Remove() }()

	private(t, x.Dir)
	checked, err := readArchive(bytes.NewReader(data), []age.Identity{id}, t.TempDir(), DefaultLimits(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(checked.ManifestData, x.ManifestData) {
		t.Fatal("check and extraction returned different manifests")
	}
	for p, want := range files {
		info, err := os.Stat(filepath.Join(checked.Dir, filepath.FromSlash(p)))
		if err != nil || info.Size() != 0 {
			t.Fatalf("check should stage only an empty placeholder for %s: %v, %v", p, info, err)
		}
		full := filepath.Join(x.Dir, filepath.FromSlash(p))
		got, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: content differs (%d bytes, want %d)", p, len(got), len(want))
		}
		private(t, full)
	}
	if got := len(x.Manifest.Artifacts()); got != len(files) {
		t.Errorf("manifest lists %d artifacts, want %d", got, len(files))
	}
	sum := sha256.Sum256(files["resources/database-main/dump.bin"])
	if a := x.Manifest.Resources[0].Artifacts[0]; a.SHA256 != hex.EncodeToString(sum[:]) || !a.Sensitive {
		t.Errorf("artifact = %+v", a)
	}
}

func TestPassphrase(t *testing.T) {
	r, err := PassphraseRecipient("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "app.slopack")
	writeArchive(t, target, []age.Recipient{r}, map[string][]byte{"RESTORE.md": []byte("x")})
	data, _ := os.ReadFile(target)

	good, _ := PassphraseIdentity("correct horse battery staple")
	if _, _, err := extract(t, data, []age.Identity{good}, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	bad, _ := PassphraseIdentity("wrong")
	_, staging, err := extract(t, data, []age.Identity{bad}, DefaultLimits())
	code(t, err, CodeDecryptFailed)
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Error("staging was not removed")
	}
}

func TestRecipients(t *testing.T) {
	classic, err := age.GenerateX25519Identity() //nolint:staticcheck // the classic key is what must be rejected
	if err != nil {
		t.Fatal(err)
	}
	_, err = ParseRecipients(strings.NewReader(classic.Recipient().String() + "\n"))
	code(t, err, CodeInvalidRecipient)
	_, err = Create(filepath.Join(t.TempDir(), "a"), []age.Recipient{classic.Recipient()})
	code(t, err, CodeInvalidRecipient)

	pass, _ := PassphraseRecipient("p")
	_, err = Create(filepath.Join(t.TempDir(), "a"), []age.Recipient{pass, newIdentity(t).Recipient()})
	code(t, err, CodeInvalidRecipient)

	pq := newIdentity(t).Recipient()
	rs, err := ParseRecipients(strings.NewReader("# team\n" + pq.String() + "\n"))
	if err != nil || len(rs) != 1 {
		t.Fatalf("ParseRecipients = %v, %v", rs, err)
	}
}

func TestNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.slopack")
	rs := []age.Recipient{newIdentity(t).Recipient()}
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Create(target, rs)
	code(t, err, CodeExists)

	// The target appears while the archive is being written.
	_ = os.Remove(target)
	w, err := Create(target, rs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	code(t, w.Close(baseManifest()), CodeExists)
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("existing file was replaced")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary file left behind: %d entries", len(entries))
	}
}

func TestCloseChecksTheFileWritten(t *testing.T) {
	dir := t.TempDir()
	w, err := Create(filepath.Join(dir, "app.slopack"), []age.Recipient{newIdentity(t).Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	// Bytes that reach the file but not the writer, as a faulty disk would.
	if _, err := w.f.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	code(t, w.Close(baseManifest()), CodeCorrupt)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Error("a corrupt archive was published or left behind")
	}
}

func TestCloseRequiresExactManifest(t *testing.T) {
	dir := t.TempDir()
	w, err := Create(filepath.Join(dir, "app.slopack"), []age.Recipient{newIdentity(t).Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := w.Create("RESTORE.md", false)
	_, _ = e.Write([]byte("x"))
	_ = e.Close()
	code(t, w.Close(baseManifest()), CodeInvalid)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Error("failed archive left files behind")
	}
}

func TestDamagedArchive(t *testing.T) {
	id := newIdentity(t)
	target := filepath.Join(t.TempDir(), "app.slopack")
	writeArchive(t, target, []age.Recipient{id.Recipient()}, map[string][]byte{
		"resources/database-main/dump.bin": pattern(1 << 20),
	})
	data, _ := os.ReadFile(target)
	ids := []age.Identity{id}

	_, _, err := extract(t, data[:len(data)-100], ids, DefaultLimits())
	code(t, err, CodeCorrupt)

	flipped := bytes.Clone(data)
	flipped[len(flipped)/2] ^= 1
	_, staging, err := extract(t, flipped, ids, DefaultLimits())
	code(t, err, CodeCorrupt)
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Error("staging was not removed")
	}

	_, _, err = extract(t, data, []age.Identity{newIdentity(t)}, DefaultLimits())
	code(t, err, CodeDecryptFailed)
}

// craft builds an archive by hand, so it can break the rules.
func craft(t *testing.T, id *age.HybridIdentity, window int, build func(tw *tar.Writer, raw io.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := age.Encrypt(&buf, id.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(enc, zstd.WithWindowSize(window))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	build(tw, zw)
	_ = zw.Close()
	_ = enc.Close()
	return buf.Bytes()
}

func add(t *testing.T, tw *tar.Writer, hdr *tar.Header, data []byte) {
	t.Helper()
	if hdr.Typeflag == 0 {
		hdr.Typeflag = tar.TypeReg
	}
	hdr.Size, hdr.Mode = int64(len(data)), 0o600
	if hdr.Typeflag != tar.TypeReg {
		hdr.Size = 0
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if hdr.Size > 0 {
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
}

func artifact(p string, data []byte) manifest.Artifact {
	sum := sha256.Sum256(data)
	return manifest.Artifact{Path: p, SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

func manifestFor(t *testing.T, files ...manifest.Artifact) []byte {
	t.Helper()
	m := baseManifest()
	m.Files = files
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMaliciousArchives(t *testing.T) {
	id := newIdentity(t)
	doc := []byte("hello")
	good := func(tw *tar.Writer) {
		add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000"}, doc)
	}
	goodManifest := func(tw *tar.Writer) {
		add(t, tw, &tar.Header{Name: manifest.FileName}, manifestFor(t, artifact("RESTORE.md", doc)))
	}
	small := DefaultLimits()
	small.FreeSpace = 0

	tests := []struct {
		name   string
		window int
		lim    func(*Limits)
		build  func(tw *tar.Writer, raw io.Writer)
		want   domain.Code
	}{
		{"symlink", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, nil)
		}, CodeInvalid},
		{"hardlink", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}, nil)
		}, CodeInvalid},
		{"directory", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000", Typeflag: tar.TypeDir}, nil)
		}, CodeInvalid},
		{"fifo", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000", Typeflag: tar.TypeFifo}, nil)
		}, CodeInvalid},
		{"device", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}, nil)
		}, CodeInvalid},
		{"path traversal", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "../evil.part-000000"}, doc)
		}, CodeInvalid},
		{"absolute path", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "/tmp/evil.part-000000"}, doc)
		}, CodeInvalid},
		{"name without part", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md"}, doc)
		}, CodeInvalid},
		{"duplicate in other case", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			add(t, tw, &tar.Header{Name: "AGENTS.md.part-000000"}, doc)
			add(t, tw, &tar.Header{Name: "restore.md.part-000000"}, doc)
		}, CodeInvalid},
		{"part out of sequence", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000001"}, doc)
		}, CodeInvalid},
		{"part after a short part", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000001"}, doc)
		}, CodeInvalid},
		{"oversized part", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "resources/db/x.part-000000"}, make([]byte, PartSize+1))
		}, CodeInvalid},
		{"no manifest", 0, nil, func(tw *tar.Writer, _ io.Writer) { good(tw); _ = tw.Close() }, CodeInvalid},
		{"entry after manifest", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			goodManifest(tw)
			add(t, tw, &tar.Header{Name: "AGENTS.md.part-000000"}, doc)
		}, CodeInvalid},
		{"artifact missing from manifest", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			add(t, tw, &tar.Header{Name: "AGENTS.md.part-000000"}, doc)
			goodManifest(tw)
			_ = tw.Close()
		}, CodeInvalid},
		{"hash mismatch", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000"}, []byte("HELLO"))
			goodManifest(tw)
			_ = tw.Close()
		}, CodeInvalid},
		{"data after tar", 0, nil, func(tw *tar.Writer, raw io.Writer) {
			good(tw)
			goodManifest(tw)
			_ = tw.Close()
			_, _ = raw.Write([]byte("smuggled"))
		}, CodeInvalid},
		{"zstd window too large", 16 << 20, nil, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "resources/db/x.part-000000"}, pattern(PartSize))
		}, CodeLimit},
		{"too many entries", 0, func(l *Limits) { l.Entries = 1 }, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			goodManifest(tw)
			_ = tw.Close()
		}, CodeLimit},
		{"total size", 0, func(l *Limits) { l.TotalSize = 3 }, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
		}, CodeLimit},
		{"expansion ratio", 0, func(l *Limits) { l.RatioAfter, l.Ratio = 1<<20, 10 }, func(tw *tar.Writer, _ io.Writer) {
			add(t, tw, &tar.Header{Name: "resources/db/zeros.part-000000"}, make([]byte, 4<<20))
		}, CodeLimit},
		{"document size", 0, func(l *Limits) { l.Document = 4 }, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
		}, CodeLimit},
		{"no free space", 0, func(l *Limits) { l.FreeSpace = 1 << 62 }, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
		}, CodeNoSpace},
		{"two signatures", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			goodManifest(tw)
			add(t, tw, &tar.Header{Name: manifest.SignatureName}, []byte("sig"))
			add(t, tw, &tar.Header{Name: manifest.SignatureName}, []byte("sig"))
			_ = tw.Close()
		}, CodeInvalid},
		{"signature before manifest", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			add(t, tw, &tar.Header{Name: manifest.SignatureName}, []byte("sig"))
			goodManifest(tw)
			_ = tw.Close()
		}, CodeInvalid},
		{"oversized signature", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			goodManifest(tw)
			add(t, tw, &tar.Header{Name: manifest.SignatureName}, make([]byte, maxSignature+1))
			_ = tw.Close()
		}, CodeInvalid},
		{"signature link", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			goodManifest(tw)
			add(t, tw, &tar.Header{Name: manifest.SignatureName, Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, nil)
			_ = tw.Close()
		}, CodeInvalid},
		{"signature in format 1", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			m := baseManifest()
			m.FormatVersion = 1
			m.Files = []manifest.Artifact{artifact("RESTORE.md", doc)}
			b, err := m.Encode()
			if err != nil {
				t.Fatal(err)
			}
			add(t, tw, &tar.Header{Name: manifest.FileName}, b)
			add(t, tw, &tar.Header{Name: manifest.SignatureName}, []byte("sig"))
			_ = tw.Close()
		}, CodeInvalid},
		{"future format", 0, nil, func(tw *tar.Writer, _ io.Writer) {
			good(tw)
			add(t, tw, &tar.Header{Name: manifest.FileName}, []byte(fmt.Sprintf("format_version: %d\nsomething_new: true\n", manifest.FormatVersion+1)))
			_ = tw.Close()
		}, manifest.CodeUnsupportedFormat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			window := tt.window
			if window == 0 {
				window = WindowSize
			}
			lim := small
			if tt.lim != nil {
				tt.lim(&lim)
			}
			data := craft(t, id, window, tt.build)
			_, staging, err := extract(t, data, []age.Identity{id}, lim)
			code(t, err, tt.want)
			_, err = Check(bytes.NewReader(data), []age.Identity{id}, staging, lim)
			code(t, err, tt.want)
			if entries, _ := os.ReadDir(staging); len(entries) != 0 {
				t.Error("staging was not removed")
			}
		})
	}
}

func TestSignedArchive(t *testing.T) {
	id := newIdentity(t)
	target := filepath.Join(t.TempDir(), "app.slopack")
	w, err := Create(target, []age.Recipient{id.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	var signed []byte
	w.Sign = func(b []byte) ([]byte, error) { signed = b; return []byte("signature"), nil }
	if err := w.Close(baseManifest()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	x, _, err := extract(t, data, []age.Identity{id}, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = x.Remove() }()
	if !bytes.Equal(x.ManifestData, signed) || string(x.Signature) != "signature" {
		t.Errorf("manifest %q, signature %q", x.ManifestData, x.Signature)
	}
	staging := t.TempDir()
	checked, err := Check(bytes.NewReader(data), []age.Identity{id}, staging, DefaultLimits())
	if err != nil || checked.Dir != "" || !bytes.Equal(checked.ManifestData, signed) || !bytes.Equal(checked.Signature, x.Signature) {
		t.Fatalf("check signed archive: %+v, %v", checked, err)
	}
	if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
		t.Fatalf("check left staging files: %v, %v", entries, err)
	}

	w, err = Create(filepath.Join(t.TempDir(), "failed.slopack"), []age.Recipient{id.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	w.Sign = func([]byte) ([]byte, error) { return nil, errors.New("no key") }
	if err := w.Close(baseManifest()); err == nil {
		t.Error("an archive was published without its signature")
	}
}

func TestCraftedValidArchive(t *testing.T) {
	id := newIdentity(t)
	data := craft(t, id, WindowSize, func(tw *tar.Writer, _ io.Writer) {
		add(t, tw, &tar.Header{Name: "RESTORE.md.part-000000"}, []byte("hello"))
		add(t, tw, &tar.Header{Name: manifest.FileName}, manifestFor(t, artifact("RESTORE.md", []byte("hello"))))
		_ = tw.Close()
	})
	x, _, err := extract(t, data, []age.Identity{id}, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	_ = x.Remove()
}

func private(t *testing.T, path string) {
	t.Helper()
	if ok, err := platform.IsPrivate(path); !ok || err != nil {
		t.Errorf("%s is not private: %v", path, err)
	}
}

// Both outer artifact hashes match the manifest even in the negative
// cases. The inner tree must independently agree with its inventory.
func TestInventoriesCheckedWithoutStaging(t *testing.T) {
	id := newIdentity(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "asset"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	var tree bytes.Buffer
	if _, err := platform.WriteTree(t.Context(), dir, []string{"asset"}, nil, &tree); err != nil {
		t.Fatal(err)
	}
	good := []byte(fmt.Sprintf("{\"path\":\"asset\",\"type\":\"file\",\"size\":4,\"sha256\":\"%x\"}\n", sha256.Sum256([]byte("data"))))
	for _, tc := range []struct {
		name  string
		index []byte
		ok    bool
	}{
		{"valid", good, true},
		{"absent", nil, false},
		{"missing tree", good, false},
		{"truncated tree", good, false},
		{"empty", []byte{}, false},
		{"wrong path", bytes.Replace(good, []byte("asset"), []byte("other"), 1), false},
		{"wrong hash", bytes.Replace(good, []byte(fmt.Sprintf("%x", sha256.Sum256([]byte("data")))), []byte(strings.Repeat("0", 64)), 1), false},
		{"duplicate", bytes.Repeat(good, 2), false},
		{"malformed", []byte("not json"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := craft(t, id, WindowSize, func(tw *tar.Writer, _ io.Writer) {
				m := baseManifest()
				r := manifest.Resource{ID: "source:worktree", Kind: domain.KindSource, AdapterID: "source.filesystem", AdapterVersion: "0.1.0", PayloadVersion: 2, Required: true}
				put := func(name string, b []byte) {
					p := "resources/source-worktree/" + name
					add(t, tw, &tar.Header{Name: p + ".part-000000"}, b)
					r.Artifacts = append(r.Artifacts, artifact(p, b))
				}
				switch tc.name {
				case "missing tree":
				case "truncated tree":
					put("files.tar", tree.Bytes()[:tree.Len()-512])
				default:
					put("files.tar", tree.Bytes())
				}
				if tc.index != nil {
					put(platform.InventoryName, tc.index)
				}
				m.Resources = []manifest.Resource{r}
				b, err := m.Encode()
				if err != nil {
					t.Fatal(err)
				}
				add(t, tw, &tar.Header{Name: manifest.FileName}, b)
				if err := tw.Close(); err != nil {
					t.Fatal(err)
				}
			})
			for _, read := range []func(io.Reader, []age.Identity, string, Limits) (*Extracted, error){Check, Extract} {
				parent := t.TempDir()
				x, err := read(bytes.NewReader(data), []age.Identity{id}, parent, DefaultLimits())
				if tc.ok {
					if err != nil {
						t.Fatal(err)
					}
					if x.Dir != "" {
						if err := x.Remove(); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					code(t, err, CodeInvalid)
				}
				if entries, err := os.ReadDir(parent); err != nil || len(entries) > 0 {
					t.Fatal("staging leaked", err, entries)
				}
			}
		})
	}
}
