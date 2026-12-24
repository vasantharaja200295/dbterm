package ui

import (
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
)

// schemaPanel is the tree of one connection.
type schemaPanel struct {
	list
	req             int
	loading, loaded bool
	err             string
	tables          []db.Table              // names only
	toggled         map[string]bool         // nodes that are not in the default state
	details         map[string]*tableDetail // by node key
	mongo           bool                    // the tree has databases with collections
}

type tableDetail struct {
	req     int
	loading bool
	table   db.Table
	err     string
}

// node is one row of the tree. key is "" for a row that does not open.
type node struct {
	depth     int
	text, key string
	open      bool
	table     *db.Table // set for a table or a view
	kind      nodeKind
}

type nodeKind int

const (
	nodeGroup nodeKind = iota
	nodeSchema
	nodeTable
	nodeView
	nodeColumn
	nodeKey
	nodeIndex
	nodeLink
	nodeText
)

// icon returns the picture of the node with its color.
func (n node) icon() string {
	switch n.kind {
	case nodeGroup:
		return paint(th.folder, icons.group)
	case nodeSchema:
		return paint(th.accent, icons.schema)
	case nodeTable:
		return paint(th.table, icons.table)
	case nodeView:
		return paint(th.view, icons.view)
	case nodeColumn:
		return paint(th.column, icons.column)
	case nodeKey:
		return paint(th.key, icons.key)
	case nodeIndex:
		return paint(th.warn, icons.index)
	case nodeLink:
		return paint(th.accent, icons.link)
	}
	return ""
}

type tablesMsg struct {
	conn   string
	req    int
	tables []db.Table
	err    error
}

type detailMsg struct {
	conn, key string
	req       int
	table     db.Table
	err       error
}

func (s *schemaPanel) rows() []node {
	var rows []node
	var schemas []string
	for _, t := range s.tables {
		if !slices.Contains(schemas, t.Schema) {
			schemas = append(schemas, t.Schema)
		}
	}
	// header adds a node that is open until the user closes it.
	header := func(depth int, text, key string, kind nodeKind) bool {
		open := !s.toggled[key]
		rows = append(rows, node{depth: depth, text: text, key: key, open: open, kind: kind})
		return open
	}
	for _, schema := range schemas {
		if s.mongo {
			if !header(0, schema, "s\x00"+schema, nodeSchema) {
				continue
			}
			for i := range s.tables {
				t := &s.tables[i]
				if t.Schema != schema || t.Name == "" {
					continue
				}
				kind, text := nodeTable, t.Name
				if t.View {
					kind = nodeView
				}
				if t.Rows >= 0 {
					text += "  " + shortCount(t.Rows)
				}
				key := tableKey(*t)
				rows = append(rows, node{1, text, key, s.toggled[key], t, kind})
				if s.toggled[key] {
					rows = append(rows, s.detailRows(2, key)...)
				}
			}
			continue
		}
		depth := 0
		if schema != "" { // only PostgreSQL has a schema level
			if !header(0, schema, "s\x00"+schema, nodeSchema) {
				continue
			}
			depth = 1
		}
		for _, view := range []bool{false, true} {
			var group []int
			for i, t := range s.tables {
				if t.Schema == schema && t.View == view {
					group = append(group, i)
				}
			}
			label, kind := "tables", nodeTable
			if view {
				label, kind = "views", nodeView
			}
			if len(group) == 0 || !header(depth, label, "g\x00"+schema+"\x00"+label, nodeGroup) {
				continue
			}
			for _, i := range group {
				t := &s.tables[i]
				key := tableKey(*t)
				open := s.toggled[key]
				rows = append(rows, node{depth + 1, t.Name, key, open, t, kind})
				if open {
					rows = append(rows, s.detailRows(depth+2, key)...)
				}
			}
		}
	}
	return rows
}

