package config

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/icex/termdesk/internal/fileutil"
	"github.com/icex/termdesk/internal/tomlval"
	"github.com/icex/termdesk/internal/trust"
)

// ProjectConfig represents a .termdesk.toml project configuration.
type ProjectConfig struct {
	Trusted    bool            // trust evaluated against the exact parsed bytes
	ConfigPath string          // file discovered on disk; empty for explicit in-memory config
	ProjectDir string          // absolute path where .termdesk.toml was found
	AutoStart  []AutoStartItem // commands to auto-start
	DockItems  []DockEntry     // custom dock shortcuts
}

// AutoStartItem represents a single auto-start command.
type AutoStartItem struct {
	Command   string   // command to run
	Args      []string // arguments
	Directory string   // working directory (relative to project root)
	Title     string   // window title
}

// DockEntry represents a custom dock shortcut from project config.
type DockEntry struct {
	Name      string   // display label
	Icon      string   // Nerd Font icon (optional)
	IconColor string   // hex color (optional)
	Command   string   // command to run
	Args      []string // arguments
	Position  int      // 0 = append at end, N = insert at position N among app items
}

// FindProjectConfig searches for .termdesk.toml starting from startDir
// and walking up to the user's home directory.
// Returns nil if not found.
func FindProjectConfig(startDir string) (*ProjectConfig, error) {
	if startDir == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}

	// Make absolute
	startDir, err := filepath.Abs(startDir)
	if err != nil {
		return nil, err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	dir := startDir
	for {
		configPath := filepath.Join(dir, ".termdesk.toml")
		if _, err := os.Stat(configPath); err == nil {
			// Found it!
			data, err := fileutil.ReadBounded(configPath, 1<<20)
			if err != nil {
				return nil, err
			}

			config := &ProjectConfig{
				ProjectDir: dir,
				ConfigPath: configPath,
				Trusted:    trust.IsTrustedData(configPath, data),
			}
			parseProjectConfig(config, string(data))
			return config, nil
		}

		// Move up one directory
		parent := filepath.Dir(dir)
		if parent == dir || dir == home {
			// Reached root or home, stop
			break
		}
		dir = parent
	}

	return nil, nil // not found
}

// parseProjectConfig parses .termdesk.toml content into ProjectConfig.
func parseProjectConfig(config *ProjectConfig, content string) {
	lines := strings.Split(content, "\n")
	var currentItem *AutoStartItem
	var currentDock *DockEntry
	section := "" // "autostart" or "dock"

	flush := func() {
		if currentItem != nil {
			config.AutoStart = append(config.AutoStart, *currentItem)
			currentItem = nil
		}
		if currentDock != nil {
			config.DockItems = append(config.DockItems, *currentDock)
			currentDock = nil
		}
	}

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			line = tomlval.Unquote(line) // drops a comment
		}

		if line == "[[autostart]]" {
			flush()
			section = "autostart"
			currentItem = &AutoStartItem{
				Directory: ".", // default to project root
			}
			continue
		}

		if line == "[[dock]]" {
			flush()
			section = "dock"
			currentDock = &DockEntry{}
			continue
		}

		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		switch section {
		case "autostart":
			if currentItem == nil {
				continue
			}
			switch key {
			case "command":
				currentItem.Command = tomlval.Unquote(val)
			case "args":
				currentItem.Args = tomlval.Strings(val)
			case "directory":
				currentItem.Directory = tomlval.Unquote(val)
			case "title":
				currentItem.Title = tomlval.Unquote(val)
			}
		case "dock":
			if currentDock == nil {
				continue
			}
			switch key {
			case "name":
				currentDock.Name = tomlval.Unquote(val)
			case "icon":
				currentDock.Icon = tomlval.Unquote(val)
			case "icon_color":
				currentDock.IconColor = tomlval.Unquote(val)
			case "command":
				currentDock.Command = tomlval.Unquote(val)
			case "args":
				currentDock.Args = tomlval.Strings(val)
			case "position":
				currentDock.Position = parseIntSafe(tomlval.Unquote(val))
			}
		}
	}

	flush()
}
