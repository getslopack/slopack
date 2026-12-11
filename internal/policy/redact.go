package policy

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/getslopack/slopack/internal/domain"
)

const CodeSecretInArgs domain.Code = "policy.secret_in_args"

// Redacted replaces removed values in output.
const Redacted = "[redacted]"

var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s@]+@`)

// Redactor removes known secret values and URL credentials from text.
// It reduces leaks in diagnostics; it cannot guarantee that arbitrary text is clean.
type Redactor struct {
	mu     sync.RWMutex
	values []string // longest first, so a secret containing another is removed whole
}

// Add registers secret values. Empty values are ignored.
func (r *Redactor) Add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		if v != "" && !slices.Contains(r.values, v) {
			r.values = append(r.values, v)
		}
	}
	slices.SortFunc(r.values, func(a, b string) int { return len(b) - len(a) })
}

func (r *Redactor) Redact(s string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, Redacted)
	}
	return urlUserinfo.ReplaceAllString(s, "${1}"+Redacted+"@")
}

// CheckArgs rejects command arguments that contain a registered secret.
// Process arguments are visible to other users of the host.
func (r *Redactor) CheckArgs(args []string) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for i, a := range args {
		for _, v := range r.values {
			if strings.Contains(a, v) {
				return &domain.Error{Code: CodeSecretInArgs, Message: fmt.Sprintf("argument %d contains a secret value", i)}
			}
		}
	}
	return nil
}
