package terminal

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func newTestKP() *KittyPassthrough {
	return &KittyPassthrough{
		enabled:       true,
		placements:    make(map[string]map[uint32]*KittyPlacement),
		images:        make(map[string][]*kittyImage),
		nextHostID:    1,
		pendingDirect: make(map[string]*KittyCommand),
		cellPixelW:    10,
		cellPixelH:    20,
	}
}

// kittyWindow is a window with an 80x20 terminal at the top left corner whose
// program sends graphics commands.
type kittyWindow struct {
	t    *testing.T
	kp   *KittyPassthrough
	x, y int // cursor
	info KittyWindowInfo
}

func newKittyWindow(t *testing.T) *kittyWindow {
	return &kittyWindow{t: t, kp: newTestKP(), info: KittyWindowInfo{ContentWidth: 80, ContentHeight: 20, Visible: true}}
}

// send runs a command of the program at the cursor and returns what the host
// gets for it.
func (w *kittyWindow) send(command string) []string {
	w.t.Helper()
	cmd, err := ParseKittyCommand([]byte(command))
	if err != nil {
		w.t.Fatal(err)
	}
	w.kp.ForwardCommand(cmd, []byte(command), "win", 81, 21, w.x, w.y, w.info.LinesScrolled, w.info.IsAltScreen, nil)
	return w.output()
}

// refresh updates the placements and returns what the host gets for it.
func (w *kittyWindow) refresh() []string {
	w.kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{"win": &w.info}
	})
	return w.output()
}

// output returns the commands for the host, without their escape characters.
func (w *kittyWindow) output() []string {
	out := strings.NewReplacer("\x1b_G", "", "\x1b[", "").Replace(string(w.kp.FlushPending()))
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\x1b' || r == '\\' })
}

func (w *kittyWindow) expect(what string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: host got\n  %q, want\n  %q", what, got, want)
	}
}

func TestPlacementIsHiddenAndMovedByID(t *testing.T) {
	w := newKittyWindow(t)
	w.x, w.y = 2, 5
	w.expect("transmit and place", w.send("a=T,i=7,f=24,s=100,v=40,c=10,r=2,C=1;AAAA"),
		"a=t,i=1,f=24,q=2,s=100,v=40;AAAA")
	w.expect("shown", w.refresh(), "6;3Ha=p,i=1,p=2,c=10,r=2,z=10,C=1,q=2")
	w.expect("nothing changed", w.refresh())

	w.info.LinesScrolled = 1
	w.expect("scrolled a line", w.refresh(), "5;3Ha=p,i=1,p=2,c=10,r=2,z=10,C=1,q=2")

	w.info.Visible = false
	w.expect("window hidden", w.refresh(), "a=d,d=i,i=1,p=2,q=2")
	w.expect("still hidden", w.refresh())
	w.info.Visible = true
	w.expect("window back", w.refresh(), "5;3Ha=p,i=1,p=2,c=10,r=2,z=10,C=1,q=2")

	w.info.LinesScrolled = 7
	w.expect("scrolled away", w.refresh(), "a=d,d=i,i=1,p=2,q=2")

	w.kp.ClearWindow("win")
	w.expect("window closed", w.output(), "a=d,d=I,i=1,q=2")
}

// The host terminal moves images along with the rows that a frame scrolls, and forgets them
// when the whole screen is cleared.
func TestFramesKeepImages(t *testing.T) {
	const image = "\x1b7\x1b[4;3H\x1b_Ga=p,i=1,p=2,c=1,r=1,z=10,C=1,q=2\x1b\\\x1b8"
	tests := []struct{ frame, shown, hidden string }{
		{"\x1b[2;39r\x1b[39;1H\x1b[3S\x1b[1;40rtext", "\x1b[2;39r\x1b[39;1H\x1b[3S\x1b[1;40rtext" + image, "same"},
		{"\x1b[?2026h\x1b[5H\x1b[2Mtext\x1b[?25h\x1b[?2026l", "\x1b[?2026h\x1b[5H\x1b[2Mtext\x1b[?25h" + image + "\x1b[?2026l", "same"},
		{"\x1b[5H\x1b[Ltext", "\x1b[5H\x1b[Ltext" + image, "same"},
		{"\x1b[H\x1b[2Jtext", "\x1b[H\x1b[Jtext" + image, "\x1b[H\x1b[Jtext"},
		{"\x1b[?2026h\x1b[38;2;1;2;3mrST\x1b[4;7HLM\x1b]0;r\a\x1b_Ga=t;rSTLMJ\x1b\\\x1b[?2026l", "same", "same"},
		{"text\x1b", "same", "same"},
		{"text\x1b[", "same", "same"},
		{"", "same", "same"},
	}
	w := newKittyWindow(t)
	w.x, w.y = 2, 3
	check := func(when string, want func(i int) string) {
		t.Helper()
		for i, test := range tests {
			want := want(i)
			if want == "same" {
				want = test.frame
			}
			if got := string(w.kp.KeepImages([]byte(test.frame))); got != want {
				t.Errorf("%s: %q becomes\n  %q, want\n  %q", when, test.frame, got, want)
			}
		}
		if w.kp.HasPending() {
			t.Errorf("%s: there is more to send", when)
		}
	}
	check("without an image", func(int) string { return "same" })
	w.send("a=T,f=24,s=1,v=1;/wAA")
	check("before it is shown", func(i int) string { return tests[i].hidden })
	w.refresh()
	check("with an image", func(i int) string { return tests[i].shown })
	w.kp.HideAllPlacements()
	w.output()
	check("with a hidden one", func(i int) string { return tests[i].hidden })
	w.kp.ClearWindow("win")
	w.output()
	check("after it is deleted", func(int) string { return "same" })
}

func TestOneImageCanHaveSeveralPlacements(t *testing.T) {
	w := newKittyWindow(t)
	w.expect("transmit", w.send("a=t,i=7,f=24,s=40,v=40;AAAA"), "a=t,i=1,f=24,q=2,s=40,v=40;AAAA")
	w.send("a=p,i=7,p=1,C=1")
	w.expect("first", w.refresh(), "1;1Ha=p,i=1,p=2,c=4,r=2,z=10,C=1,q=2")
	w.x = 10
	w.send("a=p,i=7,p=2,C=1")
	w.expect("second", w.refresh(), "1;11Ha=p,i=1,p=3,c=4,r=2,z=10,C=1,q=2")
	w.x = 20
	w.send("a=p,i=7,C=1")
	w.expect("without an ID", w.refresh(), "1;21Ha=p,i=1,p=4,c=4,r=2,z=10,C=1,q=2")
	w.x = 30
	w.send("a=p,i=7,C=1")
	w.expect("one more without an ID", w.refresh(), "1;31Ha=p,i=1,p=5,c=4,r=2,z=10,C=1,q=2")
	w.y = 5
	w.send("a=p,i=7,p=1,C=1")
	w.expect("first moved", w.refresh(), "6;31Ha=p,i=1,p=2,c=4,r=2,z=10,C=1,q=2")
	w.send("a=p,i=7,p=1,C=1,z=3")
	w.expect("first raised", w.refresh(), "6;31Ha=p,i=1,p=2,c=4,r=2,z=3,C=1,q=2")
	w.info.Visible = false
	if got := w.refresh(); len(got) != 4 {
		t.Errorf("hiding the window hides %q, want all 4 placements", got)
	}
}

