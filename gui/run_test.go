package main

import (
	"context"
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	gioevent "gioui.org/io/event"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// fakeApp is a backend whose news is whatever the test sets, and which counts the store reads.
type fakeApp struct {
	n     news
	reads int
}

func (f *fakeApp) start(form) error                       { return nil }
func (f *fakeApp) stop()                                  {}
func (f *fakeApp) chat(string) error                      { return nil }
func (f *fakeApp) react(string) error                     { return nil }
func (f *fakeApp) pick(string) (string, error)            { return "", nil }
func (f *fakeApp) saveChart() (string, error)             { return "", nil }
func (f *fakeApp) saveSettings(settings) error            { return nil }
func (f *fakeApp) saveTheme(string) error                 { return nil }
func (f *fakeApp) clearHistory() error                    { return nil }
func (f *fakeApp) deleteParty(time.Time) error            { return nil }
func (f *fakeApp) install() (string, error)               { return "", nil }
func (f *fakeApp) restart() error                         { return nil }
func (f *fakeApp) latest(context.Context) (string, error) { return "", nil }
func (f *fakeApp) tools(context.Context) []tool           { return nil }
func (f *fakeApp) state() appState                        { f.reads++; return appState{} }
func (f *fakeApp) news(run, from, saidFrom int) news {
	n := f.n
	if run == n.Run {
		n.Lines, n.Said = n.Lines[min(from-n.From, len(n.Lines)):], n.Said[min(saidFrom-n.SaidFrom, len(n.Said)):]
		n.From, n.SaidFrom = from, saidFrom
	}
	return n
}

// The window reads each party from its first line, keeps its chat only while it runs, and
// reads the store again when it ends (its history entry closed).
func TestTheWindowFollowsEachParty(t *testing.T) {
	t.Parallel()
	f := &fakeApp{}
	v := newView(&theme{}, time.Unix(0, 0))
	v.app = f
	gtx := layout.Context{Ops: new(op.Ops), Now: time.Unix(10, 0), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	v.sync(gtx)
	if v.now != nil {
		t.Fatal("vitals before any party")
	}
	f.n = news{Run: 1, Lines: []string{"2026/11/27 10:00:00 a", "2026/11/27 10:00:01 b"}, Said: []said{{Who: "sam", Text: "hi"}}, Running: true}
	v.sync(gtx)
	v.sync(gtx)
	if p := v.now; p == nil || !p.ran || strings.Join(p.lines, "|") != strings.Join(f.n.Lines, "|") || len(p.said) != 1 {
		t.Fatalf("first party: %+v", v.now)
	}
	reads := f.reads
	f.n.Running = false
	v.sync(gtx)
	if len(v.now.said) != 0 || f.reads != reads+1 {
		t.Fatalf("at its end: %d messages kept, %d store reads", len(v.now.said), f.reads-reads)
	}
	f.n = news{Run: 2, Lines: []string{"2026/11/27 11:00:00 c"}, Running: true}
	v.sync(gtx)
	if strings.Join(v.now.lines, "|") != "2026/11/27 11:00:00 c" {
		t.Fatalf("second party: %q", v.now.lines)
	}
}

// Work run with async is applied on the window's goroutine, in the frame after it finished.
func TestAsyncResultsWaitForAFrame(t *testing.T) {
	t.Parallel()
	v := newView(&theme{}, time.Unix(0, 0))
	woke := make(chan struct{}, 1)
	v.wake = func() { woke <- struct{}{} }
	got := ""
	v.async(func() func(gtx C) { return func(gtx C) { got = "done" } })
	<-woke
	if got != "" {
		t.Fatal("applied before a frame")
	}
	v.sync(layout.Context{Ops: new(op.Ops)})
	if got != "done" {
		t.Fatal("not applied in the frame")
	}
}

// A still window asks for no frame by itself: only hearts floating up, and timed changes (the
// copied label going back) wake it, each when due; moving scenes ask at 30 fps, and move
// only while the window has the focus.
func TestTheWindowDrawsOnlyWhatChanges(t *testing.T) {
	t.Parallel()
	sh, err := newShaper()
	if err != nil {
		t.Fatal(err)
	}
	v := newView(&theme{shaper: sh}, time.Unix(0, 0))
	v.focused = true
	now := time.Unix(100, 0)
	wakeup := func() (time.Duration, bool) {
		var router input.Router
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(560, 940)), Source: router.Source()}
		v.frame(gtx)
		router.Frame(&ops)
		at, ok := router.WakeupTime()
		return at.Sub(now), ok
	}
	if d, ok := wakeup(); !ok || d != frameGap {
		t.Fatalf("moving: next frame in %v (%v), want %v", d, ok, frameGap)
	}
	v.focused = false
	if d, ok := wakeup(); ok {
		t.Fatalf("unfocused: asked for a frame in %v", d)
	}
	v.focused = true
	v.still = true
	if d, ok := wakeup(); ok {
		t.Fatalf("still: asked for a frame in %v", d)
	}
	v.hearts = []heart{{at: now, x: .5}}
	if d, ok := wakeup(); !ok || d != frameGap {
		t.Fatalf("still with a heart: next frame in %v (%v), want %v", d, ok, frameGap)
	}
	v.hearts = nil
	v.now = &partyNow{ran: true, running: true, scr: screen{running: true, invite: "-relay ws://r -room R -secret S"}, w: newWatch(form{})}
	v.party.copyLabel, v.party.copiedAt = "Copied", now.Add(-time.Second)
	if d, ok := wakeup(); !ok || d != time.Second {
		t.Fatalf("copied a second ago: next frame in %v (%v), want 1s", d, ok)
	}
}

