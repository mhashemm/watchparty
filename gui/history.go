package main

import (
	"image"
	"slices"
	"strconv"
	"time"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"github.com/mhashemm/watchparty/gui/art"
)

// historyTab is the History tab's widgets: per party, by when it started, its buttons.
type historyTab struct {
	again map[time.Time]*widget.Clickable
	del   map[time.Time]*widget.Clickable
	more  map[time.Time]*widget.Clickable
	// open: the parties whose videos are all shown
	open  map[time.Time]bool
	clear widget.Clickable
}

func (t *historyTab) button(started time.Time) *widget.Clickable { return clickable(&t.again, started) }

// delButton is a party's trash can.
func (t *historyTab) delButton(started time.Time) *widget.Clickable {
	return clickable(&t.del, started)
}

// moreButton unfolds a party's videos, and folds them again.
func (t *historyTab) moreButton(started time.Time) *widget.Clickable {
	return clickable(&t.more, started)
}

// shownVideos is what a party's list shows: one video as it is; of several the last played,
// and once unfolded the rest, newest first. more is the pill beside it, "" with one video.
func (t *historyTab) shownVideos(p session) (shown []played, more string) {
	if len(p.Videos) <= 1 {
		return p.Videos, ""
	}
	newest := slices.Clone(p.Videos)
	slices.Reverse(newest)
	if t.open[p.Started] {
		return newest, "Show less"
	}
	return newest[:1], strconv.Itoa(len(newest)-1) + " more"
}

func clickable(m *map[time.Time]*widget.Clickable, started time.Time) *widget.Clickable {
	if *m == nil {
		*m = map[time.Time]*widget.Clickable{}
	}
	c := (*m)[started]
	if c == nil {
		c = new(widget.Clickable)
		(*m)[started] = c
	}
	return c
}

var (
	bContinue = buttonStyle{box: boxStyle{bg: art.Moss, border: art.MossDeep, borderW: 2, radius: 10, inset: layout.Inset{Top: 4, Bottom: 4, Left: 10, Right: 10}}, text: textStyle{font: boldFont, size: 14, color: art.White}, hover: art.MossDeep}
	tVideos   = textStyle{font: bodyFont, size: 14.4, color: art.Forest, lineHeight: 1.5}
	// the pill that unfolds a party's videos: quiet, a rule-coloured border
	bMore = buttonStyle{box: boxStyle{bg: art.White, border: art.Rule, borderW: 2, radius: 999, inset: layout.Inset{Top: 3, Bottom: 3, Left: 10, Right: 10}}, text: textStyle{font: boldFont, size: 13, color: art.Bark}, hover: hoverBg}
	// the trash can: as tall as Continue, its border the rule's, so it stays quieter
	bTrash = buttonStyle{box: boxStyle{bg: art.White, border: art.Rule, borderW: 2, radius: 10, inset: layout.UniformInset(5)}, hover: hoverBg}
)