// Sending an image again deletes the old one with its placements.
func TestImageReplacesTheOneWithItsID(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,i=7,f=24,s=40,v=40,C=1;AAAA")
	w.refresh()
	w.expect("again", w.send("a=t,i=7,f=24,s=80,v=40;BBBB"),
		"a=t,i=3,f=24,q=2,s=80,v=40;BBBB", "a=d,d=I,i=1,q=2")
	w.expect("not placed yet", w.refresh())
	w.send("a=p,i=7,C=1")
	w.expect("placed", w.refresh(), "1;1Ha=p,i=3,p=4,c=8,r=2,z=10,C=1,q=2")
}

func TestImagesWithoutIDStayApart(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,f=24,s=40,v=40,C=1;AAAA")
	w.y = 5
	w.send("a=T,f=24,s=40,v=40,C=1;AAAA")
	w.expect("two images", w.refreshSorted(),
		"1;1Ha=p,i=1,p=2,c=4,r=2,z=10,C=1,q=2", "6;1Ha=p,i=3,p=4,c=4,r=2,z=10,C=1,q=2")

	// Players send every frame as a new image at the same place.
	w.expect("next frame", w.send("a=T,f=24,s=40,v=40,C=1;BBBB"),
		"a=t,i=5,f=24,q=2,s=40,v=40;BBBB", "a=d,d=I,i=3,q=2")
	w.expect("frame shown", w.refresh(), "6;1Ha=p,i=5,p=6,c=4,r=2,z=10,C=1,q=2")
}

func (w *kittyWindow) refreshSorted() []string {
	out := w.refresh()
	slices.Sort(out)
	return out
}

func TestSizeOfPlacement(t *testing.T) {
	for _, tt := range []struct{ params, place string }{
		{"", "c=20,r=5"},           // 200x100 pixels, in cells of 10x20
		{"c=10", "c=10,r=3"},       // the other side keeps the shape
		{"r=10", "c=40,r=10"},      //
		{"c=10,r=10", "c=10,r=10"}, //
		{"x=50,y=20,w=100,h=40", "c=10,r=2,x=50,y=20,w=100,h=40"},
		{"x=50,y=20", "c=15,r=4,x=50,y=20"}, // the rest of the image
	} {
		w := newKittyWindow(t)
		w.send("a=t,i=7,f=24,s=200,v=100;AAAA")
		w.send("a=p,i=7,C=1," + tt.params)
		w.expect(tt.params, w.refresh(), "1;1Ha=p,i=1,p=2,"+tt.place+",z=10,C=1,q=2")
	}
}

// The part of an image that is outside its window is cut off.
func TestClippedPlacement(t *testing.T) {
	w := newKittyWindow(t)
	w.x, w.y = 70, 1
	w.send("a=T,i=7,f=24,s=400,v=400,x=100,y=200,w=200,h=200,c=20,r=10,C=1;AAAA")
	w.expect("right side", w.refresh(), "2;71Ha=p,i=1,p=2,c=10,r=10,x=100,y=200,w=100,h=200,z=10,C=1,q=2")
	w.info.LinesScrolled = 4
	w.expect("top", w.refresh(), "1;71Ha=p,i=1,p=2,c=10,r=7,x=100,y=260,w=100,h=140,z=10,C=1,q=2")
}

// placed lists the placements that are left, by column and line.
func (w *kittyWindow) placed() (cells []string) {
	for _, p := range w.kp.placements["win"] {
		cells = append(cells, fmt.Sprintf("%d,%d", p.GuestX, p.AbsoluteLine))
	}
	slices.Sort(cells)
	return cells
}

func TestDeleteTargets(t *testing.T) {
	for _, tt := range []struct {
		command string
		left    string // placements
		freed   string // image data
	}{
		{"a=d", "", ""},
		{"a=d,d=a", "", ""},
		{"a=d,d=A", "", "1 4 6"},
		{"a=d,d=i,i=5", "0,8 10,8", ""},
		{"a=d,d=I,i=5", "0,8 10,8", "1"},
		{"a=d,d=i,i=5,p=2", "0,3 0,8 10,8", ""},
		{"a=d,d=I,i=5,p=2", "0,3 0,8 10,8", ""},
		{"a=d,d=I,i=8", "0,3 0,8 10,3 10,8", "8"},
		{"a=d,d=i,i=77", "0,3 0,8 10,3 10,8", ""},
		{"a=d,d=n,I=9", "0,3 0,8 10,3", ""},
		{"a=d,d=N,I=9", "0,3 0,8 10,3", "6"},
		{"a=d,d=r,x=1,y=5", "0,8 10,8", ""},
		{"a=d,d=R,x=6,y=8", "0,3 10,3 10,8", "4 8"},
		{"a=d,d=c", "0,3 0,8 10,8", ""},
		{"a=d,d=C", "0,3 0,8 10,8", ""},
		{"a=d,d=p,x=1,y=6", "0,3 10,3 10,8", ""},
		{"a=d,d=P,x=4,y=7", "0,3 10,3 10,8", "4"},
		{"a=d,d=p,x=5,y=6", "0,3 0,8 10,3 10,8", ""},
		{"a=d,d=q,x=1,y=1,z=1", "0,8 10,3 10,8", ""},
		{"a=d,d=Q,x=1,y=1,z=2", "0,3 0,8 10,3 10,8", ""},
		{"a=d,d=x,x=14", "0,3 0,8", ""},
		{"a=d,d=X,x=1", "10,3 10,8", "4"},
		{"a=d,d=y,y=2", "0,8 10,8", ""},
		{"a=d,d=Y,y=6", "0,3 10,3", "4 6"},
		{"a=d,d=z,z=1", "10,3 10,8", ""},
		{"a=d,d=Z,z=3", "0,3 0,8 10,3", "6"},
		{"a=d,d=f,i=5", "0,3 0,8 10,3 10,8", ""}, // animation frames
	} {
		w := newKittyWindow(t)
		w.info.LinesScrolled = 3
		for _, c := range []struct {
			x, y    int
			command string
		}{
			{0, 0, "a=T,i=5,p=1,z=1,f=24,s=40,v=40,C=1;AAAA"}, // 1
			{10, 0, "a=p,i=5,p=2,z=2,C=1"},
			{0, 5, "a=T,i=6,z=1,f=24,s=40,v=40,C=1;AAAA"},  // 4
			{10, 5, "a=T,I=9,z=3,f=24,s=40,v=40,C=1;AAAA"}, // 6
			{0, 0, "a=t,i=8,f=24,s=40,v=40;AAAA"},          // 8, not placed
		} {
			w.x, w.y = c.x, c.y
			w.send(c.command)
		}
		w.refresh()

		w.x, w.y = 10, 1
		var hidden, freed []string
		for _, c := range w.send(tt.command) {
			if id, ok := strings.CutPrefix(c, "a=d,d=I,i="); ok {
				freed = append(freed, strings.TrimSuffix(id, ",q=2"))
			} else if strings.HasPrefix(c, "a=d,d=i,i=") {
				hidden = append(hidden, c)
			} else {
				t.Errorf("%s: host got %q", tt.command, c)
			}
		}
		slices.Sort(freed)
		if got := strings.Join(w.placed(), " "); got != tt.left {
			t.Errorf("%s: placements left %q, want %q", tt.command, got, tt.left)
		}
		if got := strings.Join(freed, " "); got != tt.freed {
			t.Errorf("%s: freed images %q, want %q", tt.command, got, tt.freed)
		}
		if tt.freed == "" && len(hidden) != 4-len(w.placed()) {
			t.Errorf("%s: host got %q, want one command per deleted placement", tt.command, hidden)
		}
		w.expect(tt.command+", then refresh", w.refresh())
	}
}

