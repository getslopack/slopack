package domain

// FileCheck counts entries, including directories and links. Paths and
// digests stay in the encrypted inventory, never in a public report.
type FileCheck struct {
	Resource ResourceID `json:"resource"`
	Expected int        `json:"expected"`
	Matched  int        `json:"matched"`
	Missing  int        `json:"missing"`
	Changed  int        `json:"changed"`
	Extra    int        `json:"extra"`
}
