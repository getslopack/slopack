// Package trusttest signs in Go, as ssh-keygen -Y sign does, for tests that
// should not need ssh-keygen.
package trusttest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/pem"
	"io"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/getslopack/slopack/internal/trust"
)

// Key returns a new Ed25519 signer.
func Key(t testing.TB) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Armored returns the armored SSHSIG of message in namespace.
func Armored(signer ssh.Signer, message []byte, namespace string) ([]byte, error) {
	h := sha512.Sum512(message)
	signed := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Namespace, Reserved, HashAlg string
		Hash                         []byte
	}{namespace, "", "sha512", h[:]})...)
	var sig *ssh.Signature
	var err error
	if as, ok := signer.(ssh.AlgorithmSigner); ok && signer.PublicKey().Type() == ssh.KeyAlgoRSA {
		sig, err = as.SignWithAlgorithm(rand.Reader, signed, ssh.KeyAlgoRSASHA512)
	} else {
		sig, err = signer.Sign(rand.Reader, signed)
	}
	if err != nil {
		return nil, err
	}
	blob := append([]byte("SSHSIG"), ssh.Marshal(struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		HashAlg   string
		Signature []byte
	}{1, signer.PublicKey().Marshal(), namespace, "", "sha512", ssh.Marshal(sig)})...)
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob}), nil
}

// Sign returns a trust.SignFunc that signs with signer.
func Sign(signer ssh.Signer) trust.SignFunc {
	return func(_ context.Context, namespace string, r io.Reader) ([]byte, error) {
		message, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		return Armored(signer, message, namespace)
	}
}