// historyTab lays out "Recent parties", newest first, each with its videos and a way back in.
func (v *view) historyTab(gtx C) D {
	t := &v.history
	running := v.now != nil && v.now.running
	parties := v.parties
	if t.clear.Clicked(gtx) {
		v.ask(confirm{title: "Clear the whole party history?", ok: "Clear history", do: func() {
			if v.app != nil {
				v.app.clearHistory()
				v.reload()
			}
		}})
	}
	var kids []layout.FlexChild
	kids = append(kids, layout.Rigid(func(gtx C) D { return v.heading(gtx, "Recent parties") }))
	if len(parties) == 0 {
		// its 6dp above folds into the heading's 10; the empty list's 18 under stays
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 18}.Layout(gtx, func(gtx C) D {
				return v.th.text(gtx, tHint, "No parties yet. Each one shows up here after you start it, with the video and everyone who joined.")
			})
		}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	}
	for i := len(parties) - 1; i >= 0; i-- {
		p := parties[i]
		c := t.button(p.Started)
		if c.Clicked(gtx) && !running {
			v.resume(p)
		}
		if t.delButton(p.Started).Clicked(gtx) {
			v.ask(confirm{title: "Delete this party from the history?", ok: "Delete", do: func() {
				if v.app != nil {
					v.app.deleteParty(p.Started)
					v.reload()
				}
			}})
		}
		kids = append(kids, layout.Rigid(func(gtx C) D { return v.partyRow(gtx, p, c, running) }))
	}
	kids = append(kids, layout.Rigid(func(gtx C) D {
		return layout.Inset{Top: 18}.Layout(gtx, func(gtx C) D { return v.th.button(gtx, &t.clear, bPlain, false, "Clear history") })
	}))
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// partyRow is one party: its file (or folder) in bold, when and with whom under it, Continue or
// Watch again and the trash can beside both, and the videos it played below, 12dp above and
// under, a rule last.
func (v *view) partyRow(gtx C, p session, c *widget.Clickable, running bool) D {
	label, style := historyButton(p, gtx.Now), bSmall
	if label == "Continue" {
		style = bContinue
	}
	hide := ""
	if !p.Playlist {
		hide = fileName(p.File)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 12, Bottom: 12}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						// grid: 1fr auto, 12dp apart; the button spans both lines, in their middle
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D {
								return fill(gtx, layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx C) D {
										return v.th.text(gtx, tBold, partyTitle(p, partyFiles(p)))
									}),
									layout.Rigid(layout.Spacer{Height: 2}.Layout),
									layout.Rigid(func(gtx C) D { return v.th.text(gtx, tHint, v.partyLine(p)) }),
								))
							}),
							layout.Rigid(func(gtx C) D {
								if label == "" {
									return D{}
								}
								return layout.Inset{Left: 12 + 6}.Layout(gtx, func(gtx C) D { return v.th.button(gtx, c, style, running, label) })
							}),
							layout.Rigid(func(gtx C) D {
								return layout.Inset{Left: 8}.Layout(gtx, func(gtx C) D {
									return v.th.iconButton(gtx, v.history.delButton(p.Started), bTrash, false, art.Trash, art.StrokeStyle(art.Bark, 1.8, true), 18)
								})
							}),
						)
					}),
					layout.Rigid(func(gtx C) D {
						if len(p.Videos) == 0 {
							return D{}
						}
						return layout.Inset{Top: 2 + 8, Left: 5}.Layout(gtx, func(gtx C) D { return v.partyVideos(gtx, p, hide) })
					}),
				)
			})
		}),
		layout.Rigid(rule),
	)
}

// partyVideos is a party's video list, the pill that unfolds it beside its first video.
func (v *view) partyVideos(gtx C, p session, hide string) D {
	t := &v.history
	c := t.moreButton(p.Started)
	if c.Clicked(gtx) {
		if t.open == nil {
			t.open = map[time.Time]bool{}
		}
		t.open[p.Started] = !t.open[p.Started]
	}
	shown, more := t.shownVideos(p)
	if more == "" {
		return v.videoList(gtx, shown, hide)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D { return fill(gtx, v.videoList(gtx, shown[:1], hide)) }),
				layout.Rigid(func(gtx C) D { return v.th.button(gtx, c, bMore, false, more) }),
			)
		}),
		layout.Rigid(func(gtx C) D {
			if len(shown) == 1 {
				return D{}
			}
			return v.videoList(gtx, shown[1:], hide)
		}),
	)
}

// videoWhen is when a video played: "9:41 PM to 10:02 PM", or "started 9:41 PM".
func (v *view) videoWhen(x played) string {
	if x.Ended.IsZero() {
		return "started " + v.th.clock.format(x.Started.Local())
	}
	return v.th.clock.format(x.Started.Local()) + " to " + v.th.clock.format(x.Ended.Local())
}

// videoList is the videos a party played, each with when, behind a dashed line on the left.
// hide is a name not to repeat: a single file's party has it as its title.
func (v *view) videoList(gtx C, videos []played, hide string) D {
	m := op.Record(gtx.Ops)
	d := layout.Inset{Left: 2 + 12}.Layout(gtx, func(gtx C) D {
		var kids []layout.FlexChild
		for _, x := range videos {
			when := v.videoWhen(x)
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 4, Bottom: 4}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if x.Name == hide {
								return D{}
							}
							return v.th.text(gtx, tVideos, x.Name)
						}),
						layout.Rigid(func(gtx C) D { return v.th.text(gtx, tHint, when) }),
					)
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
	call := m.Stop()
	// border-left: 2px dashed
	dashedDown(gtx, d.Size.Y)
	call.Add(gtx.Ops)
	return d
}

// resume is Continue or Watch again: the form filled from the party, Continue starting it.
func (v *view) resume(p session) {
	t := v.party
	t.file.SetText(p.File)
	t.playlist.Value = p.Playlist
	v.tab = "party"
	if p.Mode == "direct" {
		t.mode.Value = "direct"
		t.addrs.SetText(p.Addrs)
		t.psecret.SetText(p.Secret)
		return
	}
	t.mode.Value = "relay"
	if p.Relay != "" {
		t.relay.SetText(p.Relay)
	}
	t.room.SetText(p.Room)
	t.secret.SetText(p.Secret)
	if v.app == nil {
		return
	}
	f := t.form(v.settings)
	f.Continue = p.Started.Format(time.RFC3339Nano)
	t.err = ""
	v.startParty(f)
}

