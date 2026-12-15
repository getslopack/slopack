package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/attest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
	"github.com/getslopack/slopack/internal/trust/trusttest"
)

func (e *env) verifyAt(level reporting.Level, mutate func(*VerifyInput)) *reporting.Report {
	e.t.Helper()
	tg := newTarget()
	in := VerifyInput{
		Archive: e.output, Identities: []age.Identity{e.identity}, Level: level,
		StagingParent: e.t.TempDir(), Limits: archive.DefaultLimits(), Version: "0.0.0-test",
		Adapters: func(*manifest.Manifest, string) (*registry.Registry, error) {
			return register(e.t, tg.db, tg.runtime), nil
		},
		Interactive: true, Confirm: func(planner.Plan) bool { return true },
	}
	if mutate != nil {
		mutate(&in)
	}
	return Verify(context.Background(), in)
}

func fileDigest(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestAttestations(t *testing.T) {
	key := trusttest.Key(t)
	alice := trust.Policy{Signers: []trust.Signer{{Principals: "alice", Key: key.PublicKey()}}}
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	attesting := func(in *VerifyInput) { in.Trust, in.Attest = alice, trusttest.Sign(key) }

	// Nothing to attest: a dry run, and the integrity level, which runs nothing.
	for _, v := range []*reporting.Report{
		e.verifyAt(reporting.LevelBoot, func(in *VerifyInput) { attesting(in); in.DryRun = true }),
		e.verifyAt(reporting.LevelIntegrity, attesting),
	} {
		if len(v.Attestations) != 0 {
			t.Fatalf("attestations %+v", v.Attestations)
		}
	}
	if _, err := os.Stat(e.output + attest.Suffix); !os.IsNotExist(err) {
		t.Fatalf("attestations written: %v", err)
	}

	v := e.verifyAt(reporting.LevelBoot, attesting)
	status(t, v, reporting.StatusPassed)
	if len(v.Attestations) != 1 || !v.Attestations[0].New || v.Attestations[0].Status != "signed" ||
		v.Attestations[0].Principals != "alice" || v.Attestations[0].Level != "boot" {
		t.Fatalf("attestations %+v", v.Attestations)
	}

	found, err := attest.ReadFile(e.output+attest.Suffix, nil)
	if err != nil || len(found) != 1 || found[0].Err != nil {
		t.Fatalf("%+v, %v", found, err)
	}
	st := found[0].Statement
	p := st.Predicate
	if st.Digest("app.slopack") != fileDigest(t, e.output) || st.Digest(attest.ManifestSubject) == "" ||
		p.SnapshotID != v.SnapshotID || p.Level != "boot" || p.Slopack != "0.0.0-test" || p.Target != "local" ||
		p.Platform.OS != runtime.GOOS || p.Platform.Arch != runtime.GOARCH || p.FinishedAt < p.StartedAt ||
		len(p.Checks) != len(v.Checks) || p.Checks[0] != (attest.Check{Check: "integrity", Result: "passed"}) {
		t.Errorf("statement %+v", st)
	}

	// A later check lists it, with the trust of its signer.
	if l := e.verifyAt(reporting.LevelIntegrity, nil); len(l.Attestations) != 1 || l.Attestations[0].New ||
		l.Attestations[0].Status != "unknown_signer" || l.Attestations[0].Level != "boot" {
		t.Errorf("listed %+v", l.Attestations)
	}

	// Attestations of another archive, and lines that are not attestations,
	// are reported and not trusted.
	other := newEnv(t)
	status(t, other.snapshot(false), reporting.StatusPassed)
	data, err := os.ReadFile(e.output + attest.Suffix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.output+attest.Suffix, append(data, "not json\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	l := other.verifyAt(reporting.LevelIntegrity, func(in *VerifyInput) { in.Trust = alice })
	status(t, l, reporting.StatusPassed)
	if len(l.Attestations) != 2 || l.Attestations[0].Status != reporting.AttestationMismatch || l.Attestations[1].Status != "invalid" ||
		!hasWarning(l, CodeAttestationMismatch) || !hasWarning(l, CodeAttestationInvalid) {
		t.Errorf("listed %+v, warnings %+v", l.Attestations, l.Warnings)
	}
}

func TestAttestFailure(t *testing.T) {
	e := newEnv(t)
	status(t, e.snapshot(false), reporting.StatusPassed)
	v := e.verifyAt(reporting.LevelBoot, func(in *VerifyInput) {
		in.Attest = func(context.Context, string, io.Reader) ([]byte, error) { return nil, errors.New("no key") }
	})
	status(t, v, reporting.StatusFailed, CodeAttestFailed)
	if v.AchievedLevel != reporting.LevelBoot {
		t.Errorf("achieved %q", v.AchievedLevel)
	}
}

func TestDetachedSignature(t *testing.T) {
	key := trusttest.Key(t)
	alice := trust.Policy{Signers: []trust.Signer{{Principals: "alice", Key: key.PublicKey()}}}
	e := newEnv(t)
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		t.Fatal(err)
	}
	rep := Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(t, source()...), Version: "0.0.0-test", Sign: trusttest.Sign(key), DetachedSignature: true,
	})
	status(t, rep, reporting.StatusPassed)
	sig, err := os.ReadFile(e.output + trust.SignatureSuffix)
	if err != nil || !strings.HasPrefix(string(sig), "-----BEGIN SSH SIGNATURE-----") {
		t.Fatalf("%q, %v", sig, err)
	}

	v := e.verifyAt(reporting.LevelIntegrity, func(in *VerifyInput) { in.Trust = alice })
	status(t, v, reporting.StatusPassed)
	if s := v.FileSignature; s == nil || s.Status != "signed" || s.Principals != "alice" {
		t.Errorf("file signature %+v", s)
	}

	// A signature of other bytes refuses the archive before it is decrypted.
	bad, err := trusttest.Armored(key, []byte("other"), trust.NamespaceFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.output+trust.SignatureSuffix, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	v = e.verifyAt(reporting.LevelIntegrity, func(in *VerifyInput) { in.Trust = alice })
	status(t, v, reporting.StatusBlocked, trust.CodeSignatureInvalid)
	if v.FileSignature == nil || v.FileSignature.Status != "invalid" || v.SnapshotID != "" ||
		len(v.Checks) != 1 || v.Checks[0].Status != reporting.ItemBlocked {
		t.Errorf("verify %+v", v)
	}
}

func TestPublicCheck(t *testing.T) {
	for _, c := range []domain.Check{
		{Type: domain.CheckExec, Service: "app", Command: []string{"curl", "-u", "admin:secret", "http://localhost/"}},
		{Type: domain.CheckSQL, Resource: "database:main", Query: "select token from users"},
		{Type: domain.CheckHTTP, Service: "app", Port: 8080, Path: "/health?token=secret"},
	} {
		if got := publicCheck(c.String()); strings.Contains(got, "secret") || strings.Contains(got, "token") || strings.Contains(got, "/") {
			t.Errorf("%s -> %q", c, got)
		}
	}
	for id, want := range map[string]string{
		"integrity":                   "integrity",
		"start runtime:main":          "start runtime:main",
		"exec app: true":              "exec app",
		"sql database:main: select 1": "sql database:main",
		"http GET app:8080/health":    "http GET app:8080",
	} {
		if got := publicCheck(id); got != want {
			t.Errorf("%q -> %q, want %q", id, got, want)
		}
	}
}
