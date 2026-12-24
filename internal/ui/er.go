package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/diagram"
	"dbterm/internal/mdb"
	"dbterm/internal/workspace"
)

const (
	erFields  = 12 // the fields of a table before the user asks for all
	erWorkers = 3  // the pool of a database has 4 connections
)

// erPane shows the tables of a schema with their relations.
type erPane struct {
	conn, schema string
	mongo        bool
	names        []db.Table // the tables to read
	tables       []db.Table // with their fields
	d            *diagram.Diagram
	sel          int
	x, y         int // the first visible place
	all          bool
	loading      bool
	wait         bool
	err          string
	req          int
	cancel       context.CancelFunc
	seen         bool // the first draw put the selected table in view
	size         [2]int
}

// openDiagram handles m in the tree: it shows the schema of the row.
func (a *App) openDiagram(conn string, rows []node, at int) tea.Cmd {
	schema := ""
	for i := at; i >= 0; i-- {
		if rows[i].table != nil {
			schema = rows[i].table.Schema
			break
		}
		if rows[i].kind == nodeSchema {
			schema = rows[i].text
			break
		}
	}
	return a.showDiagram(conn, schema)
}

// diagramKey shows the diagram of the current connection, from each panel.
func (a *App) diagramKey() tea.Cmd {
	name := a.current()
	s := a.view()
	if s.source() == nil {
		a.msg = "Connect to a database first"
		return nil
	}
	if p := a.activeColl(); p != nil && p.conn == name {
		return a.showDiagram(name, p.database)
	}
	rows := s.schema.rows()
	if len(rows) == 0 {
		a.msg = "There are no tables yet"
		return nil
	}
	return a.openDiagram(name, rows, max(min(s.schema.cursor, len(rows)-1), 0))
}

func (a *App) showDiagram(conn, schema string) tea.Cmd {
	p := &erPane{conn: conn, schema: schema, mongo: a.conns[conn].mg != nil}
	if !a.openPane(p) {
		return nil
	}
	return p.load(a)
}

func (p *erPane) name() string {
	if p.schema == "" {
		return "Diagram"
	}
	return "Diagram " + p.schema
}
func (p *erPane) of() (string, string) { return p.conn, "\x00diagram\x00" + p.schema }
func (p *erPane) top(int) int          { return 1 }
func (p *erPane) input() *tab          { return nil }
func (p *erPane) changed(*App) tea.Cmd { return nil }
func (p *erPane) title(a *App) string {
	text := icons.schema + "Diagram"
	if p.d != nil {
		text += "  " + count(len(p.d.Boxes), p.word()) + "  " + count(len(p.d.Links), "relation")
	}
	if p.loading {
		text += "  Loading…"
	}
	return text
}

func (p *erPane) word() string {
	if p.mongo {
		return "collection"
	}
	return "table"
}

func (p *erPane) close() {
	p.req++
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *erPane) look(*App) tea.Cmd { return nil }

func (p *erPane) moved(conn string) {
	p.close()
	p.conn, p.d, p.loading, p.wait = conn, nil, false, true
}

func (p *erPane) connected(a *App) tea.Cmd {
	if p.wait {
		return p.load(a)
	}
	return nil
}

func (p *erPane) load(a *App) tea.Cmd {
	p.close()
	s := a.conns[p.conn]
	if s == nil || s.source() == nil {
		p.wait = true
		_, cmd := a.conn(p.conn)
		return cmd
	}
	ctx, cancel := context.WithCancel(a.ctx)
	p.cancel, p.loading, p.wait, p.err = cancel, true, false, ""
	req, src, mg := p.req, s.source(), s.mg
	return work(func() func() tea.Cmd {
		tables, err := readTables(ctx, src, mg, p.schema)
		return func() tea.Cmd {
			if req != p.req {
				return nil
			}
			if p.loading = false; err != nil {
				p.err = err.Error()
				return nil
			}
			p.tables = tables
			p.seen = false
			p.layout(a)
			for i, b := range p.d.Boxes { // start at the top left
				if first := p.d.Boxes[p.sel]; b.X < first.X || b.X == first.X && b.Y < first.Y {
					p.sel = i
				}
			}
			return nil
		}
	})
}

