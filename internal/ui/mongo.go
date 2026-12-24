package ui

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"go.mongodb.org/mongo-driver/v2/bson"

	"dbterm/internal/db"
	"dbterm/internal/mdb"
)

var mongoHints = []hint{{"enter", "Documents"}, {"a", "Add document"}, {"n", "New collection"}, {"N", "New database"}, {"m", "Diagram"}, {"D", "Drop"}, {"R", "Rename"}, {"i", "Info"}, {"b", "All databases"}, {"P", "Performance"},
	{"f5", "Refresh"}, {"f9", "Disconnect"}, {"ctrl+t", "Connections"}, {"ctrl+b", "Hide"}}

// openedDatabases is the number of databases that the tree opens by itself.
const openedDatabases = 3

// closeDatabases closes the nodes of a long tree, except the database of the
// connection.
func (a *App) closeDatabases(s *schemaPanel, tables []db.Table, home string) {
	seen := map[string]bool{}
	for _, t := range tables {
		seen[t.Schema] = true
	}
	if len(seen) <= openedDatabases {
		return
	}
	if s.toggled == nil {
		s.toggled = map[string]bool{}
	}
	for name := range seen {
		s.toggled["s\x00"+name] = name != home
	}
}

// manage runs a change of a database or a collection, and loads the tree again.
func (a *App) manage(conn string, f func(ctx context.Context) (string, error)) tea.Cmd {
	return a.manageThen(conn, f, func() tea.Cmd { return nil })
}

// manageThen is manage with a step after a change without an error.
func (a *App) manageThen(conn string, f func(ctx context.Context) (string, error), then func() tea.Cmd) tea.Cmd {
	ctx := a.ctx
	a.writes.Add(1)
	return work(func() func() tea.Cmd {
		text, err := f(ctx)
		a.writes.Done()
		return func() tea.Cmd {
			if err != nil {
				a.note(oneLine(err.Error()))
				return nil
			}
			a.note(text)
			if s := a.conns[conn]; s == nil || s.mg == nil {
				return nil
			}
			return tea.Batch(then(), a.loadTables(conn), a.eachPane(conn, func(p pane) tea.Cmd {
				if p, ok := p.(*dbsPane); ok {
					p.stale = true // it loads if the user looks at it
				}
				return nil
			}))
		}
	})
}

// mongoSchemaKey handles the keys that are only for MongoDB. done is false for
// the keys that all trees have.
func (a *App) mongoSchemaKey(conn, k string, rows []node, at int) (cmd tea.Cmd, done bool) {
	n := rows[at]
	// The database of the row, and its collection if the row belongs to one.
	database, coll := "", (*db.Table)(nil)
	for i := at; i >= 0 && database == ""; i-- {
		if rows[i].table != nil && coll == nil && rows[i].depth < n.depth+1 {
			coll = rows[i].table
		}
		if rows[i].kind == nodeSchema {
			database = rows[i].text
		}
	}
	if n.kind == nodeSchema {
		coll = nil
	}
	if k == "enter" {
		if n.table == nil {
			return nil, false
		}
		return a.openColl(conn, n.table.Schema, n.table.Name, n.table.Kind), true
	}
	return a.mongoKey(conn, database, coll, k)
}

// mongoKey handles the keys for databases and collections, which work in all
// panels. The database and the collection can be empty: then the ones of the
// tree count. done is false for a key that has no meaning here.
func (a *App) mongoKey(conn, database string, coll *db.Table, k string) (cmd tea.Cmd, done bool) {
	switch k {
	case "a", "b", "i", "m", "n", "D", "N", "P", "R", "delete":
	default:
		return nil, false
	}
	s := a.conns[conn]
	if s == nil || s.mg == nil {
		return nil, false
	}
	if database == "" && k != "N" {
		if rows := s.schema.rows(); len(rows) > 0 {
			return a.mongoSchemaKey(conn, k, rows, max(min(s.schema.cursor, len(rows)-1), 0))
		}
	}
	switch c, _ := a.lookup(conn); k {
	case "a", "n", "N", "R", "D", "delete":
		if c.ReadOnly {
			a.msg = "The connection is read-only"
			return nil, true
		}
	}
	need := func() bool {
		if coll == nil {
			a.msg = "Select a collection first"
		}
		return coll != nil
	}
	switch k {
	case "a":
		if need() {
			cmd := a.openColl(conn, database, coll.Name, coll.Kind)
			return tea.Batch(cmd, s.coll.newDocument(a)), true
		}
	case "b":
		return a.openDatabases(conn), true
	case "P":
		return a.openPerf(conn), true
	case "m":
		if database == "" {
			a.msg = "There are no databases yet. Press N to make one."
			break
		}
		return a.showDiagram(conn, database), true
	case "N":
		a.askNewCollection(conn, "")
	case "n":
		a.askNewCollection(conn, database)
	case "D", "delete":
		if database != "" {
			a.askDrop(conn, database, coll)
		}
	case "R":
		if need() {
			from, mg := coll.Name, s.mg
			a.askText("Rename", "New name for "+cleanCell(database+"."+from)+":", from, func(name string) tea.Cmd {
				if name == "" || name == from {
					return nil
				}
				return a.manage(conn, func(ctx context.Context) (string, error) {
					return "The new name is " + name, mg.Rename(ctx, database, from, name)
				})
			})
		}
	case "i":
		if database != "" {
			return a.mongoInfo(conn, database, coll), true
		}
	}
	return nil, true
}

