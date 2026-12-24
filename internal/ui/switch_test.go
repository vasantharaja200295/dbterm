package ui

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

// twoApp has the MongoDB connection "m" and the SQLite connection "sql",
// which is the default, and starts as main does.
func twoApp(t *testing.T, setup string) *App {
	t.Helper()
	a := mongoApp(t, "ui_switch", setup, "[[connection]]", `name = "sql"`, `driver = "sqlite"`, `path = "local.db"`)
	makeDB(t, filepath.Join(a.w.Root, "local.db"), "CREATE TABLE users (id INTEGER PRIMARY KEY)")
	a.w.Default = "sql"
	write(t, filepath.Join(a.w.Root, "q.sql"), "SELECT 1")
	write(t, filepath.Join(a.w.Root, "s.js"), "db.a.find()")
	settle(a, a.loadFiles())
	send(a, "alt+0")
	pickHome(t, a, "sql")
	shows(t, a, "sql (sqlite)", "users")
	return a
}

func pickHome(t *testing.T, a *App, name string) {
	t.Helper()
	a.home.cursor = slices.IndexFunc(a.w.Connections, func(c workspace.Connection) bool { return c.Name == name })
	send(a, "enter")
}

func pickList(t *testing.T, a *App, name string) {
	t.Helper()
	send(a, "ctrl+t")
	a.dialog.cursor = slices.IndexFunc(a.w.Connections, func(c workspace.Connection) bool { return c.Name == name })
	send(a, "enter")
}