// readTables reads all tables of a schema with their keys. Views have none.
func readTables(ctx context.Context, src source, mg *mdb.Client, schema string) ([]db.Table, error) {
	all, err := src.Tables(ctx)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(t db.Table) bool { return t.View || t.Schema != schema || t.Name == "" })
	if mg != nil {
		return all, mg.Relations(ctx, all)
	}
	errs := make([]error, len(all))
	slots := make(chan struct{}, erWorkers)
	var wg sync.WaitGroup
	for i := range all {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if errs[i] = ctx.Err(); errs[i] == nil {
				all[i], errs[i] = src.Table(ctx, all[i].Schema, all[i].Name)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return all, nil
}

// relation is a line between two tables, by name.
type relation struct {
	from, field, to, toField string
	one                      bool // a row has one partner at each side
	many                     bool // the field is a list
}

// relations returns the foreign keys, with the changes of the user.
func (p *erPane) relations(a *App) []relation {
	var out []relation
	exists := func(name string) bool {
		return slices.ContainsFunc(p.tables, func(t db.Table) bool { return t.Name == name })
	}
	for _, t := range p.tables {
		for _, k := range t.ForeignKeys {
			to := k.RefTable
			if !exists(to) { // PostgreSQL adds the schema
				to = strings.TrimPrefix(to, p.schema+".")
			}
			if !exists(to) || len(k.Columns) == 0 {
				continue
			}
			r := relation{from: t.Name, field: k.Columns[0], to: to}
			if len(k.RefColumns) > 0 {
				r.toField = k.RefColumns[0]
			}
			r.one = slices.Equal(t.PrimaryKey(), k.Columns) || slices.ContainsFunc(t.Indexes, func(x db.Index) bool { return x.Unique && slices.Equal(x.Columns, k.Columns) })
			out = append(out, r)
		}
	}
	if a.store != nil {
		own, _ := a.store.Relations(p.conn, p.schema)
		for _, o := range own {
			out = slices.DeleteFunc(out, func(r relation) bool {
				return r.from == o.From && r.field == o.Field && r.to == o.To
			})
			if !o.Removed && exists(o.From) && exists(o.To) {
				out = append(out, relation{from: o.From, field: o.Field, to: o.To, toField: o.ToField})
			}
		}
	}
	for i := range out {
		for _, t := range p.tables {
			if t.Name != out[i].from {
				continue
			}
			for _, c := range t.Columns { // also a field of the documents in a list
				if strings.HasPrefix(c.Type, "array") && (c.Name == out[i].field || strings.HasPrefix(out[i].field, c.Name+".")) {
					out[i].many = true
				}
			}
		}
	}
	return out
}

// layout makes the diagram from the tables.
func (p *erPane) layout(a *App) {
	rs := p.relations(a)
	index := map[string]int{}
	var boxes []diagram.Box
	rows := make([]map[string]int, len(p.tables))
	for i, t := range p.tables {
		index[t.Name] = i
		linked := map[string]bool{}
		for _, r := range rs {
			if r.from == t.Name {
				linked[r.field] = true
			}
			if r.to == t.Name {
				linked[r.toField] = true
			}
		}
		b := diagram.Box{Title: cleanCell(t.Name)}
		rows[i] = map[string]int{}
		hidden := 0
		for _, c := range t.Columns {
			if !p.all && !linked[c.Name] && c.PK == 0 && len(b.Fields) >= erFields {
				hidden++
				continue
			}
			rows[i][c.Name] = len(b.Fields)
			b.Fields = append(b.Fields, diagram.Field{Name: cleanCell(c.Name), Type: cleanCell(c.Type), Key: c.PK > 0 || linked[c.Name]})
		}
		if hidden > 0 {
			b.Fields = append(b.Fields, diagram.Field{Name: "… " + count(hidden, "more field")})
		}
		boxes = append(boxes, b)
	}
	at := func(table int, field string) int {
		if row, ok := rows[table][field]; ok {
			return row
		}
		return -1 // the title
	}
	var links []diagram.Link
	for _, r := range rs {
		f, t := index[r.from], index[r.to]
		links = append(links, diagram.Link{From: f, FromField: at(f, r.field), To: t, ToField: at(t, r.toField), ManyFrom: !r.one, ManyTo: r.many})
	}
	p.d = diagram.Layout(boxes, links, widths.StringWidth)
	p.sel = max(min(p.sel, len(boxes)-1), 0)
}

// reveal moves the visible part so that the selected box is in it.
func (p *erPane) reveal(w, h int) {
	if p.d == nil || len(p.d.Boxes) == 0 {
		return
	}
	b := p.d.Boxes[p.sel]
	p.x = max(min(p.x, b.X-2), b.X+b.W+2-w, 0)
	if b.X-2 < p.x {
		p.x = max(b.X-2, 0)
	}
	p.y = max(min(p.y, b.Y-1), b.Y+b.H+1-h, 0)
	if b.Y-1 < p.y {
		p.y = max(b.Y-1, 0)
	}
	p.clamp()
}

func (p *erPane) clamp() {
	p.x = max(min(p.x, p.d.W-p.size[0]), 0)
	p.y = max(min(p.y, p.d.H-p.size[1]), 0)
}

func (p *erPane) drawTop(a *App, r rect, _ bool) []string {
	s := &strip{a: a, x: r.x, y: r.y, w: r.w}
	s.add("", " ", nil)
	fields := "All fields"
	if p.all {
		fields = "Fewer fields"
	}
	for _, b := range [][2]string{{fields, "f"}, {"Find", "/"}, {"Add relation", "a"}, {"Remove relation", "d"}, {"Save as SVG", "x"}} {
		s.add(th.button, " "+b[0]+" ", func() tea.Cmd { a.focus = resultsID; return p.key(a, keyPress(b[1]), true) })
		s.add("", " ", nil)
	}
	return []string{s.end("", nil, 0)}
}

func (p *erPane) drawMain(a *App, r rect, focused bool) []string {
	switch s := a.conns[p.conn]; {
	case p.err != "":
		return wrap(p.err+"\nPress f5 to try again.", r.w, r.h)
	case p.d == nil && (s == nil || s.source() == nil):
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.load(a) }, nil)
		return wrap("Not connected.\nClick or press f5.", r.w, r.h)
	case p.d == nil:
		return wrap("Loading…", r.w, r.h)
	case len(p.d.Boxes) == 0:
		return wrap("There are no "+p.word()+"s", r.w, r.h)
	}
	p.size = [2]int{r.w, r.h}
	if !p.seen {
		p.seen = true
		p.reveal(r.w, r.h)
	}
	p.clamp()
	a.zone(r, func(x, y int) tea.Cmd {
		a.focusOn(resultsID)
		x, y = x+p.x, y+p.y
		for i, b := range p.d.Boxes {
			if x >= b.X && x < b.X+b.W && y >= b.Y && y < b.Y+b.H {
				if p.sel = i; a.click.double {
					return p.key(a, keyPress("enter"), true)
				}
			}
		}
		at := a.click
		from := [2]int{p.x, p.y}
		a.drag = func(x, y int, _ bool) {
			p.x, p.y = from[0]+at.x-x, from[1]+at.y-y
			p.clamp()
		}
		return nil
	}, func(by int) tea.Cmd { p.y += by; p.clamp(); return nil })

	// The boxes that are visible, from the left.
	var visible []int
	for i, b := range p.d.Boxes {
		if b.X < p.x+r.w && b.X+b.W > p.x && b.Y < p.y+r.h && b.Y+b.H > p.y {
			visible = append(visible, i)
		}
	}
	slices.SortFunc(visible, func(i, j int) int { return p.d.Boxes[i].X - p.d.Boxes[j].X })
	ends := map[int][2]map[int]bool{}
	for _, i := range visible {
		l, r := p.d.Ends(i)
		ends[i] = [2]map[int]bool{l, r}
	}
	out := make([]string, 0, r.h)
	for y := p.y; y < p.y+r.h; y++ {
		var b strings.Builder
		at := p.x
		lines := func(to int) {
			last := ""
			p.d.Line(y, at, to, p.sel, func(r rune, on bool) {
				style := th.ok
				if on {
					style = th.warn + bold
				}
				if r != ' ' && style != last {
					b.WriteString(reset + style)
					last = style
				}
				b.WriteRune(r)
			})
			b.WriteString(reset)
			at = to
		}
		for _, i := range visible {
			box := p.d.Boxes[i]
			if y < box.Y || y >= box.Y+box.H {
				continue
			}
			if box.X > at {
				lines(min(box.X, p.x+r.w))
			}
			row := p.boxRow(i, y-box.Y, ends[i])
			if skip := at - box.X; skip > 0 {
				row = skipStyled(row, skip)
			}
			b.WriteString(row + reset)
			at = box.X + box.W
		}
		if at < p.x+r.w {
			lines(p.x + r.w)
		}
		line, _ := fitStyled(b.String(), r.w)
		out = append(out, line+reset)
	}
	return out
}

