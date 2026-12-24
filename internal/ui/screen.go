package ui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type rect struct{ x, y, w, h int }

// areas has the places of the panels on the screen.
type areas struct {
	side, schema, files   rect // the box, and the rows of the two lists
	editor, text          rect // the box, and the text
	results, grid         rect
	schemaDiv, editorTabs int // the screen rows of the line in the side bar and of the tabs
}

const minSide, minRight = 20, 40

// body is the height of the panels: without the top bar, the legend and the status
// line.
func (a *App) body() int { return a.height - 3 }

// areas computes the places from the size of the window and of the panels.
func (a *App) areas() areas {
	var r areas
	top, body := 1, a.body()
	if !a.hidden {
		side := a.layout.Side
		if side == 0 {
			side = min(max(a.width/4, 26), 44)
		}
		side = max(min(side, a.width-minRight), minSide)
		r.side = rect{0, top, side, body}
		percent := a.layout.Schema
		if percent == 0 {
			percent = 60
		}
		rows := body - 5 // the borders of the two boxes, and the name of the connection
		schema := max(min(rows*percent/100, rows-2), 2)
		r.schema = rect{1, top + 2, side - 2, schema}
		r.schemaDiv = r.schema.y + schema
		r.files = rect{1, r.schemaDiv + 2, side - 2, rows - schema}
	}
	percent := a.layout.Editor
	if percent == 0 {
		percent = 50
	}
	x, w := r.side.w, a.width-r.side.w
	h := max(min(body*percent/100, body-5), 6)
	if p := a.pane(); p != nil { // it has its own height
		h = min(p.top(body)+4, body-6)
	}
	r.editor = rect{x, top, w, h}
	r.editorTabs = top + 1
	r.text = rect{x + 1, top + 3, w - 2, h - 4}
	r.results = rect{x, top + h, w, body - h}
	r.grid = rect{x + 1, top + h + 1, w - 2, body - h - 2}
	return r
}

// focusOn moves the focus. It shows the side bar if the panel is in it.
func (a *App) focusOn(id panelID) {
	a.focus = id
	if id < editorID && a.hidden {
		a.hidden = false
		a.resize()
	}
}

// grow changes the size of the panel with the focus by one step.
func (a *App) grow(by int) {
	r := a.areas()
	if a.focus < editorID {
		a.setSide(r.side.w + 2*by)
		return
	}
	if a.focus == resultsID {
		by = -by
	}
	a.setEditor(r.editor.h + by)
}

func (a *App) setSide(w int) {
	a.layout.Side = max(min(w, a.width-minRight), minSide)
	a.resize()
}

// setEditor sets the height of the editor box in rows.
func (a *App) setEditor(h int) {
	if a.pane() != nil {
		return
	}
	body := a.body()
	h = max(min(h, body-5), 6)
	a.layout.Editor = (h*100 + body - 1) / body // areas rounds down
	a.resize()
}

func (a *App) setSchema(rows int) {
	r := a.areas()
	all := r.schema.h + r.files.h
	a.layout.Schema = (max(min(rows, all-2), 2)*100 + all - 1) / all
}

// View draws the screen.
func (a *App) View() tea.View {
	v := tea.NewView(a.render())
	v.AltScreen = true
	// ponytail: a terminal that ignores these keeps its own background.
	v.BackgroundColor, v.ForegroundColor = ansi.TrueColor(backColor), ansi.TrueColor(textColor)
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "dbterm - " + cleanCell(head(filepath.Base(a.w.Root), 40))
	return v
}

func (a *App) render() string {
	a.zones = a.zones[:0]
	switch {
	case a.width == 0:
		return ""
	case a.small():
		if reasons := a.quitReasons(); len(reasons) > 0 {
			return fit("Make the window larger (80 x 20 or more). "+reasons[0], a.width)
		}
		return fit("Make the window larger (80 x 20 or more). ctrl+q quits.", a.width)
	}
	var lines []string
	if a.home != nil {
		lines = a.homeScreen()
	} else {
		lines = a.screen()
	}
	if a.dialog != nil {
		for i, line := range lines { // the dialog stands out
			lines[i] = paint(th.border, ansi.Strip(line))
		}
		a.zones = a.zones[:0]
		a.drawDialog(lines)
	}
	if a.comp != nil {
		a.popup(lines)
	}
	if a.toast != nil {
		a.drawToast(lines)
	}
	return strings.Join(lines, "\n")
}