func (s *schemaPanel) detailRows(depth int, key string) []node {
	var rows []node
	add := func(depth int, text string, kind nodeKind) {
		rows = append(rows, node{depth: depth, text: text, kind: kind})
	}
	d := s.details[key]
	if s.mongo && d != nil && !d.loading && d.err == "" && len(d.table.Columns) == 0 {
		add(depth, "No fields yet: press a to add a document", nodeText)
	}
	switch {
	case d == nil || d.loading:
		add(depth, "Loading…", nodeText)
		return rows
	case d.err != "":
		add(depth, d.err, nodeText)
		return rows
	}
	names := func(columns []string) string { return "(" + strings.Join(columns, ", ") + ")" }
	for _, c := range d.table.Columns {
		text, kind := c.Name+" "+c.Type, nodeColumn
		if c.PK > 0 {
			text, kind = text+" pk", nodeKey
		}
		if !c.Nullable && !s.mongo {
			text += " not null"
		}
		add(depth, text, kind)
	}
	if len(d.table.Indexes) > 0 {
		add(depth, "indexes", nodeText)
		for _, i := range d.table.Indexes {
			text := i.Name + " " + names(i.Columns)
			if i.Unique {
				text += " unique"
			}
			add(depth+1, text, nodeIndex)
		}
	}
	if len(d.table.ForeignKeys) > 0 {
		add(depth, "foreign keys", nodeText)
		for _, f := range d.table.ForeignKeys {
			add(depth+1, names(f.Columns)+" → "+f.RefTable+" "+names(f.RefColumns), nodeLink)
		}
	}
	return rows
}

// loadTables reads the table names. The connection must be open. An old tree
// stays on the screen until the new one is there.
func (a *App) loadTables(conn string) tea.Cmd {
	s := &a.conns[conn].schema
	d, ctx, req := a.conns[conn].source(), a.ctx, a.next()
	s.req, s.loading, s.err = req, true, ""
	return func() tea.Msg {
		tables, err := d.Tables(ctx)
		return tablesMsg{conn, req, tables, err}
	}
}

func (a *App) tablesLoaded(m tablesMsg) tea.Cmd {
	c := a.conns[m.conn]
	if c == nil || m.req != c.schema.req {
		return nil
	}
	s := &c.schema
	s.loading = false
	if m.err != nil {
		s.err, s.loaded = m.err.Error(), false
		return nil
	}
	// The cursor stays at its distance from the node with a key above it. If
	// that node is gone, the cursor goes to the header above it, and never to a
	// different table.
	before, at := s.rows(), 0
	for i := range min(s.cursor+1, len(before)) {
		if before[i].key != "" {
			at = i
		}
	}
	if s.mongo = c.mg != nil; s.mongo && !s.loaded {
		a.closeDatabases(s, m.tables, c.mg.Home())
	}
	s.tables, s.loaded = m.tables, true
	rows := s.rows()
	if at < len(before) {
		i := indexKey(rows, before[at].key)
		if i >= 0 {
			s.cursor += i - at
		} else {
			for i < 0 && at > 0 {
				if at--; before[at].key != "" && before[at].table == nil {
					i = indexKey(rows, before[at].key)
				}
			}
			s.cursor = max(i, 0) // the first row is a header
		}
	}
	// The columns of the open tables can be old. Closed tables load again when
	// the user opens them.
	old := s.details
	s.details = map[string]*tableDetail{}
	var cmds []tea.Cmd
	for _, t := range s.tables {
		key := tableKey(t)
		if !s.toggled[key] {
			continue
		}
		cmds = append(cmds, a.loadDetail(m.conn, key, t.Schema, t.Name))
		if d := old[key]; d != nil && !d.loading && d.err == "" {
			s.details[key].table, s.details[key].loading = d.table, false
		}
	}
	return tea.Batch(cmds...)
}

func tableKey(t db.Table) string { return "t\x00" + t.Schema + "\x00" + t.Name }

func indexKey(rows []node, key string) int {
	return slices.IndexFunc(rows, func(n node) bool { return n.key == key })
}

func (a *App) loadDetail(conn, key, schema, name string) tea.Cmd {
	s := &a.conns[conn].schema
	if d := s.details[key]; d != nil && (d.loading || d.err == "") {
		return nil
	}
	if s.details == nil {
		s.details = map[string]*tableDetail{}
	}
	d, ctx, req := a.conns[conn].source(), a.ctx, a.next()
	s.details[key] = &tableDetail{req: req, loading: true}
	return func() tea.Msg {
		t, err := d.Table(ctx, schema, name)
		return detailMsg{conn, key, req, t, err}
	}
}

