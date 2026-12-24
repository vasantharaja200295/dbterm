package ui

import (
	"context"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
)

// dbsPane is the first tab of a MongoDB connection: all databases with their
// collections and sizes.
type dbsPane struct {
	conn          string
	tables        []dbRow
	grid          grid
	loaded, stale bool
	loading       bool
	err           string
	req           int
	cancel        context.CancelFunc
}

// dbRow is a collection with its numbers. stats is nil for a view.
type dbRow struct {
	table db.Table
	stats bson.D
}

func (a *App) openDatabases(conn string) tea.Cmd {
	p := &dbsPane{conn: conn}
	if !a.openPane(p) {
		return nil
	}
	return p.load(a)
}

func (p *dbsPane) name() string         { return p.conn }
func (p *dbsPane) of() (string, string) { return p.conn, "\x00databases" }
func (p *dbsPane) top(int) int          { return 1 }
func (p *dbsPane) input() *tab          { return nil }

func (p *dbsPane) title(*App) string {
	text := icons.schema + "Databases"
	if p.loaded {
		names := map[string]bool{}
		for _, r := range p.tables {
			names[r.table.Schema] = true
		}
		text += "  " + count(len(names), "database") + "  " + count(len(p.tables), "collection")
	}
	if p.loading {
		text += "  Loading…"
	}
	return text
}

func (p *dbsPane) close() {
	p.req++
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *dbsPane) moved(conn string) {
	p.close()
	p.conn, p.loaded, p.loading, p.stale = conn, false, false, false
}

func (p *dbsPane) connected(a *App) tea.Cmd { return p.load(a) }
func (p *dbsPane) changed(a *App) tea.Cmd   { p.stale = true; return nil }

func (p *dbsPane) look(a *App) tea.Cmd {
	if !p.stale {
		return nil
	}
	return p.load(a)
}

// statWorkers is the number of collections that the app asks for at one time.
const statWorkers = 6

func (p *dbsPane) load(a *App) tea.Cmd {
	p.close()
	p.stale = false
	s := a.conns[p.conn]
	if s == nil || s.mg == nil {
		_, cmd := a.conn(p.conn)
		return cmd
	}
	ctx, cancel := context.WithCancel(a.ctx)
	p.cancel, p.loading, p.err = cancel, true, ""
	req, mg := p.req, s.mg
	return work(func() func() tea.Cmd {
		tables, err := mg.Tables(ctx)
		rows := make([]dbRow, len(tables))
		var wg sync.WaitGroup
		slots := make(chan struct{}, statWorkers)
		for i, t := range tables {
			if rows[i].table = t; t.View {
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				rows[i].stats, _ = mg.Stats(ctx, t.Schema, t.Name) // without the right, the numbers stay empty
			})
		}
		wg.Wait()
		return func() tea.Cmd {
			if req != p.req {
				return nil
			}
			if p.loading = false; err != nil {
				p.err = shortError(db.Config{Driver: "mongodb"}, err).Error()
				return nil
			}
			p.show(rows)
			return nil
		}
	})
}

func (p *dbsPane) show(rows []dbRow) {
	p.tables, p.loaded = rows, true
	r := db.Result{Columns: []string{"Database", "Collection", "Type", "Documents", "Average", "Storage", "Indexes", "Index size"}}
	for _, t := range rows {
		cells := []db.Cell{{Text: t.table.Schema}, {Text: t.table.Name}, {Text: t.table.Kind}, {}, {}, {}, {}, {}}
		if t.stats != nil {
			cells[3].Text = groups(number(t.stats, "count"))
			cells[4].Text = bytesText(number(t.stats, "avgObjSize"))
			cells[5].Text = bytesText(number(t.stats, "storageSize"))
			cells[6].Text = groups(number(t.stats, "nindexes"))
			cells[7].Text = bytesText(number(t.stats, "totalIndexSize"))
		}
		r.Rows = append(r.Rows, cells)
	}
	row := p.grid.row
	p.grid.SetResult(r)
	p.grid.row = max(min(row, len(rows)-1), 0)
}

