package ui

import (
	"path/filepath"
	"slices"
	"testing"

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

	// The way back, and MongoDB again, from the list. The script stays on m.
	pickList(t, a, "sql")
	if a.current() != "sql" || a.tab().Text() != "" {
		t.Error(a.current(), a.tab().Text())
	}
	shows(t, a, "users")
	send(a, "ctrl+n")
	if a.current() != "sql" {
		t.Error("the new tab moved to", a.current())
	}
	typeText(a, "SELECT 5")
	pickList(t, a, "m")
	if _, ok := a.pane().(*dbsPane); !ok {
		t.Error("the list does not show the databases\n", screen(a))
	}
	n := 0
	for _, x := range a.tabs {
		if x.pane != nil {
			n++
		}
		if name, _ := a.connFor(x); x.Text() == "SELECT 5" && name != "sql" || x.Text() == "db.a.find()" && name != "m" {
			t.Errorf("%q has the connection %s", x.Text(), name)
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
	fillEditor(t, a, `{ database: "ui_switch", collection: "first" }`)
	shows(t, a, "Made ui_switch.first", "│ first")
	p := a.pane().(*dbsPane)
	p.grid.row = slices.IndexFunc(p.tables, func(x dbRow) bool { return x.table.Name == "first" })
	send(a, "alt+4", "enter")
	if c, ok := a.pane().(*collPane); !ok || c.coll != "first" {
		t.Fatal(screen(a))
	}
	send(a, "ctrl+pgup")
	for a.pane() != pane(p) {
		send(a, "ctrl+pgup")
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

func TestFilesPickConnection(t *testing.T) {
	a := twoApp(t, `db.a.insertOne({ _id: 1 })`)
	send(a, "alt+0")
	pickHome(t, a, "m")
	openTabs(a, "s.js") // the default is SQL, so the script takes the current one
	if a.current() != "m" {
		t.Error(a.current())
	}
	openTabs(a, "q.sql")
	if a.current() != "sql" {
		t.Error(a.current())
	}
	pickList(t, a, "m") // SQL cannot run there
	if name, _ := a.connFor(a.tabs[a.findTab(filepath.Join(a.w.Root, "q.sql"))]); name != "sql" {
		t.Error("the SQL file moved to", name)
	}
	if a.current() != "m" {
		t.Error(a.current())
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
