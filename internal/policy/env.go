package policy

import (
	"slices"
	"strings"
)

// inheritedEnv lists the only variables a child process inherits from slopack.
// Everything else, including archive passphrases and identities, is dropped.
var inheritedEnv = []string{
	"PATH", "HOME", "USER", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "XDG_RUNTIME_DIR",
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
	"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "all_proxy", "no_proxy",
}

// Inherited reports whether a child process inherits the variable from slopack.
func Inherited(name string) bool { return slices.Contains(inheritedEnv, name) }

// ChildEnv builds the environment of a child process from the allowed part of
// parent plus extra variables set explicitly by the caller. Extra wins on conflict.
func ChildEnv(parent []string, extra map[string]string) []string {
	env := make(map[string]string)
	for _, kv := range parent {
		k, v, ok := strings.Cut(kv, "=")
		if ok && slices.Contains(inheritedEnv, k) {
			env[k] = v
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}