func (a *App) screen() []string {
	r, c := a.areas(), a.shown()
	lines := make([]string, 1, a.height)
	lines[0] = a.topBar(c)

	right := append(a.editorBox(c, r), a.resultsBox(c, r)...)
	if a.hidden {
		lines = append(lines, right...)
	} else {
		for i, line := range a.sideBox(c, r) {
			lines = append(lines, line+right[i])
		}
	}
	// The lines between the panels move with the mouse. These zones come last,
	// so they are above the panels.
	if !a.hidden {
		a.zone(rect{r.side.w - 1, r.side.y, 2, r.side.h}, func(int, int) tea.Cmd {
			a.drag = func(x, _ int, _ bool) { a.setSide(x + 1) }
			return nil
		}, nil)
	}
	a.zone(rect{r.results.x + 1, r.results.y - 1, r.results.w - 2, 2}, func(_, y int) tea.Cmd {
		if a.focusOn(editorID); y > 0 {
			a.focusOn(resultsID)
		}
		a.drag = func(_, y int, _ bool) { a.setEditor(y - r.editor.y) }
		return nil
	}, nil)
	return append(lines, a.legend(c), a.status(c))
}

// strip builds one screen line from parts, and makes the parts clickable.
type strip struct {
	a       *App
	b       strings.Builder
	x, y, w int
	used    int
}

// add writes a part, and cuts it at the end of the line.
func (s *strip) add(style, text string, click func() tea.Cmd) {
	text = cut(text, s.w-s.used)
	w := widths.StringWidth(text)
	if click != nil && w > 0 {
		s.a.zone(rect{s.x + s.used, s.y, w, 1}, func(int, int) tea.Cmd { return click() }, nil)
	}
	s.b.WriteString(paint(style, text))
	s.used += w
}

// end fills the line, and writes the parts of right at its end if they fit.
func (s *strip) end(style string, right func(*strip), rightW int) string {
	if free := s.w - s.used - rightW; free >= 0 && right != nil {
		s.add(style, strings.Repeat(" ", free), nil)
		right(s)
	}
	s.add(style, strings.Repeat(" ", s.w-s.used), nil)
	return s.b.String()
}

// press returns a click that does the same as the key.
func (a *App) press(k string) func() tea.Cmd {
	return func() tea.Cmd { return a.key(keyPress(k)) }
}

func (a *App) topBar(c shownConn) string {
	s := &strip{a: a, w: a.width}
	inEditor := func(k string) func() tea.Cmd {
		return func() tea.Cmd { a.focus = editorID; return a.key(keyPress(k)) }
	}
	s.add(th.badge, " "+icons.app+"dbterm ", a.press("alt+0"))
	s.add(th.bar, "  "+icons.workspace+safe(filepath.Base(a.w.Root), 20)+"   ", a.press("ctrl+o"))

	state, name := th.muted, "No connection"
	switch {
	case c.err != nil:
		state, name = th.bad, "Wrong @conn"
	case c.Name != "":
		name = safe(c.Name, 24)
		switch {
		case c.state.schema.err != "":
			state = th.bad
		case c.state.source() != nil:
			state = th.ok
		case c.state.opening:
			state = th.warn
		}
	}
	conn := name + " "
	rightW := 3 + widths.StringWidth(icons.conn+conn)
	type button struct {
		icon, label string
		click       func() tea.Cmd
	}
	put := func(b button) {
		s.add(th.bar+th.accent, b.icon, b.click)
		s.add(th.bar, b.label+"   ", b.click)
	}
	put(button{icons.add, "New", a.press("alt+n")})
	if d := c.state.db; d != nil && d.TxOpen() { // the user must see these two
		if !d.TxFailed() {
			s.add(th.bar+th.ok+bold, icons.commit+"Commit   ", a.press("alt+c"))
		}
		s.add(th.bar+th.bad+bold, icons.rollBack+"Roll back   ", a.press("alt+r"))
	}
	runFile := "Run file"
	if a.pane() != nil {
		runFile = "Refresh"
	}
	for _, b := range []button{
		{icons.run, "Run", inEditor("ctrl+r")},
		{icons.runFile, runFile, inEditor("f5")},
		{icons.stop, "Stop", a.press("alt+x")},
		{icons.save, "Save", a.press("ctrl+s")},
		{icons.schema, "Diagram", a.press("alt+m")},
		{icons.conn, "Connections", a.press("ctrl+t")},
		{icons.history, "History", a.press("alt+h")},
		{icons.help, "Help", a.press("f1")},
	} {
		if s.used+widths.StringWidth(b.icon+b.label)+3+rightW > s.w {
			break // the legend and the help have all keys
		}
		put(b)
	}
	return s.end(th.bar, func(s *strip) {
		s.add(th.bar+state, " ● ", a.press("ctrl+t"))
		s.add(th.bar, icons.conn+conn, a.press("ctrl+t"))
	}, rightW)
}

