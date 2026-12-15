package cli

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"

	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/trust"
)

// signer returns what signs the manifest of a snapshot, or nil if it is not
// signed: the key of --sign-key, or with --sign alone Git's signing key
// when Git signs with SSH. cleanup removes a key file it wrote.
func signer(ctx context.Context, run platform.Runner, projectDir string, sign bool, key string) (signFunc func(context.Context, []byte) ([]byte, error), cleanup func(), err error) {
	cleanup = func() {}
	if !sign && key == "" {
		return nil, cleanup, nil
	}
	if key == "" {
		if key, cleanup, err = gitSigningKey(ctx, run, projectDir); err != nil {
			return nil, cleanup, err
		}
	}
	if _, err := os.Stat(key); err != nil {
		cleanup()
		return nil, func() {}, usageError("signing key: %v", err)
	}
	return trust.KeygenSigner{Runner: run, Key: key}.Sign, cleanup, nil
}

// gitSigningKey is Git's user.signingkey when gpg.format is ssh. A key
// given inline is written to a file, for ssh-keygen to find in the agent.
func gitSigningKey(ctx context.Context, run platform.Runner, dir string) (string, func(), error) {
	none := func() {}
	get := func(name string) string {
		var out bytes.Buffer
		_ = run.Run(ctx, platform.Command{Path: "git", Args: []string{"-C", dir, "config", "--get", name}, Stdout: &out})
		return strings.TrimSpace(out.String())
	}
	key := get("user.signingkey")
	if get("gpg.format") != "ssh" || key == "" {
		return "", none, usageError("--sign needs --sign-key, or Git set to sign with SSH (gpg.format ssh and user.signingkey)")
	}
	inline, ok := strings.CutPrefix(key, "key::")
	if !ok && !strings.HasPrefix(key, "ssh-") && !strings.HasPrefix(key, "ecdsa-") && !strings.HasPrefix(key, "sk-") {
		if rest, home := strings.CutPrefix(key, "~/"); home {
			h, err := os.UserHomeDir()
			if err != nil {
				return "", none, usageError("signing key: %v", err)
			}
			key = filepath.Join(h, rest)
		}
		return key, none, nil
	}
	if !ok {
		inline = key
	}
	f, err := os.CreateTemp("", "slopack-signing-key-*.pub")
	if err != nil {
		return "", none, err
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	_, err = f.WriteString(inline + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		cleanup()
		return "", none, err
	}
	return f.Name(), cleanup, nil
}

// trustFlags are the flags of whom verify and restore trust to sign.
type trustFlags struct {
	allowedSigners *string
	signers        list
	require        *bool
}

func addTrustFlags(fs *flag.FlagSet) *trustFlags {
	t := &trustFlags{
		allowedSigners: fs.String("allowed-signers", "", ""),
		require:        fs.Bool("require-signature", false, ""),
	}
	fs.Var(&t.signers, "signer", "")
	return t
}

// policy reads the allowed signers, and fetches the keys of GitHub users
// only when --signer names them.
func (t *trustFlags) policy(ctx context.Context) (trust.Policy, error) {
	p := trust.Policy{Require: *t.require || os.Getenv("SLOPACK_REQUIRE_SIGNATURE") == "1"}
	path, optional := *t.allowedSigners, false
	if path == "" {
		var err error
		if path, err = trust.DefaultSigners(); err != nil {
			return p, usageError("allowed signers: %v", err)
		}
		optional = true
	}
	signers, err := trust.ReadSigners(path, optional)
	if err != nil {
		return p, err
	}
	p.Signers = signers
	for _, s := range t.signers {
		user, ok := strings.CutPrefix(s, "github:")
		if !ok {
			return p, usageError("--signer must be github:<user>, got %q", s)
		}
		keys, err := trust.GitHubSigners(ctx, user)
		if err != nil {
			return p, err
		}
		p.Signers = append(p.Signers, keys...)
	}
	return p, nil
}
