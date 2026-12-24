package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/icex/termdesk/internal/trust"
	"github.com/icex/termdesk/pkg/geometry"
)

func TestConcurrentSavesNewestSnapshotWins(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TERMDESK_HOME", t.TempDir())
	t.Setenv("TERMDESK_CONFIG_PATH", filepath.Join(t.TempDir(), "config.toml"))
	states := []WorkspaceState{{CapturedAt: time.Now().Add(-time.Second), FocusedID: "old"}, {CapturedAt: time.Now(), FocusedID: "new"}}
	var wg sync.WaitGroup
	for _, state := range states {
		wg.Add(1)
		go func(s WorkspaceState) {
			defer wg.Done()
			if err := SaveWorkspace(s, dir); err != nil {
				t.Error(err)
			}
		}(state)
	}
	wg.Wait()
	got, err := LoadWorkspace(dir)
	if err != nil || got.FocusedID != "new" {
		t.Fatalf("stale save won: %+v %v", got, err)
	}
	if !got.Trusted {
		t.Fatal("generated workspace not trusted")
	}
}
func TestSavedSecretsArePrivateAndBuffersStayIndependent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TERMDESK_HOME", home)
	t.Setenv("TERMDESK_CONFIG_PATH", filepath.Join(home, "config.toml"))
	other := SaveBuffer("other", "other workspace secret")
	state := WorkspaceState{Windows: []WindowState{{ID: "current", Width: 80, Height: 24, BufferContent: "current secret"}}, Clipboard: []string{"clipboard secret"}}
	if err := SaveWorkspace(state, ""); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{GetWorkspacePath(""), filepath.Join(buffersDir(), bufferPrefix(GetWorkspacePath(""))+"current.buf.gz")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&077 != 0 {
			t.Fatalf("not private: %s %v", path, err)
		}
	}
	if LoadBuffer(other) != "other workspace secret" {
		t.Fatal("another workspace buffer lost")
	}
	got, err := LoadWorkspace("")
	if err != nil || LoadBuffer(got.Windows[0].BufferFile) != "current secret" {
		t.Fatal("saved buffer missing")
	}
}
func TestUntrustedAndMalformedWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TERMDESK_HOME", home)
	t.Setenv("TERMDESK_CONFIG_PATH", filepath.Join(home, "config.toml"))
	dir := t.TempDir()
	state := WorkspaceState{Version: 1, SavedAt: time.Now(), Windows: []WindowState{{ID: "w", Width: 80, Height: 24, SplitTree: "S:H:0.5 L:a", Panes: []PaneState{{TermID: "a"}}}}}
	path := GetWorkspacePath(dir)
	os.WriteFile(path, []byte(serializeWorkspace(state)), 0600)
	if _, err := LoadWorkspace(dir); err == nil {
		t.Fatal("incomplete split accepted")
	}
	state.Windows = nil
	os.WriteFile(path, []byte(serializeWorkspace(state)), 0600)
	got, err := LoadWorkspace(dir)
	if err != nil || got.Trusted {
		t.Fatal("unapproved file trusted")
	}
	if err := trust.Record(path); err != nil {
		t.Fatal(err)
	}
	got, err = LoadWorkspace(dir)
	if err != nil || !got.Trusted {
		t.Fatal("approved file rejected")
	}
	data, _ := os.ReadFile(path)
	os.WriteFile(path, append(data, []byte("# changed\n")...), 0600)
	got, _ = LoadWorkspace(dir)
	if got.Trusted {
		t.Fatal("changed contents inherited trust")
	}
}
func TestBufferPathTraversalRejected(t *testing.T) {
	t.Setenv("TERMDESK_HOME", t.TempDir())
	if SaveBuffer("../escape", "secret") != "" || LoadBuffer("../escape") != "" {
		t.Fatal("unsafe buffer ID accepted")
	}
}
func TestHugePaneCountIsBounded(t *testing.T) {
	var state WorkspaceState
	parseWorkspace(&state, "[[window]]\npane_count = 1000000000\n")
	if len(state.Windows) != 1 || len(state.Windows[0].Panes) > 64 {
		t.Fatal("unbounded allocation")
	}
}