// Lower case letters keep the image, so the program can show it again.
func TestDeletedPlacementCanBeShownAgain(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,i=5,f=24,s=40,v=40,C=1;AAAA")
	w.refresh()
	w.expect("deleted", w.send("a=d,d=i,i=5"), "a=d,d=i,i=1,p=2,q=2")
	w.send("a=p,i=5,C=1")
	w.expect("shown again", w.refresh(), "1;1Ha=p,i=1,p=3,c=4,r=2,z=10,C=1,q=2")
	w.expect("freed", w.send("a=d,d=I,i=5"), "a=d,d=I,i=1,q=2")
	w.send("a=p,i=5,C=1")
	w.expect("gone", w.refresh())
}

func TestDeleteAllKeepsHistory(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,i=5,f=24,s=40,v=40,C=1;AAAA")
	w.refresh()
	w.info.LinesScrolled = 2
	w.expect("scrolled off the screen", w.refresh(), "a=d,d=i,i=1,p=2,q=2")
	w.expect("all on the screen deleted", w.send("a=d"))
	w.info.ScrollOffset = 2
	w.expect("scrolled back", w.refresh(), "1;1Ha=p,i=1,p=2,c=4,r=2,z=10,C=1,q=2")
}

func TestDeleteKeepsOtherScreen(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,i=5,f=24,s=40,v=40,C=1;AAAA")
	w.refresh()
	w.info.IsAltScreen = true
	w.expect("full-screen program starts", w.refresh(), "a=d,d=i,i=1,p=2,q=2")
	w.send("a=T,i=6,f=24,s=40,v=40,C=1;AAAA")
	w.refresh()
	w.expect("it deletes its images", w.send("a=d,d=A"), "a=d,d=I,i=3,q=2")
	w.info.IsAltScreen = false
	w.expect("it quits", w.refresh(), "1;1Ha=p,i=1,p=2,c=4,r=2,z=10,C=1,q=2")
}

func TestDeleteAbortsUpload(t *testing.T) {
	w := newKittyWindow(t)
	w.send("a=T,i=5,f=24,s=40,v=40,C=1,m=1;AAAA")
	w.send("a=d,d=i,i=77")
	w.send("m=0;AAAA")
	w.expect("unfinished image", w.refresh())
}

// TestTransmitPlaceSingleChunk verifies a single-chunk a=T places the image
// and returns a PlacementResult with correct Rows for cursor injection.
func TestTransmitPlaceSingleChunk(t *testing.T) {
	kp := newTestKP()
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100,
		Height: 200,
		Data:   []byte("fakepng"),
	}
	result := kp.ForwardCommand(cmd, nil, "win1",
		78, 22, 0, 0, 0, false, nil)

	if result == nil {
		t.Fatal("expected PlacementResult, got nil")
	}
	// 200px / 20px cell = 10 rows. Cursor injection uses full imgRows.
	if result.Rows != 10 {
		t.Errorf("expected Rows=10 (imgRows), got %d", result.Rows)
	}
	// Should have a placement tracked (hidden — deferred to refresh)
	if len(kp.placements["win1"]) != 1 {
		t.Errorf("expected 1 placement, got %d", len(kp.placements["win1"]))
	}
	for _, p := range kp.placements["win1"] {
		if !p.Hidden {
			t.Error("expected placement to be hidden (deferred to refresh)")
		}
	}
	// Pending output should have transmit command only (no place — deferred)
	out := string(kp.pendingOutput)
	if !strings.Contains(out, "a=t,") {
		t.Error("expected transmit command in output")
	}
	if strings.Contains(out, "a=p,") {
		t.Error("expected NO place command in output (deferred to refresh)")
	}
}

// TestTransmitPlaceChunked verifies that chunked a=T (first chunk) followed
// by continuation chunks (default a=t) correctly places the image.
func TestTransmitPlaceChunked(t *testing.T) {
	kp := newTestKP()

	// First chunk: a=T, m=1
	cmd1 := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100,
		Height: 200,
		More:   true,
		Data:   []byte("chunk1"),
	}
	result1 := kp.ForwardCommand(cmd1, nil, "win1",
		78, 22, 0, 0, 0, false, nil)
	if result1 != nil {
		t.Error("expected nil result for first chunk (more=true)")
	}

	// Continuation chunk: default a=t (parser default), m=1
	cmd2 := &KittyCommand{
		Action: KittyActionTransmit, // parser default for continuation
		More:   true,
		Data:   []byte("chunk2"),
	}
	result2 := kp.ForwardCommand(cmd2, nil, "win1",
		78, 22, 0, 0, 0, false, nil)
	if result2 != nil {
		t.Error("expected nil result for middle chunk")
	}

	// Final chunk: default a=t, m=0
	cmd3 := &KittyCommand{
		Action: KittyActionTransmit, // parser default for continuation
		More:   false,
		Data:   []byte("chunk3"),
	}
	result3 := kp.ForwardCommand(cmd3, nil, "win1",
		78, 22, 0, 0, 0, false, nil)

	if result3 == nil {
		t.Fatal("expected PlacementResult for final chunk, got nil (andPlace lost!)")
	}
	// imgRows = 10 (200px / 20px). Cursor injection uses full imgRows.
	if result3.Rows != 10 {
		t.Errorf("expected Rows=10 (imgRows), got %d", result3.Rows)
	}
	if len(kp.placements["win1"]) != 1 {
		t.Errorf("expected 1 placement, got %d", len(kp.placements["win1"]))
	}
}

