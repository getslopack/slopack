package manifest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/yamlstrict"
)

const (
	CodeInvalid           domain.Code = "manifest.invalid"
	CodeUnsupportedFormat domain.Code = "manifest.unsupported_format"

	// FormatVersion is the archive format this build writes. It reads every
	// version from MinFormatVersion to this one.
	FormatVersion    = 2
	MinFormatVersion = 1
	// FileName is the manifest entry, the last in the archive but for its
	// signature.
	FileName = "manifest.yaml"
	// SignatureName is the entry of the manifest's signature, which only
	// follows the manifest, from format_version 2.
	SignatureName = "manifest.sig"
	// MaxSize bounds the manifest.
	MaxSize = 16 << 20
	// PartSuffixLen is the length of ".part-000000", appended to every
	// artifact path to name its tar entries.
	PartSuffixLen = len(".part-000000")
	// MaxReasons bounds the reasons kept for restore_platforms.
	MaxReasons = 20
)

type Manifest struct {
	FormatVersion int        `yaml:"format_version"`
	SnapshotID    string     `yaml:"snapshot_id"`
	CreatedAt     string     `yaml:"created_at"`
	Producer      Producer   `yaml:"producer"`
	Project       Project    `yaml:"project"`
	Files         []Artifact `yaml:"files"`
	Resources     []Resource `yaml:"resources"`
	// ManualActions are what the snapshot could not keep, which a restore
	// leaves to a person. Format version 2 added them.
	ManualActions []ManualAction `yaml:"manual_actions,omitempty"`
	// Consistency records how the data was captured. Format version 2 added it.
	Consistency *Consistency `yaml:"consistency,omitempty"`
	// Bindings are the variables through which runtimes reach services.
	// Format version 2 added them.
	Bindings []domain.Binding `yaml:"bindings,omitempty"`
	// Secrets are the variables of the secret files, without values.
	Secrets []domain.SecretVariable `yaml:"secrets,omitempty"`
	// Checks are the application checks of the project's config, which
	// verify --level application runs.
	Checks []domain.Check `yaml:"checks,omitempty"`
}

const (
	ConsistencyLive     = "live"
	ConsistencyQuiesced = "quiesced"
)

// Consistency is live, with services running, or quiesced, with the writers
// stopped while the data was captured.
type Consistency struct {
	Mode string `yaml:"mode"`
	// StartedAt and EndedAt bound a quiesced capture: the writers were
	// stopped from the first to the second, RFC 3339 times in UTC.
	StartedAt string            `yaml:"started_at,omitempty"`
	EndedAt   string            `yaml:"ended_at,omitempty"`
	Runtimes  []QuiescedRuntime `yaml:"runtimes,omitempty"`
	// UnknownWriters are what may have written during a quiesced capture.
	UnknownWriters []string `yaml:"unknown_writers,omitempty"`
	// Resumed reports whether every stopped writer was started again.
	Resumed bool `yaml:"resumed,omitempty"`
}

// QuiescedRuntime is how a runtime's writers were stopped.
type QuiescedRuntime struct {
	Resource domain.ResourceID `yaml:"resource"`
	Method   string            `yaml:"method"`
	Stopped  []string          `yaml:"stopped,omitempty"`
	Running  []string          `yaml:"running,omitempty"`
}

// ManualAction is something the snapshot could not keep, such as data a
// service holds outside the archive.
type ManualAction struct {
	Resource domain.ResourceID `yaml:"resource,omitempty"`
	Code     domain.Code       `yaml:"code,omitempty"`
	Message  string            `yaml:"message"`
}

type Producer struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type Project struct {
	Name     string   `yaml:"name"`
	Platform Platform `yaml:"platform"`
	// RestorePlatforms, if set, limits the systems the archive can be
	// restored on.
	RestorePlatforms *RestorePlatforms `yaml:"restore_platforms,omitempty"`
}

type RestorePlatforms struct {
	// OS are the systems, sorted; the one the snapshot was taken on is one.
	OS      []string         `yaml:"os"`
	Reasons []PlatformReason `yaml:"reasons"`
	// Omitted counts reasons left out to bound the manifest.
	Omitted int `yaml:"omitted"`
}

// PlatformReason is why an archive cannot be restored on some systems.
type PlatformReason struct {
	Code    domain.Code `yaml:"code"`
	Message string      `yaml:"message"`
}

