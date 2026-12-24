package ui

import (
	"cmp"
	"fmt"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// dialog asks a yes or no question, or for a line of text if done is set, or
// for one of the items if pick is set, or shows the form or the editor of a
// cell. If body is set, it shows that text, and asks only if act is set.
type dialog struct {
	question string
	act      func() tea.Cmd // the answer yes; runs in Update, so that no other key comes first
	onYes    bool           // the selected answer; no is the default
	body     *textView

	value  string
	done   func(value string) tea.Cmd // runs in Update
	cancel func() tea.Cmd             // runs in Update if the user gives no text; can be nil
	secret bool                       // show dots

	form  *form
	edit  *cellEdit
	sheet *sheet
	doc   *docForm
	back  *dialog // shows again after esc or no; can be nil

	hints []hint // the keys of the dialog; nil means the usual ones
	page  int    // the visible rows of the list, from the last draw

	list
	title  string // of a list or a line of text
	items  []string
	keys   map[string]func(i int) tea.Cmd // more keys of a list; i is -1 without items
	pick   func(i int) tea.Cmd            // runs in Update
	search []string                       // if set, typed text filters the items by this lower case text
	shown  []int                          // the items that match
}

// filter finds the items that match the typed text.
func (d *dialog) filter() {
	want := strings.ToLower(d.value)
	d.shown = d.shown[:0]
	for i := range d.items {
		if d.search == nil || strings.Contains(d.search[i], want) {
			d.shown = append(d.shown, i)
		}
	}
}

// textView is a text that scrolls. cursor is the first visible line.
type textView struct {
	list
	text   string
	lines  []string // the text in lines of w columns
	w, h   int
	widths ansi.Method
}

// resize breaks the text into lines, and never cuts it.
func (v *textView) resize(w, h int) {
	v.h = h
	if v.lines != nil && v.w == w && v.widths == widths {
		return
	}
	v.lines, v.w, v.widths = nil, w, widths
	for part := range strings.SplitSeq(v.text, "\n") {
		v.lines = append(v.lines, strings.Split(widths.Hardwrap(cleanCell(part), w, true), "\n")...)
	}
}

// move scrolls by some lines.
func (v *textView) move(by int) {
	v.cursor += by
	v.key("")
}

func (v *textView) key(k string) { v.list.key(k, max(len(v.lines)-v.h, 0)+1, v.h) }

// view returns the visible lines.
func (v *textView) view(w, h int) []string {
	v.resize(w, h)
	v.key("")
	var out []string
	for _, line := range v.lines[v.cursor:min(v.cursor+h, len(v.lines))] {
		out = append(out, line+strings.Repeat(" ", max(w-widths.StringWidth(line), 0)))
	}
	return out
}

// ask shows the question. act runs only if the user answers yes.
func (a *App) ask(question string, act func() tea.Cmd) {
	a.dialog = &dialog{question: question, act: act}
}

func (a *App) dialogKey(m tea.KeyPressMsg) tea.Cmd {
	d, k := a.dialog, m.String()
	if d.form != nil {
		return a.formKey(d.form, m)
	}
	if d.edit != nil {
		return a.cellKey(d.edit, m)
	}
	if d.sheet != nil {
		return a.sheetKey(d.sheet, m)
	}
	if d.doc != nil {
		return a.docKey(d.doc, m)
	}
	if d.body != nil && d.act == nil {
		switch k {
		case "enter", "esc", "ctrl+q":
			a.dialog = nil
		default:
			d.body.key(k)
		}
		return nil
	}
	if d.done != nil {
		switch k {
		case "enter":
			a.dialog = nil
			return d.done(d.value)
		case "esc", "ctrl+q":
			a.dialog = nil
			if d.cancel != nil {
				return d.cancel()
			}
		case "backspace":
			_, size := utf8.DecodeLastRuneInString(d.value)
			d.value = d.value[:len(d.value)-size]
		default:
			d.value += m.Text
		}
		return nil
	}
	if d.pick != nil {
		if d.shown == nil {
			d.filter()
		}
		if act := d.keys[k]; act != nil {
			return act(min(d.cursor, len(d.items)-1))
		}
		switch k {
		case "enter":
			if len(d.shown) > 0 {
				a.dialog = nil
				return d.pick(d.shown[d.cursor])
			}
		case "esc", "ctrl+q", "ctrl+t":
			a.dialog = d.back
		case "backspace":
			if d.search != nil {
				_, size := utf8.DecodeLastRuneInString(d.value)
				d.value, d.cursor = d.value[:len(d.value)-size], 0
				d.filter()
			}
		default:
			if d.search != nil && m.Text != "" {
				d.value, d.cursor = d.value+m.Text, 0
				d.filter()
				return nil
			}
			d.key(k, len(d.shown), d.page)
		}
		return nil
	}
	switch k {
	case "left", "right", "tab":
		d.onYes = !d.onYes
		return nil
	case "enter":
	case "y":
		d.onYes = true
	case "n", "esc", "ctrl+q":
		d.onYes = false
	default:
		if d.body != nil {
			d.body.key(k)
		}
		return nil
	}
	a.dialog = nil
	if d.onYes {
		return d.act()
	}
	a.dialog = d.back
	return nil
}

// modalWidth is the width of a dialog in the window, with its border.
func modalWidth(width int) int { return min(width-2, max(76, width*3/5)) }

// wideWidth is modalWidth for a dialog that shows a text.
func wideWidth(width int) int { return min(width-2, max(78, width*4/5)) }

// canvas collects the lines of a dialog and what the mouse can click in them.
type canvas struct {
	a     *App
	w     int
	lines []string
	zones []zone // the positions are in the dialog
	text  rect   // the place of a text with a cursor
}

func (c *canvas) add(lines ...string) { c.lines = append(c.lines, lines...) }

func (c *canvas) blank() { c.add(strings.Repeat(" ", c.w)) }

// zone makes h lines from the next line clickable.
func (c *canvas) zone(x, w, h int, click func(x, y int) tea.Cmd, wheel func(by int) tea.Cmd) {
	c.zones = append(c.zones, zone{rect{x, len(c.lines), w, h}, click, wheel})
}

// keys adds a line with the keys of the dialog.
func (c *canvas) keys(hs []hint) {
	x := 0
	var b strings.Builder
	for _, h := range hs {
		w := hintsWidth([]hint{h})
		if x+w > c.w {
			break
		}
		c.zone(x, w-3, 1, func(int, int) tea.Cmd { return c.a.key(keyPress(h.key)) }, nil)
		b.WriteString(paint(th.chip, h.key) + paint(th.muted, " "+h.label) + "   ")
		x += w
	}
	c.add(b.String() + strings.Repeat(" ", c.w-x))
}

// drawDialog draws the dialog over the lines of the screen.
func (a *App) drawDialog(lines []string) {
	d := a.dialog
	width := modalWidth(a.width)
	if d.body != nil || d.edit != nil || d.doc != nil || d.sheet != nil {
		width = wideWidth(a.width)
	}
	c := &canvas{a: a, w: width - 4}
	title := d.draw(c, a.height-4)
	top := 0
	if len(c.lines)+6 <= a.height { // more space on a large screen
		top = 1
		c.lines = append([]string{strings.Repeat(" ", c.w)}, c.lines...)
		c.blank()
	}
	rows := make([]string, 0, len(c.lines))
	for _, line := range c.lines {
		rows = append(rows, " "+line+" ")
	}
	box := frame(title, width, len(rows)+2, true, rows)
	x, y := (a.width-width)/2, max((a.height-len(box))/2, 0)
	overlay(lines, box, x, y, width)
	for _, z := range c.zones {
		z.x, z.y = z.x+x+2, z.y+y+1+top
		a.zones = append(a.zones, z)
	}
	if c.text.w > 0 {
		a.textAt = rect{c.text.x + x + 2, c.text.y + y + 1 + top, c.text.w, c.text.h}
	}
	overlay(lines, []string{paint(th.accent, " ✕ ")}, x+width-5, y, 3)
	a.zone(rect{x + width - 5, y, 3, 1}, func(int, int) tea.Cmd { return a.key(keyPress("esc")) }, nil)
}

// draw puts the dialog in the canvas, with h lines at most, and returns the
// title.
func (d *dialog) draw(c *canvas, h int) string {
	a, w := c.a, c.w
	if d.form != nil {
		d.form.draw(c)
		return d.form.title()
	}
	if d.edit != nil {
		d.edit.draw(c)
		return d.title
	}
	if d.sheet != nil {
		d.sheet.draw(c, h)
		return d.title
	}
	if d.doc != nil {
		d.doc.draw(c, h)
		return d.title
	}
	c.add(wrap(d.question, w, h-4)...)
	c.blank()
	input := func() {
		value := cleanCell(d.value)
		if d.secret {
			value = dots(d.value, w)
		}
		value = cutLeft(value, w-2)
		c.add(th.bar + " " + value + reverse + " " + reset + th.bar + strings.Repeat(" ", max(w-2-widths.StringWidth(value), 0)) + reset)
	}
	title := cmp.Or(d.title, "Confirm")
	switch {
	case d.pick != nil:
		if d.shown == nil {
			d.filter()
		}
		if d.search != nil {
			input()
			c.blank()
		}
		d.page = max(h-len(c.lines)-2, 1)
		n := len(d.shown)
		page := min(d.page, max(n, 8))
		c.zone(0, w, min(n, page), func(_, y int) tea.Cmd {
			d.cursor = min(d.top+y, n-1)
			return a.key(keyPress("enter"))
		}, func(by int) tea.Cmd { d.scroll(by, n, page); return nil })
		c.add(pad(d.list.view(n, w, page, true, func(i int) string { return " " + d.items[d.shown[i]] }), w, page)...)
		c.blank()
		hs := d.hints
		if hs == nil {
			hs = []hint{{"enter", "Select"}, {"esc", "Close"}}
		}
		c.keys(hs)
	case d.done != nil:
		input()
		c.blank()
		c.keys([]hint{{"enter", "OK"}, {"esc", "Cancel"}})
	default:
		if v := d.body; v != nil {
			rows := max(h-len(c.lines)-2, 1)
			scroll := func(by int) tea.Cmd { v.move(by); return nil }
			c.zone(0, w, rows, nil, scroll)
			c.add(v.view(w, rows)...)
			c.blank()
			if len(v.lines) > v.h {
				title = fmt.Sprintf("%s  lines %d-%d of %d", d.title, v.cursor+1, v.cursor+v.h, len(v.lines))
			}
			if d.act == nil {
				c.keys([]hint{{"up", "Up"}, {"down", "Down"}, {"pgup", "Page up"}, {"pgdown", "Page down"}, {"esc", "Close"}})
				return title
			}
		}
		button := func(x int, text, k string, on bool) string {
			c.zone(x, len(text), 1, func(int, int) tea.Cmd { return a.key(keyPress(k)) }, nil)
			if on {
				return paint(th.selected, text)
			}
			return paint(th.button, text)
		}
		const yes, no = "  Yes  ", "  No  "
		line := button(0, yes, "y", d.onYes) + "  " + button(len(yes)+2, no, "n", !d.onYes)
		c.add(line + strings.Repeat(" ", w-len(yes)-2-len(no)))
	}
	return title
}

// dots hides a password in w columns at most.
func dots(password string, w int) string {
	return strings.Repeat("•", min(utf8.RuneCountInString(password), w))
}