// askDrop deletes a collection, or the database if coll is nil. The user must
// type the name.
func (a *App) askDrop(conn, database string, coll *db.Table) {
	mg := a.conns[conn].mg
	if coll == nil {
		a.askTyped("Drop a database", "This deletes the database "+cleanCell(database)+" with ALL its collections. You cannot undo this.", database, func() tea.Cmd {
			return a.manage(conn, func(ctx context.Context) (string, error) {
				return "Dropped " + database, mg.DropDatabase(ctx, database)
			})
		})
		return
	}
	name, text := coll.Name, "This deletes the collection "+cleanCell(database+"."+coll.Name)+" with all its documents and indexes. You cannot undo this."
	if coll.View {
		text = "This deletes the view " + cleanCell(database+"."+name) + ". The documents stay in their collection."
	}
	a.askTyped("Drop a collection", text, name, func() tea.Cmd {
		return a.manage(conn, func(ctx context.Context) (string, error) {
			return "Dropped " + name, mg.Drop(ctx, database, name)
		})
	})
}

// createCollection makes a collection and opens it in a tab.
func (a *App) createCollection(conn, database, coll, kind string, options bson.D) (tea.Cmd, string) {
	s := a.conns[conn]
	if s == nil || s.mg == nil {
		return nil, "The connection is closed"
	}
	return a.manageThen(conn, func(ctx context.Context) (string, error) {
		return "Made " + database + "." + coll, s.mg.CreateCollection(ctx, database, coll, options)
	}, func() tea.Cmd { return a.openColl(conn, database, coll, kind) }), ""
}

// mongoInfo shows the numbers of a database or a collection.
func (a *App) mongoInfo(conn, database string, coll *db.Table) tea.Cmd {
	mg, ctx, input := a.conns[conn].mg, a.ctx, a.inputs
	return work(func() func() tea.Cmd {
		title, text := database, ""
		var err error
		if coll != nil {
			title += "." + coll.Name
			text, err = collInfo(ctx, mg, *coll)
		} else {
			text, err = databaseInfo(ctx, mg, database)
		}
		return func() tea.Cmd {
			switch {
			case input != a.inputs || a.dialog != nil:
				a.note("The numbers did not open. Press i again.")
			case err != nil:
				a.note("Cannot read the numbers: " + oneLine(err.Error()))
			default:
				a.dialog = &dialog{title: title, question: "Connection: " + conn, body: &textView{text: text}}
			}
			return nil
		}
	})
}