// Any repository can contain a workspace file, and it is parsed before the
// user is asked to trust it.
func TestMalformedWorkspaceIsHarmless(t *testing.T) {
	t.Setenv("TERMDESK_HOME", t.TempDir())
	for name, content := range map[string]string{
		"negative pane": "[[window]]\npane_-1_id = \"x\"\n",
		"huge pane":     "[[window]]\npane_20000000_id = \"x\"\n",
		"many windows":  strings.Repeat("[[window]]\npane_count = 64\n", 1000),
	} {
		t.Run(name, func(t *testing.T) {
			var state WorkspaceState
			parseWorkspace(&state, content)
			panes := 0
			for _, w := range state.Windows {
				panes += len(w.Panes)
			}
			if panes > 65*64 {
				t.Errorf("%d bytes made %d windows with %d panes", len(content), len(state.Windows), panes)
			}

			dir := t.TempDir()
			os.WriteFile(GetWorkspacePath(dir), []byte("version = 1\nsaved_at = \"2026-01-01T00:00:00Z\"\n"+content), 0600)
			if _, err := LoadWorkspace(dir); err == nil {
				t.Error("malformed file accepted")
			}
		})
	}
}

// Restoring a maximized window gives its terminal the size from the file.
func TestHugeRestoreSizeIsRefused(t *testing.T) {
	state := &WorkspaceState{Version: 1, SavedAt: time.Now(), Windows: []WindowState{{ID: "w", Width: 80, Height: 24}}}
	for _, c := range []struct {
		rect geometry.Rect
		want bool
	}{
		{geometry.Rect{X: 3, Y: 3, Width: 80, Height: 24}, true},
		{geometry.Rect{X: -5, Y: 0, Width: 4096, Height: 256}, true},
		{geometry.Rect{Width: 1 << 40, Height: 24}, false},
		{geometry.Rect{Width: 80, Height: 1 << 40}, false},
		{geometry.Rect{Width: 4000, Height: 4000}, false},
	} {
		state.Windows[0].PreMaxRect = &c.rect
		if got := isValidWorkspace(state); got != c.want {
			t.Errorf("restore size %+v valid = %v, want %v", c.rect, got, c.want)
		}
	}
}

// The file may be a link to something that never ends, like /dev/zero.
func TestSaveDoesNotReadEndlessFile(t *testing.T) {
	t.Setenv("TERMDESK_HOME", t.TempDir())
	dir := t.TempDir()
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	os.Symlink(fifo, GetWorkspacePath(dir))
	saved := make(chan error, 1)
	go func() { saved <- SaveWorkspace(WorkspaceState{CapturedAt: time.Now()}, dir) }()
	select {
	case err := <-saved:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("save does not end")
	}
	if got, err := LoadWorkspace(dir); err != nil || got == nil {
		t.Errorf("saved workspace = %v, %v", got, err)
	}
}

func TestBlockedSavePreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := GetWorkspacePath(dir)
	os.WriteFile(path, []byte("original"), 0600)
	if SaveWorkspace(WorkspaceState{SaveBlocked: true}, dir) == nil {
		t.Fatal("save was allowed")
	}
	data, _ := os.ReadFile(path)
	if strings.TrimSpace(string(data)) != "original" {
		t.Fatal("original overwritten")
	}
}

func TestScopedCleanupKeepsOtherSavedWorkspaces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TERMDESK_HOME", home)
	t.Setenv("TERMDESK_CONFIG_PATH", filepath.Join(home, "config.toml"))
	a, b := t.TempDir(), t.TempDir()
	state := WorkspaceState{Windows: []WindowState{{ID: "same-id", Width: 80, Height: 24, BufferContent: "workspace A"}}}
	if err := SaveWorkspace(state, a); err != nil {
		t.Fatal(err)
	}
	first, _ := LoadWorkspace(a)
	state.Windows[0].BufferContent = "workspace B"
	if err := SaveWorkspace(state, b); err != nil {
		t.Fatal(err)
	}
	second, _ := LoadWorkspace(b)
	if first.Windows[0].BufferFile == second.Windows[0].BufferFile {
		t.Fatal("workspace buffer names collide")
	}
	if err := SaveWorkspace(WorkspaceState{}, b); err != nil {
		t.Fatal(err)
	}
	if LoadBuffer(first.Windows[0].BufferFile) != "workspace A" {
		t.Fatal("another saved workspace lost its buffer")
	}
	if LoadBuffer(second.Windows[0].BufferFile) != "" {
		t.Fatal("own stale buffer was not cleaned up")
	}
}