// The first Escape, or press elsewhere, after the tips open closes them, with no frame between:
// with reduced motion none comes, and Gio routes an event by what the frame before asked for.
func TestTheFirstEscapeOrPressClosesTheTips(t *testing.T) {
	t.Parallel()
	sh, err := newShaper()
	if err != nil {
		t.Fatal(err)
	}
	for _, close := range []struct {
		name string
		ev   gioevent.Event
	}{
		{"Escape", key.Event{Name: key.NameEscape, State: key.Press}},
		{"a press elsewhere", pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(5, 5)}},
	} {
		v := newView(&theme{shaper: sh}, time.Unix(0, 0))
		v.still = true
		var router input.Router
		frame := func() {
			var ops op.Ops
			gtx := layout.Context{Ops: &ops, Now: time.Unix(100, 0), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(560, 940)), Source: router.Source()}
			v.frame(gtx)
			router.Frame(&ops)
		}
		frame()
		v.tip.Click()
		frame()
		if !v.tipOpen {
			t.Fatal("the ? didn't open the tips")
		}
		router.Queue(close.ev)
		frame()
		if v.tipOpen {
			t.Errorf("%s right after the tips opened left them open", close.name)
		}
	}
}

// A press takes the keys from a field unless it lands on the field: on empty space, beside
// it or on a button it lets go, on its text it doesn't, and on its padding it focuses it, the
// caret nearest.
func TestAPressLetsGoOfAFieldUnlessItLandsOnIt(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	for _, c := range []struct {
		name string
		x, y float32
		keep bool
	}{
		{"empty space", 400, 400, false},
		{"beside the field", 10, fieldY, false},
		{"a button", 60, 200, false},
		{"its text", 60, fieldY, true},
		{"its left padding", 26, fieldY, true},
		{"its top padding", 150, 24, true},
	} {
		f.press(pointer.ButtonPrimary, 150, fieldY)
		if !f.focused() {
			t.Fatal("a click on the field's text didn't focus it")
		}
		f.press(pointer.ButtonPrimary, c.x, c.y)
		if f.focused() != c.keep {
			t.Errorf("a press on %s: the field has the keys %v, want %v", c.name, f.focused(), c.keep)
		}
	}
	if f.clicked != 1 {
		t.Errorf("the button was clicked %d times, want 1", f.clicked)
	}
	// a right-click on empty space lets go too (the user's pick), and opens nothing
	f.press(pointer.ButtonPrimary, 150, fieldY)
	f.press(pointer.ButtonSecondary, 400, 400)
	if f.focused() || f.v.menu.e != nil {
		t.Errorf("a right-click on empty space: the field has the keys %v, a menu is open %v", f.focused(), f.v.menu.e != nil)
	}
	// the text stays the editor's own: a double-click there still selects a word
	f.at += time.Second
	for range 2 {
		f.at += 50 * time.Millisecond
		for _, k := range []pointer.Kind{pointer.Press, pointer.Release} {
			f.send(pointer.Event{Kind: k, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(60, fieldY), Time: f.at})
		}
	}
	if f.e.SelectionLen() == 0 {
		t.Error("a double-click on the field's text selected nothing")
	}
	for _, c := range []struct {
		name  string
		x     float32
		caret int
	}{{"left", 26, 0}, {"right", 314, len(menuText)}} {
		f.press(pointer.ButtonPrimary, 400, 400)
		f.press(pointer.ButtonPrimary, c.x, fieldY)
		if s, _ := f.e.Selection(); !f.focused() || s != c.caret {
			t.Errorf("a press on the %s padding: the field has the keys %v, caret %d, want true, %d", c.name, f.focused(), s, c.caret)
		}
	}
}