func number(d bson.D, key string) int64 {
	switch n := mdb.Get(d, key).(type) {
	case int32:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func collInfo(ctx context.Context, mg *mdb.Client, t db.Table) (string, error) {
	var b strings.Builder
	if !t.View {
		s, err := mg.Stats(ctx, t.Schema, t.Name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "Type            %s\nDocuments       %s\nAverage size    %s\nData            %s\nStorage         %s\nIndexes         %d, %s\n\n", t.Kind, groups(number(s, "count")), bytesText(number(s, "avgObjSize")),
			bytesText(number(s, "size")), bytesText(number(s, "storageSize")), number(s, "nindexes"), bytesText(number(s, "totalIndexSize")))
	}
	list, err := mg.Collections(ctx, t.Schema)
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.Name == t.Name && len(c.Options) > 0 {
			b.WriteString("Options\n" + mdb.Format(c.Options) + "\n\n")
		}
	}
	full, err := mg.Table(ctx, t.Schema, t.Name)
	if err != nil {
		return "", err
	}
	b.WriteString("Fields of a sample\n")
	for _, f := range full.Columns {
		fmt.Fprintf(&b, "  %-30s %s\n", f.Name, f.Type)
	}
	b.WriteString("\nIndexes\n")
	for _, x := range full.Indexes {
		fmt.Fprintf(&b, "  %-30s { %s }\n", x.Name, strings.Join(x.Columns, ", "))
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func databaseInfo(ctx context.Context, mg *mdb.Client, database string) (string, error) {
	s, err := mg.Command(ctx, database, bson.D{{Key: "dbStats", Value: 1}})
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf("Collections     %d\nViews           %d\nDocuments       %s\nData            %s\nStorage         %s\nIndexes         %d, %s\n\n%-32s %12s %12s %12s %8s %12s\n", number(s, "collections"), number(s, "views"), groups(number(s, "objects")),
		bytesText(number(s, "dataSize")), bytesText(number(s, "storageSize")), number(s, "indexes"), bytesText(number(s, "indexSize")), "Collection", "Documents", "Average", "Storage", "Indexes", "Index size")
	list, err := mg.Collections(ctx, database)
	if err != nil {
		return "", err
	}
	lines := make([]string, len(list))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for i, c := range list {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			lines[i] = fmt.Sprintf("%-32s %12s", c.Name, c.Type)
			if c.Type == "view" {
				return
			}
			if s, err := mg.Stats(ctx, database, c.Name); err == nil {
				lines[i] = fmt.Sprintf("%-32s %12s %12s %12s %8d %12s", c.Name, groups(number(s, "count")), bytesText(number(s, "avgObjSize")), bytesText(number(s, "storageSize")), number(s, "nindexes"), bytesText(number(s, "totalIndexSize")))
			}
		})
	}
	wg.Wait()
	return text + strings.Join(lines, "\n"), nil
}

var docFormats = []exportFormat{{"JSON", "json", "json"}, {"JSON with all types (canonical Extended JSON)", "canonical", "json"}, {"CSV", "csv", "csv"}}

// docJob is an export of documents.
func (p *collPane) docJob(a *App, what string, source mdb.Source) (exportJob, bool) {
	s := a.conns[p.conn]
	if s == nil || s.mg == nil {
		a.note("The connection is not open")
		return exportJob{}, false
	}
	mg := s.mg
	j := exportJob{conn: p.conn, state: s, name: fileName(p.coll), unit: "document", formats: docFormats,
		info: []string{cleanCell("Collection: " + head(p.ns(), 60)), cleanCell("Export: " + head(what, 200))}}
	j.write = func(ctx context.Context, w io.Writer, format string) (int64, error) {
		return mg.Export(ctx, w, format, source, j.fields.names)
	}
	j.fields = &exportFields{}
	names := map[string]bool{}
	docs := p.docs
	if source.Stages != nil {
		docs = p.agg.docs
	}
	if docs != nil {
		for _, d := range docs.docs {
			for _, e := range d {
				if !names[e.Key] {
					names[e.Key] = true
					j.fields.known = append(j.fields.known, e.Key)
				}
			}
		}
	}
	return j, true
}

func (p *collPane) askExportDocs(a *App) {
	all := mdb.Source{Database: p.database, Coll: p.coll}
	one := p.source(nil)
	if len(one.Query.Filter)+len(one.Query.Project)+len(one.Query.Sort) == 0 && one.Query.Skip+one.Query.Limit == 0 {
		if j, ok := p.docJob(a, "all documents", all); ok {
			a.askFormat(j)
		}
		return
	}
	a.dialog = &dialog{title: "Export", question: "What do you want to export?", items: []string{"The documents of the query", "All documents of the collection"}, pick: func(i int) tea.Cmd {
		what, source := "the documents of the query "+mdb.Line(orEmptyDoc(one.Query.Filter)), one
		if i == 1 {
			what, source = "all documents", all
		}
		if j, ok := p.docJob(a, what, source); ok {
			a.askFormat(j)
		}
		return nil
	}}
}

func (p *collPane) askExportStages(a *App, stages bson.A) {
	if mdb.Writes(stages) {
		a.note("The export does not run a pipeline with $out or $merge")
		return
	}
	if j, ok := p.docJob(a, "the full result of the pipeline", p.source(stages)); ok {
		a.askFormat(j)
	}
}

// activeImport is an import that did not end yet.
type activeImport struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	res    mdb.ImportResult
}

func (p *collPane) askImport(a *App) {
	if why := p.editable(a); why != "" {
		a.msg = why
		return
	}
	if p.imp != nil {
		a.msg = "An import is already running. Press alt+x to stop it."
		return
	}
	a.askText("Import into "+p.coll, "JSON or CSV file, from the workspace folder:", "", func(value string) tea.Cmd {
		path := strings.Trim(value, `"`)
		if path == "" {
			return nil
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.w.Root, filepath.FromSlash(path))
		}
		input := a.inputs
		return work(func() func() tea.Cmd {
			m, err := mdb.Inspect(path)
			return func() tea.Cmd {
				switch {
				case err != nil:
					a.note("Cannot read the file: " + reason(err))
				case input != a.inputs || a.dialog != nil:
					a.note("The import did not open. Press m again.")
				default:
					p.importOptions(a, m, 0)
				}
				return nil
			}
		})
	})
}