func (p *dbsPane) drawTop(a *App, r rect, _ bool) []string {
	s := &strip{a: a, x: r.x, y: r.y, w: r.w}
	s.add("", " ", nil)
	for _, b := range [][2]string{{"New database", "N"}, {"New collection", "n"}, {"Open shell", "s"}, {"Performance", "p"}, {"Diagram", "m"}, {"Refresh", "f5"}} {
		s.add(th.button, " "+b[0]+" ", func() tea.Cmd { a.focus = resultsID; return p.key(a, keyPress(b[1]), true) })
		s.add("", " ", nil)
	}
	return []string{s.end("", nil, 0)}
}

func (p *dbsPane) drawMain(a *App, r rect, _ bool) []string {
	s := a.conns[p.conn]
	switch {
	case p.err != "":
		return wrap(p.err+"\nPress f5 to try again.", r.w, r.h)
	case s == nil || s.mg == nil:
		text := "Not connected.\nClick or press enter."
		if s != nil && s.schema.err != "" {
			text = s.schema.err + "\nClick or press enter to try again."
		} else if s != nil && s.opening {
			text = "Connecting…"
		}
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.load(a) }, nil)
		return wrap(text, r.w, r.h)
	case !p.loaded:
		return wrap("Loading…", r.w, r.h)
	case len(p.tables) == 0:
		a.zone(r, func(int, int) tea.Cmd { a.focusOn(resultsID); return p.key(a, keyPress("N"), true) }, nil)
		return emptyView("This server has no databases yet. Click here, or press n, to make the first one", r.w, r.h)
	}
	a.gridZone(&p.grid, r, resultsID, func() tea.Cmd { return a.key(keyPress("enter")) })
	return strings.Split(p.grid.View(r.w, r.h), "\n")
}

func (p *dbsPane) hints(bool) []hint {
	return []hint{{"enter", "Open"}, {"N", "New database"}, {"n", "New collection"}, {"s", "Shell"}, {"i", "Info"}, {"D", "Drop"}, {"p", "Performance"}, {"m", "Diagram"}, {"f5", "Refresh"}, {"alt+0", "Home"}}
}

func (p *dbsPane) key(a *App, m tea.KeyPressMsg, _ bool) tea.Cmd {
	k := m.String()
	s := a.conns[p.conn]
	if k == "f5" || k == "ctrl+r" || s == nil || s.mg == nil {
		if k == "f5" || k == "ctrl+r" || k == "enter" {
			return p.load(a)
		}
		return nil
	}
	c, _ := a.lookup(p.conn)
	var at *db.Table
	database := ""
	if len(p.tables) > 0 {
		at = &p.tables[p.grid.row].table
		database = at.Schema
	}
	switch k {
	case "n", "N":
		if c.ReadOnly {
			a.msg = "The connection is read-only"
			return nil
		}
		if k == "N" {
			database = ""
		}
		a.askNewCollection(p.conn, database)
		return nil
	case "s":
		a.newTemp()
		return nil
	case "p":
		return a.openPerf(p.conn)
	}
	if at == nil {
		return nil
	}
	switch k {
	case "enter":
		return a.openColl(p.conn, at.Schema, at.Name, at.Kind)
	case "i":
		return a.mongoInfo(p.conn, at.Schema, at)
	case "m":
		return a.showDiagram(p.conn, at.Schema)
	case "y":
		a.msg = "Copied"
		return copyText(mdb.Text(at.Schema + "." + at.Name))
	case "D", "delete":
		if c.ReadOnly {
			a.msg = "The connection is read-only"
			return nil
		}
		a.askDrop(p.conn, at.Schema, at)
	default:
		p.grid.key(k, max(p.grid.page, 1))
	}
	return nil
}