// listTitle is the top border of a list, with its name and its buttons.
func (a *App) listTitle(id panelID, y, w int, name string, buttons ...hint) string {
	s := &strip{a: a, y: y, w: w}
	border, style := th.border, th.muted
	if a.focus == id {
		border, style = th.accent, th.accent+bold
	}
	rightW := 2
	for _, b := range buttons {
		rightW += widths.StringWidth(b.label) + 1
	}
	s.add(border, "╭", nil)
	s.add(style, " "+name+" ", nil)
	s.add(border, strings.Repeat("─", max(w-s.used-rightW, 0)), nil)
	s.add("", " ", nil)
	for _, b := range buttons {
		s.add(style, b.label+" ", func() tea.Cmd { a.focusOn(id); return a.key(keyPress(b.key)) })
	}
	s.add(border, "╮", nil)
	return s.b.String()
}

// sideBox draws the boxes Schema and Files.
func (a *App) sideBox(c shownConn, r areas) []string {
	w := r.side.w - 2
	name := &strip{a: a, x: 1, y: r.schema.y - 1, w: w}
	if c.Name != "" {
		name.add(th.muted, " "+icons.conn+safe(c.Name+" ("+c.Driver+")", w), a.press("ctrl+t"))
	}
	buttons := []hint{{"f5", icons.refresh}}
	if c.state.source() != nil {
		buttons = append([]hint{{"f9", icons.disconnect}}, buttons...)
	}
	// The borders between the two boxes move with the mouse. The buttons come
	// later, so they are above this zone.
	a.zone(rect{0, r.side.y, w, 1}, func(int, int) tea.Cmd { a.focusOn(schemaID); return nil }, nil)
	a.zone(rect{0, r.schemaDiv, w, 2}, func(_, y int) tea.Cmd {
		if a.focusOn(schemaID); y > 0 {
			a.focusOn(filesID)
		}
		a.drag = func(_, at int, _ bool) { a.setSchema(at - y - r.schema.y) }
		return nil
	}, nil)
	box := func(id panelID, title string, rows []string) []string {
		out := frame("", r.side.w, len(rows)+2, a.focus == id, rows)
		out[0] = title
		return out
	}
	schemaRows := append([]string{name.end("", nil, 0)}, pad(c.schemaView(w, r.schema.h, a.focus == schemaID), w, r.schema.h)...)
	lines := append(box(schemaID, a.listTitle(schemaID, r.side.y, r.side.w, icons.schema+"Schema", buttons...), schemaRows),
		box(filesID, a.listTitle(filesID, r.schemaDiv+1, r.side.w, icons.file+"Files", hint{"ctrl+n", icons.add}, hint{"f5", icons.refresh}),
			pad(a.filesView(w, r.files.h), w, r.files.h))...)

	schema, files := &c.state.schema, &a.files
	a.treeZone(schemaID, r.schema, &schema.list, func() int {
		if !schema.loaded {
			return 0
		}
		return len(schema.rows())
	}, func(x int) tea.Cmd {
		if n := schema.rows(); schema.loaded && schema.cursor < len(n) {
			// The mark before a table opens its columns, and the name its rows.
			if row := n[schema.cursor]; row.table != nil && x < 2*row.depth+2 {
				if row.open {
					return a.schemaKey("left")
				}
				return a.schemaKey("right")
			}
		}
		return a.schemaKey("enter")
	})
	a.treeZone(filesID, r.files, &files.list, func() int { return len(files.rows()) }, func(int) tea.Cmd { return a.filesKey("enter") })
	return lines
}

