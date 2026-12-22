package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/workspace"
)

// A PostgreSQL table can have no columns, so the details can have no rows.
func TestCursorOnTableWithoutDetails(t *testing.T) {
	a := twoTables(t)
	send(a, "down")
	a.Update(keyMsg("right")) // alpha; the columns are not there yet
	send(a, "down")
	s := &a.view().schema
	key := s.rows()[1].key
	a.Update(detailMsg{a.current(), key, s.details[key].req, db.Table{}, nil})
	if got := s.rows()[s.cursor].text; got != "alpha" {
		t.Error("the cursor is on", got)
	}
}

func TestStartMessageAfterAnotherMessage(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SELECT 1", "seed.sql": "-- @conn other\nSELECT 2"}, "q.sql")
	a.w.Connections = append(a.w.Connections, workspace.Connection{Name: "third", Driver: "sqlite", Path: "other.db"})
	send(a, "alt+1", "home", "down", "r")
	_, answer := a.Update(keyMsg("y"))
	_, run := a.Update(answer())
	a.note("Hello")
	settle(a, run)
	if a.msg != "other: 1 statement done"+noteGap+"Hello" {
		t.Error(a.msg)
	}
}

// startStore is start with saved state and history.
func startStore(t *testing.T, root, openFile, sqlitePath, dir string) *App {
	t.Helper()
	a := New(load(t, root), openFile, sqlitePath, workspace.OpenStore(dir))
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	settle(a, a.Init())
	t.Cleanup(func() {
		a.dialog = nil
		if send(a, "ctrl+q"); a.dialog != nil {
			send(a, "y")
		}
	})
	return a
}

// folder makes a workspace with the SQLite connection "local".
func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"), `CREATE TABLE log (v TEXT)`)
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), `default = "local"
[[connection]]
name = "local"
driver = "sqlite"
path = "local.db"
[[connection]]
name = "other"
driver = "sqlite"
path = "local.db"
`)
	for name, text := range files {
		write(t, filepath.Join(root, name), text)
	}
	return root
}

func openTabs(a *App, names ...string) {
	for _, name := range names {
		settle(a, a.openFile(filepath.Join(a.w.Root, filepath.FromSlash(name))))
	}
}

func tabNames(a *App) string {
	var out []string
	for _, t := range a.tabs {
		rel, _ := filepath.Rel(a.w.Root, t.file.Path)
		out = append(out, filepath.ToSlash(rel))
	}
	return strings.Join(out, " ")
}

var threeFiles = map[string]string{"a.sql": "SELECT 1;\nSELECT 2", "sub/b.sql": "SELECT 'é'", "c.sql": "SELECT 3"}

func TestRestore(t *testing.T) {
	root, dir := folder(t, threeFiles), t.TempDir()
	a := startStore(t, root, "", "", dir)
	openTabs(a, "a.sql", "sub/b.sql", "c.sql")
	a.tabs[0].GoTo(2)
	send(a, "ctrl+pgdown", "ctrl+t", "down", "enter") // a.sql uses "other"
	a.newFile("never")
	a.active = 1
	a.tabs[1].set(snapshot{a.tabs[1].Text(), 8}) // before é
	a.tabs[2].SetText("unsaved")
	if !send(a, "ctrl+q") {
		send(a, "y")
	}

	b := startStore(t, root, "", "", dir)
	if got := tabNames(b); got != "a.sql sub/b.sql c.sql" || b.active != 1 {
		t.Fatal(got, b.active)
	}
	if b.tabs[0].Offset() != 10 || b.tabs[1].Offset() != 8 || b.tabs[2].Text() != "SELECT 3" {
		t.Error(b.tabs[0].Offset(), b.tabs[1].Offset(), b.tabs[2].Text())
	}
	if got, _ := b.connFor(b.tabs[0]); got != "other" {
		t.Error(got)
	}
	shows(t, b, "▸b.sql", "SELECT 'é'")

	// A deleted file and an unknown connection do not come back. A cursor
	// moves to a valid position.
	if err := os.Remove(filepath.Join(root, "sub", "b.sql")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "a.sql"), "é")
	write(t, filepath.Join(root, "c.sql"), "a\r\nb\n") // mixed line endings
	write(t, filepath.Join(root, "d.sql"), "x")
	store := workspace.OpenStore(dir)
	st := store.Load(root)
	st.OpenFiles = append(st.OpenFiles, "d.sql", "../out.sql")
	st.Cursors = map[string]int{"a.sql": 1, "d.sql": 99}
	st.Conns = map[string]string{"a.sql": "gone"}
	if err := store.Save(root, st); err != nil {
		t.Fatal(err)
	}
	c := startStore(t, root, "", "", dir)
	if got := tabNames(c); got != "a.sql d.sql" || c.msg != "" || c.dialog != nil {
		t.Fatal(got, c.msg)
	}
	if c.tabs[0].Offset() != 0 || c.tabs[1].Offset() != 1 || len(c.choices) != 0 {
		t.Error(c.tabs[0].Offset(), c.tabs[1].Offset(), c.choices)
	}
}

