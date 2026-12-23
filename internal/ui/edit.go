package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/atotto/clipboard"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const (
	moreText    = "Write or undo the changes to load more rows"
	writingText = "A write is active. Press alt+x to cancel it."
	unsetText   = "default" // a value of a new row that the database sets

	// ponytail: the text area breaks and draws all lines again after each key.
	// At these limits, one key takes 0.5 to 0.9 s for the size, and 0.2 s at
	// most for one line. A custom editor view removes the limits.
	maxCellEdit = 1 << 20
	maxCellLine = 16 << 10
)

// The clipboard. The tests replace it.
var readClip, writeClip = clipboard.ReadAll, clipboard.WriteAll

// copyText puts s in the clipboard, or asks the terminal to do it.
func copyText(s string) tea.Cmd {
	return func() tea.Msg {
		if writeClip(s) != nil {
			return tea.SetClipboard(s)()
		}
		return nil
	}
}

// step is one edit of the user.
type step struct {
	kind     db.ChangeKind // Update sets a cell, Insert adds a row, Delete removes a row
	row, col int
	cell     db.Cell
}

// pending has the changes of one result that are not in the database. The new
// rows come after the rows of the database.
type pending struct {
	table db.Table
	names []string    // the table column of each result column; nil until the rows are editable
	rows  [][]db.Cell // from the database

	steps []step
	// The result of the steps.
	set     map[int]map[int]db.Cell // the new values by row and column
	deleted map[int]bool            // rows of the database
	added   int                     // new rows

	unknown bool // a write of these changes can be saved
}

func (p *pending) count() int { return len(p.rows) + p.added }

// Set gives a cell a new value.
func (p *pending) Set(row, col int, c db.Cell) { p.do(step{db.Update, row, col, c}) }

// Add makes a new row at the end.
func (p *pending) Add() { p.do(step{kind: db.Insert}) }

// Delete marks a row for deletion, or removes a new row.
func (p *pending) Delete(row int) { p.do(step{kind: db.Delete, row: row}) }

// do adds a step. A result without known columns has no changes.
func (p *pending) do(s step) {
	if p.names == nil {
		return
	}
	p.steps = append(p.steps, s)
	p.apply(s)
}

// Undo takes back the last step.
func (p *pending) Undo() {
	if len(p.steps) == 0 {
		return
	}
	steps, unknown := p.steps[:len(p.steps)-1], p.unknown
	p.forget()
	for _, s := range steps {
		p.do(s)
	}
	p.unknown = unknown && len(steps) > 0
}

// forget removes all steps.
func (p *pending) forget() { *p = pending{table: p.table, names: p.names, rows: p.rows} }

func (p *pending) apply(s step) {
	if p.set == nil {
		p.set, p.deleted = map[int]map[int]db.Cell{}, map[int]bool{}
	}
	saved := s.row < len(p.rows)
	switch {
	case s.kind == db.Insert:
		p.added++
	case s.kind == db.Delete && saved:
		p.deleted[s.row] = true
	case s.kind == db.Delete: // the new rows after it move up
		p.added--
		for row := s.row; row < p.count(); row++ {
			p.set[row] = p.set[row+1]
		}
		delete(p.set, p.count())
	case saved && p.rows[s.row][s.col] == s.cell:
		delete(p.set[s.row], s.col)
	default:
		if p.set[s.row] == nil {
			p.set[s.row] = map[int]db.Cell{}
		}
		p.set[s.row][s.col] = s.cell
	}
}

// cell returns the value on the screen. A deleted row shows the old values.
// known is false if the user gave no value for a cell of a new row.
func (p *pending) cell(row, col int) (c db.Cell, known bool) {
	if c, ok := p.set[row][col]; ok && !p.deleted[row] {
		return c, true
	}
	if row < len(p.rows) {
		return p.rows[row][col], true
	}
	return db.Cell{}, false
}

// changed tells if the cell has a new value in a row of the database.
func (p *pending) changed(row, col int) bool {
	_, ok := p.set[row][col]
	return ok && row < len(p.rows) && !p.deleted[row]
}

// Count returns the number of changes. A row is one change.
func (p *pending) Count() int {
	n := len(p.deleted) + p.added
	for row, cells := range p.set {
		if row < len(p.rows) && len(cells) > 0 && !p.deleted[row] {
			n++
		}
	}
	return n
}

// Changes returns the deletes, then the updates, then the inserts. A new row
// can then have the unique value of a deleted row.
func (p *pending) Changes() []db.Change {
	cs, _ := p.list()
	return cs
}

