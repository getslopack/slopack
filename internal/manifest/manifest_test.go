package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/domain"
)

const sum = "0000000000000000000000000000000000000000000000000000000000000000"

func valid() *Manifest {
	return &Manifest{
		FormatVersion: FormatVersion,
		SnapshotID:    "f322df5e-1111-4444-8888-6f047323e07b",
		CreatedAt:     "2026-12-14T00:00:00Z",
		Producer:      Producer{Name: "slopack", Version: "0.0.0"},
		Project:       Project{Name: "app", Platform: Platform{OS: "linux", Architecture: "amd64"}},
		Files:         []Artifact{{Path: "RESTORE.md", SizeBytes: 1, SHA256: sum}},
		Resources: []Resource{
			{ID: "database:main", Kind: domain.KindDatabase, AdapterID: "db.postgresql", AdapterVersion: "1.0.0",
				PayloadVersion: 1, Required: true,
				Artifacts: []Artifact{{Path: "resources/database-main/app.dump", SizeBytes: 4, SHA256: sum, Sensitive: true}}},
			{ID: "runtime:main", Kind: domain.KindRuntime, AdapterID: "runtime.compose", AdapterVersion: "1.0.0",
				PayloadVersion: 1, Required: true, DependsOn: []domain.ResourceID{"database:main"}},
		},
	}
}

func wantCode(t *testing.T, err error, c domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != c {
		t.Fatalf("error = %v, want %s", err, c)
	}
}

func TestEncodeParseRoundTrip(t *testing.T) {
	m := valid()
	type pgMeta struct {
		ServerVersion string `yaml:"server_version"`
	}
	if err := m.Resources[0].AdapterMetadata.Set(pgMeta{ServerVersion: "17"}); err != nil {
		t.Fatal(err)
	}
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, b)
	}
	var meta pgMeta
	if err := got.Resources[0].AdapterMetadata.Decode(&meta); err != nil || meta.ServerVersion != "17" {
		t.Fatalf("metadata = %+v, %v", meta, err)
	}
	if len(got.Artifacts()) != 2 || !got.Artifacts()[1].Sensitive {
		t.Fatalf("artifacts = %+v", got.Artifacts())
	}
	if !got.Resources[1].AdapterMetadata.IsZero() || strings.Count(string(b), "adapter_metadata") != 1 {
		t.Errorf("empty metadata should be omitted:\n%s", b)
	}
}

func TestParseRejects(t *testing.T) {
	b, err := valid().Encode()
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	tests := map[string]struct {
		doc  string
		code domain.Code
	}{
		"unknown field":   {doc + "extra: 1\n", CodeInvalid},
		"newer format":    {strings.Replace(doc, "format_version: 2", "format_version: 3", 1) + "extra: 1\n", CodeUnsupportedFormat},
		"older format":    {strings.Replace(doc, "format_version: 2", "format_version: 0", 1), CodeUnsupportedFormat},
		"missing format":  {strings.Replace(doc, "format_version: 2\n", "", 1), CodeUnsupportedFormat},
		"text format":     {strings.Replace(doc, "format_version: 2", "format_version: one", 1), CodeUnsupportedFormat},
		"two documents":   {doc + "---\n" + doc, CodeInvalid},
		"alias":           {"format_version: &v 1\nsnapshot_id: *v\n", CodeInvalid},
		"not yaml at all": {"\x00\x01", CodeInvalid},
	}
	for name, tt := range tests {
		_, err := Parse([]byte(tt.doc))
		var de *domain.Error
		if !errors.As(err, &de) || de.Code != tt.code {
			t.Errorf("%s: error = %v, want %s", name, err, tt.code)
		}
	}
}

func bound() *Manifest {
	m := valid()
	m.Project.Platform.OS = "windows"
	m.Project.RestorePlatforms = &RestorePlatforms{
		OS:      []string{"windows"},
		Reasons: []PlatformReason{{Code: "snapshot.declared_platform", Message: ".slopack.yaml lists windows"}},
	}
	return m
}

