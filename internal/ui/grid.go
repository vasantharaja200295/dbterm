package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
)

const (
	pageSize = 200
	maxColW  = 40
	colGap   = " │ " // between two columns
	gapW     = 3
	minColW  = 3
	maxSetW  = 500 // for a width that the user sets
)

// cleanCell makes text from outside safe for the screen: it has one line and
// no character that can change the terminal.
func cleanCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029':
			return '↵'
		case r == '\t':
			return ' '
		case r == 0x1b:
			return '␛'
		case r < 0x20 || r >= 0x7f && r <= 0x9f, // control characters
			r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, // text direction
			r == 0x200e || r == 0x200f || r == 0x061c:
			return '␀'
		}
		return r
	}, s)
}

// Clean makes text from outside safe for the terminal.
func Clean(s string) string { return cleanCell(s) }

// head returns the start of s: enough for w columns. A value can have many
// megabytes, so cut it before other work.
func head(s string, w int) string {
	limit := 4*max(w, 0) + 8 // room for characters without width
	n := 0
	for i := range s {
		if n == limit {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

// wrap breaks a message into h lines of w columns at most.
func wrap(s string, w, h int) []string {
	var out []string
	for _, part := range strings.Split(head(s, w*h), "\n") {
		for _, line := range strings.Split(widths.Wrap(cleanCell(part), max(w, 1), ""), "\n") {
			if len(out) < h {
				out = append(out, fit(line, w))
			}
		}
	}
	return out
}

// grid shows the rows of one result.
type grid struct {
	res       db.Result
	widths    []int
	row, col  int
	top, left int  // the first visible row and column
	free      bool // the wheel moved the rows, so the cursor can be out of view
	markW     int  // the columns before the first cell, from the last draw
	page      int  // the visible rows, from the last draw
	headH     int  // the lines above the first row, from the last draw
	lined     bool // there is a line between two rows

	// The widths that the user set, by column. They stay for the next result
	// with the same column names.
	set      map[int]int
	setNames []string

	pending pending // the changes that are not in the database
	problem string  // why the last write failed, or ""
}

// place is a position in a grid.
type place struct{ row, col, top, left int }

// SetResult shows a new result.
func (g *grid) SetResult(r db.Result) {
	set, names := g.set, g.setNames
	if len(r.Columns) > 0 && !slices.Equal(r.Columns, names) {
		set, names = nil, slices.Clone(r.Columns)
	}
	*g = grid{res: r, widths: make([]int, len(r.Columns)), pending: pending{rows: r.Rows}, set: set, setNames: names, page: g.page}
	g.measureAll()
}

// colW is the width of column i on the screen.
func (g *grid) colW(i int) int {
	if w, ok := g.set[i]; ok {
		return w
	}
	return g.widths[i]
}

// setW changes the width of a column.
func (g *grid) setW(i, w int) {
	if g.set == nil {
		g.set = map[int]int{}
	}
	g.set[i] = max(min(w, maxSetW), minColW)
}

// fitW gives a column the width of its longest value.
func (g *grid) fitW(i int) {
	longest := widths.StringWidth(cleanCell(head(g.res.Columns[i], maxSetW)))
	for row := range g.pending.count() {
		c, _ := g.pending.cell(row, i)
		longest = max(longest, widths.StringWidth(cleanCell(head(cellText(c), maxSetW))))
	}
	g.setW(i, longest+len(changeMark))
}

// edgeAt returns the column whose right line is at x, or -1. near also accepts
// the place beside the line.
func (g *grid) edgeAt(x int, near bool) int {
	x -= g.markW
	for i := g.left; i < len(g.widths); i++ {
		x -= g.colW(i)
		if d := x - 1; d == 0 || near && (d == -1 || d == 1) {
			return i
		}
		if x -= gapW; x < 0 {
			break
		}
	}
	return -1
}

// measureAll sets the column widths from the names and all rows.
func (g *grid) measureAll() {
	for i, name := range g.res.Columns {
		g.widths[i] = width(name)
	}
	g.measure(g.res.Rows)
	g.widen()
}

// widen makes room for the changes and their marks.
func (g *grid) widen() {
	p := &g.pending
	for _, cells := range p.set {
		for i, c := range cells {
			g.widths[i] = max(g.widths[i], min(width(cellText(c))+len(changeMark), maxColW))
		}
	}
	if p.added > 0 {
		for i := range g.widths {
			g.widths[i] = max(g.widths[i], len(unsetText))
		}
	}
}

func cellText(c db.Cell) string {
	if c.Null {
		return "NULL"
	}
	return c.Text
}

// empty tells if there is no cell.
func (g *grid) empty() bool { return g.pending.count() == 0 || len(g.res.Columns) == 0 }

// goTo moves the cursor and the first visible cell to the place, or near it.
func (g *grid) goTo(p place) {
	g.row, g.col, g.top, g.left = p.row, p.col, p.top, p.left
	g.key("", 0)
}

// add puts more rows of the same columns at the end.
func (g *grid) add(rows [][]db.Cell) {
	g.res.Rows = append(g.res.Rows, rows...)
	g.pending.rows = g.res.Rows
	g.measure(rows)
}

func (g *grid) measure(rows [][]db.Cell) {
	for _, row := range rows {
		for i, c := range row {
			if g.widths[i] >= maxColW {
				continue
			}
			g.widths[i] = max(g.widths[i], width(cellText(c)))
		}
	}
}

// width is the column width that a value needs.
func width(s string) int {
	return max(min(widths.StringWidth(cleanCell(head(s, maxColW))), maxColW), 1)
}

// scroll moves the visible rows. It tells if the last row is visible.
func (g *grid) scroll(by int) (end bool) {
	n, rows := g.pending.count(), max(g.page, 1)
	g.top = max(min(g.top+by, n-rows), 0)
	g.free = true
	return by > 0 && g.top+rows >= n
}

// cellAt returns the cell at a position of the last draw.
func (g *grid) cellAt(x, y int) (row, col int, ok bool) {
	row = y - g.headH
	if g.lined {
		row /= 2
	}
	row += g.top
	if y < g.headH || row >= g.pending.count() || len(g.widths) == 0 {
		return 0, 0, false
	}
	x -= g.markW
	for col = g.left; col < len(g.widths)-1; col++ {
		if x -= g.colW(col) + gapW; x < 0 {
			break
		}
	}
	return row, col, true
}

func (g *grid) key(k string, page int) {
	g.free = false
	switch k {
	case "up":
		g.row--
	case "down":
		g.row++
	case "pgup":
		g.row -= page
	case "pgdown":
		g.row += page
	case "ctrl+home":
		g.row = 0
	case "ctrl+end":
		g.row = g.pending.count() - 1
	case "left":
		g.col--
	case "right":
		g.col++
	case "home":
		g.col = 0
	case "end":
		g.col = len(g.res.Columns) - 1
	}
	g.row = max(min(g.row, g.pending.count()-1), 0)
	g.col = max(min(g.col, len(g.res.Columns)-1), 0)
}

// The marks do not depend on the color.
const (
	changeMark  = " *"
	newMark     = "+ "
	deletedMark = "- "
	noMark      = "  "
)

// View draws the header and the rows in h lines of exactly w columns.
func (g *grid) View(w, h int) string {
	if h <= 0 {
		return ""
	}
	lines := make([]string, 0, h)
	p := &g.pending
	full, closed := w, h >= 6 // a low panel has no line at the top and at the bottom
	marks, side := "", ""     // the columns before the first cell
	if p.Count() > 0 && w > len(noMark) {
		marks = noMark // for new and deleted rows
	}
	if w > 10 {
		side = "│ "
	}
	g.markW = len(marks) + widths.StringWidth(side)
	w -= g.markW
	rows := h - 2 // the names, and the line below them
	g.headH = 2
	if closed {
		rows, g.headH = (h-3)/2, 3 // each row has a line below it
	}
	rows, g.lined = max(rows, 1), closed
	// Keep the cursor visible.
	g.page = rows
	if g.free {
		g.top = max(min(g.top, p.count()-rows), 0)
	} else {
		g.top = max(min(g.top, g.row, p.count()-rows), g.row-rows+1, 0)
	}
	g.left = min(g.left, g.col)
	for g.left < g.col {
		need := -1 // no space after the last line
		for i := g.left; i <= g.col; i++ {
			need += g.colW(i) + gapW
		}
		if need <= w {
			break
		}
		g.left++
	}

	// line draws one row. value gives the text and the style of column i, and
	// tells if the cell is changed. base is the style of the full row.
	line := func(base, mark string, value func(i int) (string, string, bool)) string {
		var b strings.Builder
		if marks != "" {
			b.WriteString(mark)
		}
		b.WriteString(base + th.border + side + reset)
		used := 0
		for i := g.left; i < len(g.widths) && used < w; i++ {
			cw := min(g.colW(i), w-used)
			text, style, changed := value(i)
			switch {
			case !changed:
				text = fit(text, cw)
			case cw > len(changeMark):
				text = fit(cut(cleanCell(head(text, cw)), cw-len(changeMark))+changeMark, cw)
			default:
				text = fit(text, cw-1) + "*"
			}
			if style != "" {
				text = style + text + reset + base
			}
			b.WriteString(base + text)
			used += cw
			// Each column has a line at its right side, also the last one, so
			// that the user can move it.
			gap := []rune(colGap)
			if i == len(g.widths)-1 {
				gap = gap[:gapW-1]
			}
			gap = gap[:min(len(gap), w-used)]
			b.WriteString(th.border + string(gap) + reset)
			used += len(gap)
		}
		return b.String() + strings.Repeat(" ", max(w-used, 0))
	}
	// rule draws a line across all columns.
	rule := func(start, joint, end string) {
		var b strings.Builder
		if side != "" {
			b.WriteString(start + "─")
		}
		for i := g.left; i < len(g.widths); i++ {
			b.WriteString(strings.Repeat("─", g.colW(i)+1))
			if i == len(g.widths)-1 {
				b.WriteString(end)
			} else {
				b.WriteString(joint + "─")
			}
		}
		line, free := []rune(b.String()), full-len(marks)
		line = line[:min(len(line), free)]
		lines = append(lines, marks+paint(th.border, string(line))+strings.Repeat(" ", free-len(line)))
	}

	if len(g.res.Columns) > 0 {
		if closed {
			rule("┌", "┬", "┐")
		}
		lines = append(lines, line(bold, noMark, func(i int) (string, string, bool) { return g.res.Columns[i], "", false }))
		if len(lines) < h && p.count() > 0 {
			rule("├", "┼", "┤")
		}
	}
	for r := g.top; r < min(p.count(), g.top+rows) && len(lines) < h; r++ {
		mark := noMark
		switch {
		case r >= len(p.rows):
			mark = newMark
		case p.deleted[r]:
			mark = deletedMark
		}
		if closed && r > g.top {
			rule("├", "┼", "┤")
		}
		lines = append(lines, line("", mark, func(i int) (string, string, bool) {
			c, known := p.cell(r, i)
			text, style := cellText(c), ""
			switch {
			case !known:
				text, style = unsetText, dim
			case c.Null:
				style = dim
			}
			if p.deleted[r] {
				style += strike
			}
			if r == g.row && i == g.col {
				style += reverse
			}
			return text, style, p.changed(r, i)
		}))
	}
	if len(g.res.Columns) > 0 && len(lines) < h {
		rule("└", "┴", "┘")
	}
	if len(g.res.Columns) > 0 && p.count() == 0 && len(lines) < h {
		lines = append(lines, fit("No rows", full))
	}
	for len(lines) < h {
		lines = append(lines, strings.Repeat(" ", max(full, 0)))
	}
	return strings.Join(lines, "\n")
}

// tableView is the table that the Results panel shows in pages.
type tableView struct {
	schema, name  string
	t             db.Table // empty before the first page
	req           int
	loading, done bool
	err           string
	want          int   // load at least this number of rows in the first page
	back          place // the cursor after the first page
	ctx           context.Context
	cancel        context.CancelFunc
}

type pageMsg struct {
	conn   string
	req    int
	table  db.Table
	result db.Result
	limit  int
}

// openTable shows the first page of a table. The connection must be open.
func (a *App) openTable(conn, schema, name string) tea.Cmd {
	s := a.conns[conn]
	v := &s.table
	if v.loading && v.schema == schema && v.name == name {
		return nil
	}
	if v.cancel != nil {
		v.cancel() // the old table is not wanted
	}
	*v = tableView{schema: schema, name: name}
	v.ctx, v.cancel = context.WithCancel(a.ctx)
	s.grid.SetResult(db.Result{})
	return a.loadPage(conn)
}

// loadPage reads the page after the rows of the grid.
func (a *App) loadPage(conn string) tea.Cmd {
	s := a.conns[conn]
	v := &s.table
	if s.db == nil || v.loading {
		return nil
	}
	if s.grid.pending.Count() > 0 { // the new rows would move
		a.note(moreText)
		return nil
	}
	s.grid.pending.forget()
	limit := pageSize
	if len(s.grid.res.Rows) == 0 {
		limit = max(limit, v.want)
	}
	if v.ctx.Err() != nil { // the user stopped the last load
		v.ctx, v.cancel = context.WithCancel(a.ctx)
	}
	v.req, v.loading, v.err = a.next(), true, ""
	d, ctx, t, offset := s.db, v.ctx, v.t, len(s.grid.res.Rows)
	schema, name, req := v.schema, v.name, v.req
	return func() tea.Msg {
		if len(t.Columns) == 0 {
			var err error
			if t, err = d.Table(ctx, schema, name); err != nil {
				return pageMsg{conn: conn, req: req, result: db.Result{Err: err}}
			}
		}
		return pageMsg{conn, req, t, d.Browse(ctx, t, offset, limit), limit}
	}
}

func (a *App) pageLoaded(m pageMsg) {
	s := a.conns[m.conn]
	if s == nil || m.req != s.table.req {
		return // a newer table or a run took its place
	}
	v := &s.table
	v.loading = false
	if m.result.Err != nil {
		v.err = m.result.Err.Error() // the rows stay
		if v.ctx.Err() != nil {
			v.err = "Cancelled"
		}
		return
	}
	v.t = m.table
	v.done = len(m.result.Rows) < m.limit
	if len(s.grid.res.Rows) == 0 {
		s.grid.SetResult(m.result)
		s.grid.goTo(v.back)
		v.want, v.back = 0, place{}
	} else {
		s.grid.add(m.result.Rows)
	}
}

// resultsKey moves in the grid. A move to the last row loads the next page.
// enter shows the full value, or loads again after an error. "[" and "]" go to
// another result, and esc cancels the run or the load. The other keys edit rows.
func (a *App) resultsKey(k string) tea.Cmd {
	s := a.view()
	v := &s.table
	if d := s.docs; d != nil && v.name == "" && d.key(k) {
		return nil
	} else if d != nil && v.name == "" && (k == "y" || k == "Y") {
		return copyText(d.toCopy(k == "Y"))
	}
	if d := s.docs; d != nil && v.name == "" && k == "enter" {
		_, path, value := d.at()
		a.viewValue(path, value)
		return nil
	}
	switch k {
	case "esc":
		return a.cancelRun(false)
	case "[":
		return a.step(s, -1)
	case "]":
		return a.step(s, 1)
	case "e", "n", "a", "d", "u", "p", "w":
		return a.editKey(k)
	case "y":
		return a.copyCell(&s.grid)
	case "-", "+", "=": // "=" is "+" without shift
		if g := &s.grid; !g.empty() || len(g.res.Columns) > 0 {
			by := 2
			if k == "-" {
				by = -2
			}
			g.setW(g.col, g.colW(g.col)+by)
		}
		return nil
	case "x":
		a.askExport()
		return nil
	case "i":
		if v.name == "" {
			return nil
		}
		return a.askStructure(a.current(), v.schema, v.name)
	case "enter":
		if v.err != "" && s.grid.pending.Count() == 0 {
			return a.loadPage(a.current())
		}
		a.viewCell(&s.grid)
		return nil
	}
	s.grid.key(k, max(s.grid.page, 1))
	if v.name == "" {
		return nil
	}
	last := s.grid.row >= s.grid.pending.count()-1
	switch k {
	case "down", "pgdown", "ctrl+end":
		if last && !v.done && len(s.grid.res.Rows) > 0 {
			return a.loadPage(a.current())
		}
	}
	return nil
}

func (c shownConn) resultsTitle() string {
	s := c.state
	v := &s.table
	if v.name == "" {
		if s.run != nil {
			return s.runTitle()
		}
		return "Results"
	}
	title := "Results  " + head(v.name, 30)
	if len(s.grid.res.Columns) > 0 {
		more := ""
		if !v.done {
			more = "+"
		}
		title += fmt.Sprintf("  %d%s rows  %d ms", len(s.grid.res.Rows), more, s.grid.res.Elapsed.Milliseconds())
	}
	if v.loading {
		title += "  loading…"
	}
	return title
}

var logo = []string{
	"█▀▄ █▀▄ ▀█▀ █▀▀ █▀█ █▀▄▀█",
	"█ █ █▀▄  █  █▀▀ █▀▄ █ ▀ █",
	"▀▀  ▀▀   ▀  ▀▀▀ ▀ ▀ ▀   ▀",
}

// emptyView shows what the user can do, and the logo if there is room.
func emptyView(text string, w, h int) []string {
	if w < len(text) || h < len(logo)+2 {
		return wrap(text, w, h)
	}
	out := make([]string, (h-len(logo)-2)/2)
	for i := range out {
		out[i] = strings.Repeat(" ", w)
	}
	for _, line := range append(slices.Clone(logo), "", text) {
		line, _ = fitStyled(strings.Repeat(" ", (w-widths.StringWidth(line))/2)+paint(th.muted, line), w)
		out = append(out, line)
	}
	return out
}

func (c shownConn) resultsView(w, h int, focused bool) []string {
	s := c.state
	v := &s.table
	if v.name == "" {
		if s.run != nil {
			return s.runView(dialectOf(c.Connection), w, h, focused)
		}
		if c.Driver == "mongodb" {
			return emptyView("Click a collection to see its documents, or run a command with ctrl+r", w, h)
		}
		return emptyView("Click a table to see its rows, or run SQL with ctrl+r", w, h)
	}
	var message []string
	if v.err != "" {
		next := "Click or press enter to try again"
		if s.grid.pending.Count() > 0 {
			next = moreText
		}
		message = wrap(v.err+"\n"+next, w, min(h, 4))
	}
	if s.grid.problem != "" {
		message = wrap(s.grid.problem, w, min(h, 4))
	}
	if len(s.grid.res.Columns) == 0 {
		if message != nil {
			return message
		}
		if !v.loading { // PostgreSQL permits this
			return wrap("The table has no columns", w, h)
		}
		return wrap("Loading…", w, h)
	}
	var out []string
	if h > len(message) {
		out = strings.Split(s.grid.View(w, h-len(message)), "\n")
	}
	return append(out, message...)
}
