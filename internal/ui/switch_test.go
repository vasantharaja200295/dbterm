package ui

import (
	"path/filepath"
	"slices"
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

func TestSwitchToMongo(t *testing.T) {
	a := twoApp(t, `db.a.insertOne({ _id: 1 })`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	if _, ok := a.pane().(*dbsPane); !ok || a.current() != "m" {
		t.Fatalf("no view of the databases: %s\n%s", a.current(), screen(a))
	}
	shows(t, a, "Databases", "ui_switch", "│ a", "New collection", "Open shell", "Performance")

	// A new tab keeps the connection of the user.
	send(a, "ctrl+n")
	if a.pane() != nil || a.current() != "m" {
		t.Error("the new tab moved to", a.current())
	}
	typeText(a, "db.a.find()")
	send(a, "ctrl+r")
	shows(t, a, "1 document")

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
	for i, x := range a.tabs { // the tab of the databases stays open
		if x.pane != nil {
			a.active = i
		}
	}
	shows(t, a, "Databases", "│ a", "sql (sqlite)", "users")
	pickList(t, a, "sql")
	if a.pane() != nil {
		t.Error("the pick of SQL shows MongoDB")
	}
	pickList(t, a, "m")
	if _, ok := a.pane().(*dbsPane); !ok {
		t.Error("the list does not show the databases\n", screen(a))
	}
	n := 0
	for _, x := range a.tabs {
		if x.pane != nil {
			n++
		}
	}
	if n != 1 {
		t.Error(n, "views of the databases")
	}
}

func TestDatabasesPane(t *testing.T) {
	a := twoApp(t, `1`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	send(a, "n")
	send(a, "esc", "N")
	shows(t, a, "Create a database")
	fillSheet(t, a, "Database", "ui_switch")
	fillSheet(t, a, "Collection", "first")
	send(a, "enter")
	shows(t, a, "Made ui_switch.first")
	for i, x := range a.tabs {
		if _, ok := x.pane.(*dbsPane); ok {
			a.active = i
		}
	}
	send(a, "f5")
	shows(t, a, "│ first")
	p := a.pane().(*dbsPane)
	p.grid.row = slices.IndexFunc(p.tables, func(x dbRow) bool { return x.table.Name == "first" })
	send(a, "alt+4", "enter")
	if c, ok := a.pane().(*collPane); !ok || c.coll != "first" {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+pgup")
	for a.pane() != pane(p) {
		send(a, "ctrl+pgdown")
	}
	send(a, "alt+4", "D")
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