// list returns the changes and the row of each of them.
func (p *pending) list() (cs []db.Change, at []int) {
	keys := p.table.PrimaryKey()
	add := func(c db.Change, row int) {
		if c.Kind != db.Insert {
			c.Key = map[string]db.Cell{}
			for i, name := range p.names {
				if slices.Contains(keys, name) {
					c.Key[name] = p.rows[row][i]
				}
			}
		}
		cs, at = append(cs, c), append(at, row)
	}
	for _, row := range slices.Sorted(maps.Keys(p.deleted)) {
		old := map[string]db.Cell{}
		for i, c := range p.rows[row] {
			if !c.Binary {
				old[p.names[i]] = c
			}
		}
		add(db.Change{Kind: db.Delete, Old: old}, row)
	}
	for _, row := range slices.Sorted(maps.Keys(p.set)) {
		if row >= len(p.rows) || len(p.set[row]) == 0 || p.deleted[row] {
			continue
		}
		c := db.Change{Kind: db.Update, Old: map[string]db.Cell{}, New: map[string]db.Cell{}}
		for i, v := range p.set[row] {
			c.Old[p.names[i]], c.New[p.names[i]] = p.rows[row][i], v
		}
		add(c, row)
	}
	for row := len(p.rows); row < p.count(); row++ {
		c := db.Change{Kind: db.Insert, New: map[string]db.Cell{}}
		for i, v := range p.set[row] {
			c.New[p.names[i]] = v
		}
		add(c, row)
	}
	return cs, at
}

// allow makes the rows editable, or tells why they are not. anyCase tells that
// the letter case of a column name does not count.
func (p *pending) allow(t db.Table, columns []string, anyCase bool) string {
	key := t.PrimaryKey()
	switch {
	case t.View:
		return fmt.Sprintf("%q is a view", t.Name)
	case len(key) == 0:
		return "the table has no primary key"
	}
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		i := slices.IndexFunc(t.Columns, func(c db.Column) bool { return c.Name == column })
		if i < 0 && anyCase {
			i = slices.IndexFunc(t.Columns, func(c db.Column) bool { return strings.EqualFold(c.Name, column) })
		}
		switch {
		case i < 0:
			return fmt.Sprintf("the column %q is not in the table", column)
		case slices.Contains(names, t.Columns[i].Name):
			return fmt.Sprintf("the column %q is in the result two times", column)
		}
		names = append(names, t.Columns[i].Name)
	}
	for _, name := range key {
		if !slices.Contains(names, name) {
			return "the result has no primary key"
		}
	}
	p.table, p.names = t, names
	return ""
}

// keyProblem tells why the app cannot find the row again, or returns "".
func (p *pending) keyProblem(row int) string {
	if row >= len(p.rows) {
		return ""
	}
	key := p.table.PrimaryKey()
	for i, c := range p.rows[row] {
		if !slices.Contains(key, p.names[i]) {
			continue
		}
		switch {
		case c.Binary:
			return fmt.Sprintf("the key column %q has binary data", p.names[i])
		case c.Null:
			return fmt.Sprintf("the key column %q is NULL", p.names[i])
		}
	}
	return ""
}

// tableAsk is an edit key that waits for the answer of SessionTable.
type tableAsk struct {
	key    string
	input  int // App.inputs at the key
	cancel context.CancelFunc
}

type tableMsg struct {
	conn  string
	state *connState
	table db.Table
	err   error
}

// activeWrite is a write of the row editor that did not end yet.
type activeWrite struct{ cancel context.CancelFunc }

// editKey handles the keys that change rows, and the preview.
func (a *App) editKey(k string) tea.Cmd {
	c := a.shown()
	s, p := c.state, &c.state.grid.pending
	switch {
	case k == "p" || k == "w":
		a.showChanges(c, k == "w")
		return nil
	case s.write != nil:
		a.msg = writingText
		return nil
	case s.table.loading: // the new rows would move
		a.msg = "Wait until the rows are loaded"
		return nil
	}
	s.grid.problem = ""
	if k != "u" && !c.ReadOnly && s.db != nil && s.db.TxOpen() {
		// Apply would refuse the changes, and a COMMIT would lose them.
		a.msg = "Not editable: commit or roll back the open transaction first"
		return nil
	}
	if k == "u" {
		if len(p.steps) == 0 {
			a.msg = "Nothing to undo"
			return nil
		}
		last := p.steps[len(p.steps)-1]
		p.Undo()
		if last.kind != db.Insert {
			s.grid.row, s.grid.col = last.row, last.col
		}
		s.grid.key("", 0)
		return nil
	}
	if p.names == nil {
		cmd, why := a.prepare(c, k)
		if why != "" {
			a.msg = "Not editable: " + why
		}
		if p.names == nil {
			return cmd
		}
	}
	a.edit(s, k)
	return nil
}