// partyLine is the line under a party's title: when, with whom, and how.
func (v *view) partyLine(p session) string {
	who := "just you"
	if len(p.People) > 0 {
		who = "with " + names(p.People)
	}
	how := "over the internet"
	if p.Mode == "direct" {
		how = "peer-to-peer"
	}
	return p.Started.Local().Format("Jan 2, 2006") + ", " + v.th.clock.format(p.Started.Local()) + ", " + who + ", " + how
}

// historyButton is a party's way back in: Continue, Watch again, or none.
func historyButton(p session, now time.Time) string {
	switch {
	case continuable(p, now):
		return "Continue"
	case p.Mode == "direct":
		return "Watch again"
	}
	return ""
}

// confirm is a question asked in the window before something that can't be undone.
type confirm struct {
	title, text string
	// ok is the button that does it; Cancel is the other
	ok string
	do func()
}

// ask opens c as the window's dialog.
func (v *view) ask(c confirm) {
	v.dialog = &modal{title: c.title, text: c.text, later: "Cancel", now: c.ok, do: c.do}
}

// modal is the page's <dialog>: a title, a line, and two buttons over a dimmed window.
type modal struct {
	title, text string
	later, now  string
	do          func()
	// nowOff: the button that does it is disabled (Restart now during a party)
	nowOff     bool
	cancel, ok widget.Clickable
	// opened: the first button has had the focus, as showModal gives it
	opened bool
}

var tDialogTitle = tHeading

// paintDialog draws the open dialog, if any, over everything; a click on a button closes it.
func (v *view) paintDialog(gtx C) {
	d := v.dialog
	if d == nil {
		return
	}
	if !d.opened {
		d.opened = true
		gtx.Execute(key.FocusCmd{Tag: &d.cancel})
	}
	// Escape cancels, as a <dialog>'s does
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			v.dialog = nil
			return
		}
	}
	if d.cancel.Clicked(gtx) {
		v.dialog = nil
		return
	}
	if d.ok.Clicked(gtx) && !d.nowOff {
		v.dialog = nil
		if d.do != nil {
			d.do()
		}
		return
	}
	W, H := gtx.Constraints.Max.X, gtx.Constraints.Max.Y
	// ::backdrop, rgba(35, 64, 43, .35), and it takes every click under it
	backdrop := art.Forest
	backdrop.A = 89
	rrect(gtx, image.Rect(0, 0, W, H), 0, shadow(gtx, backdrop))
	blockInput(gtx, image.Pt(W, H))
	w := min(gtx.Dp(420), W-gtx.Dp(32))
	g := gtx
	g.Constraints = layout.Constraints{Min: image.Pt(w, 0), Max: image.Pt(w, H)}
	m := op.Record(gtx.Ops)
	box := boxStyle{bg: art.Paper, border: art.Bark, borderW: 2, radius: 18, shadow: 6, shadowColor: art.Bark, inset: layout.Inset{Top: 22, Bottom: 22, Left: 24, Right: 24}, wide: true}
	size := v.th.box(g, box, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return v.heading(gtx, d.title) }),
			layout.Rigid(func(gtx C) D {
				if d.text == "" {
					return D{}
				}
				return v.th.text(gtx, tBody, d.text)
			}),
			layout.Rigid(func(gtx C) D {
				// its 20dp above: the heading's 10 folds into it when there is no line
				return layout.Inset{Top: unit.Dp(20 - 10*boolDp(d.text == ""))}.Layout(gtx, func(gtx C) D {
					return layout.E.Layout(gtx, func(gtx C) D {
						return layout.Flex{}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return v.th.button(gtx, &d.cancel, bPlain, false, d.later) }),
							layout.Rigid(layout.Spacer{Width: 10}.Layout),
							layout.Rigid(func(gtx C) D { return v.th.button(gtx, &d.ok, bPrimary, d.nowOff, d.now) }),
						)
					})
				})
			}),
		)
	})
	call := m.Stop()
	// in the middle of the window, as a modal dialog is
	o := op.Offset(image.Pt((W-w)/2, (H-size.Size.Y)/2)).Push(gtx.Ops)
	call.Add(gtx.Ops)
	o.Pop()
}

func boolDp(b bool) float32 {
	if b {
		return 1
	}
	return 0
}