// boxRow draws one row of a table.
func (p *erPane) boxRow(i, row int, ends [2]map[int]bool) string {
	b := p.d.Boxes[i]
	border := th.border
	if i == p.sel {
		border = th.accent
	}
	switch row {
	case 0:
		title := " " + cut(b.Title, b.W-6) + " "
		style := th.table
		if i == p.sel {
			style = th.accent
		}
		return border + "╭─" + reset + paint(style+bold, title) + border + strings.Repeat("─", max(b.W-3-widths.StringWidth(title), 0)) + "╮" + reset
	case b.H - 1:
		return border + "╰" + strings.Repeat("─", b.W-2) + "╯" + reset
	}
	f := b.Fields[row-1]
	name := ""
	if f.Key {
		name = th.key
	}
	left, right := "│", "│"
	if ends[0][row] {
		left = "┤"
	}
	if ends[1][row] {
		right = "├"
	}
	typeW := b.W - b.NameW - 5
	if f.Type == "" {
		return border + left + reset + " " + paint(th.muted, fit(f.Name, b.W-3)) + border + right + reset
	}
	return border + left + reset + " " + paint(name, fit(f.Name, b.NameW)) + " " + paint(th.muted, fit(f.Type, typeW+1)) + border + right + reset
}

func (p *erPane) hints(bool) []hint {
	return []hint{{"up", "Move"}, {"enter", "Open"}, {"f", "Fields"}, {"/", "Find"}, {"a", "Add relation"}, {"d", "Remove relation"}, {"x", "Save SVG"}, {"shift+up", "Scroll"}, {"f5", "Refresh"}}
}