// prepare makes the rows editable, or tells why they are not. For a result of
// a run it asks the session first, and the answer does the key.
func (a *App) prepare(c shownConn, k string) (cmd tea.Cmd, why string) {
	s, res := c.state, &c.state.grid.res
	switch {
	case c.ReadOnly:
		return nil, "the connection is read-only"
	case s.table.name != "" && len(res.Columns) == 0 || s.table.name == "" && (s.run == nil || s.run.at < 0):
		return nil, "there is no result"
	case s.table.name != "":
		return nil, s.grid.pending.allow(s.table.t, res.Columns, false)
	case !s.run.done:
		return nil, "the query is still running"
	case res.Err != nil:
		return nil, "the statement has an error"
	case !res.HasRows:
		return nil, "the statement has no rows"
	}
	schema, name, ok := sqltext.EditableTable(s.db.Dialect(), res.SQL)
	if !ok {
		return nil, "the result is not from one table"
	}
	// A later statement can change what the name means.
	if !s.lastResult() {
		return nil, "run this SELECT alone"
	}
	if s.ask != nil { // the session has one question at a time, and the last key counts
		s.ask.key, s.ask.input = k, a.inputs
		return nil, ""
	}
	ctx, cancel := context.WithCancel(a.ctx)
	s.ask = &tableAsk{k, a.inputs, cancel}
	d, conn := s.db, c.Name
	return func() tea.Msg {
		defer cancel()
		t, err := d.SessionTable(ctx, schema, name)
		return tableMsg{conn, s, t, err}
	}, ""
}

// lastResult tells if the grid shows the last result of the last run.
func (s *connState) lastResult() bool {
	if s.table.name != "" || s.run == nil || !s.run.done {
		return false
	}
	_, total := s.run.bounds()
	return s.run.at == total-1
}

// tableReady keeps the answer of SessionTable for the result. It does the key
// only if the user did nothing after it.
func (a *App) tableReady(m tableMsg) {
	s := m.state
	ask := s.ask
	s.ask = nil
	// startRun waits for the answer, so the last result is the one of the question.
	if !s.lastResult() {
		return
	}
	why := ""
	if m.err != nil {
		why = m.err.Error()
	} else {
		why = s.grid.pending.allow(m.table, s.grid.res.Columns, s.db.Dialect() != sqltext.Postgres)
	}
	switch {
	case ask.input != a.inputs || a.dialog != nil || a.current() != m.conn:
	case why != "":
		a.note("Not editable: " + why)
	default:
		a.edit(s, ask.key)
	}
}

// edit does an edit key. The rows are editable.
func (a *App) edit(s *connState, k string) {
	g, p := &s.grid, &s.grid.pending
	if k == "a" {
		p.Add()
		g.row, g.col = p.count()-1, 0
		g.widen()
		return
	}
	if p.count() == 0 {
		a.note("No rows")
		return
	}
	if p.deleted[g.row] {
		a.note("The row is marked for deletion. Press u to undo.")
		return
	}
	if why := p.keyProblem(g.row); why != "" {
		a.note("Not editable: " + why)
		return
	}
	switch old, known := p.cell(g.row, g.col); {
	case k == "d":
		p.Delete(g.row)
		g.key("", 0)
	case k == "n":
		if !known || !old.Null {
			p.Set(g.row, g.col, db.Cell{Null: true})
			g.widen()
		}
	case old.Binary:
		a.note("Not editable: the cell has binary data")
	default:
		e, why := newCellEdit(old, known)
		if why != "" {
			a.note("Not editable: " + why)
			return
		}
		row, col := g.row, g.col
		e.accept = func(text string) {
			p.Set(row, col, db.Cell{Text: text})
			g.widen()
		}
		e.resize(a.width, a.height)
		a.dialog = &dialog{title: "Edit " + g.res.Columns[col], edit: e}
	}
}

// cellEdit is the editor of one cell.
type cellEdit struct {
	tab    *tab
	old    db.Cell
	known  bool              // false: the cell of a new row has no value yet
	accept func(text string) // runs only for a new value
	note   string
}