func (a *App) detailLoaded(m detailMsg) {
	c := a.conns[m.conn]
	if c == nil {
		return
	}
	s := &c.schema
	d := s.details[m.key]
	if d == nil || d.req != m.req {
		return
	}
	before, first := s.rows(), d.loading
	d.loading, d.table = false, m.table
	if m.err != nil {
		d.err = m.err.Error()
	}
	after := s.rows()
	at := indexKey(before, m.key)
	if at < 0 || s.cursor <= at {
		return
	}
	// The new rows replace the old rows. The cursor stays on its node, or goes
	// to the table if that node is gone.
	end := at + 1
	for end < len(before) && before[end].depth > before[at].depth {
		end++
	}
	more := len(after) - len(before)
	if s.cursor >= end {
		s.cursor += more
		return
	}
	if end+more == at+1 { // no detail rows, for example a table without columns
		s.cursor = at
		return
	}
	if first { // the first column takes the place of "Loading…"
		return
	}
	text := before[s.cursor].text
	s.cursor = at + 1 + slices.IndexFunc(after[at+1:end+more], func(n node) bool { return n.text == text })
}

// schemaKey handles the keys of the panel. enter connects, opens a group or
// shows the rows of a table. right and left open and close a node. f5 loads the
// tree again.
func (a *App) schemaKey(k string) tea.Cmd {
	name := a.current()
	if k == "f5" {
		switch c := a.view(); {
		case c.schema.loading:
			return nil
		case c.source() == nil:
			a.msg = "The connection is not open"
			return nil
		}
		return a.loadTables(name)
	}
	if name == "" {
		if k == "enter" {
			a.askConn()
		}
		return nil
	}
	s := &a.view().schema
	if !s.loaded {
		if k == "i" {
			a.showDetails(name)
		}
		if k != "enter" {
			return nil
		}
		if s.loading {
			// The user wants the connection now, so the app can ask.
			a.view().quiet, a.view().input = false, a.inputs
			return nil
		}
		d, cmd := a.conn(name)
		if d != nil {
			return a.loadTables(name)
		}
		return cmd
	}
	rows := s.rows()
	s.key(k, len(rows), a.areas().schema.h)
	if len(rows) == 0 {
		cmd, _ := a.mongoKey(name, "", nil, k)
		return cmd
	}
	n := rows[s.cursor]
	if k == "m" {
		return a.openDiagram(name, rows, s.cursor)
	}
	if s.mongo {
		if cmd, done := a.mongoSchemaKey(name, k, rows, s.cursor); done {
			return cmd
		}
	}
	toggle := func() {
		if s.toggled == nil {
			s.toggled = map[string]bool{}
		}
		s.toggled[n.key] = !s.toggled[n.key]
	}
	switch {
	case k == "enter" && n.table != nil:
		return a.askLost(name, "Open "+head(n.table.Name, 30), func() tea.Cmd {
			return a.openTable(name, n.table.Schema, n.table.Name)
		})
	case k == "i" && n.table != nil:
		return a.askStructure(name, n.table.Schema, n.table.Name)
	case k == "enter" && n.key != "":
		toggle()
	case k == "right" && n.key != "":
		if !n.open {
			toggle()
		}
		if n.table != nil {
			return a.loadDetail(name, n.key, n.table.Schema, n.table.Name)
		}
	case k == "left" && n.open:
		toggle()
	case k == "left": // go to the parent
		for i := s.cursor - 1; i >= 0; i-- {
			if rows[i].depth < n.depth {
				s.cursor = i
				break
			}
		}
	}
	return nil
}

