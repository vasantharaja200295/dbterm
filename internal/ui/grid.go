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
	top, left int // the first visible row and column
}

// SetResult shows a new result.
func (g *grid) SetResult(r db.Result) {
	*g = grid{res: r, widths: make([]int, len(r.Columns))}
	g.measureAll()
}

// measureAll sets the column widths from the names and all rows.
func (g *grid) measureAll() {
	for i, name := range g.res.Columns {
		g.widths[i] = width(name)
	}
	g.measure(g.res.Rows)
}

// add puts more rows of the same columns at the end.
func (g *grid) add(rows [][]db.Cell) {
	g.res.Rows = append(g.res.Rows, rows...)
	g.measure(rows)
}

func (g *grid) measure(rows [][]db.Cell) {
	for _, row := range rows {
		for i, c := range row {
			if g.widths[i] >= maxColW {
				continue
			}
			text := c.Text
			if c.Null {
				text = "NULL"
			}
			g.widths[i] = max(g.widths[i], width(text))
		}
	}
}

// width is the column width that a value needs.
func width(s string) int {
	return max(min(widths.StringWidth(cleanCell(head(s, maxColW))), maxColW), 1)
}

// Selected returns the row and the column of the cursor.
func (g *grid) Selected() (row, col int) { return g.row, g.col }

func (g *grid) key(k string, page int) {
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
		g.row = len(g.res.Rows) - 1
	case "left":
		g.col--
	case "right":
		g.col++
	case "home":
		g.col = 0
	case "end":
		g.col = len(g.res.Columns) - 1
	}
	g.row = max(min(g.row, len(g.res.Rows)-1), 0)
	g.col = max(min(g.col, len(g.res.Columns)-1), 0)
}

// View draws the header and the rows in h lines of exactly w columns.
func (g *grid) View(w, h int) string {
	if h <= 0 {
		return ""
	}
	lines := make([]string, 0, h)
	// Keep the cursor visible.
	rows := max(h-1, 1)
	g.top = max(min(g.top, g.row, len(g.res.Rows)-rows), g.row-rows+1, 0)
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

	// line draws one row. value gives the text and the style of column i.
	line := func(value func(i int) (string, string)) string {
		var b strings.Builder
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
			text, style := value(i)
			if style == "" {
				b.WriteString(fit(text, cw))
			} else {
				b.WriteString(style + fit(text, cw) + reset)
			}
			used += cw
		}
		b.WriteString(strings.Repeat(" ", max(w-used, 0)))
		return b.String()
	}

	if len(g.res.Columns) > 0 {
		lines = append(lines, line(func(i int) (string, string) { return g.res.Columns[i], bold }))
	}
	for r := g.top; r < len(g.res.Rows) && len(lines) < h; r++ {
		lines = append(lines, line(func(i int) (string, string) {
			c := g.res.Rows[r][i]
			text, style := c.Text, ""
			if c.Null {
				text, style = "NULL", dim
			}
			if r == g.row && i == g.col {
				style += reverse
			}
			return text, style
		}))
	}
	if len(g.res.Columns) > 0 && len(g.res.Rows) == 0 && len(lines) < h {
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
	ctx           context.Context
	cancel        context.CancelFunc
}

type pageMsg struct {
	conn   string
	req    int
	table  db.Table
	result db.Result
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
		return pageMsg{conn, req, t, d.Browse(ctx, t, offset, pageSize)}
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
		return
	}
	v.t = m.table
	v.done = len(m.result.Rows) < pageSize
	if len(s.grid.res.Rows) == 0 {
		s.grid.SetResult(m.result)
	} else {
		s.grid.add(m.result.Rows)
	}
}

// resultsKey moves in the grid. A move to the last row loads the next page.
// enter loads again after an error. "[" and "]" go to another result, and esc
// cancels the run.
func (a *App) resultsKey(k string) tea.Cmd {
	s := a.view()
	v := &s.table
	switch k {
	case "esc":
		return a.cancelRun()
	case "[":
		a.step(s, -1)
	case "]":
		a.step(s, 1)
	}
	_, _, _, _, _, resultsH := a.layout()
	page := resultsH - 3
	if v.name == "" {
		page-- // the line with the SQL
	}
	s.grid.key(k, page)
	if v.name == "" {
		return nil
	}
	last := s.grid.row >= len(s.grid.res.Rows)-1
	switch k {
	case "down", "pgdown", "ctrl+end":
		if last && !v.done && len(s.grid.res.Rows) > 0 {
			return a.loadPage(a.current())
		}
	case "enter":
		if v.err != "" {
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
		return wrap("Press enter on a table to see its rows", w, h)
	}
	var message []string
	if v.err != "" {
		message = wrap(v.err+"\nPress enter to try again", w, min(h, 4))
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
