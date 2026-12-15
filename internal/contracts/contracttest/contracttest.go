// Package contracttest is the contract suite every adapter runs in its tests.
// It checks what the core relies on and cannot check at run time.
package contracttest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/registry"
)

// Case describes the adapter under test.
type Case struct {
	// New returns an adapter with something to capture. It is called once per subtest.
	New func(t *testing.T) contracts.Adapter
	// Empty returns an adapter to restore into, as on a new machine. Defaults to New.
	Empty func(t *testing.T) contracts.Adapter
	// Project fills the project directory that discovery and planning read. Optional.
	Project func(t *testing.T, dir string)
	// Resource is used when the adapter does not implement Discoverer.
	Resource domain.Resource
	// Restored checks the target after a restore of the resource captured from New. Optional.
	Restored func(t *testing.T, target contracts.Adapter, r domain.Resource)
	// Exec is passed to capture, and Target to restore and verify. Target
	// defaults to Exec when Exec is a RuntimeController. Both are optional.
	Exec   contracts.CommandExecutor
	Target contracts.RuntimeController
}

// Run runs the contract suite.
func Run(t *testing.T, c Case) {
	t.Helper()
	if c.New == nil {
		t.Fatal("contracttest: Case.New is required")
	}
	if c.Empty == nil {
		c.Empty = c.New
	}
	if rc, ok := c.Exec.(contracts.RuntimeController); ok && c.Target == nil {
		c.Target = rc
	}
	t.Run("descriptor", func(t *testing.T) { descriptor(t, c) })
	t.Run("discover is read-only and valid", func(t *testing.T) { discover(t, c) })
	t.Run("plan is read-only and declared", func(t *testing.T) { plan(t, c) })
	t.Run("cancellation", func(t *testing.T) { cancellation(t, c) })
	t.Run("capture and restore", func(t *testing.T) { roundTrip(t, c) })
	t.Run("restore without artifacts fails", func(t *testing.T) { missingArtifacts(t, c) })
	t.Run("quiesce and resume", func(t *testing.T) { quiesce(t, c) })
	t.Run("cleanup is repeatable", func(t *testing.T) { cleanup(t, c) })
}

func descriptor(t *testing.T, c Case) {
	a := c.New(t)
	d := a.Descriptor()
	if d.Version == "" {
		t.Error("descriptor has no version")
	}
	if d.PayloadVersion < 1 {
		t.Errorf("payload version %d, want at least 1", d.PayloadVersion)
	}
	if err := registry.New().Register(a); err != nil {
		t.Errorf("Register: %v", err)
	}
}

func projectDir(t *testing.T, c Case) string {
	dir := t.TempDir()
	if c.Project != nil {
		c.Project(t, dir)
	}
	return dir
}

// resource returns the resource the suite works on: the first one the adapter
// discovers, or Case.Resource.
func resource(t *testing.T, c Case, a contracts.Adapter) domain.Resource {
	t.Helper()
	d, ok := a.(contracts.Discoverer)
	if !ok {
		if c.Resource.ID == "" {
			t.Fatal("contracttest: the adapter does not discover; set Case.Resource")
		}
		return c.Resource
	}
	res, err := d.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: projectDir(t, c)})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(res.Resources) == 0 {
		t.Fatal("contracttest: Discover found nothing; the fixture must contain a resource")
	}
	return res.Resources[0]
}

func discover(t *testing.T, c Case) {
	a := c.New(t)
	d, ok := a.(contracts.Discoverer)
	if !ok {
		t.Skip("not a Discoverer")
	}
	desc := a.Descriptor()
	dir := projectDir(t, c)
	before := tree(t, dir)
	res, err := d.Discover(context.Background(), contracts.DiscoveryInput{ProjectDir: dir})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	unchanged(t, "Discover", before, tree(t, dir))
	if _, err := domain.NewGraph(res.Resources); err != nil {
		t.Errorf("discovered resources do not form a graph: %v", err)
	}
	for _, r := range res.Resources {
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", r.ID, err)
		}
		if r.Kind != desc.Kind || r.AdapterID != desc.ID {
			t.Errorf("%s: kind %q, adapter %q; want %q, %q", r.ID, r.Kind, r.AdapterID, desc.Kind, desc.ID)
		}
	}
}