type Platform struct {
	OS           string `yaml:"os"`
	Architecture string `yaml:"architecture"`
}

type Resource struct {
	ID              domain.ResourceID   `yaml:"id"`
	Kind            domain.Kind         `yaml:"kind"`
	AdapterID       string              `yaml:"adapter_id"`
	AdapterVersion  string              `yaml:"adapter_version"`
	PayloadVersion  int                 `yaml:"payload_version"`
	Required        bool                `yaml:"required"`
	DependsOn       []domain.ResourceID `yaml:"depends_on"`
	Artifacts       []Artifact          `yaml:"artifacts"`
	AdapterMetadata Metadata            `yaml:"adapter_metadata,omitempty"`
	// Environment and Engine are readable by every adapter, unlike
	// AdapterMetadata. Format version 2 added them.
	Environment *domain.Environment `yaml:"environment,omitempty"`
	Engine      *domain.Engine      `yaml:"engine,omitempty"`
}

// TreeName identifies the inner tar by its payload contract, even if an
// incomplete archive has omitted the artifact altogether.
func (r Resource) TreeName() string {
	switch r.AdapterID {
	case "source.filesystem", "secrets.files":
		return "files.tar"
	case "storage.docker-volume":
		return "volume.tar"
	}
	return ""
}

// Artifact is one file in the archive. It is stored as consecutive tar
// entries named Path plus ".part-NNNNNN"; see docs/archive-format.md.
type Artifact struct {
	Path      string `yaml:"path"`
	SizeBytes int64  `yaml:"size_bytes"`
	SHA256    string `yaml:"sha256"`
	Sensitive bool   `yaml:"sensitive"`
}

// Metadata is an adapter's own data, versioned by its payload_version.
type Metadata struct {
	node yaml.Node
}

func (m *Metadata) UnmarshalYAML(n *yaml.Node) error {
	m.node = *n
	return nil
}

func (m Metadata) MarshalYAML() (any, error) { return &m.node, nil }

func (m Metadata) IsZero() bool { return m.node.Kind == 0 }

// Set encodes v as the adapter metadata.
func (m *Metadata) Set(v any) error {
	return m.node.Encode(v)
}

// Decode strictly decodes the metadata into v.
func (m Metadata) Decode(v any) error {
	if m.IsZero() {
		return nil
	}
	b, err := yaml.Marshal(&m.node)
	if err != nil {
		return err
	}
	return yamlstrict.Decode(b, MaxSize, v)
}

func invalid(format string, args ...any) error {
	return &domain.Error{Code: CodeInvalid, Message: fmt.Sprintf(format, args...)}
}

