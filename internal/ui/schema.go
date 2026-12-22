package ui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
)

// schemaPanel is the tree of one connection.
type schemaPanel struct {
	list
	conn            string
	req             int
	loading, loaded bool
	err             string
	tables          []db.Table              // names only
	toggled         map[string]bool         // nodes that are not in the default state
	details         map[string]*tableDetail // by node key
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
	header := func(depth int, text, key string) bool {
		open := !s.toggled[key]
		rows = append(rows, node{depth: depth, text: text, key: key, open: open})
		return open
	}
	for _, schema := range schemas {
		depth := 0
		if schema != "" { // only PostgreSQL has a schema level
			if !header(0, schema, "s\x00"+schema) {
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
			label := "tables"
			if view {
				label = "views"
			}
			if len(group) == 0 || !header(depth, label, "g\x00"+schema+"\x00"+label) {
				continue
			}
			for _, i := range group {
				t := &s.tables[i]
				key := "t\x00" + schema + "\x00" + t.Name
				open := s.toggled[key]
				rows = append(rows, node{depth + 1, t.Name, key, open, t})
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
	add := func(depth int, text string) { rows = append(rows, node{depth: depth, text: text}) }
	d := s.details[key]
	switch {
	case d == nil || d.loading:
		add(depth, "Loading…")
		return rows
	case d.err != "":
		add(depth, d.err)
		return rows
	}
	names := func(columns []string) string { return "(" + strings.Join(columns, ", ") + ")" }
	for _, c := range d.table.Columns {
		text := c.Name + " " + c.Type
		if c.PK > 0 {
			text += " pk"
		}
		if !c.Nullable {
			text += " not null"
		}
		add(depth, text)
	}
	if len(d.table.Indexes) > 0 {
		add(depth, "indexes")
		for _, i := range d.table.Indexes {
			text := i.Name + " " + names(i.Columns)
			if i.Unique {
				text += " unique"
			}
			add(depth+1, text)
		}
	}
	if len(d.table.ForeignKeys) > 0 {
		add(depth, "foreign keys")
		for _, f := range d.table.ForeignKeys {
			add(depth+1, names(f.Columns)+" → "+f.RefTable+" "+names(f.RefColumns))
		}
	}
	return rows
}

func (a *App) schemaConnected(name string, err error) tea.Cmd {
	if a.schema.conn != name {
		return nil
	}
	a.schema.loading = false
	if err != nil {
		a.schema.err = err.Error()
		return nil
	}
	return a.loadTables()
}

// loadTables reads the table names. The connection must be open.
func (a *App) loadTables() tea.Cmd {
	s := &a.schema
	d, ctx, name, req := a.conns[s.conn].db, a.ctx, s.conn, a.next()
	s.req, s.loading, s.err = req, true, ""
	return func() tea.Msg {
		tables, err := d.Tables(ctx)
		return tablesMsg{name, req, tables, err}
	}
}

func (a *App) tablesLoaded(m tablesMsg) {
	s := &a.schema
	if m.conn != s.conn || m.req != s.req {
		return
	}
	s.loading = false
	if m.err != nil {
		s.err = m.err.Error()
		return
	}
	s.tables, s.loaded = m.tables, true
}

func (a *App) loadDetail(key, schema, name string) tea.Cmd {
	s := &a.schema
	if d := s.details[key]; d != nil && (d.loading || d.err == "") {
		return nil
	}
	if s.details == nil {
		s.details = map[string]*tableDetail{}
	}
	d, ctx, conn, req := a.conns[s.conn].db, a.ctx, s.conn, a.next()
	s.details[key] = &tableDetail{req: req, loading: true}
	return func() tea.Msg {
		t, err := d.Table(ctx, schema, name)
		return detailMsg{conn, key, req, t, err}
	}
}

func (a *App) detailLoaded(m detailMsg) {
	d := a.schema.details[m.key]
	if m.conn != a.schema.conn || d == nil || d.req != m.req {
		return
	}
	// The new rows replace one row. The cursor stays on its node.
	s := &a.schema
	before := s.rows()
	at := slices.IndexFunc(before, func(n node) bool { return n.key == m.key })
	d.loading, d.table = false, m.table
	if m.err != nil {
		d.err = m.err.Error()
	}
	if at >= 0 && s.cursor > at+1 {
		s.cursor += len(s.rows()) - len(before)
	}
}

// schemaKey handles the keys of the panel. enter connects, opens a group or
// shows the rows of a table. right and left open and close a node.
func (a *App) schemaKey(k string) tea.Cmd {
	name := a.current()
	if name == "" {
		return nil
	}
	s := &a.schema
	if s.conn != name {
		*s = schemaPanel{conn: name}
	}
	if !s.loaded {
		if k != "enter" || s.loading {
			return nil
		}
		s.err = ""
		d, cmd := a.conn(name)
		if d != nil {
			return a.loadTables()
		}
		s.loading = true
		return cmd
	}
	rows := s.rows()
	_, _, schemaH, _, _, _ := a.layout()
	s.key(k, len(rows), schemaH-2)
	if len(rows) == 0 {
		return nil
	}
	n := rows[s.cursor]
	toggle := func() {
		if s.toggled == nil {
			s.toggled = map[string]bool{}
		}
		s.toggled[n.key] = !s.toggled[n.key]
	}
	switch {
	case k == "enter" && n.table != nil:
		return a.openTable(name, n.table.Schema, n.table.Name)
	case k == "enter" && n.key != "":
		toggle()
	case k == "right" && n.key != "":
		if !n.open {
			toggle()
		}
		if n.table != nil {
			return a.loadDetail(n.key, n.table.Schema, n.table.Name)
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

func (a *App) schemaTitle() string {
	c, ok := a.lookup(a.current())
	if !ok {
		return "Schema"
	}
	return "Schema " + c.Name + " (" + c.Driver + ")"
}

func (a *App) schemaView(w, h int) []string {
	s := &a.schema
	name := a.current()
	switch {
	case name == "":
		return wrap("No connection", w, h)
	case s.conn != name:
		return wrap("Press enter to connect", w, h)
	case s.err != "":
		return wrap(s.err+"\nPress enter to try again", w, h)
	case s.loading && a.conns[name] != nil && a.conns[name].db == nil:
		return wrap("Connecting…", w, h)
	case s.loading:
		return wrap("Loading…", w, h)
	case !s.loaded:
		return wrap("Press enter to connect", w, h)
	case len(s.tables) == 0:
		return wrap("No tables", w, h)
	}
	rows := s.rows()
	return s.view(len(rows), w, h, a.focus == schemaID, func(i int) string {
		n := rows[i]
		mark := "  "
		if n.key != "" {
			mark = marker(n.open)
		}
		return strings.Repeat("  ", n.depth) + mark + head(n.text, w)
	})
}
