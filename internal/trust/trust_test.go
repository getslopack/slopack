package trust

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
)

// sign builds an SSHSIG in Go, independently of ssh-keygen.
func sign(t *testing.T, signer ssh.Signer, message []byte, namespace string) []byte {
	t.Helper()
	h := sha512.Sum512(message)
	signed := append([]byte(magic), ssh.Marshal(struct {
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
		t.Fatal(err)
	}
	blob := append([]byte(magic), ssh.Marshal(struct {
		Version   uint32
		PublicKey []byte
		Namespace string
		Reserved  string
		HashAlg   string
		Signature []byte
	}{1, signer.PublicKey().Marshal(), namespace, "", "sha512", ssh.Marshal(sig)})...)
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob})
}

func newSigner(t *testing.T, key crypto.Signer) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ed25519Signer(t *testing.T) ssh.Signer {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return newSigner(t, priv)
}

func authorized(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func TestVerify(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("format_version: 2\n")
	for name, s := range map[string]ssh.Signer{"ed25519": ed25519Signer(t), "rsa": newSigner(t, rsaKey)} {
		t.Run(name, func(t *testing.T) {
			sig, err := ParseSignature(sign(t, s, msg, NamespaceArchive))
			if err != nil {
				t.Fatal(err)
			}
			if err := sig.Verify(msg, NamespaceArchive); err != nil {
				t.Fatal(err)
			}
			if err := sig.Verify([]byte("format_version: 3\n"), NamespaceArchive); err == nil {
				t.Error("a changed message verified")
			}
			if err := sig.Verify(msg, "git"); err == nil {
				t.Error("another namespace verified")
			}
		})
	}
	for _, bad := range []string{"", "-----BEGIN SSH SIGNATURE-----\nAAAA\n-----END SSH SIGNATURE-----\n", strings.Repeat("x", MaxSignature+1)} {
		if _, err := ParseSignature([]byte(bad)); err == nil {
			t.Errorf("%.40q parsed", bad)
		}
	}
}

// TestKeygen signs with ssh-keygen, as a snapshot does, and checks the
// signature in Go.
func TestKeygen(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	msg := []byte("manifest")
	keygen := KeygenSigner{Runner: platform.Exec{Redactor: &policy.Redactor{}}, Key: key}
	out, err := keygen.SignIn(context.Background(), NamespaceArchive, bytes.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ParseSignature(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := sig.Verify(msg, NamespaceArchive); err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(string(pub)); authorized(sig.Key) != want {
		t.Errorf("key %s, want %s", authorized(sig.Key), want)
	}
	_, err = KeygenSigner{Runner: platform.Exec{Redactor: &policy.Redactor{}}, Key: filepath.Join(dir, "missing")}.SignIn(context.Background(), NamespaceArchive, bytes.NewReader(msg))
	if !hasCode(err, CodeSignFailed) {
		t.Errorf("err = %v", err)
	}

	// A file is signed and checked as a stream, in its own namespace.
	big := bytes.Repeat([]byte("archive"), 1<<20)
	out, err = keygen.SignIn(context.Background(), NamespaceFile, bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	if sig, err = ParseSignature(out); err != nil {
		t.Fatal(err)
	}
	if err := sig.VerifyReader(bytes.NewReader(big), NamespaceFile); err != nil {
		t.Error(err)
	}
	if err := sig.VerifyReader(bytes.NewReader(big[1:]), NamespaceFile); err == nil {
		t.Error("a changed file verified")
	}
	if err := sig.VerifyReader(bytes.NewReader(big), NamespaceArchive); err == nil {
		t.Error("a file signature verified as an archive signature")
	}
}

func hasCode(err error, code domain.Code) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == code
}

func TestParseSigners(t *testing.T) {
	a, b, c := ed25519Signer(t).PublicKey(), ed25519Signer(t).PublicKey(), ed25519Signer(t).PublicKey()
	file := fmt.Sprintf(`# team
alice@example.com %s alice
"bob@example.com,bob@old.example.com" namespaces="git,slopack-*",valid-after="20260101",valid-before="20270101Z" %s
*@example.com cert-authority %s
`, authorized(a), authorized(b), authorized(c))
	signers, err := ParseSigners([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(signers) != 2 || signers[1].Principals != "bob@example.com,bob@old.example.com" {
		t.Fatalf("signers %+v", signers)
	}
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		key  ssh.PublicKey
		ns   string
		at   time.Time
		want string
	}{
		"plain":           {a, NamespaceArchive, at, "alice@example.com"},
		"namespace":       {b, NamespaceArchive, at, "bob@example.com,bob@old.example.com"},
		"other namespace": {b, "file", at, ""},
		"before":          {b, NamespaceArchive, time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC), ""},
		"after":           {b, NamespaceArchive, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), ""},
		"authority":       {c, NamespaceArchive, at, ""},
	} {
		s, ok := Find(signers, tc.key, tc.ns, tc.at)
		if ok != (tc.want != "") || s.Principals != tc.want {
			t.Errorf("%s: %q, %v", name, s.Principals, ok)
		}
	}
	for _, bad := range []string{
		"alice",
		"alice ssh-ed25519 AAAA",
		fmt.Sprintf("alice unknown-option %s", authorized(a)),
		fmt.Sprintf(`alice valid-after="2026" %s`, authorized(a)),
		fmt.Sprintf(`"alice %s`, authorized(a)),
	} {
		if _, err := ParseSigners([]byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestCheck(t *testing.T) {
	s := ed25519Signer(t)
	msg := []byte("manifest")
	sig := sign(t, s, msg, NamespaceArchive)
	trusted := Policy{Signers: []Signer{{Principals: "alice", Key: s.PublicKey()}}}
	now := time.Now()
	cases := map[string]struct {
		sig      []byte
		msg      []byte
		policy   Policy
		status   Status
		warning  domain.Code
		blocking domain.Code
	}{
		"signed":           {sig: sig, msg: msg, policy: trusted, status: StatusSigned},
		"unknown":          {sig: sig, msg: msg, status: StatusUnknownSigner, warning: CodeUnknownSigner},
		"unknown required": {sig: sig, msg: msg, policy: Policy{Require: true}, status: StatusUnknownSigner, blocking: CodeSignatureRequired},
		"unsigned":         {msg: msg, status: StatusUnsigned},
		"unsigned required": {msg: msg, policy: Policy{Require: true}, status: StatusUnsigned,
			blocking: CodeSignatureRequired},
		"changed":       {sig: sig, msg: []byte("other"), policy: trusted, status: StatusInvalid, blocking: CodeSignatureInvalid},
		"other space":   {sig: sign(t, s, msg, "git"), msg: msg, policy: trusted, status: StatusInvalid, blocking: CodeSignatureInvalid},
		"not signature": {sig: []byte("junk"), msg: msg, policy: trusted, status: StatusInvalid, blocking: CodeSignatureInvalid},
	}
	for name, tc := range cases {
		res, warning, err := Check(tc.msg, tc.sig, now, tc.policy)
		if res.Status != tc.status || (tc.warning == "") != (warning == nil) || (tc.blocking == "") != (err == nil) ||
			tc.warning != "" && !hasCode(warning, tc.warning) || tc.blocking != "" && !hasCode(err, tc.blocking) {
			t.Errorf("%s: %+v, %v, %v", name, res, warning, err)
		}
		if tc.status == StatusSigned && (res.Principals != "alice" || res.Fingerprint != Fingerprint(s.PublicKey())) {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

func TestGitHubSigners(t *testing.T) {
	key := authorized(ed25519Signer(t).PublicKey())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice.keys":
			_, _ = fmt.Fprintf(w, "%s\nnot a key\n", key)
		case "/nokeys.keys":
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := GitHubURL
	GitHubURL = srv.URL + "/%s.keys"
	defer func() { GitHubURL = old }()

	signers, err := GitHubSigners(context.Background(), "alice")
	if err != nil || len(signers) != 1 || signers[0].Principals != "github:alice" || authorized(signers[0].Key) != key {
		t.Fatalf("signers %+v, %v", signers, err)
	}
	for _, user := range []string{"nokeys", "missing", "../x", "-x"} {
		if _, err := GitHubSigners(context.Background(), user); !hasCode(err, CodeSignersInvalid) {
			t.Errorf("%s: %v", user, err)
		}
	}
}
