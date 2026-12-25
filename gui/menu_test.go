package main

import (
	"image"
	"io"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	gioevent "gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
)

// fields is two text fields, 300×44, at (20, 20) and (20, 100), their text from 14 in and 12
// down (a 2dp border, 12dp and 10dp padding), and a button at (20, 180), drawn through the
// frame's layers in a 560×940 window; about, if set, is text to select between the fields.
// hidden leaves the first field out of a frame, disabled draws it disabled; win and nextAt move
// the window's edge and the second field.
type fields struct {
	v                *view
	e, next          widget.Editor
	button           widget.Clickable
	about            string
	clicked          int
	router           input.Router
	hidden, disabled bool
	win              image.Point
	nextAt           int
	// at is the time of the last press: a second apart, or Gio counts double clicks
	at time.Duration
}

const (
	menuText      = "Mo the cat"
	fieldY, nextY = 40, 120
	aboutY        = 82
)

func newFields(t *testing.T) *fields {
	sh, err := newShaper()
	if err != nil {
		t.Fatal(err)
	}
	f := &fields{v: newView(&theme{shaper: sh}, time.Unix(0, 0)), win: image.Pt(560, 940), nextAt: 100}
	f.e.SingleLine, f.next.SingleLine = true, true
	f.e.SetText(menuText)
	f.frame()
	return f
}

func (f *fields) frame() {
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Unix(100, 0), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(f.win), Source: f.router.Source()}
	f.v.layers(gtx, func(gtx C) {
		draw := func(e *widget.Editor, y int, disabled bool) {
			g := gtx
			g.Constraints = layout.Exact(image.Pt(300, 44))
			defer op.Offset(image.Pt(20, y)).Push(gtx.Ops).Pop()
			f.v.input(g, e, "", 12, 1, disabled)
		}
		if !f.hidden {
			draw(&f.e, 20, f.disabled)
		}
		draw(&f.next, f.nextAt, false)
		if f.button.Clicked(gtx) {
			f.clicked++
		}
		if f.about != "" {
			o := op.Offset(image.Pt(20, aboutY-10)).Push(gtx.Ops)
			f.v.aboutText(gtx, "about", tCode, f.about)
			o.Pop()
		}
		defer op.Offset(image.Pt(20, 180)).Push(gtx.Ops).Pop()
		f.v.th.button(gtx, &f.button, bPlain, false, "Browse")
	})
	f.router.Frame(&ops)
}

func (f *fields) send(evs ...gioevent.Event) {
	for _, ev := range evs {
		f.router.Queue(ev)
		f.frame()
	}
}

// press moves there, as a mouse does, and presses and releases b at (x, y).
func (f *fields) press(b pointer.Buttons, x, y float32) {
	f.at += time.Second
	for _, k := range []pointer.Kind{pointer.Move, pointer.Press, pointer.Release} {
		f.send(pointer.Event{Kind: k, Source: pointer.Mouse, Buttons: b, Position: f32.Pt(x, y), Time: f.at})
	}
}

func (f *fields) key(n key.Name) { f.send(key.Event{Name: n, State: key.Press}) }

// tab presses Tab as the window does: Gio moves the keys on when nothing takes it.
func (f *fields) tab() {
	f.router.WakeupTime()
	f.router.Queue(input.SystemEvent{Event: key.Event{Name: key.NameTab, State: key.Press}})
	if _, handled := f.router.WakeupTime(); !handled {
		f.router.MoveFocus(key.FocusForward)
	}
	f.frame()
}

// open right-clicks the first field at x and fails unless its menu opened.
func (f *fields) open(t *testing.T, x float32) {
	t.Helper()
	f.press(pointer.ButtonSecondary, x, fieldY)
	if f.v.menu.e != &f.e {
		t.Fatalf("a right-click on the field at %v didn't open its menu", x)
	}
}

// row finds item i of the open menu by moving the mouse up and down beside where it opened,
// on either side, until it is over it.
func (f *fields) row(t *testing.T, i int) f32.Point {
	t.Helper()
	p, ok := f.find(i)
	if !ok {
		t.Fatalf("no row of the menu is %s, or it is off", menuItems[i].label)
	}
	return p
}

