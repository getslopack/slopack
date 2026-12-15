package application

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"github.com/getslopack/slopack/internal/archive"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/manifest"
	"github.com/getslopack/slopack/internal/planner"
	"github.com/getslopack/slopack/internal/platform"
	"github.com/getslopack/slopack/internal/policy"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
	"github.com/getslopack/slopack/internal/trust"
)

func signingKey(t *testing.T) (trust.KeygenSigner, trust.Signer) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	key := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return trust.KeygenSigner{Runner: platform.Exec{Redactor: &policy.Redactor{}}, Key: key}, trust.Signer{Principals: "alice", Key: pk}
}

func (e *env) signedSnapshot(sign trust.SignFunc) *reporting.Report {
	e.t.Helper()
	if err := os.MkdirAll(e.project, 0o755); err != nil {
		e.t.Fatal(err)
	}
	return Snapshot(context.Background(), SnapshotInput{
		ProjectDir: e.project, ProjectName: "app", Output: e.output,
		Recipients: []age.Recipient{e.identity.Recipient()},
		Adapters:   register(e.t, source()...), Version: "0.0.0-test", Sign: sign,
	})
}

func (e *env) verify(p trust.Policy) *reporting.Report {
	return Verify(context.Background(), VerifyInput{Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelIntegrity,
		StagingParent: e.t.TempDir(), Limits: archive.DefaultLimits(), Trust: p})
}

func TestSignedArchive(t *testing.T) {
	keygen, alice := signingKey(t)
	e := newEnv(t)
	rep := e.signedSnapshot(keygen.SignIn)
	status(t, rep, reporting.StatusPassed)
	fingerprint := trust.Fingerprint(alice.Key)
	if s := rep.Signature; s == nil || s.Status != "signed" || s.Fingerprint != fingerprint {
		t.Fatalf("snapshot signature %+v", s)
	}

	cases := []struct {
		name      string
		policy    trust.Policy
		status    reporting.Status
		signature string
		warning   domain.Code
		blockers  []domain.Code
	}{
		{"trusted", trust.Policy{Signers: []trust.Signer{alice}, Require: true}, reporting.StatusPassed, "signed", "", nil},
		{"unknown", trust.Policy{}, reporting.StatusPassed, "unknown_signer", trust.CodeUnknownSigner, nil},
		{"unknown required", trust.Policy{Require: true}, reporting.StatusBlocked, "unknown_signer", "", []domain.Code{trust.CodeSignatureRequired}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := e.verify(tc.policy)
			status(t, v, tc.status, tc.blockers...)
			if v.Signature == nil || v.Signature.Status != tc.signature || v.Signature.Fingerprint != fingerprint {
				t.Errorf("signature %+v", v.Signature)
			}
			if tc.signature == "signed" && v.Signature.Principals != "alice" {
				t.Errorf("principals %q", v.Signature.Principals)
			}
			if (tc.warning != "") != (len(v.Warnings) == 1 && v.Warnings[0].Code == tc.warning) {
				t.Errorf("warnings %+v", v.Warnings)
			}
			if want := tc.status == reporting.StatusPassed; want != (v.AchievedLevel == reporting.LevelIntegrity) {
				t.Errorf("achieved %q", v.AchievedLevel)
			}
		})
	}
}

// TestBadSignatureChangesNothing checks that a restore refuses an archive
// whose signature does not hold before it writes the target.
func TestBadSignatureChangesNothing(t *testing.T) {
	keygen, alice := signingKey(t)
	cases := map[string]struct {
		sign trust.SignFunc
		code domain.Code
	}{
		"other manifest": {func(ctx context.Context, ns string, r io.Reader) ([]byte, error) {
			b, err := io.ReadAll(r)
			if err != nil {
				return nil, err
			}
			return keygen.SignIn(ctx, ns, bytes.NewReader(append(b, '\n')))
		}, trust.CodeSignatureInvalid},
		"unsigned": {nil, trust.CodeSignatureRequired},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			status(t, e.signedSnapshot(tc.sign), reporting.StatusPassed)
			p := trust.Policy{Signers: []trust.Signer{alice}, Require: true}

			v := e.verify(p)
			status(t, v, reporting.StatusBlocked, tc.code)
			if v.AchievedLevel != "" || len(v.Checks) != 1 || v.Checks[0].Status != reporting.ItemBlocked {
				t.Errorf("verify %+v", v)
			}

			tg := newTarget()
			b := Verify(context.Background(), VerifyInput{
				Archive: e.output, Identities: []age.Identity{e.identity}, Level: reporting.LevelBoot,
				StagingParent: t.TempDir(), Limits: archive.DefaultLimits(), Trust: p,
				Adapters: func(*manifest.Manifest, string) (*registry.Registry, error) {
					return register(t, tg.db, tg.runtime), nil
				},
				Interactive: true, Confirm: func(planner.Plan) bool { return true },
			})
			status(t, b, reporting.StatusBlocked, tc.code)
			if b.AchievedLevel != "" || len(b.Checks) != 1 || b.Checks[0].Status != reporting.ItemBlocked {
				t.Errorf("verify boot %+v", b)
			}

			dir := filepath.Join(t.TempDir(), "restored")
			r := e.restore(tg, dir, func(in *RestoreInput) {
				in.Trust, in.Interactive, in.Confirm = p, true, func(planner.Plan) bool { return true }
			})
			status(t, r, reporting.StatusBlocked, tc.code)
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("target written: %v", err)
			}
		})
	}
}