func plan(t *testing.T, c Case) {
	a := c.New(t)
	p, ok := a.(contracts.Planner)
	if !ok {
		t.Skip("not a Planner")
	}
	r := resource(t, c, a)
	dir := projectDir(t, c)
	before := tree(t, dir)
	out, err := p.Plan(context.Background(), contracts.PlanInput{Resource: r})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	unchanged(t, "Plan", before, tree(t, dir))
	caps := a.Descriptor().Capabilities
	for _, ph := range out.Phases {
		if !caps.SupportsPhase(ph) {
			t.Errorf("Plan returned phase %q, which the adapter does not declare", ph)
		}
	}
}

func cancellation(t *testing.T, c Case) {
	a := c.New(t)
	r := resource(t, c, a)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := map[string]func() error{}
	if d, ok := a.(contracts.Discoverer); ok {
		calls["Discover"] = func() error {
			_, err := d.Discover(ctx, contracts.DiscoveryInput{ProjectDir: projectDir(t, c)})
			return err
		}
	}
	if p, ok := a.(contracts.Planner); ok {
		calls["Plan"] = func() error { _, err := p.Plan(ctx, contracts.PlanInput{Resource: r}); return err }
	}
	if cp, ok := a.(contracts.Capturer); ok {
		calls["Capture"] = func() error {
			_, err := cp.Capture(ctx, contracts.CaptureInput{Resource: r, Exec: c.Exec}, newStore())
			return err
		}
	}
	if rs, ok := a.(contracts.Restorer); ok {
		calls["Restore"] = func() error {
			_, err := rs.Restore(ctx, contracts.RestoreInput{Resource: r, Runtime: c.Target, DecodeMetadata: noMetadata}, newStore())
			return err
		}
	}
	if rc, ok := a.(contracts.RestoreChecker); ok {
		calls["CheckRestore"] = func() error {
			_, err := rc.CheckRestore(ctx, contracts.RestoreInput{Resource: r, DecodeMetadata: noMetadata})
			return err
		}
	}
	if v, ok := a.(contracts.Verifier); ok {
		calls["Verify"] = func() error {
			_, err := v.Verify(ctx, contracts.VerifyInput{Resource: r, Exec: target(c)})
			return err
		}
	}
	if q, ok := a.(contracts.Quiescer); ok {
		calls["Quiesce"] = func() error { _, err := q.Quiesce(ctx, contracts.QuiesceInput{Resource: r}); return err }
	}
	if rp, ok := a.(contracts.RuntimePreparer); ok {
		calls["PrepareRuntime"] = func() error { return rp.PrepareRuntime(ctx) }
	}
	if rc, ok := a.(contracts.RuntimeController); ok {
		calls["Exec"] = func() error { return rc.Exec(ctx, contracts.ServiceCommand{Service: "db", Args: []string{"true"}}) }
		calls["StartServices"] = func() error { return rc.StartServices(ctx) }
		calls["StopServices"] = func() error { return rc.StopServices(ctx) }
	}
	if cl, ok := a.(contracts.Cleaner); ok {
		calls["Cleanup"] = func() error { return cl.Cleanup(ctx, contracts.CleanupInput{Resource: r}) }
	}
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		if err := calls[name](); !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a canceled context returned %v, want context.Canceled", name, err)
		}
	}
}

func roundTrip(t *testing.T, c Case) {
	src := c.New(t)
	cp, ok := src.(contracts.Capturer)
	if !ok {
		t.Skip("not a Capturer")
	}
	r := resource(t, c, src)
	store := newStore()
	res, err := cp.Capture(context.Background(), contracts.CaptureInput{Resource: r, Exec: c.Exec}, store)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	// Metadata travels through the manifest.
	var meta manifest.Metadata
	if res.Metadata != nil {
		if err := meta.Set(res.Metadata); err != nil {
			t.Fatalf("metadata cannot be encoded: %v", err)
		}
	}
	if store.open > 0 {
		t.Errorf("Capture left %d artifacts open", store.open)
	}
	if len(store.files) == 0 {
		t.Error("Capture wrote no artifacts")
	}

	dst := c.Empty(t)
	rs, ok := dst.(contracts.Restorer)
	if !ok {
		return
	}
	in := contracts.RestoreInput{Resource: r, Runtime: c.Target, DecodeMetadata: meta.Decode}
	if _, err := rs.Restore(context.Background(), in, store); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if store.reading > 0 {
		t.Errorf("Restore left %d artifacts open", store.reading)
	}
	if v, ok := dst.(contracts.Verifier); ok {
		if _, err := v.Verify(context.Background(), contracts.VerifyInput{Resource: r, Exec: target(c)}); err != nil {
			t.Errorf("Verify after restore: %v", err)
		}
	}
	if c.Restored != nil {
		c.Restored(t, dst, r)
	}
}

