package ui

import (
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/workspace"
)

// zone is a part of the screen for the mouse. The functions get the position in
// the zone. Each of them can be nil.
type zone struct {
	rect
	click func(x, y int) tea.Cmd
	wheel func(by int) tea.Cmd
}

func (a *App) zone(r rect, click func(x, y int) tea.Cmd, wheel func(by int) tea.Cmd) {
	a.zones = append(a.zones, zone{r, click, wheel})
}

type lastClick struct {
	x, y   int
	at     time.Time
	double bool
}

const (
	doubleClick = 400 * time.Millisecond
	wheelRows   = 3
)

// mouse handles a click, a drag and the wheel. The last zone at a place is the
// one on top.
func (a *App) mouse(m tea.MouseMsg) tea.Cmd {
	e := m.Mouse()
	switch m.(type) {
	case tea.MouseMotionMsg, tea.MouseReleaseMsg:
		if drag := a.drag; drag != nil {
			_, end := m.(tea.MouseReleaseMsg)
			if end {
				a.drag = nil
			}
			drag(e.X, e.Y, end)
		}
		return nil
	}
	if a.quitting || a.small() {
		return nil
	}
	_, isClick := m.(tea.MouseClickMsg)
	if isClick {
		if e.Button != tea.MouseLeft {
			return nil
		}
		a.inputs++
		a.drag = nil
		if a.dialog == nil { // a dialog hides the message, so keep that
			a.msg = ""
		}
		now := time.Now()
		l := a.click
		a.click = lastClick{e.X, e.Y, now, !l.double && l.x == e.X && l.y == e.Y && now.Sub(l.at) < doubleClick}
	}
	by := map[tea.MouseButton]int{tea.MouseWheelUp: -wheelRows, tea.MouseWheelDown: wheelRows}[e.Button]
	for i := len(a.zones) - 1; i >= 0; i-- {
		z := a.zones[i]
		x, y := e.X-z.x, e.Y-z.y
		if x < 0 || y < 0 || x >= z.w || y >= z.h {
			continue
		}
		if isClick && z.click != nil {
			return z.click(x, y)
		}
		if !isClick && by != 0 && z.wheel != nil {
			return z.wheel(by)
		}
	}
	return nil
}

// clickText moves the cursor in a text, and starts a selection. A double click
// selects the word. r is the place of the text on the screen.
func (a *App) clickText(t *tab, x, y int, r rect) {
	if t.code {
		r.x += gutterW
		x -= gutterW
	}
	t.shown = nil
	t.ta.BeginSelection(x, y)
	if a.click.double {
		t.ta.EndSelection()
		t.selectWord()
		return
	}
	a.drag = func(x, y int, end bool) {
		t.shown = nil
		t.ta.ExtendSelection(x-r.x, min(max(y-r.y, -1), r.h))
		if end {
			t.ta.EndSelection()
		}
		t.update(nil) // scroll to the cursor
	}
}

// selectWord selects the name or the space at the cursor.
func (t *tab) selectWord() {
	line, col := t.line(), t.ta.Column()
	if col >= len(line) {
		return
	}
	kind := func(r rune) int {
		switch {
		case r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			return 0
		case unicode.IsSpace(r) || r == workspace.TabMark:
			return 1
		}
		return 2
	}
	from, to := col, col+1
	for from > 0 && kind(line[from-1]) == kind(line[col]) {
		from--
	}
	for to < len(line) && kind(line[to]) == kind(line[col]) {
		to++
	}
	t.ta.SetCursorColumn(from)
	t.arrow(true, true)
	t.ta.SetCursorColumn(to - 1)
	t.arrow(true, true)
}

// cursorRow returns the row of the cursor in the text on the screen, from the
// start of the text.
func (t *tab) cursorRow() int {
	area := t.ta
	area.SetVirtualCursor(false)
	if at := area.Cursor(); at != nil {
		return t.ta.ScrollYOffset() + at.Y
	}
	return 0
}

// scroll moves the visible part of the text. The cursor moves only if it would
// leave the screen, because the text area always shows it.
func (t *tab) scroll(by int) {
	h, top := t.ta.Height(), t.ta.ScrollYOffset()
	line, col, row := t.ta.Line(), t.ta.Column(), t.cursorRow()
	step := func(n int) {
		for ; n > 0; n-- {
			t.ta.CursorDown()
		}
		for ; n < 0; n++ {
			t.ta.CursorUp()
		}
		t.update(nil) // scroll to the cursor
	}
	// Go past the edge, so that the text moves, and then back.
	if by > 0 {
		step(top + h - 1 + by - row)
		step(max(row, t.ta.ScrollYOffset()) - t.cursorRow())
	} else {
		step(top + by - row)
		step(min(row, t.ta.ScrollYOffset()+h-1) - t.cursorRow())
	}
	if t.ta.Line() == line {
		t.ta.SetCursorColumn(col)
		t.shown = nil
	}
}

// scroll moves the visible rows and keeps the cursor on its row.
func (l *list) scroll(by, n, h int) {
	l.top = max(min(l.top+by, n-h), 0)
	l.free = true
}