// newCellEdit returns the editor, or tells why it cannot keep the text exact.
func newCellEdit(old db.Cell, known bool) (*cellEdit, string) {
	switch {
	case len(old.Text) > maxCellEdit:
		return nil, "the value has more than 1 MB"
	case strings.Contains(old.Text, "\r"):
		return nil, "the value has CR line endings"
	case badText(old.Text): // also text that is not UTF-8
		return nil, "the value has a character that the editor cannot keep"
	case strings.Count(old.Text, "\n") >= maxLines:
		return nil, "the value has more than 10,000 lines"
	}
	for line := range strings.SplitSeq(old.Text, "\n") {
		if len(line) > maxCellLine {
			return nil, "the value has a line with more than 16 KB"
		}
	}
	t := newTab(&workspace.File{Text: old.Text})
	if t.Text() != old.Text {
		return nil, "the value has text that the editor cannot keep exact"
	}
	return &cellEdit{tab: t, old: old, known: known}, ""
}

// changed tells if the cell gets the text. An empty text replaces NULL only
// after an edit.
func (e *cellEdit) changed() bool {
	return e.tab.Text() != e.old.Text || (e.old.Null || !e.known) && len(e.tab.undo) > 0
}

func (e *cellEdit) oneLine() bool { return e.tab.ta.LineCount() == 1 }

func (a *App) cellKey(e *cellEdit, m tea.KeyPressMsg) (cmd tea.Cmd) {
	k := m.String()
	switch {
	case k == "esc" || k == "ctrl+q":
		a.dialog = nil
	case k == "ctrl+s" || k == "enter" && e.oneLine():
		a.dialog = nil
		if e.changed() {
			e.accept(e.tab.Text())
		}
	default:
		cmd, e.note = e.tab.key(m)
	}
	return cmd
}

func (e *cellEdit) resize(width, height int) { e.tab.resize(width-4, min(height-9, 12)) }

// view shows which value the cell gets, so that NULL and the empty string are
// always different.
func (e *cellEdit) view(w int) []string {
	state := ""
	switch changed := e.changed(); {
	case changed && e.tab.Text() == "":
		state = "The new value is an empty string"
	case changed:
		state = "New value"
	case !e.known:
		state = "The value is not set. The database uses its default."
	case e.old.Null:
		state = "The value is NULL. Type to replace it."
	case e.old.Text == "":
		state = "The value is an empty string"
	}
	help := "enter: accept   esc: cancel"
	if !e.oneLine() {
		help = "ctrl+s: accept   enter: new line   esc: cancel"
	}
	lines := append([]string{fit(state, w)}, e.tab.view(w, true)...)
	return append(lines, fit("", w), fit(e.note, w), dim+fit(help, w)+reset)
}

// showChanges shows the SQL of the changes. If ask is set, it asks for the
// write. The changes, the table and the database of the write are fixed here.
func (a *App) showChanges(c shownConn, ask bool) {
	s, p := c.state, &c.state.grid.pending
	cs, at := p.list()
	switch {
	case len(cs) == 0:
		a.msg = "There are no changes"
		return
	case ask && s.write != nil:
		a.msg = writingText
		return
	case ask && s.running():
		a.msg = busyText
		return
	}
	t, d := p.table, s.db
	var query sqltext.Statement
	if s.table.name == "" {
		query = sqltext.Statement{Text: s.grid.res.SQL, Line: s.grid.res.Line}
	}
	body := &textView{text: strings.Join(d.Preview(t, cs), ";\n") + ";"}
	if !ask {
		a.dialog = &dialog{title: "Preview", question: count(len(cs), "change"), body: body}
		return
	}
	table := t.Name
	if t.Schema != "" {
		table = t.Schema + "." + table
	}
	question := "Write " + count(len(cs), "change") + "?"
	if p.unknown {
		question = db.ErrCommitUnknown.Error() + ".\n" + question
	}
	// Each name has its own line, so it cannot hide the other one.
	line := func(name, value string) string { return "\n" + cut(name+cleanCell(head(value, a.width)), a.width-4) }
	question += line("Connection: ", c.Name+" ("+c.Driver+")") + line("Table: ", table)
	a.dialog = &dialog{title: "Write", question: question, body: body, act: func() tea.Cmd {
		ctx, cancel := context.WithCancel(a.ctx)
		s.write = &activeWrite{cancel}
		s.grid.problem = ""
		a.writes.Add(1) // a quit waits for the end
		return func() tea.Msg {
			defer a.writes.Done()
			defer cancel()
			return appliedMsg{c.Name, s, at, query, d.Apply(ctx, t, cs)}
		}
	}}
}

