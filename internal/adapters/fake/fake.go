// Package fake provides in-memory runtime and database adapters. They run the
// core without Docker or a database server, and are not registered in the
// binary.
package fake

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

const (
	FeatureLogicalDump    domain.Feature = "logical_dump"
	FeatureOfflineRestore domain.Feature = "offline_restore"

	CodeNotFound domain.Code = "fake.not_found"
)

const dumpName = "dump.bin"

func notFound(id domain.ResourceID, format string, args ...any) error {
	return &domain.Error{Code: CodeNotFound, Resource: id, Message: fmt.Sprintf(format, args...)}
}

func capabilities(phases []domain.Phase, features ...domain.Feature) domain.Capabilities {
	c, err := domain.NewCapabilities(phases, features)
	if err != nil {
		panic(err) // the phases below are core phases
	}
	return c
}

// Database keeps databases as byte strings keyed by resource ID. Several
// instances with different IDs act as different adapters of one kind.
type Database struct {
	id   string
	mu   sync.Mutex
	data map[domain.ResourceID][]byte
}

// NewDatabase returns a database adapter that discovers the given databases.
func NewDatabase(id string, data map[domain.ResourceID][]byte) *Database {
	return &Database{id: id, data: maps.Clone(data)}
}

func (d *Database) Descriptor() contracts.AdapterDescriptor {
	return contracts.AdapterDescriptor{
		ID:             d.id,
		Version:        "0.0.0",
		Kind:           domain.KindDatabase,
		PayloadVersion: 1,
		Capabilities: capabilities(
			[]domain.Phase{domain.PhaseDiscover, domain.PhasePlan, domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck},
			FeatureLogicalDump, FeatureOfflineRestore,
		),
	}
}

// Data returns the stored database, for example after a restore.
func (d *Database) Data(id domain.ResourceID) ([]byte, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.data[id]
	return slices.Clone(b), ok
}

func (d *Database) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var res contracts.DiscoveryResult
	for _, id := range slices.Sorted(maps.Keys(d.data)) {
		res.Resources = append(res.Resources, domain.Resource{ID: id, Kind: domain.KindDatabase, AdapterID: d.id, Required: true})
	}
	return res, nil
}

func (d *Database) Plan(ctx context.Context, _ contracts.PlanInput) (contracts.AdapterPlan, error) {
	if err := ctx.Err(); err != nil {
		return contracts.AdapterPlan{}, err
	}
	return contracts.AdapterPlan{Phases: []domain.Phase{domain.PhaseCapture, domain.PhaseImportData, domain.PhaseCheck}}, nil
}

func (d *Database) Capture(ctx context.Context, in contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	b, ok := d.Data(in.Resource.ID)
	if !ok {
		return contracts.CaptureResult{}, notFound(in.Resource.ID, "no such database")
	}
	w, err := out.Create(dumpName, true)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if _, err := w.Write(b); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{}, w.Close()
}

func (d *Database) Restore(ctx context.Context, in contracts.RestoreInput, artifacts contracts.ArtifactReader) (contracts.RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.RestoreResult{}, err
	}
	r, err := artifacts.Open(dumpName)
	if err != nil {
		return contracts.RestoreResult{}, notFound(in.Resource.ID, "dump is missing: %v", err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		return contracts.RestoreResult{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.data == nil {
		d.data = map[domain.ResourceID][]byte{}
	}
	d.data[in.Resource.ID] = b
	return contracts.RestoreResult{}, nil
}

func (d *Database) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CheckResult{}, err
	}
	data, ok := d.Data(in.Resource.ID)
	if !ok {
		return contracts.CheckResult{}, notFound(in.Resource.ID, "no such database")
	}
	// An sql check reads the data of the database, whatever its query.
	var res contracts.CheckResult
	for _, ch := range in.Checks {
		var err error
		if ch.Expected != "" && ch.Expected != string(data) {
			err = fmt.Errorf("the query returned %q, want %q", data, ch.Expected)
		}
		res.Checks = append(res.Checks, err)
	}
	return res, nil
}

