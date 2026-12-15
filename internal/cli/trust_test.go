package cli

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/trust"
)

// gitConfig answers git config --get from a map.
type gitConfig map[string]string

func (g gitConfig) Run(_ context.Context, c platform.Command) error {
	v, ok := g[c.Args[len(c.Args)-1]]
	if !ok {
		return errors.New("exit status 1")
	}
	_, err := c.Stdout.Write([]byte(v + "\n"))
	return err
}

func TestGitSigningKey(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	const inline = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGVq alice"
	for name, tc := range map[string]struct {
		config gitConfig
		path   string
		inline bool
	}{
		"path":     {gitConfig{"gpg.format": "ssh", "user.signingkey": "/keys/id.pub"}, "/keys/id.pub", false},
		"home":     {gitConfig{"gpg.format": "ssh", "user.signingkey": "~/id.pub"}, filepath.Join(home, "id.pub"), false},
		"literal":  {gitConfig{"gpg.format": "ssh", "user.signingkey": inline}, "", true},
		"key::":    {gitConfig{"gpg.format": "ssh", "user.signingkey": "key::" + inline}, "", true},
		"gpg":      {gitConfig{"user.signingkey": "ABCD"}, "", false},
		"no key":   {gitConfig{"gpg.format": "ssh"}, "", false},
		"no setup": {gitConfig{}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			path, cleanup, err := gitSigningKey(context.Background(), tc.config, ".")
			defer cleanup()
			switch {
			case tc.inline:
				data, rerr := os.ReadFile(path)
				if err != nil || rerr != nil || strings.TrimSpace(string(data)) != inline {
					t.Fatalf("%q, %v, %v", data, err, rerr)
				}
				cleanup()
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Error("the key file was left")
				}
			case tc.path != "":
				if err != nil || path != tc.path {
					t.Errorf("%q, %v", path, err)
				}
			default:
				if err == nil {
					t.Errorf("%q, no error", path)
				}
			}
		})
	}
}

func TestTrustPolicy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("SLOPACK_REQUIRE_SIGNATURE", "")
	policy := func(args ...string) (trust.Policy, error) {
		fs := flag.NewFlagSet("verify", flag.ContinueOnError)
		tf := addTrustFlags(fs)
		if _, err := parse(fs, args); err != nil {
			t.Fatal(err)
		}
		return tf.policy(context.Background())
	}

	if p, err := policy(); err != nil || len(p.Signers) != 0 || p.Require {
		t.Errorf("no default file: %+v, %v", p, err)
	}
	const line = "alice ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"
	if err := os.MkdirAll(filepath.Join(dir, "slopack"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "slopack", "allowed_signers"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := policy("--require-signature"); err != nil || len(p.Signers) != 1 || p.Signers[0].Principals != "alice" || !p.Require {
		t.Errorf("default file: %+v, %v", p, err)
	}
	t.Setenv("SLOPACK_REQUIRE_SIGNATURE", "1")
	if p, _ := policy(); !p.Require {
		t.Error("SLOPACK_REQUIRE_SIGNATURE=1 does not require a signature")
	}
	if _, err := policy("--allowed-signers", filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing --allowed-signers file was accepted")
	}
	if _, err := policy("--signer", "alice"); err == nil {
		t.Error("a signer without github: was accepted")
	}
}