// treeZone makes the rows of a list clickable. A click does the same as enter.
func (a *App) treeZone(id panelID, r rect, l *list, count func() int, open func(x int) tea.Cmd) {
	a.zone(r, func(x, y int) tea.Cmd {
		a.focusOn(id)
		if n := count(); n > 0 {
			if l.top+y >= n {
				return nil
			}
			l.cursor, l.free = l.top+y, false
		}
		return open(x)
	}, func(by int) tea.Cmd { l.scroll(by, count(), r.h); return nil })
}

func pad(rows []string, w, h int) []string {
	for len(rows) < h {
		rows = append(rows, strings.Repeat(" ", w))
	}
	return rows[:h]
}

func (a *App) editorBox(c shownConn, r areas) []string {
	w := r.text.w
	if p := a.pane(); p != nil {
		tabs := a.tabBar(r)
		a.zone(r.text, func(int, int) tea.Cmd { a.focusOn(editorID); return nil }, nil)
		rows := append([]string{tabs, ""}, pad(p.drawTop(a, r.text, a.focus == editorID), w, r.text.h)...)
		return frame("", r.editor.w, r.editor.h, a.focus == editorID, rows, 1)
	}
	rows := append([]string{a.tabBar(r), ""}, pad(a.editorView(c, w, r.text.h), w, r.text.h)...)
	a.zone(r.text, func(x, y int) tea.Cmd {
		a.focusOn(editorID)
		if t := a.tab(); t != nil {
			a.clickText(t, x, y, r.text)
		}
		return nil
	}, func(by int) tea.Cmd {
		if t := a.tab(); t != nil {
			t.scroll(by)
		}
		return nil
	})
	return frame("", r.editor.w, r.editor.h, a.focus == editorID, rows, 1)
}

// tabBar shows one part for each open file. The active tab is always visible.
func (a *App) tabBar(r areas) string {
	s := &strip{a: a, x: r.text.x, y: r.editorTabs, w: r.text.w}
	newFile := func() { s.add(th.muted, " "+strings.TrimSpace(icons.add)+" ", a.press("ctrl+n")) }
	if len(a.tabs) == 0 {
		s.add(th.muted, " No open file ", nil)
		newFile()
		return s.end("", nil, 0)
	}
	names := make([]string, len(a.tabs)) // Dirty compares the full text, so call it one time
	for i, t := range a.tabs {
		mark := " "
		if t.Dirty() {
			mark = " ● "
		}
		names[i] = " " + icons.file + a.label(i) + mark
	}
	const closeMark = "✕ "
	width := func(lo, hi int) int { // with the marks for hidden tabs, and the button
		n := 3
		if lo > 0 {
			n += 3
		}
		if hi < len(a.tabs) {
			n += 3
		}
		for i := lo; i < hi; i++ {
			n += widths.StringWidth(names[i]+closeMark) + 1
		}
		return n
	}
	lo, hi := a.active, a.active+1
	for {
		if hi < len(a.tabs) && width(lo, hi+1) <= s.w {
			hi++
		} else if lo > 0 && width(lo-1, hi) <= s.w {
			lo--
		} else {
			break
		}
	}
	show := func(i int) func() tea.Cmd {
		return func() tea.Cmd { a.active, a.focus = i, editorID; return nil }
	}
	if lo > 0 {
		s.add(th.muted, " … ", show(lo-1))
	}
	for i := lo; i < hi; i++ {
		style, text := th.tabOff, names[i]
		if i == a.active {
			style = th.tabOn
		}
		if room := s.w - s.used - 9; hi-lo == 1 && widths.StringWidth(text) > room { // one long name
			text = " " + cutLeft(strings.TrimPrefix(text, " "), room-1)
		}
		s.add(style, text, show(i))
		s.add(style, closeMark, func() tea.Cmd { a.active, a.focus = i, editorID; a.askClose(); return nil })
		s.add("", " ", nil)
	}
	if hi < len(a.tabs) {
		s.add(th.muted, " … ", show(hi))
	}
	newFile()
	return s.end("", nil, 0)
}