func (f *fields) find(i int) (f32.Point, bool) {
	at := f.v.menu.at
	for _, x := range []int{at.X + 40, at.X - 40} {
		for y := at.Y - 200; y < at.Y+200; y += 3 {
			p := f32.Pt(float32(x), float32(y))
			f.send(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
			if f.v.menu.items[i].Hovered() {
				return p, true
			}
		}
	}
	return f32.Point{}, false
}

// pick clicks item i of the open menu.
func (f *fields) pick(t *testing.T, i int) {
	t.Helper()
	p := f.row(t, i)
	f.press(pointer.ButtonPrimary, p.X, p.Y)
}

func (f *fields) focused() bool { return f.router.Source().Focused(&f.e) }

// Each item does what its key does, and the field keeps the keys throughout.
func TestTheFieldMenuDoesWhatItsKeysDo(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	copied := func() string {
		t.Helper()
		_, b, ok := f.router.WriteClipboard()
		if !ok {
			t.Fatal("nothing was put on the clipboard")
		}
		return string(b)
	}
	f.open(t, 60)
	f.pick(t, 3) // Select all
	if f.e.SelectionLen() != len(menuText) {
		t.Fatalf("Select all selected %d", f.e.SelectionLen())
	}
	f.open(t, 60) // on the selection, which stays
	f.pick(t, 1)  // Copy
	if s := copied(); s != menuText {
		t.Fatalf("Copy put %q on the clipboard", s)
	}
	f.open(t, 60)
	f.pick(t, 0) // Cut
	if s := copied(); s != menuText || f.e.Text() != "" {
		t.Fatalf("Cut put %q on the clipboard and left %q", s, f.e.Text())
	}
	f.open(t, 60)
	f.pick(t, 2) // Paste
	if !f.router.ClipboardRequested() {
		t.Fatal("Paste didn't ask for the clipboard")
	}
	f.send(transfer.DataEvent{Type: "application/text", Open: func() io.ReadCloser { return io.NopCloser(strings.NewReader("Ana")) }})
	if f.e.Text() != "Ana" {
		t.Errorf("Paste left %q", f.e.Text())
	}
	if f.v.menu.e != nil || !f.focused() {
		t.Errorf("after a pick the menu is open (%v) or the field lost the keys", f.v.menu.e != nil)
	}
}

// A right-click puts the caret where Gio's own left click would, in right-to-left text and by
// emoji of several characters too. (Where the direction changes mid-line, or by a flag, it can
// be a position off within a few pixels: Gio's own positions there aren't exported.)
func TestTheFieldMenuPutsTheCaretWhereALeftClickWould(t *testing.T) {
	t.Parallel()
	for _, s := range []string{menuText, "محمد", "a👍🏽b", "Ana 😂😂 ok"} {
		f := newFields(t)
		f.e.SetText(s)
		f.frame()
		for x := float32(35); x < 299; x += 2 {
			f.press(pointer.ButtonPrimary, x, fieldY)
			want, _ := f.e.Selection()
			// elsewhere, so only the right-click can bring it back
			if away := f.e.Len(); want != away {
				f.e.SetCaret(away, away)
			} else {
				f.e.SetCaret(0, 0)
			}
			f.open(t, x)
			got, _ := f.e.Selection()
			f.key(key.NameEscape)
			if got != want {
				t.Errorf("%q: a right-click at %v put the caret at %d, a left click at %d", s, x, got, want)
				break
			}
		}
	}
}

// Escape, a press or the wheel elsewhere, Tab, or the field going away closes the menu; only
// a right-click on an enabled field opens one.
func TestTheFieldMenuClosesOnAnythingElse(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	f.press(pointer.ButtonPrimary, 60, fieldY)
	if f.v.menu.e != nil {
		t.Fatal("a left click opened the menu")
	}
	outside := f32.Pt(500, 900)
	for _, c := range []struct {
		name string
		do   func()
		// keys: the field keeps them
		keys bool
	}{
		{"Escape", func() { f.key(key.NameEscape) }, true},
		{"a press outside", func() { f.press(pointer.ButtonPrimary, outside.X, outside.Y) }, true},
		{"a right-click on the other field", func() { f.press(pointer.ButtonSecondary, 290, nextY) }, true},
		{"the wheel", func() {
			f.send(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: outside, Scroll: f32.Pt(0, 30)})
		}, true},
		{"Tab", f.tab, false},
		{"the field going away", func() { f.hidden = true; f.frame(); f.hidden = false }, false},
	} {
		f.frame()
		f.open(t, 60)
		c.do()
		f.frame()
		if f.v.menu.e != nil {
			t.Errorf("%s left the menu open", c.name)
		}
		if f.focused() != c.keys {
			t.Errorf("after %s the field has the keys: %v, want %v", c.name, f.focused(), c.keys)
		}
	}
	f.disabled = true
	f.frame()
	f.press(pointer.ButtonSecondary, 60, fieldY)
	if f.v.menu.e != nil {
		t.Error("a disabled field opened a menu")
	}
}

