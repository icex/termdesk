package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/settings"
)

func settingsModel(t *testing.T, configTOML string) Model {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("TERMDESK_CONFIG_PATH", path)
	if err := os.WriteFile(path, []byte(configTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	return setupReadyModel()
}

// selectSetting opens the panel through the menu and selects the item with the key.
func selectSetting(t *testing.T, m Model, key string) Model {
	t.Helper()
	updated, _ := m.executeMenuAction("settings")
	m = updated.(Model)
	for tab, section := range m.settings.Sections {
		for i, item := range section.Items {
			if item.Key == key {
				m.settings.SetTab(tab)
				m.settings.SetItem(i)
				return m
			}
		}
	}
	t.Fatalf("no setting %q", key)
	return m
}

func pressKeys(m Model, keys ...tea.Key) Model {
	for _, k := range keys {
		updated, _ := m.Update(tea.KeyPressMsg(k))
		m = updated.(Model)
	}
	return m
}

func TestSettingsPanelKeepsChangesMadeElsewhere(t *testing.T) {
	m := settingsModel(t, "theme = \"modern\"\n")
	m.theme = config.GetTheme("nord")
	m.tilingMode = true
	m = selectSetting(t, m, "theme")
	if got := m.settings.CurrentItem().StrVal; got != "nord" {
		t.Errorf("the panel shows theme %q, want nord", got)
	}
	m = pressKeys(m, tea.Key{Code: tea.KeyEscape})
	if m.theme.Name != "nord" || !m.tilingMode {
		t.Errorf("closing the panel reverted to theme %q, tiling %v", m.theme.Name, m.tilingMode)
	}
	if cfg := config.LoadUserConfig(); cfg.Theme != "nord" || !cfg.TilingMode {
		t.Errorf("saved theme %q, tiling %v", cfg.Theme, cfg.TilingMode)
	}
}

func TestSettingsTextInput(t *testing.T) {
	m := selectSetting(t, settingsModel(t, ""), "wallpaper_program")
	m = pressKeys(m,
		tea.Key{Code: tea.KeyEnter},
		tea.Key{Code: 'c', Text: "c"},
		tea.Key{Code: tea.KeySpace, Text: " "},
		tea.Key{Code: '-', Text: "-"},
		tea.Key{Code: 'c', ShiftedCode: 'C', Mod: tea.ModShift, Text: "C"},
		tea.Key{Code: 'é', Text: "é"},
		tea.Key{Code: tea.KeyF5},
		tea.Key{Code: tea.KeyHome},
		tea.Key{Code: 'x', Mod: tea.ModCtrl},
	)
	if got, want := m.settings.TextBuf, "c -Cé"; got != want {
		t.Errorf("typed %q, want %q", got, want)
	}
}

func TestMouseDoesNotRedirectSettingsText(t *testing.T) {
	m := selectSetting(t, settingsModel(t, ""), "wallpaper_program")
	m = pressKeys(m, tea.Key{Code: tea.KeyEnter}, tea.Key{Code: 'x', Text: "x"})
	bounds := m.settings.Bounds(m.width, m.height)
	color := tea.Mouse{X: bounds.X + 3, Y: bounds.Y + 1 + settings.ItemStartRow + 1}
	updated, _ := m.Update(tea.MouseMotionMsg(color))
	m = updated.(Model)
	if item := m.settings.CurrentItem(); item.Key != "wallpaper_program" {
		t.Fatalf("hovering moved the text cursor to %s", item.Key)
	}
	color.Button = tea.MouseLeft
	updated, _ = m.Update(tea.MouseClickMsg(color))
	m = updated.(Model)
	cfg := config.LoadUserConfig()
	if m.settings.TextEditing || cfg.WallpaperProgram != "x" || cfg.WallpaperColor == "x" {
		t.Errorf("after clicking another setting: editing %v, program %q, color %q",
			m.settings.TextEditing, cfg.WallpaperProgram, cfg.WallpaperColor)
	}
}

func TestSettingsKeepWidgetOrder(t *testing.T) {
	m := settingsModel(t, "enabled_widgets = \"clock,cpu,mem\"\n")
	m = pressKeys(selectSetting(t, m, "theme"), tea.Key{Code: tea.KeyEscape})
	if got, want := config.LoadUserConfig().EnabledWidgets, []string{"clock", "cpu", "mem"}; !slices.Equal(got, want) {
		t.Errorf("opening and closing the panel changed the widgets to %v, want %v", got, want)
	}
	m = pressKeys(selectSetting(t, m, "widget_cpu"), tea.Key{Code: tea.KeyEnter})
	m = pressKeys(selectSetting(t, m, "widget_battery"), tea.Key{Code: tea.KeyEnter})
	if got, want := config.LoadUserConfig().EnabledWidgets, []string{"clock", "mem", "battery"}; !slices.Equal(got, want) {
		t.Errorf("widgets = %v, want %v", got, want)
	}
}

func TestDisablingEveryWidgetPersists(t *testing.T) {
	m := settingsModel(t, "enabled_widgets = \"clock,cpu\"\n")
	m = selectSetting(t, m, "widget_clock")
	m = pressKeys(m, tea.Key{Code: tea.KeyEnter})
	m = selectSetting(t, m, "widget_cpu")
	m = pressKeys(m, tea.Key{Code: tea.KeyEnter}, tea.Key{Code: tea.KeyEscape})
	if len(m.enabledWidgets) != 0 {
		t.Fatalf("still enabled: %q", m.enabledWidgets)
	}
	m = setupReadyModel() // reads the saved file
	if len(m.enabledWidgets) != 0 || len(m.menuBar.WidgetBar.Widgets) != 0 {
		t.Errorf("after a restart: %q, %d widgets", m.enabledWidgets, len(m.menuBar.WidgetBar.Widgets))
	}
	m.View()
	m.Update(tea.MouseClickMsg{X: 60, Y: 0, Button: tea.MouseLeft})
}