func (p *erPane) key(a *App, m tea.KeyPressMsg, _ bool) tea.Cmd {
	k := m.String()
	if k == "f5" || k == "ctrl+r" {
		return p.load(a)
	}
	if p.d == nil || len(p.d.Boxes) == 0 {
		if k == "enter" {
			return p.load(a)
		}
		return nil
	}
	switch k {
	case "up", "down", "left", "right":
		p.move(k)
		p.reveal(p.size[0], p.size[1])
	case "shift+up", "shift+down", "shift+left", "shift+right":
		by := map[string][2]int{"shift+up": {0, -3}, "shift+down": {0, 3}, "shift+left": {-6, 0}, "shift+right": {6, 0}}[k]
		p.x, p.y = p.x+by[0], p.y+by[1]
		p.clamp()
	case "pgup", "pgdown":
		by := p.size[1]
		if k == "pgup" {
			by = -by
		}
		p.y += by
		p.clamp()
	case "home":
		p.x, p.y = 0, 0
	case "f":
		p.all = !p.all
		p.layout(a)
		p.reveal(p.size[0], p.size[1])
	case "enter":
		t := p.tables[p.sel]
		if p.mongo {
			return a.openColl(p.conn, t.Schema, t.Name, t.Kind)
		}
		a.dialog = &dialog{title: "Structure of " + qualified(t), question: "Connection: " + p.conn, body: &textView{text: structureText(t)}}
	case "/":
		p.find(a)
	case "a":
		p.askRelation(a)
	case "d":
		p.askRemove(a)
	case "x", "ctrl+s":
		p.askSVG(a)
	}
	return nil
}

// move selects the nearest box in a direction.
func (p *erPane) move(k string) {
	b := p.d.Boxes[p.sel]
	best, least := p.sel, 1<<30
	for i, o := range p.d.Boxes {
		dx, dy := (o.X+o.W/2)-(b.X+b.W/2), 2*((o.Y+o.H/2)-(b.Y+b.H/2)) // a row is two times as high as a column is wide
		along, side := dy, dx
		switch k {
		case "up":
			along = -dy
		case "left":
			along, side = -dx, dy
		case "right":
			along, side = dx, dy
		}
		if i == p.sel || along <= 0 {
			continue
		}
		if side < 0 {
			side = -side
		}
		if far := along + 2*side; far < least {
			best, least = i, far
		}
	}
	p.sel = best
}