// importOptions shows how the app reads the file. enter changes a line.
func (p *collPane) importOptions(a *App, m mdb.Import, cursor int) {
	yes := map[bool]string{true: "yes", false: "no"}
	format := "JSON"
	items := []string{"▶ Start the import", "Stop at the first error: " + yes[m.StopOnErrors]}
	if m.CSV {
		format = "CSV"
		items = append(items, "Leave out empty values: "+yes[m.IgnoreEmpty], "Separator: "+map[rune]string{',': "comma", ';': "semicolon", '\t': "tab", '|': "|"}[m.Delimiter])
		for _, c := range m.Columns {
			items = append(items, fit("Column "+c.Name, 40)+c.Type)
		}
	}
	d := &dialog{title: "Import into " + p.coll, items: items, hints: []hint{{"enter", "Start, or change a line"}, {"esc", "Cancel"}},
		question: cleanCell(cutLeft(m.Path, 70)) + "\n" + format}
	d.cursor = cursor
	d.pick = func(i int) tea.Cmd {
		switch i {
		case 0:
			return p.startImport(a, m)
		case 1:
			m.StopOnErrors = !m.StopOnErrors
		case 2:
			m.IgnoreEmpty = !m.IgnoreEmpty
		case 3:
			all := []rune{',', ';', '\t', '|'}
			m.Delimiter = all[(slices.Index(all, m.Delimiter)+1)%len(all)]
			if err := m.Detect(); err != nil {
				a.note(err.Error())
			}
		default:
			at := i - 4
			a.dialog = &dialog{title: "Type of " + m.Columns[at].Name, question: "skip leaves the column out.", items: mdb.ImportTypes, pick: func(t int) tea.Cmd {
				m.Columns = slices.Clone(m.Columns)
				m.Columns[at].Type = mdb.ImportTypes[t]
				p.importOptions(a, m, i)
				return nil
			}}
			a.dialog.cursor = max(slices.Index(mdb.ImportTypes, m.Columns[at].Type), 0)
			return nil
		}
		p.importOptions(a, m, i)
		return nil
	}
	a.dialog = d
}

func (p *collPane) startImport(a *App, m mdb.Import) tea.Cmd {
	c, cmd := p.client(a)
	if c == nil {
		return cmd
	}
	ctx, cancel := context.WithCancel(a.ctx)
	imp := &activeImport{cancel: cancel}
	p.imp = imp
	a.writes.Add(1)
	var tick func() tea.Cmd
	tick = func() tea.Cmd { // draw the numbers
		return tea.Tick(300*time.Millisecond, func(time.Time) tea.Msg {
			return thenMsg{func() tea.Cmd {
				if p.imp != imp {
					return nil
				}
				return tick()
			}}
		})
	}
	return tea.Batch(tick(), work(func() func() tea.Cmd {
		defer a.writes.Done()
		defer cancel()
		res, err := c.Import(ctx, p.database, p.coll, m, func(r mdb.ImportResult) {
			imp.mu.Lock()
			imp.res = r
			imp.mu.Unlock()
		})
		return func() tea.Cmd {
			p.imp = nil
			text := "Added " + groups(res.Inserted) + " documents"
			if res.Failed > 0 {
				text += ", " + groups(res.Failed) + " failed"
			}
			switch {
			case ctx.Err() != nil && err != nil:
				a.note("Import stopped. " + text + ". They stay in the collection.")
			case len(res.Errors) > 0 && a.dialog == nil:
				a.dialog = &dialog{title: "Import", question: text, body: &textView{text: strings.Join(res.Errors, "\n")}}
			case err != nil:
				a.note("Import failed: " + oneLine(err.Error()) + ". " + text)
			default:
				a.note(text)
			}
			if a.conns[p.conn] == nil {
				return nil
			}
			return tea.Batch(p.changed(a), a.loadTables(p.conn))
		}
	}))
}

// progress is the state of the import for the title.
func (i *activeImport) progress() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return "Importing… " + groups(i.res.Inserted)
}

// startButtons are for the empty panel of a MongoDB connection, so that the user
// sees what to do next. y is the row on the screen.
func (a *App) startButtons(r rect, y int) string {
	buttons := [][2]string{{"New database", "N"}, {"New collection", "n"}, {"Diagram", "m"}, {"All databases", "b"}}
	w := -1
	for _, b := range buttons {
		w += widths.StringWidth(b[0]) + 3
	}
	s := &strip{a: a, x: r.x, y: y, w: r.w}
	s.add("", strings.Repeat(" ", max((r.w-w)/2, 0)), nil)
	for _, b := range buttons {
		s.add(th.button, " "+b[0]+" ", func() tea.Cmd { a.focusOn(resultsID); return a.key(keyPress(b[1])) })
		s.add("", " ", nil)
	}
	return s.end("", nil, 0)
}
