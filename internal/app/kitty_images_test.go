package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/icex/termdesk/internal/terminal"
	"github.com/icex/termdesk/internal/window"
	"github.com/icex/termdesk/pkg/geometry"
)

// imageHost runs the app in an emulator, in place of the user's terminal.
type imageHost struct {
	t        *testing.T
	p        *tea.Program
	screen   *cvt.SafeEmulator
	replaced atomic.Bool // by another program that runs on the screen

	mu     sync.Mutex
	output []byte // all of it
}

// Write gets the output of the program.
func (h *imageHost) Write(output []byte) (int, error) {
	if h.replaced.Load() {
		return len(output), nil
	}
	h.mu.Lock()
	h.output = append(h.output, output...)
	h.mu.Unlock()
	h.screen.Write(bytes.ReplaceAll(output, []byte("\n"), []byte("\r\n"))) // as the tty does
	return len(output), nil
}

// files returns the iTerm2 sequences that the user's terminal has got.
func (h *imageHost) files() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return regexp.MustCompile(`\x1b]1337;[^\a]*\a`).FindAllString(string(h.output), -1)
}

// updateFunc is something the user does, run in the app's update loop.
type updateFunc func(m *Model) tea.Cmd

type hostedModel struct{ Model }

func (h hostedModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	if f, ok := msg.(updateFunc); ok {
		cmd = f(&h.Model)
	}
	next, nextCmd := h.Model.Update(msg)
	h.Model = next.(Model)
	return h, tea.Batch(cmd, nextCmd)
}

func newImageHost(t *testing.T, graphics string) *imageHost {
	t.Helper()
	home := t.TempDir()
	t.Setenv("TERMDESK_HOME", home)
	config := filepath.Join(home, "config.toml")
	t.Setenv("TERMDESK_CONFIG_PATH", config)
	if err := os.WriteFile(config, []byte("tour_completed = true\nanimations = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERMDESK_GRAPHICS", graphics)
	t.Setenv("TERMDESK_CELL_PX", "10x20")
	m := New()

	h := &imageHost{t: t, screen: cvt.NewSafeEmulator(120, 40)}
	h.screen.SetCellSize(10, 20)
	go func() { // discard the replies to Bubble Tea's queries
		buf := make([]byte, 1024)
		for {
			if _, err := h.screen.Read(buf); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { h.screen.Close() })
	h.start(m)
	h.waitFor("the first frame", func() bool { return strings.TrimSpace(h.text(0, 0, 120, 40)) != "" })
	return h
}

// start runs a model on the screen.
func (h *imageHost) start(m Model) {
	h.p = tea.NewProgram(hostedModel{m}, tea.WithInput(nil), tea.WithOutput(h),
		tea.WithWindowSize(120, 40), tea.WithoutSignals())
	m.SetProgram(h.p)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.p.Run()
	}()
	h.t.Cleanup(func() {
		h.do(func(m *Model) tea.Cmd { m.closeAllTerminals(); return tea.Quit })
		<-done
	})
}

// replace stops the program where it is, as exec does, and runs another model on
// the same screen.
func (h *imageHost) replace(next func() Model) *imageHost {
	stopped, release := make(chan struct{}), make(chan struct{})
	h.t.Cleanup(func() { close(release) })
	go h.p.Send(updateFunc(func(*Model) tea.Cmd { close(stopped); <-release; return nil }))
	<-stopped
	h.replaced.Store(true)
	other := &imageHost{t: h.t, screen: h.screen}
	other.start(next())
	return other
}

func (h *imageHost) waitFor(what string, ok func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.t.Fatalf("waited in vain for %s, user sees:\n%s", what, h.text(0, 0, 120, 40))
		}
	}
}

// do runs f in the update loop and waits for it.
func (h *imageHost) do(f updateFunc) {
	h.t.Helper()
	done := make(chan struct{})
	go h.p.Send(updateFunc(func(m *Model) tea.Cmd { defer close(done); return f(m) }))
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		h.t.Fatal("the app does not react")
	}
}

// text returns a part of the user's screen.
func (h *imageHost) text(x, y, w, hgt int) string {
	lines := make([]string, hgt)
	for i := range lines {
		lines[i] = strings.TrimRight(h.screen.Text(uv.Pos(x, y+i), uv.Pos(x+w-1, y+i)), " \n")
	}
	return strings.Join(lines, "\n")
}

// images lists what the user sees: color, size and place of each image.
func (h *imageHost) images() []string {
	names := map[string]string{"ff0000": "red", "00ff00": "green", "0000ff": "blue"}
	list := []string{}
	for _, img := range h.screen.Images() {
		r, g, b, _ := img.Image.At(img.Source.Min.X, img.Source.Min.Y).RGBA()
		color := names[fmt.Sprintf("%02x%02x%02x", r>>8, g>>8, b>>8)]
		list = append(list, fmt.Sprintf("%s %dx%d at %d,%d", color,
			img.Bounds.Dx(), img.Bounds.Dy(), img.Bounds.Min.X, img.Bounds.Min.Y))
	}
	slices.Sort(list)
	return list
}

