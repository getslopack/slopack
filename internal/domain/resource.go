package domain

import "strings"

// ResourceID identifies a resource within a project, in the form "<kind>:<name>".
type ResourceID string

// Kind is the category of a resource. The set is open: new adapters may add kinds.
type Kind string

const (
	KindSource   Kind = "source"
	KindRuntime  Kind = "runtime"
	KindDatabase Kind = "database"
	KindStorage  Kind = "storage"
	KindSecrets  Kind = "secrets"
	KindExternal Kind = "external"
)

// Resource is a node of the project resource graph.
type Resource struct {
	ID        ResourceID
	Kind      Kind
	AdapterID string
	Required  bool
	DependsOn []ResourceID
	// Summary describes what discovery found, for people. It is not part of
	// the plan and must not contain secret values.
	Summary string
}

// Validate checks the resource in isolation, without its dependencies.
func (r Resource) Validate() error {
	kind, name, ok := strings.Cut(string(r.ID), ":")
	if !ok || kind == "" || name == "" {
		return newError(CodeInvalidResource, r.ID, "id must have the form <kind>:<name>")
	}
	if r.Kind == "" {
		return newError(CodeInvalidResource, r.ID, "kind is empty")
	}
	if Kind(kind) != r.Kind {
		return newError(CodeInvalidResource, r.ID, "id prefix %q does not match kind %q", kind, r.Kind)
	}
	if r.AdapterID == "" {
		return newError(CodeInvalidResource, r.ID, "adapter id is empty")
	}
	seen := make(map[ResourceID]struct{}, len(r.DependsOn))
	for _, dep := range r.DependsOn {
		if _, dup := seen[dep]; dup {
			return newError(CodeInvalidResource, r.ID, "dependency %q is listed twice", dep)
		}
		seen[dep] = struct{}{}
	}
	return nil
}
