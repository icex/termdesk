package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/icex/termdesk/internal/clipboard"
	"github.com/icex/termdesk/internal/config"
	"github.com/icex/termdesk/internal/dock"
	"github.com/icex/termdesk/internal/menubar"
	"github.com/icex/termdesk/internal/notification"
	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/widget"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// scripts are texts that libraries measure differently.
var scripts = []string{
	"plain ascii", "é e\u0301 ñ", "你好 世界", "日本語テキスト", "한국어", "हिन्दी में काम", "বাংলা ভাষা", "தமிழ் மொழி",
	"น้ำ ทำ ไทย", "ភាសាខ្មែរ", "العربية", "👍 👍🏽 👩‍💻 🇷🇴", "☀ ☀️ ❤️", "1️⃣ #️⃣", "\uf120 \U000f0027", "╭─╮ 5° … →",
}

// frameRows returns the rows of a buffer as text, like the host gets them.
func frameRows(t *testing.T, buf *Buffer) []string {
	t.Helper()
	rows := strings.Split(ansi.Strip(BufferToString(buf)), "\n")
	for _, row := range rows {
		if w := ansi.StringWidth(row); w != buf.Width {
			t.Errorf("row has %d columns, want %d: %q", w, buf.Width, row)
		}
	}
	return rows
}