// expect waits until the user sees these images and no others.
func (h *imageHost) expect(what string, want ...string) {
	h.t.Helper()
	slices.Sort(want)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := h.images()
		if slices.Equal(got, want) {
			// It must also stay that way.
			time.Sleep(100 * time.Millisecond)
			if got = h.images(); slices.Equal(got, want) {
				return
			}
		}
		if time.Now().After(deadline) {
			h.t.Errorf("%s: user sees %q, want %q", what, got, want)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// hostedShell is a shell in a window of the app that runs commands for a test.
type hostedShell struct {
	h    *imageHost
	id   string
	term *terminal.Terminal
}

// open starts a shell in a window. The terminal starts at x+1, y+1.
func (h *imageHost) open(x, y, w, hgt int) *hostedShell {
	h.t.Helper()
	s := &hostedShell{h: h}
	h.do(func(m *Model) tea.Cmd {
		cmd := m.openTerminalWindowWith("/bin/sh", []string{"-c",
			`stty -echo; printf 'ready\r'; while read -r line; do eval "$line"; done`}, "", "")
		win := m.wm.FocusedWindow()
		win.Rect = geometry.Rect{X: x, Y: y, Width: w, Height: hgt}
		m.resizeTerminalForWindow(win)
		s.id, s.term = win.ID, m.terminals[win.ID]
		return cmd
	})
	h.waitFor("the shell", func() bool { return strings.Contains(s.term.Render(), "ready") })
	return s
}

func (s *hostedShell) run(command string) {
	s.term.WriteInput([]byte(command + "\n"))
}

// show is a shell command that shows an image of one color.
func show(color, params string) string {
	pixel := map[string]string{"red": "/wAA", "green": "AP8A", "blue": "AAD/"}[color]
	return fmt.Sprintf(`printf "\033_Ga=T,f=24,s=1,v=1,%s;%s\033\\\\"; `, params, pixel)
}

// Images are sent apart from the text. The text that comes next must still end
// up in its place.
func TestTextNextToImages(t *testing.T) {
	for graphics, image := range map[string]string{
		"kitty":  show("red", "c=4,r=2,C=1,i=$i"),
		"sixel":  `printf '\033Pq#0;2;100;0;0#0!40~-!40~-!40~-!40~-!40~-!40~-!40~\033\\'; `,
		"iterm2": `printf '\033]1337;File=inline=1;width=4;height=2:iVBORw0KGgo=\007'; `,
	} {
		t.Run(graphics, func(t *testing.T) {
			h := newImageHost(t, graphics)
			s := h.open(2, 2, 60, 20)
			s.run(`for i in 1 2 3 4 5 6 7 8; do printf '\033[3;1H'; ` + image + `printf "\033[9;${i}H$i"; sleep 0.05; done`)
			h.waitFor("the text", func() bool { return strings.Contains(s.term.Render(), "12345678") })
			h.waitFor("the text next to the images", func() bool { return h.text(3, 11, 20, 1) == "12345678" })
		})
	}
}

// The history stops growing at 10,000 lines, but images still have to move up
// with the text.
func TestImagesScrollWithFullHistory(t *testing.T) {
	h := newImageHost(t, "kitty")
	s := h.open(10, 5, 42, 12)
	s.run("seq 1 10100")
	h.waitFor("the output", func() bool { return strings.Contains(s.term.Render(), "10100") })
	s.run(show("red", "c=4,r=2"))
	h.waitFor("the image", func() bool { return len(h.images()) == 1 })
	before := h.images()
	s.run("echo; echo; echo")
	deadline := time.Now().Add(5 * time.Second)
	for slices.Equal(h.images(), before) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.images(); slices.Equal(got, before) {
		t.Errorf("image stays at %q", got)
	}
	s.run("seq 1 30")
	h.expect("after more output")
}

func TestImagesInSplitPanes(t *testing.T) {
	for graphics, image := range map[string]string{
		"kitty": show("red", "c=4,r=2"),
		"sixel": `printf '\033Pq"1;1;40;40#0;2;100;0;0#0!40~-!40~-!40~-!40~-!40~-!40~-!40N\033\\'; `,
	} {
		t.Run(graphics, func(t *testing.T) {
			h := newImageHost(t, graphics)
			h.open(10, 5, 62, 12)
			var pane geometry.Rect
			right := &hostedShell{h: h}
			h.do(func(m *Model) tea.Cmd {
				m.splitPane(window.SplitHorizontal)
				w := m.wm.FocusedWindow()
				right.term = m.terminals[w.FocusedPane]
				pane = m.paneRectForTerm(w, w.FocusedPane)
				return nil
			})
			right.run(image + "echo; echo done")
			h.waitFor("the output", func() bool { return strings.Contains(right.term.Render(), "done") })
			h.waitFor("the image", func() bool { return len(h.images()) == 1 })
			img := h.screen.Images()[0].Bounds
			if img.Min.X != pane.X || img.Min.Y < pane.Y || img.Max.Y > pane.Bottom() {
				t.Errorf("image at %v, pane is %v", img, pane)
			}
		})
	}
}

// imageBelow shows an image in the second row, where no text is: an image that lies on
// text for some time is taken for outdated.
func (s *hostedShell) imageBelow(color string) {
	s.run("echo; " + show(color, "c=4,r=2") + "echo; echo done")
}

// The terminal can show only images that it has got. The app may be about to refresh all
// images when a program sends one.
func TestImagesComeBeforeTheirPlacements(t *testing.T) {
	h := newImageHost(t, "kitty")
	s := h.open(10, 5, 42, 12)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				h.p.Send(ImageRefreshMsg{})
			}
		}
	}()
	for range 5 {
		s.run(`printf '\033[3;1H'; ` + show("red", "c=4,r=2,C=1"))
		h.expect("an image", "red 4x2 at 11,8")
		s.run(`printf '\033_Ga=d\033\\'`)
		h.expect("the image is deleted")
	}
}

