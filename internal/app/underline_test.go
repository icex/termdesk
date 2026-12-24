package app

import (
	"strings"
	"testing"
)

func TestUnderlineIsDrawn(t *testing.T) {
	m := setupReadyModel()
	m.openTerminalWindowWith("/bin/cat", nil, "cat", "")
	w := m.wm.FocusedWindow()
	term := m.terminals[w.ID]
	defer term.Close()
	const text = "\x1b[4mlink\x1b[24m \x1b[4:3mwavy\x1b[4:0m \x1b[6mrapid\x1b[25m plain"

	term.RestoreBuffer(text)
	var got strings.Builder
	for _, row := range RenderFrame(m.wm, m.theme, m.terminals, nil, true, 0, SelectionInfo{}, false, "", 0, nil, nil, nil).Cells {
		for _, c := range row {
			if c.Attrs&AttrUnderline != 0 {
				got.WriteRune(c.Char)
			}
		}
	}
	if got.String() != "linkwavy" {
		t.Errorf("underlined: %q", got.String())
	}
	term.RestoreBuffer(text + strings.Repeat("\n", term.Height()))
	line := term.ScrollbackLine(term.ScrollbackLen() - 1)
	if line[0].Attrs != AttrUnderline || line[4].Attrs != 0 {
		t.Errorf("history: attributes %d, %d", line[0].Attrs, line[4].Attrs)
	}

	if got := sgrForAttrsAndColors(AttrUnderline, nil, nil); got != "\x1b[0;4m" {
		t.Errorf("SGR = %q", got)
	}
}