func TestRestorePlatforms(t *testing.T) {
	b, err := bound().Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil || got.Project.RestorePlatforms == nil || got.Project.RestorePlatforms.OS[0] != "windows" {
		t.Fatalf("Parse = %+v, %v\n%s", got, err, b)
	}
	if b, _ := valid().Encode(); strings.Contains(string(b), "restore_platforms") {
		t.Errorf("an archive for any system lists restore_platforms:\n%s", b)
	}

	tests := map[string]func(*RestorePlatforms){
		"no systems":       func(rp *RestorePlatforms) { rp.OS = nil },
		"every system":     func(rp *RestorePlatforms) { rp.OS = domain.OperatingSystems },
		"not where taken":  func(rp *RestorePlatforms) { rp.OS = []string{"linux"} },
		"unsorted":         func(rp *RestorePlatforms) { rp.OS = []string{"windows", "linux"} },
		"twice":            func(rp *RestorePlatforms) { rp.OS = []string{"windows", "windows"} },
		"unknown system":   func(rp *RestorePlatforms) { rp.OS = []string{"plan9", "windows"} },
		"no reasons":       func(rp *RestorePlatforms) { rp.Reasons = nil },
		"too many reasons": func(rp *RestorePlatforms) { rp.Reasons = slices.Repeat(rp.Reasons, MaxReasons+1) },
		"negative omitted": func(rp *RestorePlatforms) { rp.Omitted = -1 },
		"no code":          func(rp *RestorePlatforms) { rp.Reasons[0].Code = "" },
		"no message":       func(rp *RestorePlatforms) { rp.Reasons[0].Message = "" },
		"escape":           func(rp *RestorePlatforms) { rp.Reasons[0].Message = "a\x1b[2Jb" },
		"not utf-8":        func(rp *RestorePlatforms) { rp.Reasons[0].Message = "a\xffb" },
	}
	for name, change := range tests {
		m := bound()
		change(m.Project.RestorePlatforms)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate accepted the manifest", name)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
}

func quiesced() *Manifest {
	m := valid()
	m.Consistency = &Consistency{Mode: ConsistencyQuiesced, StartedAt: "2026-12-14T00:00:01.5Z", EndedAt: "2026-12-14T00:00:03Z",
		Runtimes:       []QuiescedRuntime{{Resource: "runtime:main", Method: "docker compose stop", Stopped: []string{"web"}, Running: []string{"db"}}},
		UnknownWriters: []string{`service "db" publishes ports`}, Resumed: true}
	return m
}

func TestConsistency(t *testing.T) {
	b, err := quiesced().Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil || got.Consistency == nil || got.Consistency.Runtimes[0].Stopped[0] != "web" || !got.Consistency.Resumed {
		t.Fatalf("Parse = %+v, %v\n%s", got, err, b)
	}
	live := valid()
	live.Consistency = &Consistency{Mode: ConsistencyLive}
	if err := live.Validate(); err != nil {
		t.Fatal(err)
	}

	tests := map[string]func(*Manifest){
		"unknown mode":     func(m *Manifest) { m.Consistency.Mode = "frozen" },
		"live interval":    func(m *Manifest) { m.Consistency.Mode = ConsistencyLive },
		"no interval":      func(m *Manifest) { m.Consistency.EndedAt = "" },
		"local time":       func(m *Manifest) { m.Consistency.StartedAt = "2026-12-14T05:00:01+05:00" },
		"no runtimes":      func(m *Manifest) { m.Consistency.Runtimes = nil },
		"not a runtime":    func(m *Manifest) { m.Consistency.Runtimes[0].Resource = "database:main" },
		"unknown resource": func(m *Manifest) { m.Consistency.Runtimes[0].Resource = "runtime:other" },
		"no method":        func(m *Manifest) { m.Consistency.Runtimes[0].Method = "" },
		"escape":           func(m *Manifest) { m.Consistency.UnknownWriters[0] = "a\x1b[2Jb" },
		"empty service":    func(m *Manifest) { m.Consistency.Runtimes[0].Stopped = []string{""} },
		"format 1":         func(m *Manifest) { m.FormatVersion = 1 },
	}
	for name, change := range tests {
		m := quiesced()
		change(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate accepted the manifest", name)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
}

func modeled() *Manifest {
	m := valid()
	m.Resources[0].Engine = &domain.Engine{Name: "postgresql", Version: "17.2"}
	m.Resources[1].Environment = &domain.Environment{
		Toolchains:      []domain.Toolchain{{Name: "node", Version: "20.11.1", Source: ".nvmrc"}},
		PackageManagers: []domain.PackageManager{{Name: "pnpm", Lockfile: "web/pnpm-lock.yaml"}},
		Images:          []domain.Image{{Service: "db", Reference: "postgres:17-alpine"}},
		Dependencies:    domain.DependenciesOffline,
	}
	m.Bindings = []domain.Binding{{Consumer: "runtime:main", Variable: "DATABASE_URL", Service: "database:main", Database: "app"}}
	m.Secrets = []domain.SecretVariable{
		{Name: "DATABASE_URL", File: ".env", Class: domain.SecretBinding},
		{Name: "STRIPE_SECRET_KEY", File: ".env", Class: domain.SecretExternal},
		{File: "config/master.key", Class: domain.SecretExternal},
	}
	return m
}

func TestModel(t *testing.T) {
	if err := modeled().Validate(); err != nil {
		t.Fatal(err)
	}
	env := func(m *Manifest) *domain.Environment { return m.Resources[1].Environment }
	tests := map[string]func(*Manifest){
		"format 1":                func(m *Manifest) { m.FormatVersion = 1 },
		"environment of database": func(m *Manifest) { m.Resources[0].Environment = env(m) },
		"engine of runtime":       func(m *Manifest) { m.Resources[1].Engine = m.Resources[0].Engine },
		"engine without version":  func(m *Manifest) { m.Resources[0].Engine.Version = "" },
		"no dependencies mode":    func(m *Manifest) { env(m).Dependencies = "" },
		"toolchain no version":    func(m *Manifest) { env(m).Toolchains[0].Version = "" },
		"source outside":          func(m *Manifest) { env(m).Toolchains[0].Source = "../.nvmrc" },
		"absolute lock file":      func(m *Manifest) { env(m).PackageManagers[0].Lockfile = "/etc/passwd" },
		"image without service":   func(m *Manifest) { env(m).Images[0].Service = "" },
		"consumer not a runtime":  func(m *Manifest) { m.Bindings[0].Consumer = "database:main" },
		"unknown service":         func(m *Manifest) { m.Bindings[0].Service = "database:other" },
		"bad variable":            func(m *Manifest) { m.Bindings[0].Variable = "DATABASE-URL" },
		"binding twice":           func(m *Manifest) { m.Bindings = append(m.Bindings, m.Bindings[0]) },
		"secret outside":          func(m *Manifest) { m.Secrets[1].File = "../.env" },
		"unknown class":           func(m *Manifest) { m.Secrets[1].Class = "password" },
		"bad secret name":         func(m *Manifest) { m.Secrets[1].Name = "STRIPE-KEY" },
		"unbound binding":         func(m *Manifest) { m.Secrets[1].Class = domain.SecretBinding },
		"secret twice":            func(m *Manifest) { m.Secrets = append(m.Secrets, m.Secrets[1]) },
		"opaque not external":     func(m *Manifest) { m.Secrets[2].Class = domain.SecretData },
		"opaque and named":        func(m *Manifest) { m.Secrets[2].File = ".env" },
		"secrets in format 1": func(m *Manifest) {
			m.FormatVersion, m.Bindings = 1, nil
			m.Resources[0].Engine, m.Resources[1].Environment = nil, nil
			m.Secrets = m.Secrets[2:]
		},
	}
	for name, change := range tests {
		m := modeled()
		change(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate accepted the manifest", name)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
}

func TestValidate(t *testing.T) {
	tests := map[string]func(*Manifest){
		"snapshot id":       func(m *Manifest) { m.SnapshotID = "F322DF5E-1111-4444-8888-6F047323E07B" },
		"local time":        func(m *Manifest) { m.CreatedAt = "2026-12-14T05:00:00+05:00" },
		"no producer":       func(m *Manifest) { m.Producer.Version = "" },
		"no platform":       func(m *Manifest) { m.Project.Platform.OS = "" },
		"traversal":         func(m *Manifest) { m.Files[0].Path = "../RESTORE.md" },
		"absolute":          func(m *Manifest) { m.Files[0].Path = "/etc/passwd" },
		"reserved":          func(m *Manifest) { m.Files[0].Path = FileName },
		"long component":    func(m *Manifest) { m.Files[0].Path = strings.Repeat("a", 117) },
		"long path":         func(m *Manifest) { m.Files[0].Path = strings.Repeat("a/", 250) + "b" },
		"bad hash":          func(m *Manifest) { m.Files[0].SHA256 = strings.ToUpper(sum[:63]) + "A" },
		"negative size":     func(m *Manifest) { m.Files[0].SizeBytes = -1 },
		"file in resources": func(m *Manifest) { m.Files[0].Path = "resources/x/RESTORE.md" },
		"duplicate by case": func(m *Manifest) { m.Files = append(m.Files, Artifact{Path: "restore.md", SHA256: sum}) },
		"outside resources": func(m *Manifest) { m.Resources[0].Artifacts[0].Path = "app.dump" },
		"no namespace":      func(m *Manifest) { m.Resources[0].Artifacts[0].Path = "resources/app.dump" },
		"shared namespace": func(m *Manifest) {
			m.Resources[1].Artifacts = []Artifact{{Path: "resources/database-main/c", SHA256: sum}}
		},
		"bad resource id":     func(m *Manifest) { m.Resources[0].ID = "storage:main" },
		"no payload version":  func(m *Manifest) { m.Resources[0].PayloadVersion = 0 },
		"missing dependency":  func(m *Manifest) { m.Resources[1].DependsOn = []domain.ResourceID{"database:other"} },
		"dependency cycle":    func(m *Manifest) { m.Resources[0].DependsOn = []domain.ResourceID{"runtime:main"} },
		"duplicate resources": func(m *Manifest) { m.Resources[1] = m.Resources[0]; m.Resources[1].Artifacts = nil },
		"empty action":        func(m *Manifest) { m.ManualActions = []ManualAction{{Code: "x.y"}} },
		"action on two lines": func(m *Manifest) { m.ManualActions = []ManualAction{{Message: "a\nb"}} },
		"action in format 1": func(m *Manifest) {
			m.FormatVersion = 1
			m.ManualActions = []ManualAction{{Message: "copy the uploads by hand"}}
		},
		"bad check": func(m *Manifest) { m.Checks = []domain.Check{{Type: domain.CheckHTTP, Service: "web"}} },
		"check in format 1": func(m *Manifest) {
			m.FormatVersion = 1
			m.Checks = []domain.Check{{Type: domain.CheckExec, Service: "web", Command: []string{"true"}}}
		},
		"check of another resource": func(m *Manifest) {
			m.Checks = []domain.Check{{Type: domain.CheckSQL, Resource: "database:other", Query: "select 1"}}
		},
	}
	for name, change := range tests {
		m := valid()
		change(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate accepted the manifest", name)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	m := valid()
	m.Checks = []domain.Check{{Type: domain.CheckSQL, Resource: "database:main", Query: "select 1", Expected: "1"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestReadsEveryFormatVersion parses a manifest of each format_version a
// release wrote. A new format version adds its file; none is ever removed.
// The current version must also encode to the same bytes, so that its
// schema cannot change without a new version.
func TestReadsEveryFormatVersion(t *testing.T) {
	files, err := filepath.Glob("testdata/format-*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden manifests: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Parse(b)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if f != fmt.Sprintf("testdata/format-%d.yaml", FormatVersion) {
			continue
		}
		again, err := m.Encode()
		if err != nil || !bytes.Equal(again, b) {
			t.Errorf("%s encodes differently:\n%s", f, again)
		}
	}
	if _, err := os.Stat(fmt.Sprintf("testdata/format-%d.yaml", FormatVersion)); err != nil {
		t.Errorf("no golden manifest for the current format: %v", err)
	}
}

func TestMySQLPayloadIntegrity(t *testing.T) {
	for _, engine := range []string{"db.mysql", "db.mariadb"} {
		m := valid()
		r := &m.Resources[0]
		r.AdapterID = engine
		r.Artifacts[0].Path = "resources/database-main/server.sql"
		if err := r.AdapterMetadata.Set(map[string]string{"engine": engine, "dump_sha256": sum, "catalog_sha256": sum}); err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		d := r.Artifacts[0]
		bad := []Artifact{d, d, d, d}
		bad[0].Path = "resources/database-main/sub/server.sql"
		bad[1].SizeBytes = 0
		bad[2].Sensitive = false
		bad[3].SHA256 = strings.Repeat("a", 64)
		for _, data := range [][]Artifact{nil, {d, d}, bad[:1], bad[1:2], bad[2:3], bad[3:]} {
			r.Artifacts = data
			if err := m.Validate(); err == nil {
				t.Errorf("%s accepted %+v", engine, data)
			}
		}
	}
}