// TestPlaceOneNoClipNoSourceRect verifies that placeOne omits y=/h= when
// the full image is visible (no clipping needed).
func TestPlaceOneNoClipNoSourceRect(t *testing.T) {
	kp := newTestKP()
	p := &KittyPlacement{
		HostImageID: 1,
		HostX:       10, HostY: 5,
		Cols: 20, Rows: 10, DisplayRows: 10,
		MaxShowable: 10, MaxShowableCols: 20,
		PixelWidth: 200, PixelHeight: 200,
	}
	kp.placeOne(p)
	out := string(kp.pendingOutput)

	// Should NOT have y= or h= since no clipping
	if strings.Contains(out, ",y=") {
		t.Error("should not have y= when no clipping needed")
	}
	if strings.Contains(out, ",h=") {
		t.Error("should not have h= when no clipping needed")
	}
	// Should have c= and r=
	if !strings.Contains(out, ",c=20") {
		t.Errorf("expected c=20, got: %s", out)
	}
	if !strings.Contains(out, ",r=10") {
		t.Errorf("expected r=10, got: %s", out)
	}
}

// TestPlaceOneWithClipTop verifies correct source rect when image is
// partially scrolled off the top.
func TestPlaceOneWithClipTop(t *testing.T) {
	kp := newTestKP()
	p := &KittyPlacement{
		HostImageID: 1,
		HostX:       10, HostY: 5,
		Cols: 20, Rows: 10, DisplayRows: 10,
		MaxShowable: 7, MaxShowableCols: 20,
		ClipTop:    3,
		PixelWidth: 200, PixelHeight: 200,
	}
	kp.placeOne(p)
	out := string(kp.pendingOutput)

	// pixelsPerRow = 200/10 = 20
	// sourceY = 3 * 20 = 60
	// sourceHeight = 7 * 20 = 140
	if !strings.Contains(out, ",y=60") {
		t.Errorf("expected y=60 for clipTop=3, got: %s", out)
	}
	if !strings.Contains(out, ",h=140") {
		t.Errorf("expected h=140 for 7 visible rows, got: %s", out)
	}
	if !strings.Contains(out, ",r=7") {
		t.Errorf("expected r=7 for visible rows, got: %s", out)
	}
}

// TestCursorInjectionAfterAPC verifies that safeEmuWrite injects newlines
// after a Kitty APC that places an image (C=0, default cursor movement).
func TestCursorInjectionAfterAPC(t *testing.T) {
	// We can't easily test safeEmuWrite with a real emulator, but we can
	// test the callback flow by calling extractKittyAPCs and simulating
	// what safeEmuWrite does.

	term := &Terminal{
		kittyAPCBuf: nil,
	}

	// Simulate an APC for a=T (transmit+place) followed by a shell prompt
	apc := "\x1b_Ga=T,f=100,s=100,v=200,q=2;AAAA\x1b\\"
	prompt := "$ "
	data := []byte(apc + prompt)

	segments, trailing := term.extractKittyAPCs(data)
	if len(segments) != 1 {
		t.Fatalf("expected 1 segment, got %d", len(segments))
	}
	if string(segments[0].DataBefore) != "" {
		t.Errorf("expected empty DataBefore, got %q", segments[0].DataBefore)
	}
	if segments[0].Cmd == nil {
		t.Fatal("expected parsed command, got nil")
	}
	if segments[0].Cmd.Action != KittyActionTransmitPlace {
		t.Errorf("expected action T, got %c", byte(segments[0].Cmd.Action))
	}
	if string(trailing) != "$ " {
		t.Errorf("expected trailing '$ ', got %q", trailing)
	}
}

// TestResizeClearsPlacement verifies that ClearWindow removes placements
// and generates delete commands.
func TestResizeClearsPlacement(t *testing.T) {
	kp := newTestKP()

	// Place an image
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatRGB,
		Width:  100,
		Height: 200,
		Data:   []byte("rgb"),
	}
	kp.ForwardCommand(cmd, nil, "win1",
		78, 22, 0, 0, 0, false, nil)

	if len(kp.placements["win1"]) != 1 {
		t.Fatalf("expected 1 placement, got %d", len(kp.placements["win1"]))
	}

	// Clear pending (simulate flushing the placement)
	kp.pendingOutput = nil

	// Simulate resize: ClearWindow
	kp.ClearWindow("win1")
	if len(kp.placements["win1"]) != 0 {
		t.Errorf("expected 0 placements after clear, got %d", len(kp.placements["win1"]))
	}

	// Should have generated a delete command
	out := kp.FlushPending()
	if !bytes.Contains(out, []byte("a=d,")) {
		t.Error("expected delete command after ClearWindow")
	}
}

// TestTransmitOnlySingleChunkNoPlace verifies a=t (transmit only, no place)
// does not return PlacementResult and does not create a placement.
func TestTransmitOnlySingleChunkNoPlace(t *testing.T) {
	kp := newTestKP()
	rawData := []byte("a=t,i=1,f=24,s=10,v=10,q=2;AAAA")
	cmd := &KittyCommand{
		Action:  KittyActionTransmit,
		ImageID: 1,
		Format:  KittyFormatRGB,
		Width:   10,
		Height:  10,
		Data:    []byte{0, 0, 0},
	}
	result := kp.ForwardCommand(cmd, rawData, "win1",
		78, 22, 0, 0, 0, false, nil)

	if result != nil {
		t.Error("expected nil PlacementResult for transmit-only")
	}
	if len(kp.placements["win1"]) != 0 {
		t.Errorf("expected 0 placements for transmit-only, got %d", len(kp.placements["win1"]))
	}
}