// A program can send an image first and show it later.
func TestImageIsShownLater(t *testing.T) {
	h := newImageHost(t, "kitty")
	s := h.open(10, 5, 42, 12)
	s.run(strings.Replace(show("red", "i=7"), "a=T", "a=t", 1) + `sleep 0.3; printf '\033[3;1H\033_Ga=p,i=7,c=4,r=2,C=1\033\\'`)
	h.expect("an image", "red 4x2 at 11,8")
}

// click presses and releases a button of the mouse.
func (h *imageHost) click(x, y int, button tea.MouseButton) {
	h.p.Send(tea.MouseClickMsg{X: x, Y: y, Button: button})
	h.p.Send(tea.MouseReleaseMsg{X: x, Y: y, Button: button})
}

// Images are drawn above the text, so they have to make way for what covers their window,
// also if the mouse opens and closes it.
func TestMenusCoverImages(t *testing.T) {
	desktop := func(h *imageHost) { h.click(100, 36, tea.MouseLeft) }
	quake := func(h *imageHost) { h.p.Send(tea.KeyPressMsg(tea.Key{Code: '`', Mod: tea.ModCtrl})) }
	const upper, lower = "green 4x2 at 11,7", "red 4x2 at 11,25"
	for name, c := range map[string]struct {
		open, close func(*imageHost)
		text        string
		others      []string
	}{
		"menu of the window": {func(h *imageHost) { h.click(12, 5, tea.MouseRight) }, desktop, "Snap Left", nil},
		"menu bar":           {func(h *imageHost) { h.click(3, 0, tea.MouseLeft) }, desktop, "New Terminal", nil},
		"dialog":             {func(h *imageHost) { h.click(50, 5, tea.MouseLeft) }, desktop, "Yes", nil},
		"quake terminal":     {quake, quake, "", []string{lower}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newImageHost(t, "kitty")
			h.open(10, 23, 42, 12).run("echo; " + show("red", "c=4,r=2"))
			h.expect("one window", lower)
			h.open(10, 5, 42, 12).run("echo; " + show("green", "c=4,r=2"))
			h.expect("two windows", upper, lower)
			c.open(h)
			h.waitFor("the "+name, func() bool { return strings.Contains(h.text(0, 0, 120, 40), c.text) })
			h.expect("with the "+name, c.others...)
			c.close(h)
			h.expect("without it", upper, lower)
		})
	}
}

// A menu is drawn over the pixels of iTerm2 images, which come back only without it.
func TestITerm2ImageAfterAMenu(t *testing.T) {
	h := newImageHost(t, "iterm2")
	h.open(10, 5, 42, 12).run(`printf '\033]1337;File=inline=1;width=4;height=2:QUJD\007'`)
	h.waitFor("the image", func() bool { return len(h.files()) > 0 })
	menu := func() bool { return strings.Contains(h.text(0, 0, 120, 40), "Snap Left") }
	h.click(12, 5, tea.MouseRight)
	h.waitFor("the menu", menu)
	time.Sleep(4 * imageDelay)
	h.mu.Lock()
	over := bytes.LastIndex(h.output, []byte("]1337;File=")) > bytes.LastIndex(h.output, []byte("Snap Left"))
	h.mu.Unlock()
	if over {
		t.Error("the image was drawn over the menu")
	}
	before := len(h.files())
	h.click(100, 36, tea.MouseLeft)
	h.waitFor("the image", func() bool { return !menu() && len(h.files()) > before })
}

