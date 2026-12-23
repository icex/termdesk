// Package clientenv carries the attached client's display environment to panes.
//
// A session keeps the environment it was created with, so one started over SSH
// has no WAYLAND_DISPLAY/DISPLAY even after a local terminal attaches. Apps that
// read the clipboard themselves (Claude Code and Codex on Ctrl+V) then fail. Each
// attaching client records its display here and new panes pick it up.
package clientenv

import (
	"os"
	"strings"

	"github.com/icex/termdesk/internal/fileutil"
)

// PathVar names the variable that tells the app where the record lives.
const PathVar = "TERMDESK_CLIENT_ENV"

const maxSize = 16 << 10

func isDisplayKey(key string) bool {
	return key == "WAYLAND_DISPLAY" || key == "DISPLAY" || key == "XAUTHORITY"
}

// Save records the display variables found in env. A client without a display
// (plain SSH, a phone) leaves the previous record alone: panes opened meanwhile
// outlive that client and are often used from the desktop later.
func Save(path string, env []string) error {
	var kept []string
	hasDisplay := false
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		if !isDisplayKey(key) || value == "" {
			continue
		}
		kept = append(kept, kv)
		hasDisplay = hasDisplay || key != "XAUTHORITY"
	}
	if !hasDisplay {
		return nil
	}
	return fileutil.WriteAtomic(path, []byte(strings.Join(kept, "\x00")))
}

// Apply returns env with its display variables replaced by the recorded ones.
// They are replaced as a set, so values from different displays never mix.
func Apply(env []string) []string {
	path := os.Getenv(PathVar)
	if path == "" {
		return env
	}
	data, err := fileutil.ReadBounded(path, maxSize)
	if err != nil || len(data) == 0 {
		return env
	}
	result := make([]string, 0, len(env)+3)
	for _, kv := range env {
		if key, _, _ := strings.Cut(kv, "="); !isDisplayKey(key) {
			result = append(result, kv)
		}
	}
	for _, kv := range strings.Split(string(data), "\x00") {
		if key, _, _ := strings.Cut(kv, "="); isDisplayKey(key) {
			result = append(result, kv)
		}
	}
	return result
}
