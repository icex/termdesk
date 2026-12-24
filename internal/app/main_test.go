package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/icex/termdesk/internal/clientenv"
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
		"XDG_RUNTIME_DIR":      dir,
		clientenv.PathVar:      "", // the tests may run inside a termdesk session
	} {
		os.Setenv(name, value)
	}
	return m.Run()
}