// Runtime is a runtime that runs the application. Like runtime.compose, it
// captures its configuration, starts and stops services, and runs commands in
// them; its files come back with the source, so it restores no data itself.
// It cannot restore offline.
type Runtime struct {
	resource domain.Resource
	mu       sync.Mutex
	config   []byte
	stopped  bool
	execs    []string
}

const configName = "runtime.json"

// NewRuntime returns a runtime adapter that discovers runtime:app depending on
// deps, with the given configuration.
func NewRuntime(config []byte, deps ...domain.ResourceID) *Runtime {
	return &Runtime{config: slices.Clone(config), resource: domain.Resource{
		ID: "runtime:app", Kind: domain.KindRuntime, AdapterID: "runtime.fake", Required: true, DependsOn: deps,
	}}
}

func (r *Runtime) Config() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.config)
}

func (r *Runtime) Capture(ctx context.Context, _ contracts.CaptureInput, out contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.CaptureResult{}, err
	}
	w, err := out.Create(configName, false)
	if err != nil {
		return contracts.CaptureResult{}, err
	}
	if _, err := w.Write(r.Config()); err != nil {
		_ = w.Close()
		return contracts.CaptureResult{}, err
	}
	return contracts.CaptureResult{}, w.Close()
}

// Exec records the command and runs nothing.
func (r *Runtime) Exec(ctx context.Context, cmd contracts.ServiceCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.execs = append(r.execs, cmd.Service+" "+strings.Join(cmd.Args, " "))
	return nil
}

func (r *Runtime) Execs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.execs)
}

func (r *Runtime) PrepareRuntime(ctx context.Context) error { return ctx.Err() }

func (r *Runtime) StartServices(ctx context.Context, _ ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = false
	return nil
}

func (r *Runtime) StopServices(ctx context.Context, _ ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	return nil
}

func (r *Runtime) Descriptor() contracts.AdapterDescriptor {
	return contracts.AdapterDescriptor{
		ID:             "runtime.fake",
		Version:        "0.0.0",
		Kind:           domain.KindRuntime,
		PayloadVersion: 1,
		Capabilities: capabilities([]domain.Phase{
			domain.PhaseDiscover, domain.PhaseQuiesce, domain.PhaseCapture, domain.PhaseResume,
			domain.PhasePrepareRuntime, domain.PhaseStartApp, domain.PhaseCheck, domain.PhaseCleanup,
		}),
	}
}

func (r *Runtime) Stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

func (r *Runtime) Discover(ctx context.Context, _ contracts.DiscoveryInput) (contracts.DiscoveryResult, error) {
	if err := ctx.Err(); err != nil {
		return contracts.DiscoveryResult{}, err
	}
	res := r.resource
	res.DependsOn = slices.Clone(res.DependsOn)
	return contracts.DiscoveryResult{Resources: []domain.Resource{res}}, nil
}

func (r *Runtime) Quiesce(ctx context.Context, in contracts.QuiesceInput) (contracts.Quiesced, error) {
	if err := ctx.Err(); err != nil {
		return contracts.Quiesced{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	return contracts.Quiesced{Token: contracts.ResumeToken(in.Resource.ID), Method: "fake", Stopped: []string{"app"}}, nil
}

func (r *Runtime) Resume(ctx context.Context, token contracts.ResumeToken) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if domain.ResourceID(token) != r.resource.ID {
		return notFound(r.resource.ID, "unknown resume token")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = false
	return nil
}

// Verify passes every check but an exec check of the program false.
func (r *Runtime) Verify(ctx context.Context, in contracts.VerifyInput) (contracts.CheckResult, error) {
	var res contracts.CheckResult
	for _, ch := range in.Checks {
		var err error
		if ch.Type == domain.CheckExec && ch.Command[0] == "false" {
			err = errors.New("exited with 1")
		}
		res.Checks = append(res.Checks, err)
	}
	return res, ctx.Err()
}

func (r *Runtime) Cleanup(ctx context.Context, _ contracts.CleanupInput) error {
	return ctx.Err()
}