func TestRestoreWithArguments(t *testing.T) {
	root, dir := folder(t, threeFiles), t.TempDir()
	a := startStore(t, root, "", "", dir)
	openTabs(a, "a.sql", "c.sql")
	send(a, "ctrl+q")

	// A file argument opens with the restored tabs.
	b := startStore(t, root, filepath.Join(root, "sub", "b.sql"), "", dir)
	if got := tabNames(b); got != "a.sql c.sql sub/b.sql" || b.active != 2 {
		t.Fatal(got, b.active)
	}
	c := startStore(t, root, filepath.Join(root, "a.sql"), "", dir)
	if got := tabNames(c); got != "a.sql c.sql" || c.active != 0 {
		t.Fatal(got, c.active)
	}

	// With a database argument: no restore and no save, but history.
	d := startStore(t, root, "", filepath.Join(root, "local.db"), dir)
	if len(d.tabs) != 0 {
		t.Fatal(tabNames(d))
	}
	openTabs(d, "sub/b.sql")
	send(d, "f5")
	send(d, "ctrl+q")
	store := workspace.OpenStore(dir)
	if got := store.Load(root).OpenFiles; !slices.Equal(got, []string{"a.sql", "c.sql"}) {
		t.Error(got)
	}
	if got, err := store.History(root, 10); err != nil || len(got) != 1 || got[0].Conn != "local.db" {
		t.Error(got, err)
	}
}

func TestSaveFailureDoesNotStopQuit(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "state.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, folder(t, nil), "", "", dir)
	if !send(a, "ctrl+q") {
		t.Error("no quit")
	}
}

func TestSwitch(t *testing.T) {
	first := folder(t, map[string]string{"q.sql": "BEGIN; INSERT INTO log VALUES ('a')"})
	second := folder(t, map[string]string{"new.sql": "SELECT 1"})
	dir := t.TempDir()
	store := workspace.OpenStore(dir)
	a := startStore(t, first, "", "", dir)
	send(a, "ctrl+o")
	shows(t, a, "No other workspace. Start dbterm with a folder to add one.")
	for _, root := range []string{filepath.Join(first, "gone"), second} {
		if err := store.Visit(root); err != nil {
			t.Fatal(err)
		}
	}

	openTabs(a, "q.sql")
	send(a, "f5")
	a.tab().SetText("changed")
	old := a.conns["local"].db
	send(a, "ctrl+o")
	if a.dialog == nil || len(a.dialog.items) != 1 {
		t.Fatal("list", screen(a))
	}
	shows(t, a, filepath.Base(second))
	send(a, "enter")
	for _, want := range []string{"Switch", "Unsaved text in q.sql", "open transaction on local"} {
		if !strings.Contains(dialogText(a), want) {
			t.Errorf("no %q in %q", want, dialogText(a))
		}
	}
	send(a, "enter") // the default is no
	if a.w.Root != first || !old.TxOpen() || a.tab().Text() != "changed" {
		t.Fatal("switched")
	}
	send(a, "ctrl+o", "enter", "y")
	if a.w.Root != second || len(a.tabs) != 0 || len(a.conns) != 0 {
		t.Fatal(a.w.Root, tabNames(a))
	}
	shows(t, a, "new.sql")
	hides(t, a, "q.sql")
	if _, err := old.Tables(context.Background()); err == nil {
		t.Error("the old database is open")
	}
	if got := store.Load(first).OpenFiles; !slices.Equal(got, []string{"q.sql"}) {
		t.Error(got)
	}
	if got := store.Recent(); got[0] != second {
		t.Error(got)
	}

	// Back without a question, with the old tabs.
	send(a, "ctrl+o", "enter")
	if a.dialog != nil || a.w.Root != first || tabNames(a) != "q.sql" {
		t.Fatal(a.w.Root, tabNames(a), screen(a))
	}
	send(a, "alt+3", "f5") // the new context is not cancelled
	shows(t, a, "1/2", "TX open")
}

func TestSwitchFails(t *testing.T) {
	first, second := folder(t, map[string]string{"q.sql": "SELECT 1"}), folder(t, nil)
	write(t, filepath.Join(second, ".dbterm", "workspace.toml"), "nonsense = 1")
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, first, "", "", dir)
	openTabs(a, "q.sql")
	send(a, "f5", "ctrl+o", "enter")
	if !strings.Contains(a.msg, "unknown key") {
		t.Error(a.msg)
	}
	if a.w.Root != first || tabNames(a) != "q.sql" || a.conns["local"].db == nil {
		t.Fatal("changed")
	}
	send(a, "f5")
	shows(t, a, "1/1  1 row")
}