// appliedMsg is the end of a write.
type appliedMsg struct {
	conn  string
	state *connState
	rows  []int             // the row of each change
	query sqltext.Statement // the SELECT of the result, or empty for a table
	err   error
}

// applied handles the end of a write. It can come after a workspace switch.
func (a *App) applied(m appliedMsg) tea.Cmd {
	s, g := m.state, &m.state.grid
	s.write = nil
	here, where := a.conns[m.conn] == s, ""
	if !here || m.conn != a.current() {
		where = m.conn + ": "
	}
	var conflict db.ConflictError
	switch {
	case m.err == nil:
		a.note(where + count(len(m.rows), "change") + " saved")
		if !here {
			return nil
		}
		return a.showSaved(m.conn, m.query)
	case errors.Is(m.err, db.ErrCommitUnknown): // before all other errors
		g.pending.unknown = true
		g.problem = m.err.Error()
	case errors.As(m.err, &conflict):
		g.row = m.rows[conflict.Index]
		g.problem = "No change is saved. Conflict: " + conflict.Reason
	case errors.Is(m.err, context.Canceled):
		g.problem = "Cancelled. No change is saved."
	default:
		g.problem = "No change is saved. " + m.err.Error()
	}
	if where != "" { // the panel does not show it
		a.note(where + g.problem)
	}
	return nil
}

// showSaved loads the rows again after a write, because the database can store
// a different value than the text. The cursor stays near its place. query is
// the SELECT from the time of the question, or empty for a table.
func (a *App) showSaved(conn string, query sqltext.Statement) tea.Cmd {
	s := a.conns[conn]
	g := &s.grid
	back := place{g.row, g.col, g.top, g.left}
	if query.Text == "" {
		s.table.back, s.table.want = back, len(g.res.Rows)
		g.SetResult(db.Result{})
		return a.loadPage(conn)
	}
	r := newRun(runPlan{Conn: conn, Statements: []sqltext.Statement{query}})
	r.file, r.again, r.back = "the SELECT", true, back
	g.SetResult(db.Result{}) // the changes are saved
	return a.startRun(r)
}

// lost tells which changes of the connection an action loses, or returns "".
func (a *App) lost(conn string) string {
	s := a.conns[conn]
	if s == nil || s.grid.pending.Count() == 0 {
		return ""
	}
	p := &s.grid.pending
	return fmt.Sprintf("%s in %s on %s will be lost.", count(p.Count(), "change"), cleanCell(head(p.table.Name, 30)), cleanCell(head(conn, 30)))
}

// askLost does the action, or asks first if it loses changes. An active write
// stops the action.
func (a *App) askLost(conn, action string, act func() tea.Cmd) tea.Cmd {
	s := a.conns[conn]
	if s != nil && s.write != nil {
		a.note(writingText)
		return nil
	}
	lost := a.lost(conn)
	if lost == "" {
		return act()
	}
	a.ask(cleanCell(action)+"? "+lost, func() tea.Cmd {
		if a.conns[conn] != s { // the connection is gone
			return nil
		}
		return act()
	})
	return nil
}

// copyCell copies the exact value.
func (a *App) copyCell(g *grid) tea.Cmd {
	if g.empty() {
		return nil
	}
	switch c, known := g.pending.cell(g.row, g.col); {
	case !known:
		a.msg = "The cell has no value yet. The clipboard did not change."
	case c.Null:
		a.msg = "The cell is NULL. The clipboard did not change."
	case c.Binary:
		return copyText(hexText(c))
	default:
		return copyText(c.Text)
	}
	return nil
}

func hexText(c db.Cell) string { return fmt.Sprintf("0x%X", c.Raw) }

// viewCell shows the full value.
func (a *App) viewCell(g *grid) {
	if g.empty() {
		return
	}
	c, known := g.pending.cell(g.row, g.col)
	text, what := c.Text, ""
	switch {
	case !known:
		what = "Not set. The database uses its default."
	case c.Null:
		what = "NULL"
	case c.Binary:
		text, what = hexText(c), fmt.Sprintf("Binary data, %s", count(len(c.Raw), "byte"))
	case text == "":
		what = "Empty string"
	default:
		what = count(utf8.RuneCountInString(text), "character") + ", " + count(strings.Count(text, "\n")+1, "line")
	}
	a.dialog = &dialog{title: g.res.Columns[g.col], question: what, body: &textView{text: text}}
}
