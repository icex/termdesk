package terminal

import (
	"os"
	"testing"
)

// TestMain keeps the tests away from the user's files and shell.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "termdesk-terminal-test-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	os.Setenv("HOME", dir)
	os.Setenv("SHELL", "/bin/sh")
	return m.Run()
}
