package main

import (
	"image"
	"math"
	"runtime"
	"unicode/utf8"

	"gioui.org/io/clipboard"
	gioevent "gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"

	"github.com/mhashemm/watchparty/gui/art"
)

// menuTarget is what a menu can be for: a field's *widget.Editor, or a *widget.Selectable, text
// that can be selected but not changed.
type menuTarget interface {
	Text() string
	SelectedText() string
	SelectionLen() int
	Selection() (start, end int)
	SetCaret(start, end int)
	ClearSelection()
	Regions(start, end int, regions []widget.Region) []widget.Region
}

// fieldMenu is what a right-click on a text field opens: Cut, Copy, Paste and Select all,
// which Gio's editor has only as keys; on selectable text, Copy and Select all. The text keeps
// the keys while it is open, so typing, Tab and the shortcuts work as ever.
type fieldMenu struct {
	// e is the text the open menu is for, nil while closed; at is its corner in the window
	e  menuTarget
	at image.Point
	// had: e has had the keys since the menu opened, which Gio may only say a frame later
	had   bool
	items [4]widget.Clickable
}

var menuItems = [4]struct{ label, key string }{{"Cut", "X"}, {"Copy", "C"}, {"Paste", "V"}, {"Select all", "A"}}

// fieldTag tags the area over a text that sees the presses on it, its widget's too.
type fieldTag struct{ e menuTarget }

// watchField puts an area over a field of size that sees every press on it and passes it on.
// Its editor starts at origin and takes presses only inside text. A right-click focuses the
// field, puts its caret there (or keeps the selection it landed on, for Cut and Copy) and opens
// the menu, at the press in the window (presses). A left click on the padding around text, the
// field too, focuses it with the caret nearest, as in a browser. Selectable text is all text,
// and shows no caret to put anywhere: a right-click off its selection only clears that.
func (v *view) watchField(gtx C, e menuTarget, size, origin image.Point, text image.Rectangle) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: fieldTag{e}, Kinds: pointer.Press})
		if !ok {
			break
		}
		p, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		pt := image.Pt(int(p.Position.X), int(p.Position.Y))
		at := pt.Sub(origin)
		right := p.Buttons == pointer.ButtonSecondary
		if right && !inSelection(e, at) || !right && !pt.In(text) {
			e.ClearSelection()
			if f, ok := e.(*widget.Editor); ok {
				c := caretAt(f, at)
				f.SetCaret(c, c)
			}
		}
		if right {
			v.menu.e, v.menu.at, v.menu.had = e, v.pressAt, false
		}
		gtx.Execute(key.FocusCmd{Tag: e})
	}
	defer clip.Rect{Max: size}.Push(gtx.Ops).Pop()
	defer pointer.PassOp{}.Push(gtx.Ops).Pop()
	gioevent.Op(gtx.Ops, fieldTag{e})
}

// paintMenu draws the open menu over everything, at the press that opened it, turned back from
// the window's edges. A pick, Escape, a press or the wheel anywhere else, or its field losing
// the keys (Tab, the field gone, a dialog) closes it.
func (v *view) paintMenu(gtx C) {
	m := &v.menu
	if m.e == nil {
		return
	}
	if f := gtx.Focused(m.e); !f && m.had {
		m.e = nil
		return
	} else {
		m.had = f
	}
	for i := range m.items {
		if m.items[i].Clicked(gtx) {
			m.pick(gtx, i)
			m.e = nil
			return
		}
	}
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if k, ok := ev.(key.Event); ok && k.State == key.Press {
			m.e = nil
			return
		}
	}
	W, H := gtx.Constraints.Max.X, gtx.Constraints.Max.Y
	// the backdrop takes a press or the wheel anywhere else, and closes it
	bd := clip.Rect{Max: image.Pt(W, H)}.Push(gtx.Ops)
	gioevent.Op(gtx.Ops, &m.at)
	bd.Pop()
	all := pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &m.at, Kinds: pointer.Press | pointer.Scroll, ScrollX: all, ScrollY: all})
		if !ok {
			break
		}
		if _, ok := ev.(pointer.Event); ok {
			m.e = nil
			return
		}
	}
	selected := m.e.SelectionLen() > 0
	off := [4]bool{!selected, !selected, false, m.e.Text() == ""}
	rec := op.Record(gtx.Ops)
	g := gtx
	g.Constraints = layout.Constraints{Max: image.Pt(W, H)}
	size := menuLook(v.th, g, m, off)
	call := rec.Stop()
	at := m.at
	if at.X+size.X > W {
		at.X -= size.X
	}
	if at.Y+size.Y > H {
		at.Y -= size.Y
	}
	defer op.Offset(image.Pt(max(at.X, 0), max(at.Y, 0))).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
}

