// Package trust signs archives with SSH keys and checks who signed them.
package trust

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/pem"
	"errors"
	"fmt"

	"golang.org/x/crypto/ssh"
)

// NamespaceArchive is the SSHSIG namespace of an archive's manifest.
const NamespaceArchive = "slopack-archive@getslopack.dev"

// MaxSignature bounds the size of an armored signature.
const MaxSignature = 16 << 10

const magic = "SSHSIG"

// Signature is a parsed SSHSIG, as ssh-keygen -Y sign writes it.
type Signature struct {
	Key       ssh.PublicKey
	Namespace string
	hashAlg   string
	sig       *ssh.Signature
}

// ParseSignature reads an armored SSHSIG.
func ParseSignature(armored []byte) (*Signature, error) {
	if len(armored) > MaxSignature {
		return nil, fmt.Errorf("signature is larger than %d bytes", MaxSignature)
	}
	block, rest := pem.Decode(armored)
	if block == nil || block.Type != "SSH SIGNATURE" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("not an armored SSH signature")
	}
	blob, ok := bytes.CutPrefix(block.Bytes, []byte(magic))
	if !ok {
		return nil, errors.New("not an SSHSIG")
	}
	var w struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		HashAlg   string
		Signature []byte
	}
	if err := ssh.Unmarshal(blob, &w); err != nil {
		return nil, fmt.Errorf("SSHSIG: %w", err)
	}
	if w.Version != 1 {
		return nil, fmt.Errorf("SSHSIG version %d is not supported", w.Version)
	}
	if w.HashAlg != "sha256" && w.HashAlg != "sha512" {
		return nil, fmt.Errorf("SSHSIG hash %q is not supported", w.HashAlg)
	}
	key, err := ssh.ParsePublicKey(w.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("SSHSIG key: %w", err)
	}
	if _, cert := key.(*ssh.Certificate); cert {
		return nil, errors.New("signatures by SSH certificates are not supported")
	}
	sig := new(ssh.Signature)
	if err := ssh.Unmarshal(w.Signature, sig); err != nil {
		return nil, fmt.Errorf("SSHSIG signature: %w", err)
	}
	return &Signature{Key: key, Namespace: w.Namespace, hashAlg: w.HashAlg, sig: sig}, nil
}

// Verify checks that the signature is over message in namespace.
func (s *Signature) Verify(message []byte, namespace string) error {
	if s.Namespace != namespace {
		return fmt.Errorf("signed for namespace %q, not %q", s.Namespace, namespace)
	}
	// ssh-rsa signatures use SHA-1, which PROTOCOL.sshsig does not allow.
	if s.Key.Type() == ssh.KeyAlgoRSA && s.sig.Format != ssh.KeyAlgoRSASHA256 && s.sig.Format != ssh.KeyAlgoRSASHA512 {
		return fmt.Errorf("RSA signature format %q is not allowed", s.sig.Format)
	}
	var digest []byte
	if s.hashAlg == "sha256" {
		h := sha256.Sum256(message)
		digest = h[:]
	} else {
		h := sha512.Sum512(message)
		digest = h[:]
	}
	signed := append([]byte(magic), ssh.Marshal(struct {
		Namespace string
		Reserved  string
		HashAlg   string
		Hash      []byte
	}{namespace, "", s.hashAlg, digest})...)
	if err := s.Key.Verify(signed, s.sig); err != nil {
		return errors.New("the signature does not match")
	}
	return nil
}

// Fingerprint is the key's SHA-256 fingerprint, as ssh-keygen -l prints it.
func Fingerprint(key ssh.PublicKey) string { return ssh.FingerprintSHA256(key) }
