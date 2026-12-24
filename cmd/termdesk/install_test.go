package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runInstallStep runs shell code with the functions of install.sh loaded, src
// as the source tree and home as HOME. The installer itself is never started.
func runInstallStep(t *testing.T, src, home, code string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	functions, ok := strings.CutSuffix(strings.TrimSpace(string(script)), `main "$@"`)
	if !ok {
		t.Fatal("install.sh does not end with the call to main")
	}
	step := filepath.Join(src, "step.sh")
	if err := os.WriteFile(step, []byte(functions+code), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, step)
	cmd.Env = append(os.Environ(), "HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

func TestInstallReplacesRunningBinary(t *testing.T) {
	src, home := t.TempDir(), t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	installed := filepath.Join(bin, "termdesk")
	for _, dir := range []string{bin, filepath.Join(src, "bin")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// This test's own binary stands in for a termdesk with a running session.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(self, installed); err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bin", "termdesk"), []byte("new version"), 0o755); err != nil {
		t.Fatal(err)
	}

	runInstallStep(t, src, home, "OS=linux; install_binary")

	if got, err := os.ReadFile(installed); err != nil || string(got) != "new version" {
		t.Errorf("installed binary was not replaced (%v)", err)
	}
	if info, err := os.Stat(installed); err != nil || info.Mode()&0o100 == 0 {
		t.Errorf("installed binary is not executable (%v)", err)
	}
	files, _ := filepath.Glob(filepath.Join(bin, "*"))
	if want := []string{filepath.Join(bin, "td"), installed}; strings.Join(files, " ") != strings.Join(want, " ") {
		t.Errorf("installed files = %v, want %v", files, want)
	}
}