// pick does item i as the field's key would.
func (m *fieldMenu) pick(gtx C, i int) {
	e := m.e
	switch i {
	case 0, 1: // Cut, Copy
		gtx.Execute(clipboardWrite(e.SelectedText()))
		if f, ok := e.(*widget.Editor); ok && i == 0 {
			f.Delete(1)
		}
	case 2: // Paste: the editor inserts it at its caret when the clipboard answers
		gtx.Execute(clipboard.ReadCmd{Tag: e})
	case 3: // Select all
		e.SetCaret(0, utf8.RuneCountInString(e.Text()))
	}
}

// inSelection is whether p, in e's coordinates, is on its selected text.
func inSelection(e menuTarget, p image.Point) bool {
	start, end := e.Selection()
	if start == end {
		return false
	}
	for _, r := range e.Regions(start, end, nil) {
		if p.In(r.Bounds) {
			return true
		}
	}
	return false
}

// caretAt is the caret position nearest p in e's coordinates, as Gio's own left click would
// put it, which Gio doesn't export: on the nearest line, the position whose caret is nearest.
// Each caret is asked where it is, not worked out from the characters, which gets
// right-to-left text and emoji of several characters as Gio has them; SetCaret moves a
// position inside one to its edge.
func caretAt(e *widget.Editor, p image.Point) int {
	start, end := e.Selection()
	defer e.SetCaret(start, end)
	// a line's height around its baseline, from a character on view
	above, below := 0, 0
	var rs []widget.Region
	for i := range e.Len() {
		if rs = e.Regions(i, i+1, rs); len(rs) > 0 {
			above, below = rs[0].Bounds.Dy()-rs[0].Baseline, rs[0].Baseline
			break
		}
	}
	best, bestD := 0, math.Inf(1)
	px, py := float32(p.X), float32(p.Y)
	for j := range e.Len() + 1 {
		e.SetCaret(j, j)
		j, _ = e.Selection()
		// in fractions of a pixel: two carets can be less than one apart
		c := e.CaretCoords()
		dy := max(c.Y-float32(above)-py, py-(c.Y+float32(below)), 0)
		// another line is always farther than anything on this one
		if d := float64(dy)*1e6 + math.Abs(float64(c.X-px)); d < bestD {
			best, bestD = j, d
		}
	}
	return best
}

// shortcut is how the OS writes the key that does the same: Ctrl+C, or ⌘C on macOS.
func shortcut(k string) string {
	if runtime.GOOS == "darwin" {
		return "⌘" + k
	}
	return "Ctrl+" + k
}

// menuLook is the card's paper and bark border around a desktop menu's rows: the words, the
// keys that do the same in grey, moss under the mouse as a selection is (the user's pick).
func menuLook(th *theme, gtx C, m *fieldMenu, off [4]bool) image.Point {
	box := boxStyle{bg: art.Paper, border: art.Bark, borderW: 2, radius: 12, shadow: 4, shadowColor: art.Bark, inset: layout.UniformInset(5)}
	rec := op.Record(gtx.Ops)
	d := th.box(gtx, box, func(gtx C) D {
		var kids []layout.FlexChild
		_, field := m.e.(*widget.Editor)
		for i, it := range menuItems {
			if !field && (i == 0 || i == 2) { // Cut and Paste are a field's
				continue
			}
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return th.menuRow(gtx, &m.items[i], off[i], gtx.Dp(176), it.label, shortcut(it.key))
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
	call := rec.Stop()
	// under the items: the clicks between them stay in the menu
	blockInput(gtx, d.Size)
	around(gtx, box, d.Size, false, call)
	return d.Size
}

// menuRow is one item, w wide: its word and its key, moss under the mouse, faded when off.
func (th *theme) menuRow(gtx C, c *widget.Clickable, off bool, w int, label, key string) D {
	if off {
		gtx = gtx.Disabled()
		defer paint.PushOpacity(gtx.Ops, .55).Pop()
	}
	return c.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Min.X, gtx.Constraints.Max.X = w, w
		lit := !off && c.Hovered()
		if !off {
			pointer.CursorPointer.Add(gtx.Ops)
		}
		st, h := tBody, tSmall
		if lit {
			st, h = st.with(art.White), h.with(art.White)
		}
		rec := op.Record(gtx.Ops)
		d := layout.Inset{Top: 6, Bottom: 6, Left: 10, Right: 10}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle, Spacing: layout.SpaceBetween}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return th.text(gtx, st, label) }),
				layout.Rigid(func(gtx C) D { return th.text(gtx, h, key) }),
			)
		})
		call := rec.Stop()
		if lit {
			rrect(gtx, image.Rectangle{Max: d.Size}, gtx.Dp(8), art.Moss)
		}
		call.Add(gtx.Ops)
		return d
	})
}