// Where the menu would run off the window, it opens to the pointer's left and above it, as the
// bottom of the party page's chat needs.
func TestTheFieldMenuTurnsBackFromTheWindowsEdges(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	f.win, f.nextAt = image.Pt(400, 900), 840
	f.next.SetText(menuText)
	f.frame()
	at := f32.Pt(310, 860)
	f.press(pointer.ButtonSecondary, at.X, at.Y)
	if f.v.menu.e != &f.next {
		t.Fatal("a right-click on the field by the corner didn't open its menu")
	}
	// Select all is the last row: once it is left of and above the pointer, all of them are
	if p := f.row(t, 3); p.X >= at.X || p.Y >= at.Y {
		t.Errorf("by the window's corner the menu's last row is at %v, not left of and above the pointer at %v", p, at)
	}
	f.pick(t, 3)
	if f.next.SelectionLen() != len(menuText) {
		t.Errorf("Select all from the turned menu selected %d", f.next.SelectionLen())
	}
}

// Text that can only be selected has the menu too, of Copy and Select all: a right-click on its
// selection keeps it, one off it clears it. The text is of a size drawn scaled (exact), where
// its own pixels aren't the window's.
func TestSelectableTextHasTheMenuWithoutCutAndPaste(t *testing.T) {
	t.Parallel()
	const word, rest = `C:\mpv\mpv.exe`, " and more"
	f := newFields(t)
	f.about = word + rest
	f.frame()
	open := func(x float32) {
		t.Helper()
		f.press(pointer.ButtonSecondary, x, aboutY)
		if e := f.v.menu.e; e == nil || e.Text() != f.about {
			t.Fatalf("a right-click on the text at %v didn't open its menu", x)
		}
	}
	copies := func(want string) {
		t.Helper()
		f.pick(t, 1)
		if _, b, _ := f.router.WriteClipboard(); string(b) != want {
			t.Errorf("Copy put %q on the clipboard, want %q", b, want)
		}
		if f.v.menu.e != nil {
			t.Error("a pick left the menu open")
		}
	}
	// a double-click selects the path, as the first word
	f.press(pointer.ButtonPrimary, 60, aboutY)
	f.at -= time.Second
	f.press(pointer.ButtonPrimary, 60, aboutY)
	open(60)
	for _, i := range []int{0, 2} {
		if _, ok := f.find(i); ok {
			t.Errorf("the menu of text that can't be changed has %s", menuItems[i].label)
		}
	}
	copies(word)
	open(170) // on the rest, off the selection
	if f.v.menu.e.SelectionLen() != 0 {
		t.Error("a right-click off the selection kept it")
	}
	f.pick(t, 3) // Select all
	open(170)
	copies(word + rest)
}

// Every path, link and command in About can be selected: a right-click on each opens its menu.
func TestAboutsPathsAndStepsCanBeSelected(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	f.v.tab, f.v.still = "settings", true
	steps := []string{"Download it from github.com/mpv-player/mpv", `Unpack it into C:\mpv`}
	f.v.about = about{version: "v1", storePath: "/home/you/.config/watchparty", tools: []tool{
		{Name: "ffmpeg", Update: "Not found.", Steps: steps},
		{Name: "yt-dlp", Version: "2026.11.20", Path: `C:\yt-dlp.exe`, Update: "Run yt-dlp -U in a terminal."},
	}}
	f.v.prefs.steps["ffmpeg"] = &widget.Bool{Value: true}
	want := append([]string{"Not found.", `C:\yt-dlp.exe`, "Run yt-dlp -U in a terminal.", f.v.about.storePath}, steps...)
	// the settings tab alone, from the top of a window tall enough for all of it
	draw := func() {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Unix(100, 0), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(460, 1500)), Source: f.router.Source()}
		f.v.layers(gtx, func(gtx C) {
			gtx.Constraints.Min = image.Point{}
			f.v.aboutSection(gtx, false)
		})
		f.router.Frame(&ops)
	}
	draw()
	got := map[string]bool{}
	for y := float32(0); y < 500; y += 8 {
		f.router.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonSecondary, Position: f32.Pt(40, y)},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: f32.Pt(40, y)})
		draw()
		if e := f.v.menu.e; e != nil {
			got[e.Text()] = true
			f.v.menu.e = nil
			draw()
		}
	}
	for _, s := range want {
		if !got[s] {
			t.Errorf("a right-click on %q opened no menu", s)
		}
	}
}