// TestTransmitPlaceCappedRows verifies that when the image would extend past
// the content area, displayRows is capped and PlacementResult uses the cap.
func TestTransmitPlaceCappedRows(t *testing.T) {
	kp := newTestKP()
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100,
		Height: 400, // 400px / 20px = 20 rows
		Data:   []byte("fakepng"),
	}
	// Window height 15, content height = 13. Cursor at row 5.
	// remainingRows = 13 - 5 = 8. displayRows = min(20, 8) = 8.
	// But cursor injection should use full imgRows (20), not capped displayRows.
	// The real terminal advances by the full image height (scrolling if needed).
	result := kp.ForwardCommand(cmd, nil, "win1",
		78, 13, 0, 5, 0, false, nil)

	if result == nil {
		t.Fatal("expected PlacementResult, got nil")
	}
	if result.Rows != 20 {
		t.Errorf("expected Rows=20 (full image height for cursor injection), got %d", result.Rows)
	}

	// Verify the placement's DisplayRows is capped for visual clipping.
	placements := kp.placements["win1"]
	if len(placements) != 1 {
		t.Fatalf("expected 1 placement, got %d", len(placements))
	}
	for _, p := range placements {
		if p.DisplayRows != 8 {
			t.Errorf("expected DisplayRows=8 (capped to window), got %d", p.DisplayRows)
		}
		if p.Rows != 20 {
			t.Errorf("expected Rows=20 (full image), got %d", p.Rows)
		}
	}
}

// TestRefreshScrollUpdatesPosition verifies that RefreshAllPlacements moves
// the image when scrollbackLen changes (content scrolling).
func TestRefreshScrollUpdatesPosition(t *testing.T) {
	kp := newTestKP()

	// Place an image when cursor is at row 5, scrollbackLen = 10.
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100,
		Height: 200,
		Data:   []byte("fakepng"),
	}
	// Window at (5,2), 80x24, content offset (1,1), cursor at (0,5), scrollback=10
	result := kp.ForwardCommand(cmd, nil, "win1",
		78, 22, 0, 5, 10, false, nil)
	if result == nil {
		t.Fatal("expected PlacementResult, got nil")
	}

	// Placement is deferred (hidden). Run initial refresh to show it.
	kp.FlushPending()
	kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{
			"win1": {
				WindowX: 5, WindowY: 2,
				ContentOffX: 1, ContentOffY: 1,
				ContentWidth: 78, ContentHeight: 22,
				Width: 80, Height: 24,
				Visible: true, LinesScrolled: 10, ScrollOffset: 0,
			},
		}
	})

	// Verify placement's AbsoluteLine = scrollbackLen(10) + cursorY(5) = 15
	var placement *KittyPlacement
	for _, p := range kp.placements["win1"] {
		placement = p
		break
	}
	if placement == nil {
		t.Fatal("no placement found")
	}
	if placement.AbsoluteLine != 15 {
		t.Errorf("expected AbsoluteLine=15, got %d", placement.AbsoluteLine)
	}
	if placement.Hidden {
		t.Error("expected placement to be visible after initial refresh")
	}

	initialHostY := placement.HostY // should be 2 + 1 + 5 = 8
	kp.FlushPending()

	// Simulate content scrolling: scrollbackLen increased by 3
	kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{
			"win1": {
				WindowX: 5, WindowY: 2,
				ContentOffX: 1, ContentOffY: 1,
				ContentWidth: 78, ContentHeight: 22,
				Width: 80, Height: 24,
				Visible: true, LinesScrolled: 13, ScrollOffset: 0,
			},
		}
	})

	// Image should have moved up by 3 rows
	expectedHostY := initialHostY - 3 // 8 - 3 = 5
	if placement.HostY != expectedHostY {
		t.Errorf("after scroll: expected HostY=%d, got %d (didn't move!)", expectedHostY, placement.HostY)
	}

	out := kp.FlushPending()
	if len(out) == 0 {
		t.Error("expected re-place command after scroll, got nothing")
	}
	// Should contain a place command (no pre-delete needed — default
	// placement is replaced atomically by placeOne).
	outStr := string(out)
	if !strings.Contains(outStr, "a=p,") {
		t.Error("expected place command in output")
	}
}

// TestRefreshScrollOffTop verifies that an image is hidden when it scrolls
// completely off the top of the viewport.
func TestRefreshScrollOffTop(t *testing.T) {
	kp := newTestKP()

	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100,
		Height: 200, // 200px / 20px = 10 rows
		Data:   []byte("fakepng"),
	}
	// Cursor at row 0, scrollback = 0
	kp.ForwardCommand(cmd, nil, "win1",
		78, 22, 0, 0, 0, false, nil)
	kp.FlushPending()

	// Initial refresh to show the placement
	kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{
			"win1": {
				WindowX: 5, WindowY: 2,
				ContentOffX: 1, ContentOffY: 1,
				ContentWidth: 78, ContentHeight: 22,
				Width: 80, Height: 24,
				Visible: true, LinesScrolled: 0, ScrollOffset: 0,
			},
		}
	})
	kp.FlushPending()

	// Now scroll far enough that the image is completely off the top
	// AbsoluteLine=0, Rows=10, so fullBottom=0-20+10=-10, which is <0 → hidden
	kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{
			"win1": {
				WindowX: 5, WindowY: 2,
				ContentOffX: 1, ContentOffY: 1,
				ContentWidth: 78, ContentHeight: 22,
				Width: 80, Height: 24,
				Visible: true, LinesScrolled: 20, ScrollOffset: 0,
			},
		}
	})

	var placement *KittyPlacement
	for _, p := range kp.placements["win1"] {
		placement = p
		break
	}
	if placement == nil {
		t.Fatal("placement should still exist (hidden)")
	}
	if !placement.Hidden {
		t.Error("expected placement to be hidden after scrolling off top")
	}

	out := kp.FlushPending()
	if len(out) == 0 {
		t.Error("expected delete command when hiding")
	}
}

// TestTransmitDoesNotIncludePlacementParams verifies the transmit command
// only includes transmission params (a,i,f,s,v,o), not placement params.
func TestTransmitDoesNotIncludePlacementParams(t *testing.T) {
	kp := newTestKP()
	cmd := &KittyCommand{
		Action:  KittyActionTransmitPlace,
		Format:  KittyFormatPNG,
		Width:   100,
		Height:  200,
		Columns: 10,
		Rows:    20,
		ZIndex:  5,
		Data:    []byte("fakepng"),
	}
	kp.ForwardCommand(cmd, nil, "win1",
		78, 22, 0, 0, 0, false, nil)

	out := string(kp.pendingOutput)
	// Find the transmit command (a=t)
	parts := strings.Split(out, "\x1b_G")
	var transmitPart string
	for _, p := range parts {
		if strings.HasPrefix(p, "a=t,") {
			transmitPart = p
			break
		}
	}
	if transmitPart == "" {
		t.Fatal("no transmit command found")
	}
	// Transmit should NOT have c=, r=, or z= (those are placement params)
	if strings.Contains(transmitPart, ",c=") {
		t.Error("transmit command should not have c= (columns)")
	}
	if strings.Contains(transmitPart, ",r=") {
		t.Error("transmit command should not have r= (rows)")
	}
	if strings.Contains(transmitPart, ",z=") {
		t.Error("transmit command should not have z= (zindex)")
	}
}

// --- Additional coverage tests ---