// editorView draws the lines of the editor panel.
func (a *App) editorView(c shownConn, w, h int) []string {
	t := a.tab()
	if t == nil {
		return wrap("\n  Click a file in the side bar to open it.\n  Press ctrl+n for a new file, or ctrl+o for a different folder.", w, h)
	}
	if t.size != [2]int{w, h} {
		t.resize(w, h)
	}
	t.dialect = textDialect(c.Connection, t)
	a.textAt = a.areas().text
	return t.view(w, a.focus == editorID)
}

func (a *App) resultsBox(c shownConn, r areas) []string {
	s := c.state
	if p := a.pane(); p != nil {
		a.zone(r.grid, func(int, int) tea.Cmd { a.focusOn(resultsID); return nil }, nil)
		rows := pad(p.drawMain(a, r.grid, a.focus == resultsID), r.grid.w, r.grid.h)
		return frame(p.title(a), r.results.w, r.results.h, a.focus == resultsID, rows)
	}
	var rows []string
	if s.coll == nil {
		rows = c.resultsView(r.grid.w, r.grid.h, a.focus == resultsID)
	}
	if s.docs != nil && s.table.name == "" {
		at := r.grid
		at.y, at.h = at.y+1, at.h-1
		s.docs.zones(a, at, resultsID)
		return frame(icons.results+c.resultsTitle(), r.results.w, r.results.h, a.focus == resultsID, rows)
	}
	if p := s.coll; p != nil {
		at := r.grid
		a.zone(at, func(int, int) tea.Cmd { p.toDocs(a); return nil }, nil)
		rows := pad(p.drawInline(a, at, a.focus == resultsID), at.w, at.h)
		return frame(strings.Replace(p.title(a), "Documents", cleanCell(p.ns()), 1), r.results.w, r.results.h, a.focus == resultsID, rows)
	}
	start := s.mg != nil && s.run == nil && s.table.name == "" && len(rows)+2 <= r.grid.h
	line := 0 // the first line of the grid
	if s.table.name == "" {
		line = 1 // the SQL is above it
	}
	a.zone(r.grid, func(x, y int) tea.Cmd {
		a.focusOn(resultsID)
		_, _, cell := s.grid.cellAt(x, y-line)
		header := y >= line && y-line < s.grid.headH
		if i := s.grid.edgeAt(x, header); i >= 0 && (header || cell) {
			if a.click.double {
				s.grid.fitW(i)
				return nil
			}
			start, from := s.grid.colW(i), a.click.x
			g := &s.grid
			names := g.setNames
			a.drag = func(x, _ int, _ bool) {
				if slices.Equal(g.setNames, names) && i < len(g.widths) { // no new result came
					g.setW(i, start+x-from)
				}
			}
			return nil
		}
		if row, col, ok := s.grid.cellAt(x, y-line); ok {
			s.grid.row, s.grid.col, s.grid.free = row, col, false
			if a.click.double {
				a.viewCell(&s.grid)
			}
		} else if s.table.err != "" && s.grid.pending.Count() == 0 {
			return a.resultsKey("enter")
		}
		return nil
	}, func(by int) tea.Cmd {
		if s.grid.scroll(by) && s.table.name != "" && !s.table.done && s.table.err == "" && s.grid.pending.Count() == 0 {
			return a.loadPage(c.Name)
		}
		return nil
	})
	if start { // after the zone of the panel, so that the buttons are above it
		rows = append(rows, strings.Repeat(" ", r.grid.w), a.startButtons(r.grid, r.grid.y+len(rows)+1))
	}
	return frame(icons.results+c.resultsTitle(), r.results.w, r.results.h, a.focus == resultsID, rows)
}

