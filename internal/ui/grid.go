package ui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
)

const (
	pageSize = 200
	maxColW  = 40
	colGap   = "  "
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

	pending pending // the changes that are not in the database
	problem string  // why the last write failed, or ""
}

// place is a position in a grid.
type place struct{ row, col, top, left int }

// SetResult shows a new result.
func (g *grid) SetResult(r db.Result) {
	*g = grid{res: r, widths: make([]int, len(r.Columns)), pending: pending{rows: r.Rows}}
	g.measureAll()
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
func (g *grid) scroll(by, rows int) (end bool) {
	n := g.pending.count()
	g.top = max(min(g.top+by, n-rows), 0)
	g.free = true
	return by > 0 && g.top+rows >= n
}

// cellAt returns the cell at a position of the last draw.
func (g *grid) cellAt(x, y int) (row, col int, ok bool) {
	row = g.top + y - 1 // the header
	if y < 1 || row >= g.pending.count() || len(g.widths) == 0 {
		return 0, 0, false
	}
	x -= g.markW
	for col = g.left; col < len(g.widths)-1; col++ {
		if x -= g.widths[col] + len(colGap); x < 0 {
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
	marks := p.Count() > 0 && w > len(noMark) // the first columns show new and deleted rows
	g.markW = 0
	if marks {
		g.markW = len(noMark)
		w -= g.markW
	}
	// Keep the cursor visible.
	rows := max(h-1, 1)
	if g.free {
		g.top = max(min(g.top, p.count()-rows), 0)
	} else {
		g.top = max(min(g.top, g.row, p.count()-rows), g.row-rows+1, 0)
	}
	g.left = min(g.left, g.col)
	for g.left < g.col {
		need := -len(colGap)
		for _, cw := range g.widths[g.left : g.col+1] {
			need += cw + len(colGap)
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
		b.WriteString(base)
		if marks {
			b.WriteString(mark)
		}
		used := 0
		for i := g.left; i < len(g.widths) && used < w; i++ {
			if i > g.left {
				gap := min(len(colGap), w-used)
				b.WriteString(colGap[:gap])
				used += gap
			}
			cw := min(g.widths[i], w-used)
			if cw <= 0 {
				break
			}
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
			b.WriteString(text)
			used += cw
		}
		b.WriteString(strings.Repeat(" ", max(w-used, 0)))
		if base != "" {
			b.WriteString(reset)
		}
		return b.String()
	}

	if len(g.res.Columns) > 0 {
		lines = append(lines, line(th.header, noMark, func(i int) (string, string, bool) { return g.res.Columns[i], "", false }))
	}
	for r := g.top; r < p.count() && len(lines) < h; r++ {
		mark := noMark
		switch {
		case r >= len(p.rows):
			mark = newMark
		case p.deleted[r]:
			mark = deletedMark
		}
		base := ""
		if r == g.row {
			base = th.row
		}
		lines = append(lines, line(base, mark, func(i int) (string, string, bool) {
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
	if marks {
		w += len(noMark)
	}
	if len(g.res.Columns) > 0 && p.count() == 0 && len(lines) < h {
		lines = append(lines, fit("No rows", w))
	}
	for len(lines) < h {
		lines = append(lines, strings.Repeat(" ", max(w, 0)))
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
	page := a.areas().grid.h - 1
	if v.name == "" {
		page-- // the line with the SQL
	}
	s.grid.key(k, page)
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

func (c shownConn) resultsView(w, h int) []string {
	s := c.state
	v := &s.table
	if v.name == "" {
		if s.run != nil {
			return s.runView(dialectOf(c.Connection), w, h)
		}
		return wrap("Click a table to see its rows, or run SQL with ctrl+r", w, h)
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
