package cli

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"filippo.io/age"
	"github.com/getslopack/slopack/internal/application"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/reporting"
)

// CodeKeyCreated warns that snapshot created the user's key, without which
// the archive cannot be opened.
const CodeKeyCreated domain.Code = "key.created"

// DefaultKeyPath is the user's key: key.agekey in $XDG_CONFIG_HOME/slopack,
// or ~/.config/slopack. snapshot encrypts to it when given no recipient, and
// creates it if it is missing; verify, restore, and extract decrypt with it
// when given no identity.
func DefaultKeyPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "slopack", "key.agekey"), nil
}

// userRecipient returns the recipient of the user's key, and the warning
// that it was created, if it was missing.
func userRecipient() (*age.HybridRecipient, *domain.Error, error) {
	path, err := DefaultKeyPath()
	if err != nil {
		return nil, nil, err
	}
	var ids []age.Identity
	var created *domain.Error
	if _, err = os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		ids, err = createKey(path)
		created = &domain.Error{Code: CodeKeyCreated, Message: fmt.Sprintf(
			"created your key in %s; archives made for it open only with it, so keep a copy somewhere safe, "+
				"such as a password manager, and pass it with --identity on another machine", path)}
	} else if err == nil {
		ids, err = readIdentities(path)
	}
	if err != nil {
		return nil, nil, err
	}
	if id, ok := ids[0].(*age.HybridIdentity); ok {
		return id.Recipient(), created, nil
	}
	return nil, nil, usageError("%s is not a post-quantum age key; pass --recipient", path)
}

// key shows where the user's key is and its public key, which others pass
// to --recipient, creating the key if it is missing.
func key(args []string) (*reporting.Report, bool, error) {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	json := fs.Bool("json", false, "")
	positional, err := parse(fs, args)
	switch {
	case err != nil:
		return nil, *json, err
	case len(positional) > 0:
		return nil, *json, usageError("key takes no arguments, got %q", positional)
	}
	r, created, err := userRecipient()
	if err != nil {
		return nil, *json, err
	}
	path, err := DefaultKeyPath()
	if err != nil {
		return nil, *json, err
	}
	rep := reporting.New(application.NewID(), "key")
	if created != nil {
		rep.Add(created)
	}
	rep.KeyFile, rep.Recipient = path, r.String()
	return rep, *json, nil
}

// userIdentities reads the user's key, for an archive opened without
// --identity or --passphrase.
func userIdentities() ([]age.Identity, error) {
	path, err := DefaultKeyPath()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, usageError("pass --identity or --passphrase: there is no key in %s, which snapshot creates", path)
	}
	return readIdentities(path)
}

// createKey writes a new post-quantum age key to path, readable only by
// the user, in the format of age-keygen.
func createKey(path string) ([]age.Identity, error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprintf(f, "# created: %s\n# public key: %s\n%s\n", time.Now().Format(time.RFC3339), id.Recipient(), id)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return []age.Identity{id}, nil
}