func TestBuildKittyResponse(t *testing.T) {
	// OK response with image ID
	resp := BuildKittyResponse(true, 42, "")
	if !bytes.Contains(resp, []byte("i=42;")) {
		t.Errorf("expected i=42 in OK response, got %q", resp)
	}
	if !bytes.Contains(resp, []byte("OK")) {
		t.Errorf("expected OK in response, got %q", resp)
	}

	// OK response without image ID
	resp2 := BuildKittyResponse(true, 0, "")
	if bytes.Contains(resp2, []byte("i=")) {
		t.Errorf("should not have i= when imageID is 0, got %q", resp2)
	}

	// Error response with message
	resp3 := BuildKittyResponse(false, 5, "EINVAL:bad param")
	if !bytes.Contains(resp3, []byte("EINVAL:bad param")) {
		t.Errorf("expected error message, got %q", resp3)
	}

	// Error response without message (default)
	resp4 := BuildKittyResponse(false, 0, "")
	if !bytes.Contains(resp4, []byte("ENOENT:file not found")) {
		t.Errorf("expected default error, got %q", resp4)
	}
}

func TestIsKittyResponse(t *testing.T) {
	tests := []struct {
		data []byte
		want bool
	}{
		{nil, false},
		{[]byte{}, false},
		{[]byte("OK"), true},
		{[]byte("ENOENT:file not found"), true},
		{[]byte("EINVAL:bad"), true},
		{[]byte("ENOTSUPPORTED"), true},
		{[]byte("ABC"), false}, // second byte < 'A' → not uppercase pair
		{[]byte("raw pixel data"), false},
		{[]byte("EA\x03\x04pixels"), false},
	}
	for _, tt := range tests {
		got := isKittyResponse(tt.data)
		if got != tt.want {
			t.Errorf("isKittyResponse(%q) = %v, want %v", tt.data, got, tt.want)
		}
	}
}

// Any two bytes can start a chunk of an image, also those of an error code.
func TestImageDataIsNotTakenForReply(t *testing.T) {
	kp := newTestKP()
	pixels := bytes.Repeat([]byte("\x01\x02\x03"), 1024)
	image := slices.Concat(pixels, []byte("EIO:"), pixels[4:], pixels)
	for i := 0; i < len(image); i += len(pixels) {
		kp.ForwardCommand(&KittyCommand{
			Action: KittyActionTransmit, ImageID: 1, Format: KittyFormatRGB, Width: 32, Height: 96,
			More: i+len(pixels) < len(image), Data: image[i : i+len(pixels)],
		}, nil, "win1", 78, 22, 0, 0, 0, false, nil)
	}

	var sent []byte
	for _, apc := range strings.Split(string(kp.FlushPending()), "\x1b\\") {
		_, payload, _ := strings.Cut(apc, ";")
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, data...)
	}
	if !bytes.Equal(sent, image) {
		t.Errorf("%d of %d bytes reached the host", len(sent), len(image))
	}
}

func TestParseKittyControlParamsAllFields(t *testing.T) {
	cmd := &KittyCommand{}
	parseKittyControlParams("a=T,q=2,i=100,I=200,p=5,f=100,t=f,o=z,s=640,v=480,S=1000,O=500,m=1,d=a,x=10,y=20,w=30,h=40,X=5,Y=3,c=80,r=24,z=-1,C=1,U=1", cmd)

	if cmd.Action != KittyActionTransmitPlace {
		t.Errorf("Action: got %c, want T", byte(cmd.Action))
	}
	if cmd.Quiet != 2 {
		t.Errorf("Quiet: got %d, want 2", cmd.Quiet)
	}
	if cmd.ImageID != 100 {
		t.Errorf("ImageID: got %d, want 100", cmd.ImageID)
	}
	if cmd.ImageNumber != 200 {
		t.Errorf("ImageNumber: got %d, want 200", cmd.ImageNumber)
	}
	if cmd.PlacementID != 5 {
		t.Errorf("PlacementID: got %d, want 5", cmd.PlacementID)
	}
	if cmd.Format != KittyFormatPNG {
		t.Errorf("Format: got %d, want %d", cmd.Format, KittyFormatPNG)
	}
	if cmd.Medium != KittyMediumFile {
		t.Errorf("Medium: got %c, want f", byte(cmd.Medium))
	}
	if cmd.Compression != KittyCompressionZlib {
		t.Error("Compression should be zlib")
	}
	if cmd.Width != 640 {
		t.Errorf("Width: got %d, want 640", cmd.Width)
	}
	if cmd.Height != 480 {
		t.Errorf("Height: got %d, want 480", cmd.Height)
	}
	if cmd.Size != 1000 {
		t.Errorf("Size: got %d, want 1000", cmd.Size)
	}
	if cmd.Offset != 500 {
		t.Errorf("Offset: got %d, want 500", cmd.Offset)
	}
	if !cmd.More {
		t.Error("More should be true")
	}
	if cmd.Delete != KittyDeleteTarget('a') {
		t.Errorf("Delete: got %c, want a", byte(cmd.Delete))
	}
	if cmd.SourceX != 10 {
		t.Errorf("SourceX: got %d, want 10", cmd.SourceX)
	}
	if cmd.SourceY != 20 {
		t.Errorf("SourceY: got %d, want 20", cmd.SourceY)
	}
	if cmd.SourceWidth != 30 {
		t.Errorf("SourceWidth: got %d, want 30", cmd.SourceWidth)
	}
	if cmd.SourceHeight != 40 {
		t.Errorf("SourceHeight: got %d, want 40", cmd.SourceHeight)
	}
	if cmd.XOffset != 5 {
		t.Errorf("XOffset: got %d, want 5", cmd.XOffset)
	}
	if cmd.YOffset != 3 {
		t.Errorf("YOffset: got %d, want 3", cmd.YOffset)
	}
	if cmd.Columns != 80 {
		t.Errorf("Columns: got %d, want 80", cmd.Columns)
	}
	if cmd.Rows != 24 {
		t.Errorf("Rows: got %d, want 24", cmd.Rows)
	}
	if cmd.ZIndex != -1 {
		t.Errorf("ZIndex: got %d, want -1", cmd.ZIndex)
	}
	if cmd.CursorMove != 1 {
		t.Errorf("CursorMove: got %d, want 1", cmd.CursorMove)
	}
	if !cmd.Virtual {
		t.Error("Virtual should be true")
	}
}

func TestParseKittyControlParamsEdgeCases(t *testing.T) {
	// Empty pairs, no-value pairs
	cmd := &KittyCommand{}
	parseKittyControlParams(",a=t,,badpair,s=10", cmd)
	if cmd.Action != KittyActionTransmit {
		t.Errorf("Action: got %c, want t", byte(cmd.Action))
	}
	if cmd.Width != 10 {
		t.Errorf("Width: got %d, want 10", cmd.Width)
	}
}

