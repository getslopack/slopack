package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// CheckType is what an application check does.
type CheckType string

const (
	// CheckHTTP sends GET to a service's port from inside its network.
	CheckHTTP CheckType = "http"
	// CheckExec runs a command in a service; it passes if it exits with 0.
	CheckExec CheckType = "exec"
	// CheckSQL runs a query in a database resource.
	CheckSQL CheckType = "sql"
)

// Check is an application check of a project, run by verify --level
// application once the project is up. Which fields apply depends on Type.
type Check struct {
	Type CheckType `yaml:"type"`
	// Service is the Compose service of an http or exec check; empty for the
	// application of a runtime that has no services, such as a recipe.
	Service string `yaml:"service,omitempty"`
	// Port, Path and ExpectedStatus are the request of an http check.
	Port           int    `yaml:"port,omitempty"`
	Path           string `yaml:"path,omitempty"`
	ExpectedStatus int    `yaml:"expected_status,omitempty"`
	// Command is the argument list of an exec check.
	Command []string `yaml:"command,omitempty"`
	// Resource, Query and Expected are an sql check: the query runs in the
	// database resource, and if Expected is set, its output must equal it.
	Resource ResourceID `yaml:"resource,omitempty"`
	Query    string     `yaml:"query,omitempty"`
	Expected string     `yaml:"expected,omitempty"`
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// Validate checks the fields of the check's type, and that no other is set.
func (c Check) Validate() error {
	var other []string
	set := func(name string, isSet bool) {
		if isSet {
			other = append(other, name)
		}
	}
	switch c.Type {
	case CheckHTTP:
		switch {
		case c.Service != "" && !serviceName.MatchString(c.Service):
			return errors.New("service must be a Compose service name")
		case c.Port < 1 || c.Port > 65535:
			return errors.New("port must be between 1 and 65535")
		case !strings.HasPrefix(c.Path, "/") || len(c.Path) > 1024 || strings.ContainsFunc(c.Path, func(r rune) bool { return r <= ' ' || r >= 0x7f }):
			return errors.New("path must start with / and hold printable ASCII without spaces, at most 1024 bytes")
		case c.ExpectedStatus < 100 || c.ExpectedStatus > 599:
			return errors.New("expected_status must be an HTTP status code")
		}
		set("command", len(c.Command) > 0)
		set("resource", c.Resource != "")
		set("query", c.Query != "")
		set("expected", c.Expected != "")
	case CheckExec:
		switch {
		case c.Service != "" && !serviceName.MatchString(c.Service):
			return errors.New("service must be a Compose service name")
		case len(c.Command) == 0 || c.Command[0] == "":
			return errors.New("command must be a list of arguments, starting with the program")
		case strings.ContainsRune(strings.Join(c.Command, ""), 0):
			return errors.New("command must not hold NUL")
		}
		set("port", c.Port != 0)
		set("path", c.Path != "")
		set("expected_status", c.ExpectedStatus != 0)
		set("resource", c.Resource != "")
		set("query", c.Query != "")
		set("expected", c.Expected != "")
	case CheckSQL:
		kind, name, _ := strings.Cut(string(c.Resource), ":")
		switch {
		case Kind(kind) != KindDatabase || name == "":
			return errors.New("resource must be a database resource, such as database:main")
		case strings.TrimSpace(c.Query) == "":
			return errors.New("query is required")
		}
		set("service", c.Service != "")
		set("port", c.Port != 0)
		set("path", c.Path != "")
		set("expected_status", c.ExpectedStatus != 0)
		set("command", len(c.Command) > 0)
	default:
		return fmt.Errorf("type must be %s, %s or %s", CheckHTTP, CheckExec, CheckSQL)
	}
	if len(other) > 0 {
		return fmt.Errorf("%s does not apply to a %s check", strings.Join(other, ", "), c.Type)
	}
	return nil
}

// String describes the check in a plan and a report, in one line.
func (c Check) String() string {
	switch c.Type {
	case CheckHTTP:
		return fmt.Sprintf("http GET %s:%d%s", c.target(), c.Port, c.Path)
	case CheckExec:
		args := make([]string, len(c.Command))
		for i, a := range c.Command {
			args[i] = a
			if a == "" || strings.ContainsFunc(a, func(r rune) bool { return r <= ' ' || r == '"' || r >= 0x7f }) {
				args[i] = strconv.Quote(a)
			}
		}
		return fmt.Sprintf("exec %s: %s", c.target(), strings.Join(args, " "))
	case CheckSQL:
		q := strings.Join(strings.Fields(c.Query), " ")
		if r := []rune(q); len(r) > 80 {
			q = string(r[:77]) + "..."
		}
		return fmt.Sprintf("sql %s: %s", c.Resource, q)
	}
	return string(c.Type)
}

// target names where an http or exec check runs.
func (c Check) target() string {
	if c.Service == "" {
		return "app"
	}
	return c.Service
}
