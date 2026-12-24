package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps the tests away from the user's files.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "termdesk-config-test-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	os.Setenv("HOME", dir)
	os.Setenv(envConfigDir, dir)
	os.Setenv(envConfigPath, filepath.Join(dir, "config.toml"))
	return m.Run()
}