// Parse decodes and validates a manifest. An unknown format_version is
// reported before the schema is checked, because a newer schema is expected
// to differ.
func Parse(data []byte) (*Manifest, error) {
	var doc yaml.Node
	if err := yamlstrict.Decode(data, MaxSize, &doc); err != nil {
		return nil, invalid("%v", err)
	}
	if v, ok := formatVersion(&doc).(int); !ok || v < MinFormatVersion || v > FormatVersion {
		return nil, &domain.Error{Code: CodeUnsupportedFormat, Message: fmt.Sprintf(
			"archive format_version %v is not supported; this slopack reads format_version %d to %d",
			formatVersion(&doc), MinFormatVersion, FormatVersion)}
	}
	var m Manifest
	if err := yamlstrict.Decode(data, MaxSize, &m); err != nil {
		return nil, invalid("%v", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func formatVersion(doc *yaml.Node) any {
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == "format_version" {
				var v int
				if err := root.Content[i+1].Decode(&v); err != nil {
					return root.Content[i+1].Value
				}
				return v
			}
		}
	}
	return "missing"
}

// Encode returns the manifest as YAML after validating it.
func (m *Manifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return yaml.Marshal(m)
}

var (
	component = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
	uuid      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ValidPath reports whether path can name an artifact: its part entries must
// satisfy the tar naming rules, and it must not collide with the manifest.
func ValidPath(path string) error {
	if path == FileName || path == SignatureName {
		return invalid("artifact path %q is reserved", path)
	}
	entry := path + ".part-000000"
	if len(entry) > 512 {
		return invalid("artifact path %q is too long", path)
	}
	for _, c := range strings.Split(entry, "/") {
		if !component.MatchString(c) {
			return invalid("artifact path %q breaks the naming rules", path)
		}
	}
	return nil
}

// Artifacts returns every artifact: files first, then resource artifacts in order.
func (m *Manifest) Artifacts() []Artifact {
	out := append([]Artifact{}, m.Files...)
	for _, r := range m.Resources {
		out = append(out, r.Artifacts...)
	}
	return out
}

func (m *Manifest) Validate() error {
	if m.FormatVersion < MinFormatVersion || m.FormatVersion > FormatVersion {
		return invalid("format_version must be %d to %d", MinFormatVersion, FormatVersion)
	}
	if m.FormatVersion < 2 && len(m.ManualActions) > 0 {
		return invalid("manual_actions needs format_version 2")
	}
	if m.FormatVersion < 2 && len(m.Checks) > 0 {
		return invalid("checks needs format_version 2")
	}
	for i, c := range m.Checks {
		if err := c.Validate(); err != nil {
			return invalid("checks[%d]: %v", i, err)
		}
		if c.Type == domain.CheckSQL && !slices.ContainsFunc(m.Resources, func(r Resource) bool { return r.ID == c.Resource }) {
			return invalid("checks[%d]: resource %s is not in the manifest", i, c.Resource)
		}
	}
	for _, a := range m.ManualActions {
		optional := func(s string) bool { return s == "" || printable(s) }
		if !printable(a.Message) || !optional(string(a.Code)) || !optional(string(a.Resource)) {
			return invalid("manual_actions: every action needs a printable message")
		}
	}
	if c := m.Consistency; c != nil {
		if err := c.validate(m.FormatVersion, func(id domain.ResourceID) bool {
			return slices.ContainsFunc(m.Resources, func(r Resource) bool { return r.ID == id && r.Kind == domain.KindRuntime })
		}); err != nil {
			return err
		}
	}
	if !uuid.MatchString(m.SnapshotID) {
		return invalid("snapshot_id must be a lowercase UUID")
	}
	if t, err := time.Parse(time.RFC3339, m.CreatedAt); err != nil || t.Location() != time.UTC {
		return invalid("created_at must be an RFC 3339 time in UTC")
	}
	if m.Producer.Name == "" || m.Producer.Version == "" {
		return invalid("producer name and version are required")
	}
	if m.Project.Name == "" || m.Project.Platform.OS == "" || m.Project.Platform.Architecture == "" {
		return invalid("project name and platform are required")
	}
	if rp := m.Project.RestorePlatforms; rp != nil {
		if err := rp.validate(m.Project.Platform.OS); err != nil {
			return err
		}
	}

	seen := map[string]bool{}
	check := func(a Artifact) error {
		if err := ValidPath(a.Path); err != nil {
			return err
		}
		key := strings.ToLower(a.Path)
		if seen[key] {
			return invalid("artifact %q is listed twice", a.Path)
		}
		seen[key] = true
		if a.SizeBytes < 0 || !sha256Hex.MatchString(a.SHA256) {
			return invalid("artifact %q needs a size and a lowercase SHA-256", a.Path)
		}
		return nil
	}
	for _, f := range m.Files {
		if err := check(f); err != nil {
			return err
		}
		if strings.HasPrefix(f.Path, "resources/") {
			return invalid("file %q must not be under resources/", f.Path)
		}
	}

	resources := make([]domain.Resource, 0, len(m.Resources))
	namespaces := map[string]domain.ResourceID{}
	for _, r := range m.Resources {
		res := domain.Resource{ID: r.ID, Kind: r.Kind, AdapterID: r.AdapterID, Required: r.Required, DependsOn: r.DependsOn}
		if err := res.Validate(); err != nil {
			return invalid("%v", err)
		}
		if r.AdapterVersion == "" || r.PayloadVersion < 1 {
			return invalid("%s: adapter_version and payload_version are required", r.ID)
		}
		// Integrity verification also runs without an adapter registry. A
		// database with no SQL payload must never pass that level.
		if (r.AdapterID == "db.mysql" || r.AdapterID == "db.mariadb") && r.PayloadVersion == 1 {
			var meta struct {
				Dump   string `yaml:"dump_sha256"`
				Engine string `yaml:"engine"`
			}
			if len(r.Artifacts) != 1 || r.Kind != domain.KindDatabase || r.AdapterMetadata.IsZero() || r.AdapterMetadata.node.Decode(&meta) != nil {
				return invalid("%s: missing database dump or metadata", r.ID)
			}
			dump := r.Artifacts[0]
			if strings.Count(dump.Path, "/") != 2 || !strings.HasSuffix(dump.Path, "/server.sql") || dump.SizeBytes == 0 || !dump.Sensitive ||
				meta.Engine != r.AdapterID || meta.Dump != dump.SHA256 {
				return invalid("%s: invalid database dump or digest", r.ID)
			}
		}
		resources = append(resources, res)
		for _, a := range r.Artifacts {
			if err := check(a); err != nil {
				return err
			}
			ns, _, ok := strings.Cut(strings.TrimPrefix(a.Path, "resources/"), "/")
			if !strings.HasPrefix(a.Path, "resources/") || !ok {
				return invalid("%s: artifact %q must be under resources/<namespace>/", r.ID, a.Path)
			}
			key := strings.ToLower(ns)
			if owner, taken := namespaces[key]; taken && owner != r.ID {
				return invalid("%s: namespace %q belongs to %s", r.ID, ns, owner)
			}
			namespaces[key] = r.ID
		}
	}
	if _, err := domain.NewGraph(resources); err != nil {
		return invalid("%v", err)
	}
	return m.validateModel()
}

func (c *Consistency) validate(format int, runtime func(domain.ResourceID) bool) error {
	utc := func(s string) bool {
		t, err := time.Parse(time.RFC3339Nano, s)
		return err == nil && t.Location() == time.UTC
	}
	all := func(list []string) bool {
		return !slices.ContainsFunc(list, func(s string) bool { return !printable(s) })
	}
	switch {
	case format < 2:
		return invalid("consistency needs format_version 2")
	case c.Mode == ConsistencyLive && (c.StartedAt != "" || c.EndedAt != "" || len(c.Runtimes) > 0 || len(c.UnknownWriters) > 0 || c.Resumed):
		return invalid("consistency: a live snapshot records only its mode")
	case c.Mode == ConsistencyQuiesced && (!utc(c.StartedAt) || !utc(c.EndedAt) || len(c.Runtimes) == 0):
		return invalid("consistency: a quiesced snapshot needs its interval and runtimes")
	case c.Mode != ConsistencyLive && c.Mode != ConsistencyQuiesced:
		return invalid("consistency: mode must be %s or %s", ConsistencyLive, ConsistencyQuiesced)
	case !all(c.UnknownWriters):
		return invalid("consistency: unknown writers must be printable")
	}
	for _, r := range c.Runtimes {
		if !runtime(r.Resource) || !printable(r.Method) || !all(r.Stopped) || !all(r.Running) {
			return invalid("consistency: every runtime needs a runtime resource of the manifest, a method, and printable service names")
		}
	}
	return nil
}

func (rp *RestorePlatforms) validate(taken string) error {
	if len(rp.OS) == 0 || len(rp.OS) == len(domain.OperatingSystems) || !slices.IsSorted(rp.OS) || !slices.Contains(rp.OS, taken) {
		return invalid("restore_platforms.os must be a sorted list of some systems, including %s, where the snapshot was taken", taken)
	}
	for i, os := range rp.OS {
		if !slices.Contains(domain.OperatingSystems, os) || i > 0 && rp.OS[i-1] == os {
			return invalid("restore_platforms.os: %q is not a known system or is listed twice", os)
		}
	}
	if len(rp.Reasons) == 0 || len(rp.Reasons) > MaxReasons || rp.Omitted < 0 {
		return invalid("restore_platforms needs 1 to %d reasons and a count of the others", MaxReasons)
	}
	for _, r := range rp.Reasons {
		if r.Code == "" || !printable(r.Message) {
			return invalid("restore_platforms: every reason needs a code and a printable message")
		}
	}
	return nil
}

// printable reports whether s is non-empty UTF-8 text on one line.
func printable(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateModel checks the environments, engines, and bindings, which
// format version 2 added.
func (m *Manifest) validateModel() error {
	kinds := map[domain.ResourceID]domain.Kind{}
	modeled := len(m.Bindings) > 0 || len(m.Secrets) > 0
	for _, r := range m.Resources {
		kinds[r.ID] = r.Kind
		modeled = modeled || r.Environment != nil || r.Engine != nil
	}
	if modeled && m.FormatVersion < 2 {
		return invalid("environment, engine, bindings, and secrets need format_version 2")
	}
	served := func(k domain.Kind) bool { return k == domain.KindDatabase || k == domain.KindStorage }
	for _, r := range m.Resources {
		if e := r.Environment; e != nil {
			if r.Kind != domain.KindRuntime {
				return invalid("%s: only a runtime has an environment", r.ID)
			}
			if err := validateEnvironment(e); err != nil {
				return invalid("%s: environment: %v", r.ID, err)
			}
		}
		if e := r.Engine; e != nil && (!served(r.Kind) || !printable(e.Name) || !printable(e.Version)) {
			return invalid("%s: only a database or storage has an engine, with a name and a version", r.ID)
		}
	}
	seen := map[string]bool{}
	bound := map[string]bool{}
	for _, b := range m.Bindings {
		bound[b.Variable] = true
		key := string(b.Consumer) + "\x00" + b.Variable
		switch {
		case kinds[b.Consumer] != domain.KindRuntime || !served(kinds[b.Service]):
			return invalid("binding %s: it must lead from a runtime to a database or storage of the manifest", b.Variable)
		case !variableName.MatchString(b.Variable):
			return invalid("binding %q: not a variable name", b.Variable)
		case b.Database != "" && !printable(b.Database):
			return invalid("binding %s: the database name must be printable", b.Variable)
		case seen[key]:
			return invalid("binding %s of %s is listed twice", b.Variable, b.Consumer)
		}
		seen[key] = true
	}
	return validateSecrets(m.Secrets, bound)
}

var secretClasses = []domain.SecretClass{domain.SecretBinding, domain.SecretExternal, domain.SecretData, domain.SecretGenerated, domain.SecretSetting}

// validateSecrets checks the schema of the secret files. A file is either
// opaque, with one external entry without a name, or a list of variables.
func validateSecrets(secrets []domain.SecretVariable, bound map[string]bool) error {
	opaque := map[string]bool{}
	named := map[string]bool{}
	seen := map[string]bool{}
	for _, s := range secrets {
		key := s.File + "\x00" + s.Name
		switch {
		case !projectFile(s.File):
			return invalid("secret %q: %q is not a file of the project", s.Name, s.File)
		case !slices.Contains(secretClasses, s.Class):
			return invalid("secret %q of %s: class %q is not one of %q", s.Name, s.File, s.Class, secretClasses)
		case s.Name == "" && s.Class != domain.SecretExternal:
			return invalid("secret file %s: a file kept whole is external", s.File)
		case s.Name != "" && !variableName.MatchString(s.Name):
			return invalid("secret %q of %s: not a variable name", s.Name, s.File)
		case s.Class == domain.SecretBinding && !bound[s.Name]:
			return invalid("secret %s of %s: no binding names it", s.Name, s.File)
		case seen[key]:
			return invalid("secret %q of %s is listed twice", s.Name, s.File)
		}
		seen[key] = true
		if s.Name == "" {
			opaque[s.File] = true
		} else {
			named[s.File] = true
		}
		if opaque[s.File] && named[s.File] {
			return invalid("secret file %s is kept whole and also has variables", s.File)
		}
	}
	return nil
}

func validateEnvironment(e *domain.Environment) error {
	if e.Dependencies != domain.DependenciesLockfile && e.Dependencies != domain.DependenciesOffline {
		return fmt.Errorf("dependencies must be %s or %s", domain.DependenciesLockfile, domain.DependenciesOffline)
	}
	file := func(p string) bool { return p == "" || projectFile(p) }
	optional := func(s string) bool { return s == "" || printable(s) }
	for _, t := range e.Toolchains {
		if !printable(t.Name) || !printable(t.Version) || !file(t.Source) {
			return fmt.Errorf("every toolchain needs a name, a version, and a project file as its source")
		}
	}
	for _, p := range e.PackageManagers {
		if !printable(p.Name) || !optional(p.Version) || !file(p.Lockfile) {
			return fmt.Errorf("every package manager needs a name, and a project file as its lock file")
		}
	}
	for _, i := range e.Images {
		if !printable(i.Service) || !optional(i.Reference) || !optional(i.Digest) {
			return fmt.Errorf("every image needs a service and printable references")
		}
	}
	return nil
}

// projectFile reports whether p is a file of the project: a relative,
// slash-separated path that stays inside it.
func projectFile(p string) bool {
	if !printable(p) || strings.Contains(p, "\\") {
		return false
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." {
			return false
		}
	}
	return true
}
