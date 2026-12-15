package domain

import "fmt"

// Code is a stable, machine-readable error identifier.
type Code string

const (
	CodeInvalidResource   Code = "resource.invalid"
	CodeInvalidPhase      Code = "capability.invalid_phase"
	CodeDuplicateResource Code = "graph.duplicate_resource"
	CodeMissingDependency Code = "graph.missing_dependency"
	CodeDependencyCycle   Code = "graph.cycle"
)

// Error is a typed domain error. Message must not contain secret values.
type Error struct {
	Code     Code
	Resource ResourceID
	Message  string
	// ConfigFragment is .slopack.yaml that resolves the error, if
	// configuration can. Like Message, it must not contain secret values.
	ConfigFragment string
}

func (e *Error) Error() string {
	if e.Resource == "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s: %s", e.Code, e.Resource, e.Message)
}

func newError(code Code, id ResourceID, format string, args ...any) *Error {
	return &Error{Code: code, Resource: id, Message: fmt.Sprintf(format, args...)}
}
