package app

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
	"time"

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
	for name, script := range map[string]string{"htop": "exec cat", "less": `cat "$1"; exec cat`, "lf": "exec cat", "npm": "exec cat"} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755)
	}

	// A test that changes settings would change them for all others, too. This way
	// they are not saved. Tests that need them use a file of their own.
	config := filepath.Join(dir, "config.toml")
	os.Mkdir(config, 0o755)

	for name, value := range map[string]string{
		"HOME":                 dir,
		"PATH":                 bin + ":" + os.Getenv("PATH"),
		"SHELL":                "/bin/sh",
		"TERMDESK_HOME":        dir,
		"TERMDESK_CONFIG_PATH": config,
		"XDG_RUNTIME_DIR":      dir,
		clientenv.PathVar:      "", // the tests may run inside a termdesk session
	} {
		os.Setenv(name, value)
	}
	return m.Run()
}

var backgroundSave = regexp.MustCompile(`created by \S+\.(switchToProject|saveWorkspaceNow|stashCurrentWorkspace) `)

// waitForSaves waits for workspaces that are being saved in the background. Their
// files would come into a directory that the test is about to remove.
func waitForSaves() {
	stacks := make([]byte, 1<<20)
	for backgroundSave.Match(stacks[:runtime.Stack(stacks, true)]) {
		time.Sleep(time.Millisecond)
	}
}