// hint is a key with its name, for the legend.
type hint struct{ key, label string }

var hints = map[panelID][]hint{
	schemaID: {{"enter", "Open rows"}, {"right", "Columns"}, {"i", "Structure"}, {"m", "Diagram"}, {"f5", "Refresh"}, {"f9", "Disconnect"}, {"ctrl+t", "Connections"}, {"f7", "Narrower"}, {"f8", "Wider"}, {"ctrl+b", "Hide"}},
	filesID:  {{"enter", "Open"}, {"r", "Run file"}, {"ctrl+n", "New"}, {"f5", "Refresh"}, {"ctrl+o", "Open folder"}, {"f7", "Narrower"}, {"f8", "Wider"}, {"ctrl+b", "Hide"}},
	editorID: {{"ctrl+r", "Run"}, {"ctrl+l", "Run line"}, {"f5", "Run file"}, {"ctrl+space", "Complete"}, {"ctrl+s", "Save"}, {"ctrl+z", "Undo"}, {"alt+w", "Close tab"}, {"f7", "Smaller"}, {"f8", "Larger"}},
	resultsID: {{"enter", "View"}, {"e", "Edit"}, {"a", "Add"}, {"d", "Delete"}, {"n", "NULL"}, {"u", "Undo"}, {"w", "Write"}, {"p", "SQL"},
		{"y", "Copy"}, {"x", "Export"}, {"-", "Narrower"}, {"+", "Wider"}, {"[", "Back"}, {"]", "Next"}},
}

// legend shows the keys of the panel with the focus.
func (a *App) legend(c shownConn) string {
	s := &strip{a: a, y: a.height - 2, w: a.width}
	s.add("", " ", nil)
	global := []hint{{"f6", "Next pane"}, {"f1", "Help"}, {"ctrl+q", "Quit"}}
	rightW := hintsWidth(global)
	keys := hints[a.focus]
	switch p, view := a.pane(), c.state; {
	case p != nil && a.focus >= editorID:
		keys = p.hints(a.focus == resultsID)
	case a.focus == resultsID && view.coll != nil:
		keys = view.coll.hints(!view.coll.typing)
	case a.focus == schemaID && view.mg != nil:
		keys = mongoHints
	case a.focus == resultsID && view.docs != nil && view.table.name == "":
		keys = docHints
	}
	a.addHints(s, keys, rightW)
	return s.end("", func(s *strip) { a.addHints(s, global, 0) }, rightW)
}

func hintsWidth(hs []hint) int {
	w := 0
	for _, h := range hs {
		w += widths.StringWidth(h.key+h.label) + 4
	}
	return w
}

// addHints writes the hints that fit, and keeps some columns free.
func (a *App) addHints(s *strip, hs []hint, keep int) {
	for _, h := range hs {
		if s.used+hintsWidth([]hint{h})+keep > s.w {
			return
		}
		s.add(th.chip, h.key, a.press(h.key))
		s.add(th.muted, " "+h.label+"   ", a.press(h.key))
	}
}

// frame draws a border around the lines. Each line must have the width w-2.
// It adds empty lines, or removes lines, to get the height h. The lines with
// the numbers in dividers are lines across the box.
func frame(title string, w, h int, focused bool, lines []string, dividers ...int) []string {
	color, titleStyle := th.border, th.muted
	if focused {
		color, titleStyle = th.accent, th.accent+bold
	}
	out := make([]string, 0, h)
	if title = cut(cleanCell(head(title, w)), w-4); title != "" {
		title = " " + title + " "
	}
	out = append(out, color+"╭"+reset+paint(titleStyle, title)+color+
		strings.Repeat("─", max(w-2-widths.StringWidth(title), 0))+"╮"+reset)
	side := color + "│" + reset
	for i := range h - 2 {
		line := strings.Repeat(" ", w-2)
		if slices.Contains(dividers, i) {
			out = append(out, color+"├"+strings.Repeat("─", w-2)+"┤"+reset)
			continue
		}
		if i < len(lines) {
			line = lines[i]
		}
		out = append(out, side+line+side)
	}
	return append(out, color+"╰"+strings.Repeat("─", w-2)+"╯"+reset)
}