// A press inside a dialog, on its text or behind it, leaves the keys on its first button, as
// it opened with: Enter still presses it.
func TestADialogKeepsItsKeysOnAPress(t *testing.T) {
	t.Parallel()
	f := newFields(t)
	f.v.ask(confirm{title: "Delete this party?", text: "It goes from your history.", ok: "Delete", do: func() {}})
	d := f.v.dialog
	f.frame()
	f.frame()
	if !f.router.Source().Focused(&d.cancel) {
		t.Fatal("the dialog opened without the keys on its first button")
	}
	for _, at := range []f32.Point{{X: 10, Y: 10}, {X: 280, Y: 470}} {
		f.press(pointer.ButtonPrimary, at.X, at.Y)
		if !f.router.Source().Focused(&d.cancel) {
			t.Errorf("a press at %v took the keys from the dialog's first button", at)
		}
	}
	f.send(key.Event{Name: key.NameReturn, State: key.Press}, key.Event{Name: key.NameReturn, State: key.Release})
	if f.v.dialog != nil {
		t.Error("Enter didn't press the dialog's first button")
	}
}

// The frame draws through layers: a press on the window's margin takes the keys from a field,
// and the wheel there still scrolls the page.
func TestThePageLetsGoOfAFieldOnAPressElsewhere(t *testing.T) {
	t.Parallel()
	sh, err := newShaper()
	if err != nil {
		t.Fatal(err)
	}
	v := newView(&theme{shaper: sh}, time.Unix(0, 0))
	v.still = true
	var router input.Router
	frame := func(focus any) {
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Unix(100, 0), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(560, 940)), Source: router.Source()}
		v.frame(gtx)
		if focus != nil {
			gtx.Execute(key.FocusCmd{Tag: focus})
		}
		router.Frame(&ops)
	}
	frame(nil)
	frame(&v.party.hostname)
	if !router.Source().Focused(&v.party.hostname) {
		t.Fatal("the name field didn't take the keys")
	}
	for _, k := range []pointer.Kind{pointer.Move, pointer.Press, pointer.Release} {
		router.Queue(pointer.Event{Kind: k, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: f32.Pt(6, 500)})
		frame(nil)
	}
	if router.Source().Focused(&v.party.hostname) {
		t.Error("a press on the window's margin left the name field focused")
	}
	router.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(6, 500), Scroll: f32.Pt(0, 50)})
	frame(nil)
	if v.list.Position.Offset == 0 && v.list.Position.First == 0 {
		t.Error("the wheel over the margin didn't scroll the page")
	}
}

// The scenes' time stops while they rest and goes on from there: back in focus, the turtles
// are where they were left, not where they would have walked to.
func TestTheScenesCarryOnWhereTheyStopped(t *testing.T) {
	t.Parallel()
	v := newView(&theme{}, time.Unix(0, 0))
	frame := func(at int64) float64 {
		gtx := layout.Context{Ops: new(op.Ops), Now: time.Unix(at, 0)}
		v.clock(gtx)
		return v.t(gtx)
	}
	v.focused = true
	if got := frame(10); got != 10 {
		t.Fatalf("moving: at %v, want 10", got)
	}
	v.focused = false
	frame(12)
	if got := frame(500); got != 12 {
		t.Fatalf("unfocused since 12s: at %v, want 12", got)
	}
	v.focused = true
	if got := frame(600); got != 12 {
		t.Fatalf("back in focus: at %v, want 12, where it stopped", got)
	}
	if got := frame(601); got != 13 {
		t.Fatalf("a second later: at %v, want 13", got)
	}
	v.still = true
	frame(700)
	if got := frame(800); got != 112 {
		t.Fatalf("reduced motion since 700s: at %v, want 112", got)
	}
}
