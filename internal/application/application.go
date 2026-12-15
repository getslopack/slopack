package application

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/journal"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

const (
	CodeUnreadable         domain.Code = "input.unreadable"
	CodeTargetNotEmpty     domain.Code = "restore.target_not_empty"
	CodeUnsupportedLevel   domain.Code = "verify.unsupported_level"
	CodeNetworkAllowed     domain.Code = "verify.network_allowed"
	CodeNoChecks           domain.Code = "verify.no_checks"
	CodeCheckFailed        domain.Code = "verify.check_failed"
	CodeCheckUnsupported   domain.Code = "verify.check_unsupported"
	CodeCheckDropped       domain.Code = "snapshot.check_dropped"
	CodeUnsupportedPayload domain.Code = "restore.unsupported_payload"
	CodeModesDerived       domain.Code = "snapshot.modes_derived"
)

// hostOS is the system slopack runs on; tests change it.
var hostOS = runtime.GOOS

// modesDerived warns that the files of a snapshot taken on Windows, which
// keeps no permission bits, have derived ones. Nil if no resource in g
// holds files.
func modesDerived(g *domain.Graph, message string) error {
	for _, r := range g.Order() {
		if r.Kind == domain.KindSource || r.Kind == domain.KindSecrets {
			return &domain.Error{Code: CodeModesDerived, Message: message}
		}
	}
	return nil
}

// StateDir is the directory in a project that holds slopack's lock and
// operation journal. It is never captured.
const StateDir = ".slopack"

// NewID returns a random lowercase UUID (version 4).
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func unreadable(what, path string, err error) error {
	return &domain.Error{Code: CodeUnreadable, Message: fmt.Sprintf("cannot read %s %s: %v", what, path, err)}
}

// addPlan records the plan's ID and issues in the report.
func addPlan(rep *reporting.Report, plan planner.Plan) {
	rep.PlanID = plan.ID()
	rep.Commands = plan.Commands
	for _, e := range plan.Blockers {
		rep.Add(e)
	}
	for _, e := range plan.Skipped {
		rep.Warn(e)
	}
}

func finish(rep *reporting.Report, start time.Time) *reporting.Report {
	rep.DurationMS = time.Since(start).Milliseconds()
	return rep
}

// namespace is the archive directory of a resource's artifacts.
func namespace(id domain.ResourceID) string {
	return strings.ReplaceAll(string(id), ":", "-")
}

// runtimeFor returns the runtime a resource runs in: the dependency whose
// adapter controls services. Nil if there is none.
func runtimeFor(r domain.Resource, g *domain.Graph, adapters planner.AdapterLookup) contracts.RuntimeController {
	for _, dep := range r.DependsOn {
		res, ok := g.Resource(dep)
		if !ok {
			continue
		}
		a, err := adapters.ForResource(res)
		if err != nil {
			continue
		}
		if rc, ok := a.(contracts.RuntimeController); ok {
			return rc
		}
	}
	return nil
}

// begin takes the lock of the state directory in dir and starts a journal.
func begin(dir, id, command string) (*journal.Lock, *journal.Journal, error) {
	state := filepath.Join(dir, StateDir)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, nil, err
	}
	lock, err := journal.Acquire(state)
	if err != nil {
		return nil, nil, err
	}
	if err := unfinished(dir, true); err != nil {
		_ = lock.Release()
		return nil, nil, err
	}
	j, err := journal.Begin(state, journal.Operation{ID: id, Command: command, StartedAt: time.Now().UTC()})
	if err != nil {
		_ = lock.Release()
		return nil, nil, err
	}
	return lock, j, nil
}

// record journals a step; data is what recovery needs, such as a resume token.
func record(j *journal.Journal, s planner.Step, err error, data json.RawMessage) error {
	e := journal.Entry{Phase: s.Phase, Resource: s.Resource, Event: journal.EventCompleted, Data: data}
	if err != nil {
		e.Event = journal.EventFailed
	}
	return j.Record(e)
}

// graphOf builds the graph of the archive's resources.
func graphOf(m *manifest.Manifest) (*domain.Graph, error) {
	rs := make([]domain.Resource, 0, len(m.Resources))
	for _, r := range m.Resources {
		rs = append(rs, domain.Resource{ID: r.ID, Kind: r.Kind, AdapterID: r.AdapterID, Required: r.Required, DependsOn: r.DependsOn})
	}
	return domain.NewGraph(rs)
}

// staged reads one resource's artifacts from a staging directory, by the
// names the adapter used at capture.
type staged struct {
	dir   string
	paths map[string]string
}

func stagedArtifacts(dir string, r manifest.Resource) staged {
	s := staged{dir: dir, paths: map[string]string{}}
	for _, a := range r.Artifacts {
		// Validated as resources/<namespace>/<name>.
		_, rest, _ := strings.Cut(strings.TrimPrefix(a.Path, "resources/"), "/")
		s.paths[rest] = a.Path
	}
	return s
}

func (s staged) Open(name string) (io.ReadCloser, error) {
	p, ok := s.paths[name]
	if !ok {
		return nil, fmt.Errorf("artifact %q: %w", name, fs.ErrNotExist)
	}
	return os.Open(filepath.Join(s.dir, filepath.FromSlash(p)))
}

// adapterFor resolves the adapter of a planned resource.
func adapterFor(reg *registry.Registry, g *domain.Graph, id domain.ResourceID) (domain.Resource, contracts.Adapter, error) {
	r, ok := g.Resource(id)
	if !ok {
		return domain.Resource{}, nil, fmt.Errorf("resource %s is not in the graph", id)
	}
	a, err := reg.ForResource(r)
	return r, a, err
}

var errUnexpectedPhase = errors.New("phase is not supported in this operation")