// The work is the same for SQL and MongoDB: the code is above, and the rows or
// the documents are below it.
func TestSwitchToMongo(t *testing.T) {
	a := twoApp(t, `db.a.insertMany([{ _id: 1, name: "Meera" }, { _id: 2 }])`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	if a.pane() != nil || a.current() != "m" {
		t.Fatal(a.current(), screen(a))
	}
	shows(t, a, "ui_switch", "a  2", "New database", "New collection", "All databases", "Diagram")

	// The documents show below the code.
	a.tab().SetText("db.a.countDocuments()")
	s := &a.view().schema
	s.cursor = slices.IndexFunc(s.rows(), func(n node) bool { return n.table != nil && n.table.Name == "a" && n.table.Schema == "ui_switch" })
	send(a, "alt+1", "enter")
	shows(t, a, "db.a.countDocuments()", "ui_switch.a", "1–2 of 2", `name: "Meera"`, "+ Add document", "Filter")
	send(a, "/")
	typeKeys(a, "{ _id: 2 }")
	send(a, "enter")
	shows(t, a, "1–1 of 1")
	hides(t, a, "Meera")
	if a.tab().Text() != "db.a.countDocuments()" {
		t.Error("the filter went to the code")
	}

	// A run takes the place of the documents.
	send(a, "alt+3", "ctrl+r")
	shows(t, a, "1/1", "2")
	if a.inlineColl() != nil {
		t.Error("the documents hide the result")
	}

	// No tab changes the connection, and an SQL file only shows its text.
	openTabs(a, "q.sql")
	shows(t, a, "SELECT 1", "m (mongodb)", "ui_switch")
	for range a.tabs {
		send(a, "ctrl+pgdown")
		if a.current() != "m" {
			t.Fatal("a tab moved the app to", a.current())
		}
	}
	a.active = a.findTab(filepath.Join(a.w.Root, "q.sql"))
	send(a, "alt+3", "ctrl+r")
	shows(t, a, "does not run on MongoDB")
	pickList(t, a, "sql")
	shows(t, a, "sql (sqlite)", "users", "SELECT 1")
	send(a, "ctrl+r")
	shows(t, a, "1 row")
	pickList(t, a, "m")
	shows(t, a, "ui_switch", "SELECT 1")
}

// The keys for databases and collections work in each panel except the editor.
func TestMongoKeysInAllPanels(t *testing.T) {
	a := twoApp(t, `db.a.insertOne({ _id: 1 })`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	s := &a.view().schema
	at := func() {
		s.cursor = slices.IndexFunc(s.rows(), func(n node) bool { return n.table != nil && n.table.Name == "a" && n.table.Schema == "ui_switch" })
	}
	open := func() { at(); send(a, "alt+1", "enter") }
	for panel, focus := range map[string]func(){
		"schema": func() { at(); send(a, "alt+1") }, "files": func() { at(); send(a, "alt+2") }, "empty results": func() { at(); a.view().coll = nil; send(a, "alt+4") },
		"documents": func() { open(); send(a, "alt+4") }, "tab": func() { open(); send(a, "t") },
	} {
		for k, title := range map[string]string{"N": "Create a database", "n": "Create a collection", "R": "New name for ui_switch.a", "D": "deletes the collection ui_switch.a", "i": "Average size", "a": "Add a document to a"} {
			a.dialog = nil
			a.tabs, a.active = a.tabs[:1], 0
			focus()
			send(a, k)
			if a.dialog == nil || !strings.Contains(screen(a), title) {
				t.Errorf("%s in %s: no %q %s\n%s", k, panel, title, a.msg, screen(a))
			}
			a.dialog = nil
		}
		for _, k := range []string{"m", "alt+m"} {
			a.tabs, a.active = a.tabs[:1], 0
			focus()
			send(a, k)
			if _, ok := a.pane().(*erPane); !ok {
				t.Errorf("%s in %s: no diagram", k, panel)
			}
		}
	}
	a.tabs, a.active = a.tabs[:1], 0
	send(a, "alt+3", "N")
	if a.dialog != nil || !strings.HasSuffix(a.tab().Text(), "N") {
		t.Error("the editor does not get the letter")
	}
	mouseOn(t, a, " Diagram ", 2)
	if _, ok := a.pane().(*erPane); !ok {
		t.Error("no diagram from the top bar")
	}
}

func TestDatabasesPane(t *testing.T) {
	a := twoApp(t, `1`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	send(a, "N")
	shows(t, a, "Create a database")
	fillSheet(t, a, "Database", "ui_switch")
	fillSheet(t, a, "Collection", "first")
	send(a, "enter")
	shows(t, a, "Made ui_switch.first", "No documents yet", "no fixed fields")
	send(a, "alt+1", "b")
	p, _ := a.pane().(*dbsPane)
	if p == nil {
		t.Fatal(screen(a))
	}
	shows(t, a, "│ first")
	row := func() {
		p.grid.row = slices.IndexFunc(p.tables, func(x dbRow) bool { return x.table.Name == "first" })
	}
	row()
	send(a, "enter")
	if c := a.inlineColl(); c == nil || c.coll != "first" {
		t.Fatal(screen(a))
	}
	send(a, "b")
	row()
	send(a, "D")
	typeText(a, "first")
	send(a, "enter")
	hides(t, a, "│ first")
	send(a, "s")
	if a.pane() != nil || a.current() != "m" || a.focus != editorID {
		t.Error("no shell")
	}
}

// A file has the colors and the names of its own language.
func TestFileLanguage(t *testing.T) {
	a := twoApp(t, `db.a.insertOne({ _id: 1 })`)
	openTabs(a, "s.js")
	screen(a)
	if a.current() != "sql" || a.tab().dialect != sqltext.Mongo {
		t.Error(a.current(), a.tab().dialect)
	}
	pickList(t, a, "m")
	if a.pane() != nil {
		t.Error("the script is hidden")
	}
	openTabs(a, "q.sql")
	screen(a)
	if a.current() != "m" || a.tab().dialect == sqltext.Mongo {
		t.Error(a.current(), a.tab().dialect)
	}
	a.tab().SetText("sel")
	a.tab().GoTo(1)
	send(a, "end", "ctrl+space")
	if a.comp == nil || a.comp.items[0].text != "SELECT" {
		t.Error("no SQL words in an SQL file")
	}
}

func TestHomeDelete(t *testing.T) {
	a := homeApp(t, "")
	send(a, "d")
	shows(t, a, "Delete the connection down")
	send(a, "y")
	if len(a.w.Connections) != 1 || a.home == nil {
		t.Error(a.w.Connections)
	}
	hides(t, a, "postgres ")
}

// ctrl+s saves the file in each panel, and tells it.
func TestSaveInAllPanels(t *testing.T) {
	a := twoApp(t, `db.a.insertOne({ _id: 1 })`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	openTabs(a, "s.js")
	path := filepath.Join(a.w.Root, "s.js")
	s := &a.view().schema
	s.cursor = slices.IndexFunc(s.rows(), func(n node) bool { return n.table != nil && n.table.Name == "a" && n.table.Schema == "ui_switch" })
	send(a, "alt+1", "enter") // the documents are below the file now
	for i, panel := range []string{"alt+1", "alt+2", "alt+3", "alt+4"} {
		text := "db.a.find() // " + strconv.Itoa(i)
		a.tab().SetText(text)
		send(a, panel, "ctrl+s")
		if got := disk(t, path); got != text || a.dialog != nil {
			t.Errorf("%s: the file has %q", panel, got)
		}
		shows(t, a, "Saved s.js")
	}
	send(a, "alt+4", "/")
	a.tab().SetText("db.a.find()")
	mouseOn(t, a, " Save ", 2)
	if got := disk(t, path); got != "db.a.find()" {
		t.Errorf("the button: %q", got)
	}
	send(a, "alt+4", "esc", "s") // this key saves the filter
	shows(t, a, "nothing to save")
}