func (c shownConn) schemaView(w, h int, focused bool) []string {
	s := &c.state.schema
	switch {
	case c.err != nil:
		return wrap(c.err.Error(), w, h)
	case c.Name == "":
		return wrap("No connection.\nClick, or press ctrl+t.", w, h)
	case s.err != "":
		next := "\nClick or press enter to try again."
		if c.state.failed != nil {
			next += "\nPress i for details."
		}
		return wrap(s.err+next, w, h)
	case c.state.opening:
		return wrap("Connecting…", w, h)
	case s.loading && !s.loaded:
		return wrap("Loading…", w, h)
	case c.state.locked:
		return wrap("Password needed.\nClick or press enter.", w, h)
	case !s.loaded:
		return wrap("Not connected.\nClick or press enter.", w, h)
	case len(s.tables) == 0 && c.state.db != nil && c.state.db.TxOpen():
		return wrap("No tables.\nA transaction is open. New tables show after COMMIT.", w, h)
	case len(s.tables) == 0 && s.mongo:
		return wrap("No databases yet.\nPress N to make one.", w, h)
	case len(s.tables) == 0:
		return wrap("No tables", w, h)
	}
	rows := s.rows()
	return s.view(len(rows), w, h, focused, func(i int) string {
		n := rows[i]
		mark := "  "
		if n.key != "" {
			mark = marker(n.open)
		}
		return strings.Repeat("  ", n.depth) + mark + n.icon() + safe(n.text, w)
	})
}

// structureMsg is the answer for the structure of a table.
type structureMsg struct {
	conn  string
	state *connState
	input int // App.inputs at the key
	table db.Table
	err   error
}

// askStructure handles i: it reads the table, and then shows its structure.
func (a *App) askStructure(conn, schema, name string) tea.Cmd {
	s := a.conns[conn]
	if s == nil || s.source() == nil {
		return nil
	}
	d, ctx, input := s.source(), a.ctx, a.inputs
	return func() tea.Msg {
		t, err := d.Table(ctx, schema, name)
		return structureMsg{conn, s, input, t, err}
	}
}

func (a *App) showStructure(m structureMsg) {
	// The next key must not go to a dialog that the user did not see.
	if m.input != a.inputs || a.dialog != nil || a.conns[m.conn] != m.state {
		a.note("The structure did not open. Press i again.")
		return
	}
	if m.err != nil {
		a.note("Cannot read the structure of " + cleanCell(head(m.table.Name, 30)) + ": " + m.err.Error())
		return
	}
	c, _ := a.lookup(m.conn)
	kind := "Table: "
	if m.table.View {
		kind = "View: "
	}
	line := func(s string) string { return cut(cleanCell(head(s, a.width)), wideWidth(a.width)-4) }
	a.dialog = &dialog{title: "Structure of " + qualified(m.table),
		question: line("Connection: "+m.conn+" ("+c.Driver+")") + "\n" + line(kind+qualified(m.table)),
		body:     &textView{text: structureText(m.table)}}
}

// structureText has one line for each column, index and foreign key.
func structureText(t db.Table) string {
	var b strings.Builder
	// A name from the database must not make a new line.
	list := func(names []string) string { return "(" + cleanCell(strings.Join(names, ", ")) + ")" }
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			lines = []string{"none"}
		}
		b.WriteString(title + "\n  " + strings.Join(lines, "\n  ") + "\n")
	}
	var columns, indexes, keys []string
	for _, c := range t.Columns {
		text := c.Name + "  " + c.Type
		if c.Nullable {
			text += ", null"
		} else {
			text += ", not null"
		}
		if c.Default != "" {
			text += ", default " + c.Default
		}
		if c.PK > 0 {
			text += ", key " + strconv.Itoa(c.PK)
		}
		columns = append(columns, cleanCell(text))
	}
	for _, i := range t.Indexes {
		text := cleanCell(i.Name) + " " + list(i.Columns)
		if i.Unique {
			text += " unique"
		}
		indexes = append(indexes, text)
	}
	for _, f := range t.ForeignKeys {
		text := list(f.Columns) + " → " + cleanCell(f.RefTable) + " " + list(f.RefColumns)
		if f.Name != "" { // SQLite has no names for foreign keys
			text = cleanCell(f.Name) + " " + text
		}
		keys = append(keys, text)
	}
	section("Columns", columns)
	section("Indexes", indexes)
	section("Foreign keys", keys)
	return strings.TrimSuffix(b.String(), "\n")
}
