package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func TestStartNoteAfterAnotherNote(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SELECT 1", "seed.sql": "-- @conn other\nSELECT 2"}, "q.sql")
	a.w.Connections = append(a.w.Connections, workspace.Connection{Name: "third", Driver: "sqlite", Path: "other.db"})
	send(a, "alt+2", "home", "down", "r")
	_, run := a.Update(keyMsg("y"))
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
	a.newTemp()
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
	shows(t, b, " b.sql ✕", "SELECT 'é'")

	// A deleted file does not come back. A cursor moves to a valid position.
	if err := os.Remove(filepath.Join(root, "sub", "b.sql")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "a.sql"), "é")
	write(t, filepath.Join(root, "c.sql"), "a\r\nb\n") // mixed line endings
	write(t, filepath.Join(root, "d.sql"), "x")
	write(t, filepath.Join(root, "..", "out.sql"), "SELECT 'outside'")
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
	if c.tabs[0].Offset() != 0 || c.tabs[1].Offset() != 1 {
		t.Error(c.tabs[0].Offset(), c.tabs[1].Offset())
	}
	for i, want := range []string{"é", "x"} {
		if got := c.tabs[i].Text(); got != want || c.tabs[i].Dirty() {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// The connection of a saved choice can be gone. The file must not use the
// default then.
func TestRestoreKeepsUnknownChoice(t *testing.T) {
	root, dir := folder(t, map[string]string{"a.sql": "INSERT INTO log VALUES ('x')"}), t.TempDir()
	if err := workspace.OpenStore(dir).Save(root, workspace.State{OpenFiles: []string{"a.sql"}, Conns: map[string]string{"a.sql": "gone"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the choice stays after a quit
		a := startStore(t, root, "", "", dir)
		send(a, "alt+3")
		for _, k := range []string{"f5", "ctrl+r", "ctrl+l"} {
			send(a, k)
			if got := logged(t, a, "local"); got != "" || len(a.conns) != 0 {
				t.Fatalf("%s: the default got %q", k, got)
			}
			shows(t, a, `Unknown connection "gone"`)
		}
		if a.current() != "" {
			t.Error(a.current())
		}
		send(a, "ctrl+q")
	}
	a := startStore(t, root, "", "", dir)
	send(a, "ctrl+t", "home", "enter", "alt+3", "f5")
	if got := logged(t, a, "local"); got != "x" || a.current() != "local" {
		t.Error(got, a.current())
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
	shows(t, a, "No other workspace yet. Press o to open a folder.")
	send(a, "esc")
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
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, first, "", "", dir)
	openTabs(a, "q.sql")
	write(t, a.w.File(), "nonsense = 1")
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

// A message of the old workspace does not change the new one. All commands come
// from Init and Update, as in the program.
func TestLateMessages(t *testing.T) {
	first := folder(t, map[string]string{"q.sql": "SELECT 1", "z.sql": "SELECT 2"})
	second := folder(t, map[string]string{"new.sql": "SELECT 1"})
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, first, "", "", dir)
	openTabs(a, "q.sql")
	send(a, "f5") // a history entry and the schema tree
	var late []tea.Msg
	hold := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			t.Fatal("no command")
		}
		late = append(late, cmd())
	}
	press := func(keys ...string) {
		t.Helper()
		send(a, keys[:len(keys)-1]...)
		_, cmd := a.Update(keyMsg(keys[len(keys)-1]))
		hold(cmd)
	}
	press("alt+2", "end", "enter")          // a file read: z.sql
	press("alt+1", "home", "down", "enter") // a table page
	press("alt+3", "f5")                    // a run result
	press("alt+h")                          // the history
	send(a, "ctrl+t", "end", "enter")       // q.sql uses "other"
	press("alt+1", "enter")                 // a connect
	hold(a.Init())                          // the file list; the panel waits for it
	send(a, "ctrl+o", "enter", "y")
	if a.w.Root != second {
		t.Fatal(screen(a))
	}
	for _, m := range late {
		_, cmd := a.Update(m)
		settle(a, cmd)
	}
	if len(a.tabs) != 0 || len(a.conns) != 0 || a.msg != "" || a.focus != filesID || a.dialog != nil {
		t.Fatal(tabNames(a), a.conns, a.msg, screen(a))
	}
	shows(t, a, "new.sql")
	hides(t, a, "z.sql")
	connect := payload(late[len(late)-2]).(connMsg)
	if _, err := connect.db.Tables(context.Background()); err == nil {
		t.Error("the late database is open")
	}
}

// A switch forgets the database argument and the picks.
func TestSwitchForgetsConnections(t *testing.T) {
	first, second := folder(t, map[string]string{"q.sql": "SELECT 1"}), folder(t, nil)
	makeDB(t, filepath.Join(second, "local.db"), `CREATE TABLE second_only (v TEXT)`)
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := startStore(t, first, "", ordersDB(t), dir)
	send(a, "ctrl+t", "end", "enter") // without a tab: "other"
	openTabs(a, "q.sql")
	send(a, "ctrl+t", "end", "enter")
	if a.picked != "other" || len(a.choices) != 1 {
		t.Fatal(a.picked, a.choices)
	}
	send(a, "ctrl+o", "enter")
	if a.w.Root != second {
		t.Fatal(screen(a))
	}
	if got := a.current(); got != "local" || len(a.choices) != 0 {
		t.Fatal(got, a.choices)
	}
	send(a, "alt+1", "enter")
	shows(t, a, "second_only")
}

// The quit waits until the history of a run is written.
func TestQuitWaitsForHistory(t *testing.T) {
	root, dir := folder(t, map[string]string{"q.sql": "SELECT 1"}), t.TempDir()
	a := startStore(t, root, "", "", dir)
	openTabs(a, "q.sql")
	send(a, "f5")
	_, run := a.Update(keyMsg("f5")) // the run did not start to work
	_, ask := a.Update(keyMsg("ctrl+q"))
	if ask != nil || a.dialog == nil {
		t.Fatal("no question")
	}
	_, quit := a.Update(keyMsg("y"))
	end := background(quit)
	select {
	case <-end:
		t.Fatal("the quit does not wait")
	case <-time.After(200 * time.Millisecond):
	}
	run()
	select {
	case <-end:
	case <-time.After(10 * time.Second):
		t.Fatal("the quit does not end")
	}
	if got, err := workspace.OpenStore(dir).History(root, 10); len(got) != 2 || err != nil {
		t.Error(len(got), err)
	}
}

// switchApp has the workspace first, and second in the list of ctrl+o.
func switchApp(t *testing.T) (a *App, first, second string) {
	t.Helper()
	first, second = folder(t, map[string]string{"q.sql": "SELECT 1"}), folder(t, nil)
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	return startStore(t, first, "", "", dir), first, second
}

// A key during a load stops the question and the list.
func TestKeyStopsLateDialog(t *testing.T) {
	a, first, _ := switchApp(t)
	send(a, "ctrl+o")
	_, load := a.Update(keyMsg("enter"))
	send(a, "down")
	settle(a, load)
	if a.w.Root != first || a.dialog != nil || !strings.Contains(a.msg, "did not switch") {
		t.Error("switch", a.w.Root, a.msg)
	}
	openTabs(a, "q.sql")
	send(a, "f5")
	_, history := a.Update(keyMsg("alt+h"))
	send(a, "down")
	settle(a, history)
	if a.dialog != nil || !strings.Contains(a.msg, "did not open") {
		t.Error("history", a.msg)
	}
}

func TestNoSwitchDuringQuit(t *testing.T) {
	a, first, _ := switchApp(t)
	openTabs(a, "q.sql")
	a.tab().SetText("changed")
	send(a, "ctrl+o")
	_, load := a.Update(keyMsg("enter"))
	send(a, "ctrl+q")
	a.Update(keyMsg("y")) // the quit starts, and does not end yet
	settle(a, load)
	if !a.quitting || a.w.Root != first || a.dialog != nil {
		t.Error("switched during the quit")
	}
}

func TestSwitchToGoneFolder(t *testing.T) {
	a, first, second := switchApp(t)
	send(a, "ctrl+o")
	if err := os.RemoveAll(second); err != nil {
		t.Fatal(err)
	}
	send(a, "enter")
	if a.w.Root != first || !strings.Contains(a.msg, "Cannot switch") {
		t.Error(a.w.Root, a.msg)
	}
}

// pgup and pgdown move by the number of rows on the screen.
func TestDialogPage(t *testing.T) {
	root, dir := folder(t, map[string]string{"q.sql": "SELECT 1"}), t.TempDir()
	a := startStore(t, root, "", "", dir)
	store := workspace.OpenStore(dir)
	for i := range 40 {
		a.w.Connections = append(a.w.Connections, workspace.Connection{Name: fmt.Sprint("c", i), Driver: "sqlite"})
		if err := store.AddHistory(root, workspace.HistoryEntry{Conn: "local", SQL: fmt.Sprint("SELECT ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	for _, c := range []struct {
		open string
		rows int
	}{{"ctrl+t", 12}, {"alt+h", 10}} {
		send(a, c.open, "home")
		shown := 0
		lines := strings.Split(screen(a), "\n")
		for _, line := range lines[:len(lines)-1] { // not the status line
			if strings.Contains(line, "(sqlite)") || strings.Contains(line, "local  SELECT") {
				shown++
			}
		}
		send(a, "pgdown")
		if shown != c.rows || a.dialog.cursor != c.rows {
			t.Errorf("%s: %d rows, the cursor is on %d, want %d", c.open, shown, a.dialog.cursor, c.rows)
		}
		send(a, "esc")
	}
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
	send(a, "alt+1", "home", "down", "enter")
	if got, _ := store.History(root, 10); len(got) != 2 {
		t.Error(got)
	}
	if err := store.AddHistory(root, workspace.HistoryEntry{Conn: "other", SQL: long}); err != nil {
		t.Fatal(err)
	}

	openTabs(a, "e.sql")
	typeText(a, "[]")
	send(a, "left", "alt+2", "alt+h")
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

// The commands of Init with a file argument can end after a switch.
func TestLateInitWithFileArgument(t *testing.T) {
	first := folder(t, map[string]string{"q.sql": "SELECT 1"})
	second := folder(t, map[string]string{"new.sql": "SELECT 1"})
	dir := t.TempDir()
	if err := workspace.OpenStore(dir).Visit(second); err != nil {
		t.Fatal(err)
	}
	a := New(load(t, first), filepath.Join(first, "q.sql"), "", workspace.OpenStore(dir))
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	held := a.Init()
	send(a, "ctrl+o", "enter")
	if a.w.Root != second {
		t.Fatal(screen(a))
	}
	settle(a, held)
	if len(a.tabs) != 0 {
		t.Error("a tab of the old workspace:", tabNames(a))
	}
	if !slices.Equal(a.files.files, []string{"new.sql"}) {
		t.Error("files", a.files.files)
	}
}

// The connections and the temporary tabs are the same in all workspaces. The
// files belong to one workspace.
func TestGlobal(t *testing.T) {
	first, second := folder(t, map[string]string{"q.sql": "SELECT 1"}), folder(t, nil)
	dir := t.TempDir()
	connections := workspace.OldFile(first)
	open := func(root, sqlite string) *App {
		w, err := workspace.Load(root, connections)
		if err != nil {
			t.Fatal(err)
		}
		a := New(w, "", sqlite, workspace.OpenStore(dir))
		a.Auto = true
		cmd := a.Init()
		_, next := a.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
		settle(a, tea.Batch(cmd, next))
		return a
	}
	check := func(a *App) {
		t.Helper()
		i := slices.IndexFunc(a.tabs, func(t *tab) bool { return t.temp && t.Text() == "SELECT 'kept'" })
		if i < 0 {
			t.Fatal("the temporary tab is gone", screen(a))
		}
		a.active = i
		if got := a.current(); got != "other" {
			t.Error("the connection of the tab:", got)
		}
		if len(a.w.Connections) != 2 {
			t.Error(a.w.Connections)
		}
	}
	a := open(first, "")
	typeText(a, "SELECT 'kept'")
	send(a, "esc", "ctrl+t", "end", "enter")
	openTabs(a, "q.sql")
	settle(a, a.loadWorkspace(second))
	if a.w.Root != second || a.dialog != nil || len(a.tabs) != 1 {
		t.Fatal(a.w.Root, len(a.tabs), screen(a))
	}
	check(a)
	if !send(a, "ctrl+q") {
		t.Fatal("the app asks about text that it keeps")
	}
	a = open(first, "")
	if len(a.tabs) != 2 || a.tabs[0].temp {
		t.Error("the file of the workspace is gone", len(a.tabs))
	}
	check(a)
	send(a, "ctrl+q")
	a = open(second, ordersDB(t))
	check(a)
	// A closed tab is gone in all workspaces.
	a.focus = editorID
	send(a, "alt+w", "y", "ctrl+q")
	if got := workspace.OpenStore(dir).Temps(); len(got) != 0 {
		t.Error(got)
	}
}
