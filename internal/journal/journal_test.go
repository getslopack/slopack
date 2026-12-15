package journal

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

func wantCode(t *testing.T, err error, code domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Acquire(dir)
	wantCode(t, err, CodeLocked)

	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	again, err := Acquire(dir)
	if err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	_ = again.Release()
}

func op() Operation {
	return Operation{ID: "op-1", Command: "snapshot", StartedAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
}

func TestUnfinishedOperationBlocksTheNext(t *testing.T) {
	dir := t.TempDir()
	j, err := Begin(dir, op())
	if err != nil {
		t.Fatal(err)
	}
	token := json.RawMessage(`{"stopped":["web","worker"]}`)
	if err := j.Record(Entry{Phase: domain.PhaseQuiesce, Resource: "runtime:app", Event: EventCompleted, Data: token}); err != nil {
		t.Fatal(err)
	}

	_, err = Begin(dir, Operation{ID: "op-2", Command: "restore"})
	wantCode(t, err, CodeUnfinished)

	got, entries, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "op-1" || len(entries) != 1 || string(entries[0].Data) != string(token) {
		t.Fatalf("read %+v %+v", got, entries)
	}

	if err := j.Finish(); err != nil {
		t.Fatal(err)
	}
	if got, _, err := Read(dir); got != nil || err != nil {
		t.Fatalf("after finish: %+v, %v", got, err)
	}
	j2, err := Begin(dir, Operation{ID: "op-2", Command: "restore"})
	if err != nil {
		t.Fatalf("begin after finish: %v", err)
	}
	_ = j2.Finish()
}

func TestReadIgnoresLineCutByCrash(t *testing.T) {
	dir := t.TempDir()
	j, err := Begin(dir, op())
	if err != nil {
		t.Fatal(err)
	}
	// Windows cannot remove the directory while the file is open.
	t.Cleanup(func() { _ = j.f.Close() })
	if err := j.Record(Entry{Phase: domain.PhaseCapture, Resource: "database:main", Event: EventStarted}); err != nil {
		t.Fatal(err)
	}
	appendRaw(t, dir, `{"entry":{"event":"compl`)

	_, entries, err := Read(dir)
	if err != nil || len(entries) != 1 || entries[0].Event != EventStarted {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
}

func TestCrashBeforeHeaderLeavesNothingToRecover(t *testing.T) {
	dir := t.TempDir()
	appendRaw(t, dir, `{"operation":{"id":"op-`)

	if got, _, err := Read(dir); got != nil || err != nil {
		t.Fatalf("read = %+v, %v", got, err)
	}
	j, err := Begin(dir, op())
	if err != nil {
		t.Fatal(err)
	}
	_ = j.Finish()
}

func TestReadRejectsCorruptJournal(t *testing.T) {
	for name, content := range map[string]string{
		"bad json":      "{\"operation\":{\"id\":\"op-1\"}}\nnot json\n",
		"no header":     "{\"entry\":{\"event\":\"started\"}}\n",
		"second header": "{\"operation\":{\"id\":\"op-1\"}}\n{\"operation\":{\"id\":\"op-2\"}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			appendRaw(t, dir, content)
			_, _, err := Read(dir)
			wantCode(t, err, CodeCorrupt)
		})
	}
}

func TestJournalIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	j, err := Begin(dir, op())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = j.Finish() }()
	for _, path := range []string{dir, filepath.Join(dir, FileName)} {
		if ok, err := platform.IsPrivate(path); !ok || err != nil {
			t.Errorf("%s is not private: %v", path, err)
		}
	}
}

func appendRaw(t *testing.T, dir, s string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, FileName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}
