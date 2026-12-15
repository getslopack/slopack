package trust

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

const (
	CodeUnknownSigner     domain.Code = "trust.unknown_signer"
	CodeSignatureInvalid  domain.Code = "trust.signature_invalid"
	CodeSignatureRequired domain.Code = "trust.signature_required"
	CodeSignFailed        domain.Code = "trust.sign_failed"
	CodeSignersInvalid    domain.Code = "trust.signers_invalid"
)

// Status is what a check found about an archive's signature.
type Status string

const (
	StatusSigned        Status = "signed"
	StatusUnknownSigner Status = "unknown_signer"
	StatusUnsigned      Status = "unsigned"
	StatusInvalid       Status = "invalid"
)

// Result is the signature of an archive, as a check found it.
type Result struct {
	Status Status `json:"status"`
	// Principals name a trusted signer.
	Principals string `json:"principals,omitempty"`
	// Fingerprint is the SHA-256 fingerprint of the signing key.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Policy is whom a check trusts.
type Policy struct {
	Signers []Signer
	// Require turns an unsigned archive and an unknown signer into blockers.
	Require bool
}

// Check checks the signature of a manifest, signed at createdAt. The error
// says why the archive must not be used; a warning is for a signer the
// policy does not trust, when it does not require one.
func Check(manifestData, signature []byte, createdAt time.Time, p Policy) (res Result, warning, err error) {
	if signature == nil {
		res.Status = StatusUnsigned
		if p.Require {
			return res, nil, &domain.Error{Code: CodeSignatureRequired, Message: "the archive is not signed, and a signature is required"}
		}
		return res, nil, nil
	}
	sig, perr := ParseSignature(signature)
	if perr == nil {
		res.Fingerprint = Fingerprint(sig.Key)
		perr = sig.Verify(manifestData, NamespaceArchive)
	}
	if perr != nil {
		res.Status = StatusInvalid
		return res, nil, &domain.Error{Code: CodeSignatureInvalid, Message: "the archive's signature is not valid: " + perr.Error()}
	}
	if res = Trusted(p.Signers, sig.Key, NamespaceArchive, createdAt); res.Status == StatusSigned {
		return res, nil, nil
	}
	e := &domain.Error{Code: CodeUnknownSigner, Message: fmt.Sprintf(
		"the archive is signed by %s, which is not a trusted signer; add the key to allowed_signers to trust it", res.Fingerprint)}
	if p.Require {
		e.Code = CodeSignatureRequired
		return res, nil, e
	}
	return res, e, nil
}

// Trusted says whether a signer of signers may sign with key in namespace
// at t: signed, with its principals, or unknown_signer.
func Trusted(signers []Signer, key ssh.PublicKey, namespace string, t time.Time) Result {
	res := Result{Status: StatusUnknownSigner, Fingerprint: Fingerprint(key)}
	if s, ok := Find(signers, key, namespace, t); ok {
		res.Status, res.Principals = StatusSigned, s.Principals
	}
	return res
}

// DefaultSigners is the allowed signers file read when none is given:
// allowed_signers in $XDG_CONFIG_HOME/slopack, or ~/.config/slopack.
func DefaultSigners() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "slopack", "allowed_signers"), nil
}

// ReadSigners reads an allowed signers file. A missing default file is no
// signers.
func ReadSigners(path string, optional bool) ([]Signer, error) {
	data, err := os.ReadFile(path)
	if optional && os.IsNotExist(err) {
		return nil, nil
	}
	if err == nil {
		var signers []Signer
		if signers, err = ParseSigners(data); err == nil {
			return signers, nil
		}
	}
	return nil, &domain.Error{Code: CodeSignersInvalid, Message: fmt.Sprintf("allowed signers %s: %v", path, err)}
}

var githubUser = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// GitHubURL is where the keys of a GitHub user are; tests replace it.
var GitHubURL = "https://github.com/%s.keys"

// GitHubSigners fetches the public keys of a GitHub user, as signers named
// github:<user> that may sign archives at any time.
func GitHubSigners(ctx context.Context, user string) ([]Signer, error) {
	fail := func(format string, args ...any) error {
		return &domain.Error{Code: CodeSignersInvalid, Message: fmt.Sprintf("GitHub keys of %q: ", user) + fmt.Sprintf(format, args...)}
	}
	if !githubUser.MatchString(user) {
		return nil, fail("not a GitHub user name")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(GitHubURL, user), nil)
	if err != nil {
		return nil, fail("%v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fail("%v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fail("GitHub answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxSigners+1))
	if err != nil || len(data) > MaxSigners {
		return nil, fail("cannot read the keys")
	}
	var out []Signer
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			continue
		}
		out = append(out, Signer{Principals: "github:" + user, Key: key})
	}
	if len(out) == 0 {
		return nil, fail("the user has no SSH keys")
	}
	return out, nil
}

// SignFunc returns the armored SSHSIG of what r reads, in namespace.
type SignFunc func(ctx context.Context, namespace string, r io.Reader) ([]byte, error)

// KeygenSigner signs with ssh-keygen -Y sign, so the private key stays in
// ssh-agent, on a hardware key, or in its file. Key is a public key whose
// private half is in the agent or beside it, or a private key file.
type KeygenSigner struct {
	Runner platform.Runner
	Key    string
}

// SignIn returns the armored SSHSIG of what r reads, in namespace.
func (k KeygenSigner) SignIn(ctx context.Context, namespace string, r io.Reader) ([]byte, error) {
	var out bytes.Buffer
	// Only ssh-keygen reaches the agent; other commands do not inherit it.
	var settings map[string]string
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		settings = map[string]string{"SSH_AUTH_SOCK": sock}
	}
	err := k.Runner.Run(ctx, platform.Command{
		Path: "ssh-keygen", Args: []string{"-Y", "sign", "-n", namespace, "-f", k.Key},
		Settings: settings, Stdin: r, Stdout: &out,
	})
	if err != nil {
		return nil, &domain.Error{Code: CodeSignFailed, Message: fmt.Sprintf("ssh-keygen could not sign with %s: %v", k.Key, err)}
	}
	if _, err := ParseSignature(out.Bytes()); err != nil {
		return nil, &domain.Error{Code: CodeSignFailed, Message: fmt.Sprintf("ssh-keygen wrote no signature: %v", err)}
	}
	return out.Bytes(), nil
}