func TestFrameKeepsTextOfAllScripts(t *testing.T) {
	const width = 40
	term, err := terminal.New("printf", []string{strings.Join(scripts, "\r\n")}, width, len(scripts), 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	term.ReadPtyLoop()

	content := NewBuffer(width+1, len(scripts), "#000000")
	renderTerminalContent(content, geometry.Rect{Width: width, Height: len(scripts)}, term, hexToColor("#C0C0C0"), hexToColor("#000000"), 0)
	stamped := NewBuffer(width+1, len(scripts), "#000000")
	written := NewBuffer(width+1, len(scripts), "#000000")
	for y, text := range scripts {
		stampANSI(stamped, 0, y, text, width, 1)
		written.SetText(0, y, text, nil, nil, 0)
	}
	for name, buf := range map[string]*Buffer{"terminal": content, "stampANSI": stamped, "SetText": written} {
		for y := range scripts {
			buf.SetCell(width, y, '#', nil, nil, 0)
		}
		for y, row := range frameRows(t, buf) {
			got := strings.TrimRight(strings.TrimSuffix(row, "#"), " ")
			if want := scripts[y]; got != want {
				t.Errorf("%s: got %q, want %q", name, got, want)
			}
		}
	}
}

func TestCoveredHalfOfWideCharacter(t *testing.T) {
	buf := NewBuffer(8, 1, "#000000")
	buf.SetText(0, 0, "你好世界", nil, nil, 0)
	buf.SetText(3, 0, "││", nil, nil, 0)
	if row := frameRows(t, buf)[0]; row != "你 ││ 界" {
		t.Errorf("got %q", row)
	}
}

func TestTitleBarWithAllScripts(t *testing.T) {
	theme := config.GetTheme("retro")
	for _, text := range scripts {
		title := strings.Repeat(text+" ", 8)
		for width := 20; width < 60; width++ {
			w := window.NewWindow("w", title, geometry.Rect{Width: width, Height: 5}, nil)
			w.Icon, w.IconColor = "\uf120", "#FF0000"
			w.HasBell = width%2 == 0
			buf := NewBuffer(width, 5, "#000000")
			renderWindowChrome(buf, w, theme, window.HitNone)
			row := frameRows(t, buf)[0]
			if want := theme.MinButton + theme.CloseButton + string(theme.BorderTopRight); !strings.HasSuffix(row, want) {
				t.Fatalf("%q in %d columns: %q does not end with the buttons", text, width, row)
			}
		}
	}
}

func TestMenuBarZonesWithAllScripts(t *testing.T) {
	theme := config.GetTheme("retro")
	for _, text := range scripts {
		mb := menubar.New(120, config.DefaultKeyBindings(), nil, nil)
		mb.WidgetBar = &widget.Bar{Widgets: []widget.Widget{&widget.WeatherWidget{Text: text}, &widget.WeatherWidget{Text: "CPU 95%"}}}
		buf := NewThemedBuffer(120, 1, theme)
		RenderMenuBar(buf, mb, theme, ModeNormal, false, "", -1)
		row := frameRows(t, buf)[0]
		_, _, width := menuBarLayout(120, ModeNormal, false)
		for i, zone := range mb.RightZones(width) {
			want := " " + mb.WidgetBar.Widgets[i].Render() + " "
			var got string
			for _, cell := range buf.Cells[0][zone.Start:zone.End] {
				if cell.Content == "" && cell.Width > 0 {
					cell.Content = string(cell.Char)
				}
				got += cell.Content
			}
			if got != want || !strings.Contains(row, want) {
				t.Errorf("zone shows %q in %q, want %q", got, row, want)
			}
		}
	}
}

func TestDockLabelsWithAllScripts(t *testing.T) {
	theme := config.GetTheme("retro")
	for _, text := range scripts {
		d := &dock.Dock{HoverIndex: -1, Items: []dock.DockItem{
			{Special: "running", WindowID: "a", Label: fitDockLabel(text, 14)},
			{Special: "running", WindowID: "b", Label: fitDockLabel(strings.Repeat(text, 5), 14)},
		}}
		d.SetWidth(80)
		buf := NewThemedBuffer(80, 2, theme)
		RenderDock(buf, d, theme, nil)
		if row := frameRows(t, buf)[1]; !strings.Contains(row, " "+text+" ") {
			t.Errorf("%q is not in %q", text, row)
		}
	}
}

// boxText returns the text inside a frame, row by row.
func boxText(t *testing.T, buf *Buffer) []string {
	t.Helper()
	var lines []string
	for _, row := range frameRows(t, buf) {
		if parts := strings.Split(row, "│"); len(parts) >= 3 {
			lines = append(lines, strings.TrimRight(strings.Join(parts[1:len(parts)-1], "│"), " "))
		}
	}
	return lines
}

func TestPreviewsAreOneLine(t *testing.T) {
	theme := config.GetTheme("retro")
	long := strings.Repeat("界", 60)
	for in, want := range map[string]string{
		"func f() {\n\t\treturn 1\n}": "func f() {↵  return 1↵}",
		"\x1b[31mred\x1b[m\r\nplain":  "red ↵plain",
		long:                          "界界界界",
	} {
		clip := clipboard.New()
		clip.Copy("first")
		clip.Copy(in)
		clip.ShowHistory()
		buf := NewBuffer(80, 24, "#000000")
		RenderClipboardHistory(buf, clip, theme)
		rows := boxText(t, buf)
		if !strings.Contains(rows[4], "▸ "+want) || !strings.Contains(rows[5], "first") {
			t.Errorf("clipboard shows %q as %q", in, rows[4:6])
		}

		notifs := notification.New()
		notifs.Push("", "first", notification.Info)
		notifs.Push("", in, notification.Info)
		notifs.ShowCenter()
		buf = NewBuffer(80, 24, "#000000")
		RenderNotificationCenter(buf, notifs, theme)
		rows = boxText(t, buf)
		if !strings.Contains(rows[4], want) || !strings.Contains(rows[5], "first") {
			t.Errorf("notification centre shows %q as %q", in, rows[4:6])
		}
	}
}

func TestToastWithOneLongWord(t *testing.T) {
	notifs := notification.New()
	notifs.Push("Saved", "/home/"+strings.Repeat("x", 60), notification.Info)
	buf := NewBuffer(80, 24, "#000000")
	RenderToasts(buf, notifs, config.GetTheme("retro"))
	rows := boxText(t, buf)
	if len(rows) != 3 || !strings.HasPrefix(rows[1], "  /home/xxx") || !strings.HasPrefix(rows[2], "  xxx") {
		t.Errorf("got %q", rows)
	}
}

// A panic while drawing ends the session with everything that runs in it.
func TestViewSizeOnTinyScreens(t *testing.T) {
	views := map[string]func(m *Model){
		"none":  func(m *Model) {},
		"toast": func(m *Model) { m.notifications.Push("Title", "some text", notification.Info) },
		"show keys": func(m *Model) {
			m.showKeys = true
			m.showKeysEvents = []showKeyEvent{{Key: "ctrl+a", Action: "Prefix"}}
		},
		"menu":   func(m *Model) { m.menuBar.OpenMenu(0) },
		"expose": func(m *Model) { m.exposeMode = true },
		"copy search": func(m *Model) {
			m.enterCopyModeForFocusedWindow()
			m.copySearchActive = true
			m.copySearchQuery = "text"
		},
		"quake": func(m *Model) { m.toggleQuakeTerminal() },
	}
	for name, open := range overlays {
		views[name] = open
	}
	for name, open := range views {
		t.Run(name, func(t *testing.T) {
			m := quakeModel(t)
			open(&m)
			for width := 1; width <= 40; width++ {
				for _, height := range []int{1, 2, 3, 4, 6, 9, 14, 24} {
					m = send(m, tea.WindowSizeMsg{Width: width, Height: height})
					func() {
						defer func() {
							if err := recover(); err != nil {
								t.Errorf("%dx%d: %v", width, height, err)
							}
						}()
						rows := strings.Split(ansi.Strip(m.View().Content), "\n")
						wantW, wantH := max(width, minScreenWidth), max(height, minScreenHeight)
						if len(rows) != wantH || ansi.StringWidth(rows[0]) != wantW {
							t.Errorf("%dx%d: drew %dx%d", width, height, ansi.StringWidth(rows[0]), len(rows))
						}
					}()
				}
			}
		})
	}
}