// A program can delete its image while a refresh is on its way. The next image needs
// another one.
func TestImageAfterADeletedOne(t *testing.T) {
	t.Setenv("TERMDESK_GRAPHICS", "kitty")
	m := setupReadyModel()
	image := &terminal.KittyCommand{Action: terminal.KittyActionTransmitPlace, Format: 24, Width: 1, Height: 1, Data: []byte("red")}
	show := func() {
		m.kittyPass.ForwardCommand(image, nil, "a window", 40, 10, 0, 0, 0, false, nil)
		_, cmd := m.Update(ImagesChangedMsg{})
		commands, _ := cmd().(tea.BatchMsg)
		if !slices.ContainsFunc(commands, func(cmd tea.Cmd) bool { return cmd() == ImageRefreshMsg{} }) {
			t.Error("no refresh after an image")
		}
	}
	show()
	m.kittyPass.ClearWindow("a window")
	m.Update(ImageRefreshMsg{})
	show()
}

// imgcat sends images in many small parts.
func TestITerm2ImageInParts(t *testing.T) {
	h := newImageHost(t, "iterm2")
	s := h.open(10, 5, 42, 12)
	s.run(`printf '\033]1337;MultipartFile=inline=1;width=4;height=2\007'; ` +
		`for i in 1 2 3 4 5 6 7 8 9; do printf "\033]1337;FilePart=AAA$i\007"; done; printf '\033]1337;FileEnd\007'; echo below`)
	const image = "\x1b]1337;File=inline=1;width=4;height=2:AAA1AAA2AAA3AAA4AAA5AAA6AAA7AAA8AAA9\a"
	h.waitFor("the image", func() bool { return slices.Contains(h.files(), image) })
	for _, got := range h.files() {
		if got != image {
			t.Errorf("the terminal gets %q", got)
		}
	}
	h.waitFor("the text below", func() bool { return strings.TrimSpace(h.text(11, 8, 20, 1)) == "below" })
}

// A file without inline=1 is a download. The terminal asks the user for each one that it
// gets.
func TestDownloadIsSentOnce(t *testing.T) {
	h := newImageHost(t, "iterm2")
	s := h.open(10, 5, 42, 12)
	s.run(`printf 'one \033]1337;File=name=eA==;size=3:QUJD\007two'`)
	h.waitFor("the text", func() bool { return strings.Contains(h.text(11, 6, 20, 4), "one two") })
	h.waitFor("the file", func() bool { return len(h.files()) > 0 })
	for range 3 {
		h.do(func(m *Model) tea.Cmd { m.wm.WindowByID(s.id).Rect.X++; return nil })
		h.do(func(*Model) tea.Cmd { return func() tea.Msg { return ImageRefreshMsg{} } })
		time.Sleep(50 * time.Millisecond)
	}
	if got := h.files(); len(got) != 1 {
		t.Errorf("the terminal gets %q", got)
	}
}

// A click raises a window. The images of the others must not cover it, and its own can
// be seen again.
func TestClickShowsImagesOfTheRaisedWindow(t *testing.T) {
	h := newImageHost(t, "kitty")
	h.open(10, 5, 42, 12).imageBelow("green")
	h.expect("one window", "green 4x2 at 11,7")
	h.open(12, 6, 42, 12).imageBelow("red")
	h.expect("a second one over it", "red 4x2 at 13,8")
	for range 3 {
		for _, w := range []struct {
			x, y  int
			image string
		}{{11, 10, "green 4x2 at 11,7"}, {52, 14, "red 4x2 at 13,8"}} {
			h.p.Send(tea.MouseClickMsg{X: w.x, Y: w.y, Button: tea.MouseLeft})
			h.p.Send(tea.MouseReleaseMsg{X: w.x, Y: w.y, Button: tea.MouseLeft})
			h.expect("after a click on the other one", w.image)
		}
	}
}

// A window hides the images that it covers and no others of the window below.
func TestImagesNextToAWindow(t *testing.T) {
	h := newImageHost(t, "kitty")
	h.open(10, 5, 42, 12).imageBelow("green")
	h.expect("one window", "green 4x2 at 11,7")
	right := h.open(15, 6, 42, 12)
	right.imageBelow("red")
	h.expect("a second one next to the image", "green 4x2 at 11,7", "red 4x2 at 16,8")
	h.do(func(m *Model) tea.Cmd { m.wm.WindowByID(right.id).Rect.X--; return nil })
	h.expect("over a part of the image", "red 4x2 at 15,8")
	h.do(func(m *Model) tea.Cmd { m.wm.WindowByID(right.id).Minimized = true; return nil })
	h.expect("without the second one", "green 4x2 at 11,7")
}