func missingArtifacts(t *testing.T, c Case) {
	src := c.New(t)
	r := resource(t, c, src)
	rs, ok := c.Empty(t).(contracts.Restorer)
	if !ok {
		t.Skip("not a Restorer")
	}
	_, err := rs.Restore(context.Background(), contracts.RestoreInput{Resource: r, Runtime: c.Target, DecodeMetadata: noMetadata}, newStore())
	var de *domain.Error
	if !errors.As(err, &de) {
		t.Errorf("Restore without artifacts returned %v, want a *domain.Error", err)
	}
}

func quiesce(t *testing.T, c Case) {
	a := c.New(t)
	q, ok := a.(contracts.Quiescer)
	if !ok {
		t.Skip("not a Quiescer")
	}
	r := resource(t, c, a)
	res, err := q.Quiesce(context.Background(), contracts.QuiesceInput{Resource: r})
	if err != nil {
		t.Fatalf("Quiesce: %v", err)
	}
	// The token comes back from the journal after a crash, not from memory.
	if err := q.Resume(context.Background(), bytes.Clone(res.Token)); err != nil {
		t.Errorf("Resume: %v", err)
	}
}

func cleanup(t *testing.T, c Case) {
	a := c.New(t)
	cl, ok := a.(contracts.Cleaner)
	if !ok {
		t.Skip("not a Cleaner")
	}
	r := resource(t, c, a)
	for i := range 2 {
		if err := cl.Cleanup(context.Background(), contracts.CleanupInput{Resource: r}); err != nil {
			t.Errorf("Cleanup #%d: %v", i+1, err)
		}
	}
}

func noMetadata(any) error { return nil }

// target returns Case.Target as an executor, keeping a missing one nil.
func target(c Case) contracts.CommandExecutor {
	if c.Target == nil {
		return nil
	}
	return c.Target
}

// tree records every entry under dir so that changes can be detected.
// unchanged reports every entry that differs between two trees.
func unchanged(t *testing.T, op string, before, after map[string]string) {
	t.Helper()
	for p := range before {
		if _, ok := after[p]; !ok {
			after[p] = "(missing)"
		}
	}
	for p, a := range after {
		if b, ok := before[p]; !ok || a != b {
			t.Errorf("%s changed %s: %q, was %q", op, p, a, b)
		}
	}
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path) // d.Info on Windows reads the parent's index, updated lazily
		if err != nil {
			return err
		}
		sum := ""
		if d.Type().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		out[path] = fmt.Sprintf("%v %d %d %s", info.Mode(), info.Size(), info.ModTime().UnixNano(), sum)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var component = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// store holds artifacts in memory and enforces the archive naming rules.
type store struct {
	files   map[string][]byte
	folded  map[string]bool
	open    int
	reading int
}

func newStore() *store { return &store{files: map[string][]byte{}, folded: map[string]bool{}} }

func validName(name string) error {
	if len(name) > 512 {
		return fmt.Errorf("artifact name is longer than 512 bytes")
	}
	for _, part := range strings.Split(name, "/") {
		if !component.MatchString(part) {
			return fmt.Errorf("artifact name %q breaks the archive naming rules", name)
		}
	}
	return nil
}

func (s *store) Create(name string, _ bool) (io.WriteCloser, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	key := strings.ToLower(name)
	if s.folded[key] {
		return nil, fmt.Errorf("artifact %q is written twice", name)
	}
	s.folded[key] = true
	s.open++
	return &writer{s: s, name: name}, nil
}

func (s *store) Open(name string) (io.ReadCloser, error) {
	b, ok := s.files[name]
	if !ok {
		return nil, fmt.Errorf("artifact %q: %w", name, fs.ErrNotExist)
	}
	s.reading++
	return &reader{Reader: bytes.NewReader(b), s: s}, nil
}

type writer struct {
	s      *store
	name   string
	buf    bytes.Buffer
	closed bool
}

func (w *writer) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fs.ErrClosed
	}
	return w.buf.Write(p)
}

func (w *writer) Close() error {
	if w.closed {
		return fs.ErrClosed
	}
	w.closed = true
	w.s.open--
	w.s.files[w.name] = w.buf.Bytes()
	return nil
}

type reader struct {
	*bytes.Reader
	s      *store
	closed bool
}

func (r *reader) Close() error {
	if r.closed {
		return fs.ErrClosed
	}
	r.closed = true
	r.s.reading--
	return nil
}
