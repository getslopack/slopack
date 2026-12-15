// Package attest writes and reads attestations: signed statements that an
// archive was restored and checked, as in-toto statements in DSSE envelopes.
package attest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/getslopack/slopack/internal/trust"
)

const (
	PayloadType   = "application/vnd.in-toto+json"
	StatementType = "https://in-toto.io/Statement/v1"
	PredicateType = "https://getslopack.dev/attestation/verify/v1"
	// Suffix names the attestations of an archive: app.slopack.att.
	Suffix = ".att"
	// ManifestSubject names the archive's manifest in a statement.
	ManifestSubject = "manifest.yaml"
)

// Limits of an attestations file and of one envelope in it.
const (
	MaxFile = 64 << 20
	MaxLine = 1 << 20
)

type Statement struct {
	Type          string    `json:"_type"`
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"`
	Predicate     Predicate `json:"predicate"`
}

type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// Predicate is what was checked. It holds no secrets, paths, or host names.
type Predicate struct {
	SnapshotID string   `json:"snapshot_id"`
	Level      string   `json:"level"`
	Slopack    string   `json:"slopack"`
	Platform   Platform `json:"platform"`
	// Target is where the archive was restored: local, for a sandbox.
	Target     string  `json:"target"`
	StartedAt  string  `json:"started_at"`
	FinishedAt string  `json:"finished_at"`
	Checks     []Check `json:"checks"`
	// NotVerified are the resources the check could not verify.
	NotVerified []string `json:"not_verified"`
}

type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

type Check struct {
	Check  string `json:"check"`
	Result string `json:"result"`
}

// Digest returns the SHA-256 the statement gives for subject name.
func (s *Statement) Digest(name string) string {
	for _, sub := range s.Subject {
		if sub.Name == name {
			return sub.Digest["sha256"]
		}
	}
	return ""
}

type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     []byte      `json:"payload"`
	Signatures  []Signature `json:"signatures"`
}

type Signature struct {
	// KeyID is the SHA-256 fingerprint of the key, a hint only.
	KeyID string `json:"keyid"`
	// Sig is a binary SSHSIG over the pre-authentication encoding.
	Sig []byte `json:"sig"`
}

// PAE is DSSE's pre-authentication encoding of a payload.
func PAE(payloadType string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString("DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(payload)) + " ")
	b.Write(payload)
	return b.Bytes()
}

// Seal signs a statement and returns its envelope as one line of JSON.
func Seal(ctx context.Context, st Statement, sign trust.SignFunc) ([]byte, error) {
	payload, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	armored, err := sign(ctx, trust.NamespaceAttestation, bytes.NewReader(PAE(PayloadType, payload)))
	if err != nil {
		return nil, err
	}
	blob, err := trust.Unarmor(armored)
	if err != nil {
		return nil, err
	}
	sig, err := trust.ParseSignatureBlob(blob)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{PayloadType: PayloadType, Payload: payload,
		Signatures: []Signature{{KeyID: trust.Fingerprint(sig.Key), Sig: blob}}})
}

// Append adds an envelope to an attestations file, never rewriting the
// envelopes already in it.
func Append(path string, envelope []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(envelope, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Found is an attestation read from a file. Statement is set only if an
// envelope's signature holds; Err says why it does not.
type Found struct {
	Statement *Statement
	Signer    trust.Result
	Err       error
}

// ReadFile reads the attestations of an archive and checks their
// signatures against signers. A missing file holds none.
func ReadFile(path string, signers []trust.Signer) ([]Found, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || info.Size() > MaxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, MaxFile)
	}
	var out []Found
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), MaxLine)
	for sc.Scan() {
		if line := bytes.TrimSpace(sc.Bytes()); len(line) > 0 {
			out = append(out, Open(line, signers))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// Open checks one envelope: its first signature that holds names the
// signer, trusted as of the statement's finished_at.
func Open(line []byte, signers []trust.Signer) Found {
	var env Envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return Found{Signer: trust.Result{Status: trust.StatusInvalid}, Err: fmt.Errorf("not a DSSE envelope: %w", err)}
	}
	if env.PayloadType != PayloadType {
		return Found{Signer: trust.Result{Status: trust.StatusInvalid}, Err: fmt.Errorf("payload type %q is not an in-toto statement", env.PayloadType)}
	}
	pae := PAE(env.PayloadType, env.Payload)
	var sig *trust.Signature
	for _, s := range env.Signatures {
		parsed, err := trust.ParseSignatureBlob(s.Sig)
		if err == nil && parsed.Verify(pae, trust.NamespaceAttestation) == nil {
			sig = parsed
			break
		}
	}
	if sig == nil {
		return Found{Signer: trust.Result{Status: trust.StatusInvalid}, Err: errors.New("no signature of the envelope holds")}
	}
	var st Statement
	if err := json.Unmarshal(env.Payload, &st); err != nil || st.Type != StatementType || st.PredicateType != PredicateType {
		return Found{Signer: trust.Result{Status: trust.StatusInvalid, Fingerprint: trust.Fingerprint(sig.Key)},
			Err: errors.New("the payload is not a slopack verify statement")}
	}
	finished, _ := time.Parse(time.RFC3339, st.Predicate.FinishedAt)
	return Found{Statement: &st, Signer: trust.Trusted(signers, sig.Key, trust.NamespaceAttestation, finished)}
}
