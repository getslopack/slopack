package attest

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/getslopack/slopack/internal/trust"
	"github.com/getslopack/slopack/internal/trust/trusttest"
)

func statement(level string) Statement {
	return Statement{
		Type: StatementType, PredicateType: PredicateType,
		Subject: []Subject{{Name: ManifestSubject, Digest: map[string]string{"sha256": "aa"}}},
		Predicate: Predicate{
			SnapshotID: "snap", Level: level, Slopack: "0.0.0-test", Target: "local",
			StartedAt: "2026-12-15T10:00:00Z", FinishedAt: "2026-12-15T10:03:12Z",
			Checks: []Check{{Check: "integrity", Result: "passed"}}, NotVerified: []string{},
		},
	}
}

// TestPAE checks the encoding against the example of the DSSE protocol.
func TestPAE(t *testing.T) {
	if got := string(PAE("http://example.com/HelloWorld", []byte("hello world"))); got != "DSSEv1 29 http://example.com/HelloWorld 11 hello world" {
		t.Errorf("PAE = %q", got)
	}
}

func TestSealAndRead(t *testing.T) {
	key, other := trusttest.Key(t), trusttest.Key(t)
	trusted := []trust.Signer{{Principals: "alice", Key: key.PublicKey()}}
	path := filepath.Join(t.TempDir(), "app.slopack"+Suffix)
	for _, level := range []string{"boot", "application"} {
		line, err := Seal(context.Background(), statement(level), trusttest.Sign(key))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.ContainsRune(line, '\n') {
			t.Fatalf("envelope spans lines: %s", line)
		}
		if err := Append(path, line); err != nil {
			t.Fatal(err)
		}
	}
	line, err := Seal(context.Background(), statement("boot"), trusttest.Sign(other))
	if err != nil {
		t.Fatal(err)
	}
	if err := Append(path, line); err != nil {
		t.Fatal(err)
	}

	found, err := ReadFile(path, trusted)
	if err != nil || len(found) != 3 {
		t.Fatalf("%d found, %v", len(found), err)
	}
	for i, want := range []struct{ level, status, principals string }{
		{"boot", "signed", "alice"}, {"application", "signed", "alice"}, {"boot", "unknown_signer", ""},
	} {
		f := found[i]
		if f.Err != nil || f.Statement.Predicate.Level != want.level || string(f.Signer.Status) != want.status || f.Signer.Principals != want.principals {
			t.Errorf("%d: %+v", i, f)
		}
		if f.Statement.Digest(ManifestSubject) != "aa" {
			t.Errorf("%d: digest %q", i, f.Statement.Digest(ManifestSubject))
		}
	}

	if found, err := ReadFile(filepath.Join(t.TempDir(), "missing.att"), nil); err != nil || found != nil {
		t.Errorf("missing file: %v, %v", found, err)
	}
}

func TestOpenRefuses(t *testing.T) {
	key := trusttest.Key(t)
	good, err := Seal(context.Background(), statement("boot"), trusttest.Sign(key))
	if err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err := json.Unmarshal(good, &env); err != nil {
		t.Fatal(err)
	}
	mutate := func(f func(*Envelope)) []byte {
		e := env
		e.Signatures = append([]Signature(nil), env.Signatures...)
		f(&e)
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	otherSpace := func() []byte {
		armored, err := trusttest.Armored(key, PAE(PayloadType, env.Payload), trust.NamespaceArchive)
		if err != nil {
			t.Fatal(err)
		}
		blob, err := trust.Unarmor(armored)
		if err != nil {
			t.Fatal(err)
		}
		return blob
	}()
	for name, line := range map[string][]byte{
		"not json":        []byte("{"),
		"payload type":    mutate(func(e *Envelope) { e.PayloadType = "text/plain" }),
		"changed payload": mutate(func(e *Envelope) { e.Payload = bytes.Replace(e.Payload, []byte("boot"), []byte("application"), 1) }),
		"no signature":    mutate(func(e *Envelope) { e.Signatures = nil }),
		"other namespace": mutate(func(e *Envelope) { e.Signatures[0].Sig = otherSpace }),
	} {
		if f := Open(line, nil); f.Err == nil || f.Statement != nil || f.Signer.Status != trust.StatusInvalid {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

// TestSignerValidity checks a signer's dates against finished_at.
func TestSignerValidity(t *testing.T) {
	key := trusttest.Key(t)
	line, err := Seal(context.Background(), statement("boot"), trusttest.Sign(key))
	if err != nil {
		t.Fatal(err)
	}
	retired := []trust.Signer{{Principals: "alice", Key: key.PublicKey(), ValidBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	if f := Open(line, retired); f.Signer.Status != trust.StatusUnknownSigner {
		t.Errorf("a retired key is trusted: %+v", f.Signer)
	}
}

func TestReadFileLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.att")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), MaxLine+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path, nil); err == nil {
		t.Error("an oversized line was read")
	}
}
