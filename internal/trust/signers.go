package trust

import (
	"bufio"
	"bytes"
	"fmt"
	"path"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Signer is a key trusted to sign archives, as a line of an allowed
// signers file says.
type Signer struct {
	// Principals name the signer, as the file lists them.
	Principals string
	Key        ssh.PublicKey
	// Namespaces are patterns of the namespaces the key may sign in; none
	// means any.
	Namespaces []string
	// ValidAfter and ValidBefore bound the time of the signature; zero is
	// no bound.
	ValidAfter, ValidBefore time.Time
}

// MaxSigners bounds the size of an allowed signers file.
const MaxSigners = 1 << 20

// ParseSigners reads an allowed signers file, in the format of ssh-keygen
// and Git: principals, options, and a key on each line. Lines for
// certificate authorities are left out: slopack checks plain keys only.
func ParseSigners(data []byte) ([]Signer, error) {
	if len(data) > MaxSigners {
		return nil, fmt.Errorf("allowed signers file is larger than %d bytes", MaxSigners)
	}
	var out []Signer
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), MaxSigners)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		s, ca, err := parseSigner(line)
		if err != nil {
			return nil, fmt.Errorf("allowed signers line %d: %w", n, err)
		}
		if !ca {
			out = append(out, s)
		}
	}
	return out, sc.Err()
}

func parseSigner(line string) (s Signer, ca bool, err error) {
	var rest string
	if line[0] == '"' {
		end := strings.IndexByte(line[1:], '"')
		if end < 0 {
			return s, false, fmt.Errorf("unterminated quoted principals")
		}
		s.Principals, rest = line[1:end+1], line[end+2:]
	} else {
		s.Principals, rest, _ = strings.Cut(line, " ")
	}
	if s.Principals == "" {
		return s, false, fmt.Errorf("no principals")
	}
	key, _, options, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(rest)))
	if err != nil {
		return s, false, fmt.Errorf("key: %w", err)
	}
	s.Key = key
	for _, o := range options {
		name, value, _ := strings.Cut(o, "=")
		value = strings.Trim(value, `"`)
		switch strings.ToLower(name) {
		case "cert-authority":
			ca = true
		case "namespaces":
			s.Namespaces = strings.Split(value, ",")
		case "valid-after":
			if s.ValidAfter, err = parseTime(value); err != nil {
				return s, false, err
			}
		case "valid-before":
			if s.ValidBefore, err = parseTime(value); err != nil {
				return s, false, err
			}
		default:
			return s, false, fmt.Errorf("unknown option %q", name)
		}
	}
	return s, ca, nil
}

// parseTime reads YYYYMMDD[HHMM[SS]], in local time unless it ends in Z.
func parseTime(v string) (time.Time, error) {
	loc := time.Local
	if t, ok := strings.CutSuffix(v, "Z"); ok {
		v, loc = t, time.UTC
	}
	for _, layout := range []string{"20060102", "200601021504", "20060102150405"} {
		if len(v) == len(layout) {
			if t, err := time.ParseInLocation(layout, v, loc); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("time %q is not YYYYMMDD[HHMM[SS]][Z]", v)
}

// Find returns the signer of key allowed to sign in namespace at t.
func Find(signers []Signer, key ssh.PublicKey, namespace string, t time.Time) (Signer, bool) {
	k := key.Marshal()
	for _, s := range signers {
		if !bytes.Equal(s.Key.Marshal(), k) {
			continue
		}
		if !s.ValidAfter.IsZero() && t.Before(s.ValidAfter) || !s.ValidBefore.IsZero() && !t.Before(s.ValidBefore) {
			continue
		}
		if len(s.Namespaces) > 0 && !matchAny(s.Namespaces, namespace) {
			continue
		}
		return s, true
	}
	return Signer{}, false
}

func matchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if ok, err := path.Match(strings.TrimSpace(p), s); err == nil && ok {
			return true
		}
	}
	return false
}
