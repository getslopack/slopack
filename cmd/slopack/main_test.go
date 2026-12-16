package main

import (
	"os"
	"testing"
)

// TestMain keeps the tests away from the user's config, where snapshot
// would create the user's key.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "slopack-config-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("XDG_CONFIG_HOME", dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
