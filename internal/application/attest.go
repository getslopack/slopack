package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/getslopack/slopack/internal/attest"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

const (
	CodeAttestationMismatch domain.Code = "trust.attestation_mismatch"
	CodeAttestationInvalid  domain.Code = "trust.attestation_invalid"
	CodeAttestFailed        domain.Code = "trust.attest_failed"
)

// checkFileSignature checks the detached signature beside an archive, if
// there is one, before the archive is decrypted. It returns false if the
// signature does not match the file.
func checkFileSignature(path string, p trust.Policy, rep *reporting.Report) bool {
	armored, err := readSmall(path+trust.SignatureSuffix, trust.MaxSignature)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	sig, err := parseAnd(armored, err)
	if err == nil {
		err = verifyFile(path, sig)
	}
	if err != nil {
		rep.FileSignature = &reporting.Signature{Status: string(trust.StatusInvalid)}
		rep.Add(&domain.Error{Code: trust.CodeSignatureInvalid, Message: fmt.Sprintf(
			"the detached signature %s does not hold for the file: %v", filepath.Base(path)+trust.SignatureSuffix, err)})
		return false
	}
	// A detached signature has no date of its own.
	res := trust.Trusted(p.Signers, sig.Key, trust.NamespaceFile, time.Now())
	rep.FileSignature = &reporting.Signature{Status: string(res.Status), Principals: res.Principals, Fingerprint: res.Fingerprint}
	return true
}

func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	return b, err
}

func parseAnd(armored []byte, err error) (*trust.Signature, error) {
	if err != nil {
		return nil, err
	}
	return trust.ParseSignature(armored)
}

func verifyFile(path string, sig *trust.Signature) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return sig.VerifyReader(f, trust.NamespaceFile)
}

// attestations lists the attestations of an archive whose manifest is
// manifestData and, with in.Attest, adds one for the check just run.
func attestations(ctx context.Context, in VerifyInput, started time.Time, manifestData []byte, rep *reporting.Report) {
	sum := sha256.Sum256(manifestData)
	digest := hex.EncodeToString(sum[:])
	path := in.Archive + attest.Suffix
	found, err := attest.ReadFile(path, in.Trust.Signers)
	if err != nil {
		rep.Warn(&domain.Error{Code: CodeAttestationInvalid, Message: fmt.Sprintf("the attestations cannot be read: %v", err)})
	}
	for _, f := range found {
		rep.Attestations = append(rep.Attestations, listed(f, digest, rep))
	}
	if in.Attest == nil || in.DryRun || (rep.AchievedLevel != reporting.LevelBoot && rep.AchievedLevel != reporting.LevelApplication) {
		return
	}
	st, err := statement(in, started, digest, rep)
	if err == nil {
		var line []byte
		if line, err = attest.Seal(ctx, st, in.Attest); err == nil {
			if err = attest.Append(path, line); err == nil {
				a := listed(attest.Open(line, in.Trust.Signers), digest, rep)
				a.New = true
				rep.Attestations = append(rep.Attestations, a)
				return
			}
		}
	}
	rep.Add(&domain.Error{Code: CodeAttestFailed, Message: fmt.Sprintf("the check passed, but no attestation was written: %v", err)})
}

func listed(f attest.Found, digest string, rep *reporting.Report) reporting.Attestation {
	a := reporting.Attestation{Status: string(f.Signer.Status), Principals: f.Signer.Principals, Fingerprint: f.Signer.Fingerprint}
	if f.Err != nil {
		rep.Warn(&domain.Error{Code: CodeAttestationInvalid, Message: "an attestation of the archive is not valid: " + f.Err.Error()})
		return a
	}
	a.Level, a.FinishedAt = f.Statement.Predicate.Level, f.Statement.Predicate.FinishedAt
	if f.Statement.Digest(attest.ManifestSubject) != digest {
		a.Status = reporting.AttestationMismatch
		rep.Warn(&domain.Error{Code: CodeAttestationMismatch, Message: fmt.Sprintf(
			"an attestation of %s finished at %s is for another archive; it is not trusted", a.Level, a.FinishedAt)})
	}
	return a
}

// publicCheck names a check without what it runs: an attestation is not
// encrypted, and commands, queries, and request paths may hold secrets.
func publicCheck(id string) string {
	switch {
	case strings.HasPrefix(id, "exec "), strings.HasPrefix(id, "sql "):
		name, _, _ := strings.Cut(id, ": ")
		return name
	case strings.HasPrefix(id, "http "):
		name, _, _ := strings.Cut(id, "/")
		return name
	}
	return id
}

// statement says what the check just run did, and nothing more.
func statement(in VerifyInput, started time.Time, manifestDigest string, rep *reporting.Report) (attest.Statement, error) {
	f, err := os.Open(in.Archive)
	if err != nil {
		return attest.Statement{}, err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		return attest.Statement{}, err
	}
	p := attest.Predicate{
		SnapshotID: rep.SnapshotID, Level: string(rep.AchievedLevel), Slopack: in.Version,
		Platform: attest.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}, Target: "local",
		StartedAt: started.UTC().Format(time.RFC3339), FinishedAt: time.Now().UTC().Format(time.RFC3339),
		Checks: []attest.Check{}, NotVerified: []string{},
	}
	for _, c := range rep.Checks {
		p.Checks = append(p.Checks, attest.Check{Check: publicCheck(c.ID), Result: string(c.Status)})
	}
	for _, r := range rep.Resources {
		if r.Status == reporting.ItemNotVerified {
			p.NotVerified = append(p.NotVerified, string(r.ID))
		}
	}
	return attest.Statement{
		Type: attest.StatementType, PredicateType: attest.PredicateType, Predicate: p,
		Subject: []attest.Subject{
			{Name: attest.ManifestSubject, Digest: map[string]string{"sha256": manifestDigest}},
			{Name: filepath.Base(in.Archive), Digest: map[string]string{"sha256": hex.EncodeToString(h.Sum(nil))}},
		},
	}, nil
}