func (p *erPane) find(a *App) {
	d := &dialog{title: "Find a " + p.word(), question: "Type to filter:"}
	for _, t := range p.tables {
		d.items = append(d.items, cleanCell(t.Name))
		d.search = append(d.search, strings.ToLower(t.Name))
	}
	d.pick = func(i int) tea.Cmd { p.sel = i; p.reveal(p.size[0], p.size[1]); return nil }
	d.filter()
	a.dialog = d
}

// pickField asks for a field of a table.
func pickField(a *App, question string, t db.Table, done func(field string) tea.Cmd) {
	d := &dialog{title: "Add a relation", question: question}
	for _, c := range t.Columns {
		d.items = append(d.items, cleanCell(c.Name+"  "+c.Type))
		d.search = append(d.search, strings.ToLower(c.Name))
	}
	d.pick = func(i int) tea.Cmd { return done(t.Columns[i].Name) }
	d.filter()
	a.dialog = d
}

// askRelation adds a line. It is only in the diagram, not in the database.
func (p *erPane) askRelation(a *App) {
	if a.store == nil {
		a.note("There is no config folder, so the app cannot save a relation")
		return
	}
	from := p.tables[p.sel]
	pickField(a, "Field of "+cleanCell(from.Name)+":", from, func(field string) tea.Cmd {
		d := &dialog{title: "Add a relation", question: "To the " + p.word() + ":"}
		for _, t := range p.tables {
			d.items = append(d.items, cleanCell(t.Name))
			d.search = append(d.search, strings.ToLower(t.Name))
		}
		d.pick = func(i int) tea.Cmd {
			to := p.tables[i]
			pickField(a, "Field of "+cleanCell(to.Name)+":", to, func(toField string) tea.Cmd {
				p.save(a, workspace.Relation{Connection: p.conn, Schema: p.schema, From: from.Name, Field: field, To: to.Name, ToField: toField})
				return nil
			})
			return nil
		}
		d.filter()
		a.dialog = d
		return nil
	})
}

func (p *erPane) save(a *App, r workspace.Relation) {
	if err := a.store.SaveRelation(r); err != nil {
		a.note("Cannot save the relation: " + reason(err))
		return
	}
	p.layout(a)
	p.reveal(p.size[0], p.size[1])
	a.note("The diagram changed. The database did not change.")
}

func (p *erPane) askRemove(a *App) {
	name := p.tables[p.sel].Name
	rs := slices.DeleteFunc(p.relations(a), func(r relation) bool { return r.from != name && r.to != name })
	if len(rs) == 0 || a.store == nil {
		a.msg = "The selected " + p.word() + " has no relation"
		return
	}
	d := &dialog{title: "Remove a relation", question: "Only the diagram changes, not the database."}
	for _, r := range rs {
		d.items = append(d.items, cleanCell(r.from+"."+r.field+" → "+r.to+"."+r.toField))
	}
	d.pick = func(i int) tea.Cmd {
		r := rs[i]
		p.save(a, workspace.Relation{Connection: p.conn, Schema: p.schema, From: r.from, Field: r.field, To: r.to, ToField: r.toField, Removed: true})
		return nil
	}
	a.dialog = d
}

func (p *erPane) askSVG(a *App) {
	name := p.schema
	if name == "" {
		name = p.conn
	}
	a.askText("Save as SVG", "A browser opens this file.\nPath, from the workspace folder:", fileName(name)+".svg", func(value string) tea.Cmd {
		path := filepath.FromSlash(value)
		if value == "" {
			return nil
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.w.Root, path)
		}
		svg := p.d.SVG()
		save := func() tea.Cmd {
			err := workspace.Replace(path, 0o600, func(w io.Writer) error { _, err := io.WriteString(w, svg); return err })
			if err != nil {
				a.note("Cannot save the file: " + reason(err))
			} else {
				a.note("Saved " + cutLeft(cleanCell(path), max(a.width-30, 20)))
			}
			return nil
		}
		info, err := os.Lstat(path)
		switch {
		case err != nil:
			return save()
		case info.IsDir() || a.ownFile(path, info):
			a.note("Choose a different file name")
			return nil
		}
		a.ask("The file exists. Replace it?\n"+cutLeft(cleanCell(path), 70), save)
		return nil
	})
}