// A message of the old workspace does not change the new one.
func TestLateMessages(t *testing.T) {
	first := folder(t, map[string]string{"q.sql": "SELECT 1", "z.sql": "SELECT 2"})
	second := folder(t, map[string]string{"new.sql": "SELECT 1"})
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, first, "", "", dir)
	openTabs(a, "q.sql")
	_, run := a.Update(keyMsg("f5")) // it connects
	connect := run()
	// A run of the old workspace that ends late.
	old := newRun(runPlan{Conn: "local"})
	old.end(nil)
	result := a.tag(old.wait)()
	files := a.tag(a.loadFiles())()
	read := a.tag(a.readFile(filepath.Join(first, "z.sql"), true))()
	send(a, "ctrl+o", "enter", "y")
	if a.w.Root != second {
		t.Fatal(screen(a))
	}
	for _, m := range []tea.Msg{files, read, connect, result} {
		_, cmd := a.Update(m)
		settle(a, cmd)
	}
	if len(a.tabs) != 0 || len(a.conns) != 0 || a.msg != "" || a.focus != filesID {
		t.Fatal(tabNames(a), a.conns, a.msg)
	}
	shows(t, a, "new.sql")
	hides(t, a, "z.sql")
}

func TestHistoryList(t *testing.T) {
	long := "SELECT 'Zebra'\nFROM log -- " + strings.Repeat("x", 200)
	root, dir := folder(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a');\nSELECT * FROM nope", "e.sql": ""}), t.TempDir()
	a := startStore(t, root, "", "", dir)
	send(a, "alt+h")
	shows(t, a, "No history")
	openTabs(a, "q.sql")
	send(a, "f5")
	store := workspace.OpenStore(dir)
	got, err := store.History(root, 10)
	if err != nil || len(got) != 2 || got[1].SQL != "INSERT INTO log VALUES ('a')" || got[1].Conn != "local" ||
		got[1].Error != "" || got[0].Error == "" || got[0].Time.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	// A table view has no entry.
	send(a, "alt+2", "home", "down", "enter")
	if got, _ := store.History(root, 10); len(got) != 2 {
		t.Error(got)
	}
	if err := store.AddHistory(root, workspace.HistoryEntry{Conn: "other", SQL: long}); err != nil {
		t.Fatal(err)
	}

	openTabs(a, "e.sql")
	typeText(a, "[]")
	send(a, "left", "alt+1", "alt+h")
	shows(t, a, "other  SELECT 'Zebra' FROM log", "local  SELECT * FROM nope", "local  INSERT INTO log")
	typeText(a, "zEbRa")
	shows(t, a, "Zebra")
	hides(t, a, "nope", "INSERT")
	send(a, "enter")
	if a.tab().Text() != "["+long+"]" || a.focus != editorID || a.dialog != nil {
		t.Errorf("%q", a.tab().Text())
	}
	if got, _ := store.History(root, 10); len(got) != 3 {
		t.Error("the pick ran", len(got))
	}

	send(a, "alt+h")
	typeText(a, "nothing matches")
	send(a, "enter", "esc")
	if a.dialog != nil {
		t.Error("open")
	}
	send(a, "alt+w", "y", "alt+w", "y", "alt+h", "enter")
	shows(t, a, "Open a file first")
}

func TestHistoryKeepsLastResults(t *testing.T) {
	var sql strings.Builder
	for i := range 60 {
		fmt.Fprintf(&sql, "SELECT %d;\n", i)
	}
	root, dir := folder(t, map[string]string{"q.sql": sql.String()}), t.TempDir()
	a := startStore(t, root, "", "", dir)
	openTabs(a, "q.sql")
	send(a, "f5")
	got, err := workspace.OpenStore(dir).History(root, 100)
	if err != nil || len(got) != 50 || got[0].SQL != "SELECT 59" || got[49].SQL != "SELECT 10" {
		t.Error(len(got), err)
	}
}

func TestHistoryCannotBeWritten(t *testing.T) {
	root, dir := folder(t, map[string]string{"q.sql": "SELECT 1; SELECT 2"}), t.TempDir()
	write(t, filepath.Join(dir, "history"), "a file, not a folder")
	a := startStore(t, root, "", "", dir)
	openTabs(a, "q.sql")
	send(a, "f5")
	shows(t, a, "1/2  1 row", "Cannot write the history")
	if strings.Count(a.msg, "history") != 1 {
		t.Error(a.msg)
	}
}
