package app

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps the tests away from the user's files, programs and shell,
// whose startup files can take a while and start other processes.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "termdesk-app-test-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	// Tests start these programs, which need not be installed.
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	for _, name := range []string{"htop", "lf", "npm"} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexec cat\n"), 0o755)
	}

	for name, value := range map[string]string{
		"HOME":                 dir,
		"PATH":                 bin + ":" + os.Getenv("PATH"),
		"SHELL":                "/bin/sh",
		"TERMDESK_HOME":        dir,
		"TERMDESK_CONFIG_PATH": filepath.Join(dir, "config.toml"),
	} {
		os.Setenv(name, value)
	}
	return m.Run()
}