func (a *App) status(c shownConn) string {
	text, state := "no connection", ""
	if c.err != nil {
		text = c.err.Error()
	} else if c.Name != "" {
		text = head(c.Name, 30) + " (" + c.Driver + ")"
		if c.state.source() != nil {
			if place := c.state.place(); place != "" { // the SQL goes there
				state = " → " + cut(cleanCell(head(place, 30)), 30)
			}
		}
		if c.ReadOnly {
			state += " │ READ-ONLY"
		}
		if c.state.db != nil && c.state.db.TxOpen() {
			state += " │ TX open"
			if c.state.db.TxFailed() {
				state += ", failed"
			}
		}
		if c.state.running() || c.state.export != nil {
			state += " │ running"
		}
		if c.state.write != nil {
			state += " │ writing"
		}
		if n := c.state.grid.pending.Count(); n > 0 {
			state += " │ " + count(n, "change")
		}
	}
	if state != "" {
		state += " "
	}
	// The state is always visible. The names and the message can be cut.
	root := " " + cut(cleanCell(head(filepath.Base(a.w.Root), 20)), 20) + " "
	names := cut(cleanCell(root+" "+text), a.width-widths.StringWidth(state))
	free := a.width - widths.StringWidth(names+state)
	msg, place := "", ""
	if a.msg != "" {
		msg = " │ " + a.msg
		if widths.StringWidth(cleanCell(msg)) > free { // the message takes the place of the names
			names, state, msg = "", strings.TrimPrefix(state, " │"), strings.TrimPrefix(msg, " │")
			if state != "" {
				msg = " │" + msg
			}
		}
	} else if t := a.tab(); t != nil && t.pane == nil && a.home == nil {
		if place = fmt.Sprintf(" Ln %d, Col %d ", t.ta.Line()+1, t.ta.Column()+1); free <= len(place) {
			place = ""
		}
	}
	if rest, ok := strings.CutPrefix(names, root); ok {
		names = paint(th.root, root) + paint(th.status, rest)
	} else {
		names = paint(th.status, names)
	}
	if rest, ok := strings.CutPrefix(state, " │"); ok {
		state = paint(th.status, " │") + paint(th.statusWarn, rest)
	} else if state != "" {
		state = paint(th.statusWarn, state)
	}
	line := names + state
	free = max(a.width-widths.StringWidth(line)-len(place), 0)
	line, _ = fitStyled(line+paint(th.message, fit(msg, free))+paint(th.place, place), a.width)
	return line
}

// safe cleans s and cuts it to w columns.
func safe(s string, w int) string { return cut(cleanCell(head(s, w)), w) }

// overlay draws the box over the lines of the screen.
func overlay(lines, box []string, x, y, w int) {
	for i, line := range box {
		if at := y + i; at >= 0 && at < len(lines) {
			left, _ := fitStyled(lines[at], x)
			lines[at] = left + reset + line + skipStyled(lines[at], x+w)
		}
	}
}

// keyPress makes the message of a key from its name.
func keyPress(name string) tea.KeyPressMsg {
	var k tea.Key
	for _, mod := range []struct {
		name string
		mod  tea.KeyMod
	}{{"ctrl+", tea.ModCtrl}, {"alt+", tea.ModAlt}, {"shift+", tea.ModShift}} {
		if rest, ok := strings.CutPrefix(name, mod.name); ok {
			name, k.Mod = rest, k.Mod|mod.mod
		}
	}
	codes := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "space": tea.KeySpace,
		"up": tea.KeyUp, "down": tea.KeyDown, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "left": tea.KeyLeft, "right": tea.KeyRight,
		"f1": tea.KeyF1, "f5": tea.KeyF5, "f6": tea.KeyF6, "f7": tea.KeyF7, "f8": tea.KeyF8, "f9": tea.KeyF9}
	if code, ok := codes[name]; ok {
		k.Code = code
		return tea.KeyPressMsg(k)
	}
	k.Code, _ = utf8.DecodeRuneInString(name)
	if k.Mod == 0 {
		k.Text = name
	}
	return tea.KeyPressMsg(k)
}