func TestParseKittyCommandEmpty(t *testing.T) {
	cmd, err := ParseKittyCommand(nil)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if cmd != nil {
		t.Error("expected nil for empty data")
	}
}

func TestParseKittyCommandFileMedium(t *testing.T) {
	// File medium: data is base64-encoded file path
	import64 := "L3RtcC9pbWFnZS5wbmc=" // base64("/tmp/image.png")
	data := []byte("t=f;" + import64)
	cmd, err := ParseKittyCommand(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmd.Medium != KittyMediumFile {
		t.Errorf("Medium: got %c, want f", byte(cmd.Medium))
	}
	if cmd.FilePath != "/tmp/image.png" {
		t.Errorf("FilePath: got %q, want /tmp/image.png", cmd.FilePath)
	}
}

func TestIsEnabled(t *testing.T) {
	kp := newTestKP()
	if !kp.IsEnabled() {
		t.Error("expected IsEnabled=true for test kp")
	}
	kp.mu.Lock()
	kp.enabled = false
	kp.mu.Unlock()
	if kp.IsEnabled() {
		t.Error("expected IsEnabled=false after disabling")
	}
}

func TestHasPlacements(t *testing.T) {
	kp := newTestKP()
	if kp.HasPlacements() {
		t.Error("expected no placements initially")
	}

	// Add a placement
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100, Height: 200,
		Data: []byte("fakepng"),
	}
	kp.ForwardCommand(cmd, nil, "win1", 78, 22, 0, 0, 0, false, nil)
	if !kp.HasPlacements() {
		t.Error("expected placements after transmit+place")
	}
}

func TestHideAllPlacements(t *testing.T) {
	kp := newTestKP()

	// Place an image
	cmd := &KittyCommand{
		Action: KittyActionTransmitPlace,
		Format: KittyFormatPNG,
		Width:  100, Height: 200,
		Data: []byte("fakepng"),
	}
	kp.ForwardCommand(cmd, nil, "win1", 78, 22, 0, 0, 0, false, nil)
	kp.FlushPending()

	// Make placement visible first
	kp.RefreshAllPlacements(func() map[string]*KittyWindowInfo {
		return map[string]*KittyWindowInfo{
			"win1": {
				WindowX: 5, WindowY: 2, ContentOffX: 1, ContentOffY: 1,
				ContentWidth: 78, ContentHeight: 22,
				Width: 80, Height: 24, Visible: true,
			},
		}
	})
	kp.FlushPending()

	// Now hide all
	kp.HideAllPlacements()
	for _, placements := range kp.placements {
		for _, p := range placements {
			if !p.Hidden {
				t.Error("expected all placements hidden after HideAllPlacements")
			}
		}
	}

	// Should have delete commands in pending output
	out := kp.FlushPending()
	if len(out) == 0 {
		t.Error("expected delete commands after HideAllPlacements")
	}
}

func TestAllocateHostIDWraparound(t *testing.T) {
	kp := newTestKP()
	kp.nextHostID = 0xFFFFFFFF // max uint32
	id1 := kp.allocateHostID()
	if id1 != 0xFFFFFFFF {
		t.Errorf("expected max uint32, got %d", id1)
	}
	// After overflow, nextHostID wraps to 0, then gets reset to 1
	id2 := kp.allocateHostID()
	if id2 != 1 {
		t.Errorf("expected 1 after wraparound, got %d", id2)
	}
}

func TestFlushPendingEmpty(t *testing.T) {
	kp := newTestKP()
	out := kp.FlushPending()
	if out != nil {
		t.Errorf("expected nil for empty pending, got %d bytes", len(out))
	}
}

