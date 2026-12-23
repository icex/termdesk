package clientenv

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestApplyFollowsLatestClientWithDisplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.env")
	t.Setenv(PathVar, path)

	sshEnv := []string{"HOME=/h", "XAUTHORITY=/stale"}
	if got := Apply(sshEnv); !slices.Equal(got, sshEnv) {
		t.Fatalf("without a record env must be unchanged, got %q", got)
	}

	local := []string{"SECRET=x", "WAYLAND_DISPLAY=wayland-1", "DISPLAY=:0"}
	if err := Save(path, local); err != nil {
		t.Fatal(err)
	}
	want := []string{"HOME=/h", "WAYLAND_DISPLAY=wayland-1", "DISPLAY=:0"}
	if got := Apply(sshEnv); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	// A client without a display keeps the last known one.
	if err := Save(path, []string{"SSH_TTY=/dev/pts/0", "DISPLAY="}); err != nil {
		t.Fatal(err)
	}
	if got := Apply(sshEnv); !slices.Equal(got, want) {
		t.Fatalf("after SSH attach got %q, want %q", got, want)
	}
}
