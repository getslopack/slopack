package platform

import "testing"

// specialFiles creates files WriteTree must refuse besides links. Windows
// has no FIFOs or device files in the file system.
func specialFiles(*testing.T, string) []string { return nil }