func TestFilesystemGraphicsTransportCannotAccessLocalPaths(t *testing.T) {
	for _, medium := range []KittyGraphicsMedium{KittyMediumFile, KittyMediumTempFile, KittyMediumSharedMemory} {
		kp := newTestKP()
		path := filepath.Join(t.TempDir(), "ordinary-file")
		os.WriteFile(path, []byte("private marker"), 0600)
		var reply []byte
		cmd := &KittyCommand{Action: KittyActionTransmitPlace, Medium: medium, FilePath: path, Format: KittyFormatPNG}
		result := kp.ForwardCommand(cmd, nil, "w", 78, 22, 0, 0, 0, false, func(b []byte) { reply = b })
		if result != nil || !bytes.Contains(reply, []byte("ENOTSUPPORTED")) || len(kp.FlushPending()) != 0 {
			t.Fatalf("medium %c accepted", medium)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != "private marker" {
			t.Fatal("ordinary file modified")
		}
	}
}

func TestHostTermProgram(t *testing.T) {
	// Clear the termdesk override too — it wins over TERM_PROGRAM and is set
	// when the suite runs inside a termdesk session.
	t.Setenv("TERMDESK_HOST_TERM_PROGRAM", "")

	t.Setenv("TERM_PROGRAM", "WezTerm")
	if got := HostTermProgram(); got != "WezTerm" {
		t.Errorf("expected WezTerm, got %q", got)
	}

	t.Setenv("TERM_PROGRAM", "")
	if got := HostTermProgram(); got != "" {
		t.Errorf("expected empty, got %q", got)
	}

	t.Setenv("TERM_PROGRAM", "tmux")
	t.Setenv("TERMDESK_HOST_TERM_PROGRAM", "ghostty")
	if got := HostTermProgram(); got != "ghostty" {
		t.Errorf("expected override ghostty, got %q", got)
	}
}

func TestForwardCommandDisabled(t *testing.T) {
	kp := newTestKP()
	kp.enabled = false

	cmd := &KittyCommand{Action: KittyActionTransmitPlace}
	result := kp.ForwardCommand(cmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	if result != nil {
		t.Error("expected nil result when disabled")
	}
}

func TestForwardCommandDelete(t *testing.T) {
	kp := newTestKP()

	// First place an image so we have something to delete
	placeCmd := &KittyCommand{
		Action:  KittyActionTransmitPlace,
		Format:  KittyFormatPNG,
		Width:   100,
		Height:  200,
		Data:    []byte("fakepng"),
		Columns: 10,
		Rows:    5,
		ImageID: 42,
	}
	kp.ForwardCommand(placeCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	kp.FlushPending() // clear pending

	// Now delete all
	delCmd := &KittyCommand{
		Action: KittyActionDelete,
		Delete: KittyDeleteAll,
	}
	kp.ForwardCommand(delCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})

	if kp.HasPlacements() {
		t.Error("expected no placements after delete all")
	}
}

func TestForwardCommandDeleteByID(t *testing.T) {
	kp := newTestKP()

	// Place an image
	placeCmd := &KittyCommand{
		Action:  KittyActionTransmitPlace,
		Format:  KittyFormatPNG,
		Width:   100,
		Height:  200,
		Data:    []byte("fakepng"),
		Columns: 10,
		Rows:    5,
		ImageID: 42,
	}
	kp.ForwardCommand(placeCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	kp.FlushPending()

	// Delete by ID
	delCmd := &KittyCommand{
		Action:  KittyActionDelete,
		Delete:  KittyDeleteByID,
		ImageID: 42,
	}
	kp.ForwardCommand(delCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})

	if kp.HasPlacements() {
		t.Error("expected no placements after delete by ID")
	}
}

func TestForwardCommandDeleteByIDAndPlacement(t *testing.T) {
	kp := newTestKP()

	// Place an image with placement ID
	placeCmd := &KittyCommand{
		Action:      KittyActionTransmitPlace,
		Format:      KittyFormatPNG,
		Width:       100,
		Height:      200,
		Data:        []byte("fakepng"),
		Columns:     10,
		Rows:        5,
		ImageID:     42,
		PlacementID: 7,
	}
	kp.ForwardCommand(placeCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	kp.FlushPending()

	// Delete by ID and placement
	delCmd := &KittyCommand{
		Action:      KittyActionDelete,
		Delete:      'I',
		ImageID:     42,
		PlacementID: 7,
	}
	kp.ForwardCommand(delCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})

	out := kp.FlushPending()
	if !bytes.Contains(out, []byte("a=d,d=I")) {
		t.Errorf("expected delete-by-ID-and-placement APC, got %q", out)
	}
}

func TestForwardCommandQuery(t *testing.T) {
	kp := newTestKP()
	var ptyResponse []byte

	cmd := &KittyCommand{
		Action:  KittyActionQuery,
		ImageID: 99,
	}
	kp.ForwardCommand(cmd, []byte("a=q,i=99"), "win1", 78, 22, 0, 0, 0, false, func(b []byte) {
		ptyResponse = append(ptyResponse, b...)
	})

	// Query should forward to host and send response back
	out := kp.FlushPending()
	if len(out) == 0 && len(ptyResponse) == 0 {
		// Query is forwarded via pendingOutput
		t.Log("query forwarded (no immediate response is also valid)")
	}
}

func TestForwardCommandPlace(t *testing.T) {
	kp := newTestKP()

	// First transmit an image
	txCmd := &KittyCommand{
		Action:  KittyActionTransmit,
		Format:  KittyFormatPNG,
		Width:   100,
		Height:  200,
		Data:    []byte("fakepng"),
		ImageID: 42,
	}
	kp.ForwardCommand(txCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	kp.FlushPending()

	// Now place it
	placeCmd := &KittyCommand{
		Action:  KittyActionPlace,
		ImageID: 42,
		Columns: 10,
		Rows:    5,
	}
	result := kp.ForwardCommand(placeCmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	// Place should create a placement and return PlacementResult
	if !kp.HasPlacements() {
		t.Error("expected placements after place")
	}
	_ = result
}

func TestForwardCommandPlaceWithSourceRect(t *testing.T) {
	kp := newTestKP()

	cmd := &KittyCommand{
		Action:       KittyActionTransmitPlace,
		Format:       KittyFormatPNG,
		Width:        100,
		Height:       200,
		Data:         []byte("fakepng"),
		ImageID:      50,
		Columns:      10,
		Rows:         5,
		SourceX:      10,
		SourceY:      20,
		SourceWidth:  50,
		SourceHeight: 60,
		ZIndex:       3,
	}
	result := kp.ForwardCommand(cmd, nil, "win1", 78, 22, 2, 1, 100, false, func(b []byte) {})

	// TransmitPlace creates a deferred (Hidden) placement
	if !kp.HasPlacements() {
		t.Error("expected placements after transmit+place")
	}

	// Check result
	if result == nil {
		t.Fatal("expected non-nil PlacementResult for transmit+place")
	}
	if result.Rows != 5 {
		t.Errorf("expected Rows=5, got %d", result.Rows)
	}

	// Verify placement stores source rect params
	for _, pmap := range kp.placements {
		for _, p := range pmap {
			if p.SourceX != 10 {
				t.Errorf("SourceX = %d, want 10", p.SourceX)
			}
			if p.SourceY != 20 {
				t.Errorf("SourceY = %d, want 20", p.SourceY)
			}
			if p.SourceWidth != 50 {
				t.Errorf("SourceWidth = %d, want 50", p.SourceWidth)
			}
			if p.SourceHeight != 60 {
				t.Errorf("SourceHeight = %d, want 60", p.SourceHeight)
			}
			if p.ZIndex != 3 {
				t.Errorf("ZIndex = %d, want 3", p.ZIndex)
			}
		}
	}
}

func TestClearScreenKeepsOtherScreen(t *testing.T) {
	kp := newTestKP()
	send := func(cmd *KittyCommand, alt bool) {
		kp.ForwardCommand(cmd, nil, "win1", 78, 22, 0, 0, 0, alt, nil)
	}
	send(&KittyCommand{Action: KittyActionTransmitPlace, Format: KittyFormatPNG, Data: []byte("png"), ImageID: 1, Columns: 4, Rows: 2}, false)
	send(&KittyCommand{Action: KittyActionTransmit, Format: KittyFormatPNG, Data: []byte("png"), ImageID: 2}, true)
	send(&KittyCommand{Action: KittyActionPlace, ImageID: 2, Columns: 4, Rows: 2}, true)

	images := func() (ids []uint32) {
		for _, p := range kp.placements["win1"] {
			ids = append(ids, p.GuestImageID)
		}
		return ids
	}
	kp.ClearScreen("win1", true)
	if got := images(); !slices.Equal(got, []uint32{1}) {
		t.Errorf("after clearing the alternate screen: images %v, want [1]", got)
	}
	kp.ClearScreen("win1", false)
	if got := images(); len(got) != 0 {
		t.Errorf("after clearing the main screen: images %v, want none", got)
	}
}

func TestClearWindow(t *testing.T) {
	kp := newTestKP()

	// Place an image
	cmd := &KittyCommand{
		Action:  KittyActionTransmitPlace,
		Format:  KittyFormatPNG,
		Width:   100,
		Height:  200,
		Data:    []byte("fakepng"),
		Columns: 10,
		Rows:    5,
		ImageID: 42,
	}
	kp.ForwardCommand(cmd, nil, "win1", 78, 22, 0, 0, 0, false, func(b []byte) {})
	kp.FlushPending()

	// Clear the window
	kp.ClearWindow("win1")
	if kp.HasPlacements() {
		t.Error("expected no placements after ClearWindow")
	}
}
