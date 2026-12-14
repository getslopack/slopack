package domain

// OperatingSystems are the systems slopack runs on, by GOOS name, sorted.
var OperatingSystems = []string{"darwin", "linux", "windows"}

// PlatformLimit restricts the systems a snapshot can be restored on.
type PlatformLimit struct {
	// OS are the systems it can be restored on, by GOOS name.
	OS []string
	// Code and Message say why.
	Code    Code
	Message string
}
