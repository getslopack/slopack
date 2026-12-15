package journal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeUnfinished domain.Code = "operation.unfinished"
	CodeCorrupt    domain.Code = "journal.corrupt"
)

// FileName is the journal in the state directory.
const FileName = "operation.jsonl"

type Event string

const (
	EventStarted   Event = "started"
	EventCompleted Event = "completed"
	EventFailed    Event = "failed"
)

// Operation identifies the operation a journal belongs to.
type Operation struct {
	ID        string    `json:"id"`
	Command   string    `json:"command"`
	StartedAt time.Time `json:"started_at"`
}

// Entry is one durable record. Data holds what recovery needs, such as a
// resume token or the IDs of resources slopack created. It must not hold secrets.
type Entry struct {
	Time     time.Time         `json:"time"`
	Phase    domain.Phase      `json:"phase,omitempty"`
	Resource domain.ResourceID `json:"resource,omitempty"`
	Event    Event             `json:"event"`
	Data     json.RawMessage   `json:"data,omitempty"`
}

type record struct {
	Operation *Operation `json:"operation,omitempty"`
	Entry     *Entry     `json:"entry,omitempty"`
}

// Journal is the record of the one operation in progress on a project. The
// caller must hold the project Lock while using it.
type Journal struct {
	f    *os.File
	path string
}

// Begin starts a journal for op. It refuses while an unfinished operation is recorded.
func Begin(dir string, op Operation) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := platform.MakePrivate(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, FileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		prev, _, rerr := Read(dir)
		if rerr != nil {
			return nil, rerr
		}
		if prev != nil {
			return nil, &domain.Error{Code: CodeUnfinished,
				Message: fmt.Sprintf("operation %s (%s) did not finish; resolve it before starting another", prev.ID, prev.Command)}
		}
		f, err = os.OpenFile(path, os.O_TRUNC|os.O_WRONLY, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if err := platform.SyncDir(dir); err != nil {
		_ = f.Close()
		return nil, err
	}
	j := &Journal{f: f, path: path}
	if err := j.write(record{Operation: &op}); err != nil {
		_ = f.Close()
		return nil, err
	}
	return j, nil
}

// Record appends an entry and syncs it to disk before returning.
func (j *Journal) Record(e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	return j.write(record{Entry: &e})
}

// Finish removes the journal: nothing is left to recover.
func (j *Journal) Finish() error {
	if err := j.f.Close(); err != nil {
		return err
	}
	if err := os.Remove(j.path); err != nil {
		return err
	}
	return platform.SyncDir(filepath.Dir(j.path))
}

func (j *Journal) write(r record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := j.f.Write(append(b, '\n')); err != nil {
		return err
	}
	return j.f.Sync()
}

// Read returns the unfinished operation in dir and its entries. If there is
// none, it returns a nil Operation. A last line cut short by a crash is ignored.
func Read(dir string) (*Operation, []Entry, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if i := bytes.LastIndexByte(data, '\n'); i != len(data)-1 {
		data = data[:i+1]
	}
	if len(data) == 0 {
		// The header is written before any mutation, so nothing happened yet.
		return nil, nil, nil
	}

	var op *Operation
	var entries []Entry
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	for line := 1; sc.Scan(); line++ {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, nil, corrupt("line %d is not valid JSON", line)
		}
		switch {
		case line == 1 && r.Operation != nil:
			op = r.Operation
		case line > 1 && r.Entry != nil:
			entries = append(entries, *r.Entry)
		default:
			return nil, nil, corrupt("line %d has an unexpected record", line)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, corrupt("%v", err)
	}
	if op == nil {
		return nil, nil, corrupt("operation header is missing")
	}
	return op, entries, nil
}

func corrupt(format string, args ...any) error {
	return &domain.Error{Code: CodeCorrupt, Message: fmt.Sprintf(format, args...)}
}
