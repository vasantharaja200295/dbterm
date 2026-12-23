package ui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

const src = "SELECT 1;\n\nDELETE FROM users\nWHERE id = 1;\nSELECT 2; SELECT 3;\n"

const lineQuestion = "This line is part of a longer statement. Run only this line?"

func texts(p runPlan) (out []string) {
	for _, s := range p.Statements {
		out = append(out, s.Text)
	}
	return
}

func TestPlans(t *testing.T) {
	at := func(s string) int { return strings.Index(src, s) }

	p, _ := planStatement(sqltext.SQLite, src, at("WHERE"))
	if !slices.Equal(texts(p), []string{"DELETE FROM users\nWHERE id = 1"}) {
		t.Error(texts(p))
	}

	if _, err := planStatement(sqltext.SQLite, src, 10); err == nil || err.Error() != "No statement at the cursor" {
		t.Error(err)
	}

	p, _ = planLine(sqltext.SQLite, src, at("DELETE"))
	if !slices.Equal(texts(p), []string{"DELETE FROM users"}) || p.Question != lineQuestion {
		t.Errorf("%+v", p)
	}

	p, _ = planLine(sqltext.SQLite, src, at("SELECT 2"))
	if !slices.Equal(texts(p), []string{"SELECT 2", "SELECT 3"}) || p.Question != "" {
		t.Errorf("%+v", p)
	}
	if len(p.Statements) == 2 && p.Statements[1].Line != 5 {
		t.Error("line", p.Statements[1].Line)
	}

	p, _ = planSelection(sqltext.SQLite, "SELECT 2; SEL")
	if !slices.Equal(texts(p), []string{"SELECT 2", "SEL"}) {
		t.Error(texts(p))
	}

	p, _ = planFile(sqltext.SQLite, src)
	if len(p.Statements) != 4 {
		t.Error(texts(p))
	}
}

func TestPlanLineAsks(t *testing.T) {
	for _, c := range []struct {
		d         sqltext.Dialect
		src, line string
		ask       bool
	}{
		{sqltext.SQLite, "SELECT 1;\nDELETE FROM a", "DELETE", false}, // no delimiter at the end
		{sqltext.SQLite, "SELECT 1\n;", "SELECT", false},
		{sqltext.SQLite, "SELECT 1; SELECT\n2;", "SELECT 1", true},
		{sqltext.SQLite, "SELECT\n1; SELECT 2;", "1;", true},
		{sqltext.SQLite, "/*\nDELETE FROM a;\n*/ SELECT 1;", "DELETE", true},
		{sqltext.SQLite, "/*\nDELETE FROM a;\n*/", "DELETE", true},
		{sqltext.SQLite, "/*\n DELETE FROM a;\n*/ SELECT 1;\nDELETE FROM a;", "DELETE", true}, // the same text in a different place
		{sqltext.SQLite, "SELECT '\nDELETE FROM a;\n';", "DELETE", true},
		{sqltext.Postgres, "SELECT $$\nDELETE FROM a;\n$$;", "DELETE", true},
		{sqltext.MySQL, "DELIMITER //\nDELETE FROM a;\n//\n", "DELETE", true},
		{sqltext.MySQL, "DELIMITER ;\nDELETE FROM a;\n", "DELETE", false},
		{sqltext.SQLite, "DELETE FROM a;\n/*\n DELETE FROM a;\n*/", " DELETE", true}, // the same text before
		// Only comments are before the line.
		{sqltext.SQLite, "-- note\nSELECT 1;", "SELECT", false},
		{sqltext.SQLite, "SELECT 0;\n/* a\nb */\n\n  -- note\n  SELECT 1; SELECT 2", "SELECT 1", false},
		{sqltext.SQLite, "/*+ note */\nSELECT 1;", "SELECT", false},
		{sqltext.Postgres, "/*! note */\nSELECT 1;", "SELECT", false},
		{sqltext.MySQL, "# note\nSELECT 1;", "SELECT", false},
		{sqltext.SQLite, "-- note\nSELECT 1\n+ 1;", "SELECT", true},
		{sqltext.SQLite, "/* a\nSELECT 1 */ SELECT 2;", "SELECT 1", true},
		{sqltext.SQLite, "/* a\n*/ SELECT 2;", "SELECT 2", true},
		{sqltext.Postgres, "/* a\n/* b */ SELECT 1; */ SELECT 2", "/* b", true},
		{sqltext.Postgres, "CREATE FUNCTION f() RETURNS void\nBEGIN ATOMIC\nDELETE FROM a;\nEND;", "DELETE", true},
		// These comments can change the run.
		{sqltext.MySQL, "/*! SET x = 1 */\nSELECT 1;", "SELECT", true},
		{sqltext.MySQL, "/*M! SET x = 1 */\nSELECT 1;", "SELECT", true},
		{sqltext.MySQL, "/*+ hint */\nSELECT 1;", "SELECT", true},
		{sqltext.Postgres, "/*+ SeqScan(a) */\n-- note\nSELECT 1;", "SELECT", true},
	} {
		p, err := planLine(c.d, c.src, strings.Index(c.src, c.line))
		if err != nil || (p.Question == lineQuestion) != c.ask || len(p.Statements) == 0 {
			t.Errorf("%q: %+v %v", c.src, p, err)
		}
	}
}

func TestPlanNothing(t *testing.T) {
	for name, plan := range map[string]func(string) (runPlan, error){
		"selection": func(s string) (runPlan, error) { return planSelection(sqltext.SQLite, s) },
		"statement": func(s string) (runPlan, error) { return planStatement(sqltext.SQLite, s, 0) },
		"line":      func(s string) (runPlan, error) { return planLine(sqltext.SQLite, s, 0) },
		"file":      func(s string) (runPlan, error) { return planFile(sqltext.SQLite, s) },
	} {
		for _, s := range []string{"", " \n", "-- note", ";"} {
			if p, err := plan(s); err == nil || len(p.Statements) > 0 {
				t.Errorf("%s %q: %+v %v", name, s, p, err)
			}
		}
	}
}

// slow does not end without a cancel.
const slow = "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT count(*) FROM c"

// runApp has the SQLite connections "local" (the default) and "other". Both
// have a table "log". It opens the named files. The last one is active.
func runApp(t *testing.T, files map[string]string, open ...string) *App {
	t.Helper()
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"), `CREATE TABLE log (v TEXT)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)`,
		`INSERT INTO users VALUES (1, 'Asha'), (2, 'Ravi'), (3, 'Mei')`)
	makeDB(t, filepath.Join(root, "other.db"), `CREATE TABLE log (v TEXT)`, `CREATE TABLE invoices (id INTEGER)`)
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), `default = "local"
[[connection]]
name = "local"
driver = "sqlite"
path = "local.db"
[[connection]]
name = "other"
driver = "sqlite"
path = "other.db"
`)
	for name, text := range files {
		write(t, filepath.Join(root, name), text)
	}
	a := start(t, load(t, root), "", "")
	for _, name := range open {
		settle(a, a.openFile(filepath.Join(a.w.Root, name)))
	}
	return a
}

// logged returns the values in the table "log" of the database.
func logged(t *testing.T, a *App, conn string) string {
	t.Helper()
	pool, err := sql.Open("sqlite", filepath.Join(a.w.Root, conn+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var s sql.NullString
	if err := pool.QueryRow("SELECT group_concat(v, ' ') FROM (SELECT v FROM log ORDER BY rowid)").Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s.String
}

func shows(t *testing.T, a *App, want ...string) {
	t.Helper()
	got := screen(a)
	for _, line := range strings.Split(got, "\n") {
		if a.dialog == nil && widths.StringWidth(line) != a.width {
			t.Errorf("width %d: %q", widths.StringWidth(line), line)
		}
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
}

func hides(t *testing.T, a *App, bad ...string) {
	t.Helper()
	got := screen(a)
	for _, b := range bad {
		if strings.Contains(got, b) {
			t.Errorf("%q in\n%s", b, got)
		}
	}
}

// dialogText returns the question of the open dialog without line breaks.
func dialogText(a *App) string {
	if a.dialog == nil {
		return ""
	}
	return a.dialog.question
}

// background runs a command that can block. The channel gets its message.
func background(cmd tea.Cmd) chan tea.Msg {
	c := make(chan tea.Msg, 1)
	go func() { c <- cmd() }()
	return c
}

// finish gives the message to the app and runs all commands that follow.
func finish(t *testing.T, a *App, c chan tea.Msg) {
	t.Helper()
	select {
	case msg := <-c:
		_, cmd := a.Update(msg)
		settle(a, cmd)
	case <-time.After(10 * time.Second):
		t.Fatal("the command does not end")
	}
}

// waitFor waits for the work of a background command.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for limit := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("no ", what)
		}
	}
}

func TestRunKeys(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a');\n\nINSERT INTO log\nVALUES ('b');\nINSERT INTO log VALUES ('c'); INSERT INTO log VALUES ('d');"}, "q.sql")
	tb := a.tab()
	want := ""
	check := func(what, add string) {
		t.Helper()
		want = strings.TrimSpace(want + " " + add)
		if got := logged(t, a, "local"); got != want {
			t.Fatalf("%s: %q, want %q\n%s", what, got, want, screen(a))
		}
	}
	send(a, "ctrl+r")
	check("ctrl+r", "a")
	tb.GoTo(2)
	send(a, "ctrl+r")
	check("blank line", "")
	shows(t, a, "No statement at the cursor")
	send(a, "ctrl+l")
	check("ctrl+l on a blank line", "")
	if a.msg == "" {
		t.Error("no message for a blank line")
	}
	tb.GoTo(4)
	send(a, "ctrl+enter")
	check("ctrl+enter", "b")
	tb.GoTo(5)
	send(a, "ctrl+l")
	check("ctrl+l", "c d")
	tb.GoTo(4)
	send(a, "ctrl+l")
	if dialogText(a) != lineQuestion {
		t.Error(dialogText(a))
	}
	send(a, "n")
	check("part of a statement", "")

	// Exactly the selection runs.
	tb.GoTo(5)
	for range len("INSERT INTO log VALUES ('c')") {
		send(a, "shift+right")
	}
	send(a, "ctrl+r")
	check("selection", "c")
	tb.GoTo(2)
	send(a, "shift+down", "ctrl+r")
	check("empty selection", "")
	if a.msg == "" {
		t.Error("no message for an empty selection")
	}

	tb.SetText("INSERT INTO log VALUES ('unsaved')")
	send(a, "f5")
	check("f5", "unsaved")
	if !tb.Dirty() {
		t.Error("f5 saves the file")
	}
	for _, panel := range []string{"alt+2", "alt+1", "alt+4"} {
		send(a, panel, "ctrl+r", "ctrl+l", "f5", "ctrl+enter")
		if a.dialog != nil {
			t.Fatal(dialogText(a))
		}
		check(panel, "")
	}
}

func TestResults(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "-- all users\nSELECT id, name\nFROM users;\nUPDATE users SET name = 'x' WHERE id > 1;\nCREATE TABLE made (i);\nUPDATE users SET id = 9 WHERE id = 100;\nDELETE FROM users WHERE id = 1"}, "q.sql")
	a.tab().SetText(strings.Join(strings.SplitN(a.tab().Text(), "\n", 6)[:5], "\n"))
	send(a, "f5")
	shows(t, a, "Results  1/3  3 rows", " ms", "SELECT id, name FROM users", "Asha")
	hides(t, a, "running")
	t.Log("\n" + screen(a))
	send(a, "alt+4", "[")
	shows(t, a, "1/3")
	send(a, "]")
	shows(t, a, "2/3", "2 rows changed", "UPDATE users SET name")
	send(a, "]")
	shows(t, a, "3/3", "Done", "CREATE TABLE made")
	send(a, "]")
	shows(t, a, "3/3")
	send(a, "[", "[")
	shows(t, a, "1/3", "Asha")

	a.tab().SetText("DELETE FROM users WHERE id = 1; DELETE FROM users WHERE id = 1")
	send(a, "alt+3", "f5")
	shows(t, a, "1/2", "1 row changed")
	send(a, "alt+4", "]")
	shows(t, a, "2/2", "0 rows changed")

	a.w.MaxRows = 2
	a.tab().SetText("SELECT 1 AS n UNION ALL SELECT 2 UNION ALL SELECT 3")
	send(a, "alt+3", "f5")
	shows(t, a, "1/1", "first 2 rows")
	a.tab().SetText("SELECT 1 AS n UNION ALL SELECT 2")
	send(a, "f5")
	shows(t, a, "1/1", "2 rows")
	hides(t, a, "first 2")
}

func TestRunError(t *testing.T) {
	text := "INSERT INTO log VALUES ('a');\n\n\n\nSELECT * FROM missing;\nINSERT INTO log VALUES ('b');"
	a := runApp(t, map[string]string{"q.sql": text, "z.sql": "SELECT 1"}, "z.sql", "q.sql")
	tb := a.tab()
	line := func() int { return strings.Count(tb.Text()[:tb.Offset()], "\n") + 1 }
	send(a, "f5")
	shows(t, a, "2/2", "Statement 2, line 5:", "no such table", "SELECT * FROM missing")
	if line() != 5 || logged(t, a, "local") != "a" {
		t.Error(line(), logged(t, a, "local"))
	}
	send(a, "alt+4", "[")
	shows(t, a, "1/2", "1 row changed")

	// The line of a selection is a line of the file.
	a.focus = editorID
	tb.GoTo(4)
	send(a, "shift+down", "shift+down", "ctrl+r")
	shows(t, a, "Statement 1, line 5:")
	if line() != 5 {
		t.Error("selection: line", line())
	}

	// A late error does not change the active tab or the focus.
	tb.GoTo(1)
	_, cmd := a.Update(keyMsg("f5"))
	send(a, "ctrl+pgup", "alt+2")
	settle(a, cmd)
	if a.active != 0 || a.focus != filesID || line() != 5 {
		t.Error(a.active, a.focus, line())
	}

	// The text changed after the key press, so line 5 is not the same line.
	send(a, "ctrl+pgdown", "alt+3")
	tb.GoTo(1)
	_, cmd = a.Update(keyMsg("f5"))
	send(a, "x")
	settle(a, cmd)
	shows(t, a, "Statement 2, line 5:")
	if line() != 1 {
		t.Error("the cursor moved in a changed text:", line())
	}

	_, cmd = a.Update(keyMsg("f5"))
	a.closeTab(tb)
	settle(a, cmd) // no panic
}

func TestOneRun(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a')"}, "q.sql")
	for _, want := range []string{"a", "a a"} { // while it connects, and on an open connection
		_, first := a.Update(keyMsg("f5"))
		_, second := a.Update(keyMsg("f5"))
		if first == nil || second != nil {
			t.Fatal("want exactly one run")
		}
		shows(t, a, "A query is already running. Press alt+x to cancel it.", "running")
		settle(a, first)
		a.msg = ""
		hides(t, a, "running")
		if got := logged(t, a, "local"); got != want {
			t.Fatal(got)
		}
	}
}

func TestCancelRun(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "BEGIN;\nINSERT INTO log VALUES ('a');\n" + slow + ";\nINSERT INTO log VALUES ('b')"}, "q.sql")
	send(a, "alt+1", "enter", "alt+3") // connect
	for _, keys := range [][]string{{"alt+x"}, {"alt+4", "esc"}} {
		a.focus = editorID
		a.tab().GoTo(1)
		_, cmd := a.Update(keyMsg("f5"))
		c := background(cmd)
		shows(t, a, "running")
		waitFor(t, "two results", func() bool { _, total := a.conns["local"].run.bounds(); return total == 2 })
		send(a, keys...)
		finish(t, a, c)
		shows(t, a, "3/3", "Cancelled", "TX open")
		hides(t, a, "running", "Statement 3")
		if a.tab().Offset() != 0 {
			t.Error("a cancel moves the cursor")
		}
		a.tab().SetText("ROLLBACK;" + slow)
		send(a, "alt+3")
		_, cmd = a.Update(keyMsg("ctrl+r")) // the cursor is on ROLLBACK
		settle(a, cmd)
		hides(t, a, "TX open")
		a.tab().Undo()
	}
	send(a, "alt+x") // nothing to cancel
	if got := logged(t, a, "local"); got != "" {
		t.Error(got)
	}
}

func TestCancelConnect(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a')"}, "q.sql")
	_, connect := a.Update(keyMsg("f5"))
	send(a, "alt+x")
	shows(t, a, "Cancelled")
	hides(t, a, "running")
	settle(a, connect)
	if got := logged(t, a, "local"); got != "" {
		t.Error("the cancelled run ran", got)
	}
	send(a, "f5")
	if got := logged(t, a, "local"); got != "a" {
		t.Error(got)
	}
}

func TestConnectFails(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SELECT 7"}, "q.sql")
	path := filepath.Join(a.w.Root, "local.db")
	if err := os.Rename(path, path+".x"); err != nil {
		t.Fatal(err)
	}
	send(a, "f5")
	hides(t, a, "running")
	if got := strings.Join(a.shown().resultsView(70, 10), "\n"); !strings.Contains(got, "open database") {
		t.Error(got)
	}
	if err := os.Rename(path+".x", path); err != nil {
		t.Fatal(err)
	}
	send(a, "f5")
	shows(t, a, "1/1  1 row")
}

// A question, a slow connect or a tab change does not change what runs.
func TestRunIsFixed(t *testing.T) {
	a := runApp(t, map[string]string{
		"one.sql": "INSERT INTO log VALUES ('one'),\n('two')",
		"two.sql": "-- @conn other\nINSERT INTO log VALUES ('wrong')"}, "two.sql", "one.sql")
	one := a.tab()
	change := func() {
		one.SetText("INSERT INTO log VALUES ('changed')")
		a.active = 0
	}
	_, connect := a.Update(keyMsg("f5"))
	change()
	settle(a, connect)
	if l, o := logged(t, a, "local"), logged(t, a, "other"); l != "one two" || o != "" {
		t.Fatalf("connect: %q %q", l, o)
	}

	a.active = 1
	one.SetText("SELECT 1\n, 2;")
	one.GoTo(1)
	send(a, "ctrl+l")
	change()
	send(a, "y")
	shows(t, a, "two.sql")
	a.active = 1
	shows(t, a, "1/1  1 row", "SELECT 1")
	if l, o := logged(t, a, "local"), logged(t, a, "other"); l != "one two" || o != "" {
		t.Fatalf("question: %q %q", l, o)
	}
}

func TestConnOrder(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a')", "z.sql": "SELECT 1"}, "z.sql", "q.sql")
	conn := func(want string) {
		t.Helper()
		if got, err := a.connFor(a.tab()); got != want || err != nil || a.current() != want {
			t.Fatalf("%q %v, want %q", got, err, want)
		}
	}
	conn("local")
	send(a, "ctrl+t")
	shows(t, a, "local", "other")
	send(a, "esc")
	if a.dialog != nil {
		t.Fatal("esc does not close the list")
	}
	conn("local")
	send(a, "ctrl+t", "down", "enter")
	conn("other")
	shows(t, a, "SCHEMA  other (sq")
	send(a, "f5")
	if logged(t, a, "local") != "" || logged(t, a, "other") != "a" {
		t.Error("the run is not on the picked connection")
	}

	// The choice is only for that file.
	send(a, "ctrl+pgup")
	conn("local")
	send(a, "ctrl+pgdown")
	conn("other")

	// The comment is first, also if it is not saved.
	text := a.tab().Text()
	a.tab().SetText("-- @conn local\n" + text)
	conn("local")
	send(a, "ctrl+t")
	const refused = "This file uses @conn %s. Change the comment to use a different connection."
	if got := dialogText(a); got != fmt.Sprintf(refused, "local") {
		t.Error(got)
	}
	send(a, "down", "enter")
	conn("local") // the pick does not replace the comment

	// With a problem in the comment, the list opens. The user can add the
	// connection there, but a pick does not replace the comment.
	for comment, want := range map[string]string{"-- @conn nope": fmt.Sprintf(refused, "nope"), "-- @conn: other": "The @conn comment is not valid. Use: -- @conn name"} {
		a.tab().SetText(comment + "\n" + text)
		before := fmt.Sprint(a.choices, a.picked)
		send(a, "ctrl+t")
		shows(t, a, "local (sqlite)", "a  Add")
		send(a, "down", "enter")
		if a.msg != want || a.dialog != nil || a.current() != "" || fmt.Sprint(a.choices, a.picked) != before {
			t.Errorf("%s: %q %q %v", comment, a.msg, a.current(), a.choices)
		}
	}
	a.tab().SetText("-- @conn added\n" + text)
	send(a, "ctrl+t", "a")
	fill(a, "added")
	send(a, "left", "tab") // sqlite
	fill(a, "other.db")
	send(a, "enter")
	conn("added")

	a.tab().SetText("-- @conn nope\n" + text)
	send(a, "f5", "ctrl+l", "ctrl+r")
	if a.dialog != nil || logged(t, a, "local") != "" || logged(t, a, "other") != "a" {
		t.Error("a run with an unknown connection")
	}
	if name, err := a.connFor(a.tab()); name != "" || err == nil {
		t.Error(name, err)
	}
	send(a, "right") // the message goes away, the problem stays
	hides(t, a, "local (sqlite)", "other (sqlite)")
	if got := strings.Join(a.shown().schemaView(60, 5, false), ""); !strings.Contains(got, "nope") {
		t.Error(got)
	}
	if !strings.Contains(a.status(a.shown()), "nope") {
		t.Error(a.status(a.shown()))
	}

	// Without a tab: the last choice.
	a.tabs, a.active = nil, 0
	conn("other")
	// A file that opens again keeps its choice.
	settle(a, a.openFile(filepath.Join(a.w.Root, "q.sql")))
	conn("other")
}

// Each rule for the connection of a file, with each way to run. The row shows
// the database that got the SQL.
func TestRowGoesTo(t *testing.T) {
	const insert = "INSERT INTO log VALUES ('x')"
	choose := func(name string) func(a *App) {
		return func(a *App) { a.choices = map[string]string{a.choiceKey(filepath.Join(a.w.Root, "q.sql")): name} }
	}
	cases := []struct {
		name, comment string
		setup         func(a *App)
		want          string // the connection, or "" if nothing runs
		status        string // a part of the status bar
	}{
		{"default", "", nil, "local", "local (sqlite)"},
		{"choice", "", choose("other"), "other", "other (sqlite)"},
		{"comment", "-- @conn other\n", nil, "other", "other (sqlite)"},
		{"comment before choice", "-- @conn local\n", choose("other"), "local", "local (sqlite)"},
		{"comment after a block comment", "/* report\n */\n-- @conn other\n", nil, "other", "other (sqlite)"},
		{"unknown comment", "-- @conn nope\n", choose("other"), "", "nope"},
		{"unknown choice", "", choose("gone"), "", "gone"},
		{"no default", "", func(a *App) { a.w.Default = "" }, "", "no connection"},
		{"comment switched off", "-- -- @conn other\n", nil, "local", "local (sqlite)"},
		{"address", "-- me@conn.example\n", nil, "local", "local (sqlite)"},
		{"two names", "-- @conn other\n-- @conn local\n", nil, "", "-- @conn name"},
	}
	for _, bad := range []string{"-- @conn: other", "-- @conn=other", "-- @Conn other", "-- @conn", "/* @conn other */", "# @conn other",
		"--- @conn other", "---- @conn other ----", "--! @conn other", "-- - @conn other", "-- <@conn other>", "-- [@conn other]",
		"/*-- @conn other */", "-- @connection other", "## @conn other"} {
		cases = append(cases, struct {
			name, comment string
			setup         func(a *App)
			want, status  string
		}{bad, bad + "\n", nil, "", "-- @conn name"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := runApp(t, map[string]string{"q.sql": c.comment + insert}, "q.sql")
			if c.setup != nil {
				c.setup(a)
			}
			a.tab().GoTo(strings.Count(c.comment, "\n") + 1)
			if got := ansi.Strip(a.status(a.shown())); !strings.Contains(got, c.status) {
				t.Errorf("status %q", got)
			}
			if c.want == "" {
				hides(t, a, "SCHEMA  local", "SCHEMA  other")
			}
			runs := 0
			for name, run := range map[string]func(){
				"statement": func() { send(a, "ctrl+r") },
				"line":      func() { send(a, "ctrl+l") },
				"file":      func() { send(a, "f5") },
				"selection": func() {
					for range len(insert) {
						send(a, "shift+right")
					}
					send(a, "ctrl+r")
				},
				"disk": func() {
					if send(a, "alt+2", "r"); a.dialog != nil {
						send(a, "y")
					}
				},
			} {
				a.dialog, a.focus = nil, editorID
				a.tab().GoTo(strings.Count(c.comment, "\n") + 1)
				run()
				runs++
				for _, conn := range []string{"local", "other"} {
					want := ""
					if conn == c.want {
						want = strings.TrimSpace(strings.Repeat("x ", runs))
					}
					if got := logged(t, a, conn); got != want {
						t.Fatalf("%s: %s has %q, want %q", name, conn, got, want)
					}
				}
				if c.want == "" && a.msg == "" && a.dialog == nil {
					t.Errorf("%s: no message", name)
				}
			}
		})
	}

	t.Run("command line", func(t *testing.T) {
		b := runApp(t, map[string]string{"q.sql": insert})
		path := filepath.Join(b.w.Root, "arg.db")
		makeDB(t, path, "CREATE TABLE log (v TEXT)")
		a := start(t, load(t, b.w.Root), "", path)
		openTabs(a, "q.sql")
		send(a, "f5")
		if got := logged(t, a, "arg") + "|" + logged(t, a, "local"); got != "x|" {
			t.Error(got)
		}
	})
}

func TestNoConnection(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('a')"}, "q.sql")
	a.w.Default = ""
	send(a, "f5")
	if a.dialog == nil || len(a.conns) != 0 {
		t.Fatal("no connection list")
	}
	send(a, "enter")
	if a.current() != "local" || logged(t, a, "local") != "" {
		t.Error("the pick runs the file")
	}
	a.w.Connections, a.choices = nil, nil
	send(a, "f5")
	if a.dialog != nil || a.msg == "" {
		t.Error("no message without connections")
	}
}

func TestTempInList(t *testing.T) {
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "local.db"))
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), "default = \"local\"\n[[connection]]\nname = \"local\"\ndriver = \"sqlite\"\npath = \"local.db\"\n")
	a := start(t, load(t, root), "", ordersDB(t))
	if a.current() != "app.db" {
		t.Fatal(a.current())
	}
	send(a, "ctrl+t")
	shows(t, a, "app.db", "local")
	send(a, "home", "enter")
	first := a.current()
	send(a, "ctrl+t", "end", "enter")
	if a.current() == first {
		t.Error("the list has one connection")
	}
}

func TestTwoConnections(t *testing.T) {
	a := runApp(t, map[string]string{
		"l.sql": "SELECT 'L' || 77", "o.sql": "-- @conn other\nSELECT 'O' || 77"}, "l.sql", "o.sql")
	send(a, "f5", "ctrl+pgup", "f5")
	shows(t, a, "SCHEMA  local", "users", "L77")
	hides(t, a, "invoices", "O77", "SCHEMA  other")
	send(a, "ctrl+pgdown")
	shows(t, a, "SCHEMA  other", "invoices", "O77")
	hides(t, a, "users", "L77")

	// A table view stays with its connection.
	send(a, "alt+1", "down", "enter")
	shows(t, a, "Results  invoices")
	send(a, "ctrl+pgup")
	shows(t, a, "L77")

	// Both run at the same time. The first cancel stops only the current one.
	a.tabs[0].SetText(slow)
	a.tabs[1].SetText("-- @conn other\n" + slow)
	a.focus = editorID
	_, cmd := a.Update(keyMsg("f5"))
	one := background(cmd)
	send(a, "ctrl+pgdown")
	hides(t, a, "running")
	_, cmd = a.Update(keyMsg("f5"))
	two := background(cmd)
	time.Sleep(50 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, two)
	shows(t, a, "Cancelled")
	hides(t, a, "running")
	send(a, "ctrl+pgup")
	shows(t, a, "running")
	hides(t, a, "Cancelled")
	// The current connection has no work now. esc stops only the current one.
	send(a, "ctrl+pgdown", "alt+4", "esc")
	shows(t, a, "No query is running")
	send(a, "alt+x")
	shows(t, a, "Stopping the query on local")
	finish(t, a, one)
	shows(t, a, "local: Cancelled")
	hides(t, a, "Stopping")
	send(a, "alt+x")
	shows(t, a, "No query is running")
}

// alt+x stops the work of a different connection only if the current one has
// none, and one thing for each key.
func TestCancelOther(t *testing.T) {
	a := runApp(t, map[string]string{"l.sql": "SELECT 1", "o.sql": "-- @conn other\n" + slow}, "l.sql", "o.sql")
	for _, conn := range []string{"local", "other"} {
		_, cmd := a.conn(conn)
		settle(a, cmd)
	}
	var stopped []string
	stop := func(name string) func() { return func() { stopped = append(stopped, name) } }
	l, o := a.conns["local"], a.conns["other"]
	check := func(key, want, message string) {
		t.Helper()
		stopped = nil
		send(a, key)
		if got := strings.Join(stopped, " "); got != want {
			t.Errorf("%s stopped %q, want %q", key, got, want)
		}
		if !strings.Contains(a.msg, message) || message == "" && a.msg != "" {
			t.Errorf("%s: message %q, want %q", key, a.msg, message)
		}
	}
	a.focus = resultsID // the current connection is "other"
	l.write = &activeWrite{stop("local write")}
	l.export = &activeExport{cancel: stop("local export")}
	o.export = &activeExport{cancel: stop("other export")}
	check("alt+x", "other export", stopExportText)
	o.export = nil
	check("esc", "", "No query is running")
	check("alt+x", "local write", "Stopping the write on local…")
	a.applied(appliedMsg{conn: "local", state: l, err: context.Canceled})
	check("alt+x", "local export", "Stopping the export on local…")
	a.exported(exportedMsg{conn: "local", state: l, err: context.Canceled})
	hides(t, a, "Stopping")
	check("alt+x", "", "No query is running")

	// A run that waits for its connection.
	d := l.db
	l.db, l.opening = nil, true
	defer func() { l.db = d }()
	a.startRun(newRun(runPlan{Conn: "local", Statements: planned("SELECT 1")}))
	check("alt+x", "", "local: Cancelled")
	if l.running() {
		t.Error("the run waits")
	}
}

// A table that loads stops, and enter loads it again.
func TestCancelTable(t *testing.T) {
	for _, k := range []string{"alt+x", "esc"} {
		a := twoTables(t)
		send(a, "down")
		_, load := a.Update(keyMsg("enter"))
		a.focus = resultsID
		shows(t, a, "loading…")
		send(a, k)
		settle(a, load)
		shows(t, a, "Cancelled", "press enter to try again")
		hides(t, a, "loading…", "context canceled")
		send(a, "enter")
		if n := len(a.view().grid.res.Rows); n != 1 || a.view().table.err != "" {
			t.Errorf("%s: %d rows, %q", k, n, a.view().table.err)
		}
	}

	// The next page stops too, and the rows stay.
	a := start(t, load(t, t.TempDir()), "", ordersDB(t))
	send(a, "alt+1", "enter", "down", "enter", "alt+4")
	_, page := a.Update(keyMsg("ctrl+end"))
	send(a, "alt+x")
	settle(a, page)
	shows(t, a, "Cancelled")
	if n := len(a.view().grid.res.Rows); n != 200 {
		t.Error(n, "rows")
	}
	send(a, "enter")
	if n := len(a.view().grid.res.Rows); n != 400 {
		t.Error(n, "rows after enter")
	}

	// An active run is first. The next key stops the table.
	a = runApp(t, map[string]string{"q.sql": slow}, "q.sql")
	send(a, "alt+1", "enter", "alt+3")
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	page = a.openTable("local", "", "users")
	send(a, "alt+x")
	if s := a.view(); s.run.ctx.Err() == nil || s.table.ctx.Err() != nil {
		t.Error("run", s.run.ctx.Err(), "table", s.table.ctx.Err())
	}
	finish(t, a, run)
	send(a, "alt+x")
	settle(a, page)
	if got := a.view().table.err; got != "Cancelled" {
		t.Error(got)
	}
}

func TestLateSchema(t *testing.T) {
	a := runApp(t, map[string]string{"l.sql": "", "o.sql": "-- @conn other"}, "l.sql", "o.sql")
	_, late := a.Update(keyMsg("alt+1"))
	settle(a, late)
	_, late = a.Update(keyMsg("enter"))
	send(a, "ctrl+pgup", "enter")
	settle(a, late)
	shows(t, a, "SCHEMA  local", "users")
	hides(t, a, "invoices")
}

func TestRunFromFiles(t *testing.T) {
	seed := "INSERT INTO log VALUES ('1');\nINSERT INTO log VALUES ('2');\nINSERT INTO log VALUES ('3');"
	a := runApp(t, map[string]string{"seed.sql": seed}, "seed.sql")
	path := filepath.Join(a.w.Root, "seed.sql")
	send(a, "alt+2", "r")
	if got := dialogText(a); got != "Run seed.sql on local? It has 3 statements." {
		t.Fatal(got)
	}
	send(a, "enter") // the default is no
	if logged(t, a, "local") != "" {
		t.Fatal("no runs the file")
	}

	// The file on disk runs, not the tab. A change after the question has no effect.
	a.tab().SetText("INSERT INTO log VALUES ('tab')")
	send(a, "r")
	if got := dialogText(a); got != "Run seed.sql on local? It has 3 statements. The text in the tab is different and does not run." {
		t.Fatal(got)
	}
	write(t, path, "INSERT INTO log VALUES ('late')")
	send(a, "y")
	if got := logged(t, a, "local"); got != "1 2 3" {
		t.Fatal(got)
	}
	shows(t, a, "1/3")

	// The connection is the one of the file, not of the active tab.
	send(a, "ctrl+t", "end", "enter") // seed.sql on other
	send(a, "r")
	if got := dialogText(a); !strings.HasPrefix(got, "Run seed.sql on other? It has 1 statement. The text in the tab") {
		t.Fatal(got)
	}
	// Another program changed the file. The tab is clean, but it is different.
	send(a, "n")
	a.tab().SetText(seed)
	send(a, "r")
	if got := dialogText(a); a.tab().Dirty() || !strings.HasSuffix(got, "The text in the tab is different and does not run.") {
		t.Fatal(got)
	}
	// The tab has unsaved text, but the file has the same text.
	send(a, "n")
	a.tab().SetText("INSERT INTO log VALUES ('late')")
	send(a, "r")
	if got := dialogText(a); !a.tab().Dirty() || got != "Run seed.sql on other? It has 1 statement." {
		t.Fatal(got)
	}
	send(a, "n", "alt+w", "y", "r")
	if got := dialogText(a); got != "Run seed.sql on other? It has 1 statement." {
		t.Fatal(got)
	}
	send(a, "n")
	write(t, path, "\ufeff-- @conn local\r\nINSERT INTO log VALUES ('⇥');\nSELECT * FROM missing") // the editor refuses it
	send(a, "r")
	if got := dialogText(a); got != "Run seed.sql on local? It has 2 statements." {
		t.Fatal(got)
	}
	send(a, "y")
	if got := logged(t, a, "local"); got != "1 2 3 ⇥" || logged(t, a, "other") != "" {
		t.Fatal(got)
	}
	// "other" is current, so the panels do not show the run.
	shows(t, a, "SCHEMA  other", "local: Statement 2, line 3:")

	write(t, path, "-- @conn nope\nSELECT 1")
	send(a, "r")
	if a.dialog != nil || !strings.Contains(a.msg, "nope") {
		t.Error(a.msg)
	}
	write(t, path, "-- nothing")
	send(a, "r")
	if a.dialog != nil || a.msg == "" {
		t.Error(a.msg)
	}

	write(t, path, seed)
	for name, set := range map[string]func(){
		"loading": func() { a.files.loading = true },
		"error":   func() { a.files.err = "no access" },
	} {
		set()
		if send(a, "r"); a.dialog != nil {
			t.Error(name, dialogText(a))
			send(a, "n")
		}
		a.files.loading, a.files.err = false, ""
	}

	// A question that comes late must not get the next key as its answer.
	_, read := a.Update(keyMsg("r"))
	send(a, "down")
	settle(a, read)
	if a.dialog != nil {
		t.Error("a late question is open")
	}
}

func TestQuitAsks(t *testing.T) {
	a := runApp(t, map[string]string{"l.sql": "BEGIN; INSERT INTO log VALUES ('a')", "o.sql": "-- @conn other\n" + slow}, "l.sql", "o.sql")
	send(a, "ctrl+pgup", "f5")
	shows(t, a, "TX open")
	send(a, "ctrl+pgdown")
	hides(t, a, "TX open")
	if send(a, "ctrl+q") || !strings.Contains(dialogText(a), "transaction") || !strings.Contains(dialogText(a), "local") {
		t.Fatal(dialogText(a))
	}
	send(a, "enter") // the default is no
	a.focus = editorID
	_, cmd := a.Update(keyMsg("f5"))
	settle2 := background(cmd) // connects
	finish2 := func() chan tea.Msg {
		_, cmd := a.Update(<-settle2)
		batch := cmd().(tea.BatchMsg)
		return background(batch[0])
	}()
	send(a, "x")
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if send(a, "ctrl+q") || a.dialog != nil {
		t.Fatal("a quit without a visible question")
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	send(a, "ctrl+q")
	for _, want := range []string{"Unsaved text in o.sql", "transaction", "local", "query", "other"} {
		if !strings.Contains(dialogText(a), want) {
			t.Errorf("no %q in %q", want, dialogText(a))
		}
	}
	began := time.Now()
	if !send(a, "y") {
		t.Fatal("no quit")
	}
	if time.Since(began) > closeLimit {
		t.Error("the quit waits for the query")
	}
	select {
	case <-finish2:
	case <-time.After(5 * time.Second):
		t.Error("the run does not end")
	}
	if got := logged(t, a, "local"); got != "" {
		t.Error("the transaction is not rolled back:", got)
	}
}

func TestSchemaLoadsAgain(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "CREATE TABLE aaa (i)"}, "q.sql")
	send(a, "alt+1", "enter", "down", "down", "right", "down", "down") // open users, go to its last column
	node := func() string { s := a.view(); return s.schema.rows()[s.schema.cursor].text }
	if node() != "name TEXT" {
		t.Fatal(node())
	}
	send(a, "alt+3", "f5")
	shows(t, a, "aaa", "id INTEGER")
	if node() != "name TEXT" {
		t.Error("the cursor moved to", node())
	}
	run := func(s string) {
		a.tab().SetText(s)
		send(a, "f5")
	}
	tree := func(want, bad string) {
		t.Helper()
		got := strings.Join(a.shown().schemaView(40, 20, false), "\n")
		if !strings.Contains(got, want) || bad != "" && strings.Contains(got, bad) {
			t.Errorf("want %q, not %q, in\n%s", want, bad, got)
		}
	}
	run("ALTER TABLE users ADD COLUMN age INTEGER; DROP TABLE aaa")
	tree("age INTEGER", "aaa")
	if node() != "name TEXT" {
		t.Error("the cursor moved to", node())
	}

	run("CREATE INDEX by_name ON users (name)")
	for node() != "by_name (name)" {
		send(a, "alt+1", "down", "alt+3")
	}
	run("ALTER TABLE users ADD COLUMN zip TEXT")
	if tree("zip TEXT", ""); node() != "by_name (name)" {
		t.Error("the cursor moved to", node())
	}

	// An open table in a closed group also loads again.
	send(a, "alt+1", "home", "enter", "alt+3")
	run("ALTER TABLE users ADD COLUMN town TEXT")
	send(a, "alt+1", "home", "enter", "alt+3")
	tree("town TEXT", "Loading")

	// Another connection sees the table only after the commit.
	run("BEGIN; CREATE TABLE bbb (i)")
	run("COMMIT")
	tree("bbb", "")
	run("DROP TABLE users")
	tree("bbb", "users")
	run("CREATE TABLE ccc (i); SELECT * FROM missing") // also after an error
	tree("ccc", "")
}

func TestTableAndRun(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SELECT 1234 + 1"}, "q.sql")
	send(a, "alt+1", "enter", "down", "down")
	_, page := a.Update(keyMsg("enter")) // the table users
	late := page()
	send(a, "alt+3", "f5")
	a.Update(late)
	shows(t, a, "1235", "1/1")
	hides(t, a, "Asha")
	send(a, "alt+1")
	_, page = a.Update(keyMsg("enter"))
	send(a, "alt+3", "f5")
	if err := payload(page()).(pageMsg).result.Err; !errors.Is(err, context.Canceled) {
		t.Error("the old table still loads:", err)
	}

	// The table is newer than the run.
	_, run := a.Update(keyMsg("f5"))
	send(a, "alt+1", "enter")
	settle(a, run)
	shows(t, a, "Asha", "Results  users")
	hides(t, a, "1235")
}

func TestRunKeepsLastResults(t *testing.T) {
	r := newRun(runPlan{})
	done := make(chan struct{})
	go func() { // no reader
		for i := range 200 {
			r.put(i, db.Result{Line: i + 1})
		}
		r.end(nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the run blocks without a reader")
	}
	if len(r.results) != 50 || r.total != 200 || r.results[0].Line != 151 {
		t.Error(len(r.results), r.total)
	}

	var b strings.Builder
	for i := range 60 {
		fmt.Fprintf(&b, "SELECT 'row %d';\n", i+1)
	}
	a := runApp(t, map[string]string{"q.sql": b.String()}, "q.sql")
	send(a, "f5", "alt+4")
	shows(t, a, "11/60", "row 11")
	send(a, "[")
	shows(t, a, "11/60", "50")
	send(a, "]")
	shows(t, a, "12/60", "row 12")
}

// The status bar keeps the state in a narrow window and with a long message.
func TestStatusState(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "BEGIN"}, "q.sql")
	send(a, "f5")
	a.w.Root = filepath.Join(a.w.Root, strings.Repeat("long", 30))
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	shows(t, a, "TX open", "local (sqlite)")
	a.msg = strings.Repeat("message ", 20)
	shows(t, a, "TX open", "message")
	a.msg = ""
	a.tab().SetText("COMMIT")
	send(a, "f5")
	hides(t, a, "TX open")
}

// One file can have two paths, for example with a different letter case.
func TestChoiceOfTwoPaths(t *testing.T) {
	a := runApp(t, map[string]string{"a.sql": "SELECT 1", "b.sql": "SELECT 2", "c.sql": "SELECT 3"}, "b.sql", "a.sql")
	send(a, "ctrl+t", "end", "enter", "ctrl+pgup", "ctrl+t", "home", "enter") // a.sql on other, b.sql on local
	link := func(name string) {
		t.Helper()
		path := filepath.Join(a.w.Root, name)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(a.w.Root, "a.sql"), path); err != nil {
			t.Skip("no hard links:", err)
		}
	}
	question := func(name string) string {
		t.Helper()
		send(a, "alt+2", "home")
		for a.files.rows()[a.files.cursor].path != name {
			send(a, "down")
		}
		send(a, "r")
		got := dialogText(a)
		send(a, "n")
		return got
	}
	// b.sql has its own choice, but the open tab of the same file decides.
	link("b.sql")
	a.closeTab(a.tabs[0])
	if got := question("b.sql"); !strings.HasPrefix(got, "Run b.sql on other?") {
		t.Error(got)
	}
	// c.sql has no choice and no tab. It is the same file as a.sql.
	// b.sql is also that file now, so remove its choice: else one of two wins.
	delete(a.choices, filepath.Join(a.w.Root, "b.sql"))
	link("c.sql")
	a.closeTab(a.tabs[0])
	if got := question("c.sql"); !strings.HasPrefix(got, "Run c.sql on other?") {
		t.Error(got)
	}
}

func TestCursorLeavesGoneNode(t *testing.T) {
	for _, c := range []struct{ on, sql, want string }{
		{"users", "DROP TABLE users", "tables"},
		{"name TEXT", "DROP TABLE users", "tables"},
		{"users", "ALTER TABLE users RENAME TO aaa", "tables"},
		{"name TEXT", "ALTER TABLE users RENAME TO aaa", "tables"},
		{"seen", "DROP VIEW seen", "tables"},                         // the header "views" is gone too
		{"name TEXT", "ALTER TABLE users RENAME name TO n", "users"}, // a column
		{"by_id (id)", "DROP INDEX by_id", "users"},
		{"zeta", "ALTER TABLE users ADD COLUMN age INTEGER; DROP TABLE log", "zeta"},
	} {
		a := runApp(t, map[string]string{"q.sql": "CREATE TABLE zeta (i); CREATE VIEW seen AS SELECT 1 AS i; CREATE INDEX by_id ON users (id)"}, "q.sql")
		send(a, "f5", "alt+1")
		node := func() string { a.View(); s := &a.view().schema; return s.rows()[s.cursor].text }
		find := func(want string) {
			send(a, "home")
			for range 20 {
				if node() == want {
					return
				}
				send(a, "down")
			}
			t.Fatal("no node", want)
		}
		find("users")
		send(a, "right")
		find(c.on)
		a.tab().SetText(c.sql)
		send(a, "alt+3", "f5")
		if node() != c.want {
			t.Errorf("%s on %q: the cursor is on %q, want %q", c.sql, c.on, node(), c.want)
		}
	}
}

func TestStartMessage(t *testing.T) {
	a := runApp(t, map[string]string{"l.sql": "SELECT 1", "seed.sql": "-- @conn other\nSELECT 2", "slow.sql": "-- @conn other\n" + slow}, "slow.sql", "l.sql")
	begin := func() tea.Cmd {
		_, cmd := a.Update(keyMsg("y"))
		return cmd
	}
	send(a, "alt+2", "home", "down", "r")
	cmd := begin()
	if a.msg != "Running seed.sql on other" {
		t.Error(a.msg)
	}
	settle(a, cmd)
	if a.msg != "other: 1 statement done" {
		t.Error(a.msg)
	}
	send(a, "home", "r")
	cmd = begin()
	if a.msg != "" { // the status bar shows "running"
		t.Error(a.msg)
	}
	settle(a, cmd)

	// The run ends while a dialog is open. The answer key keeps its message.
	send(a, "ctrl+pgup", "alt+3")
	_, cmd = a.Update(keyMsg("f5"))
	end := background(cmd)
	send(a, "ctrl+pgdown", "ctrl+t")
	a.conns["other"].run.cancel()
	finish(t, a, end)
	send(a, "down", "esc")
	shows(t, a, "other: Cancelled")
	send(a, "right")
	hides(t, a, "Cancelled")

	// A start message does not replace it.
	a.w.Connections = append(a.w.Connections, workspace.Connection{Name: "third", Driver: "sqlite", Path: "other.db"})
	write(t, filepath.Join(a.w.Root, "seed.sql"), "-- @conn third\nSELECT 2")
	send(a, "ctrl+pgup", "alt+3")
	_, cmd = a.Update(keyMsg("f5"))
	end = background(cmd)
	send(a, "ctrl+pgdown", "alt+2", "home", "down", "r")
	a.conns["other"].run.cancel()
	finish(t, a, end)
	cmd = begin()
	shows(t, a, "Running seed.sql on third", "other: Cancelled")
	settle(a, cmd)
	shows(t, a, "third: 1 statement done", "other: Cancelled")
	hides(t, a, "Running seed.sql")
}

// A draw reads the connection from the text of the tab one time.
func TestRenderReadsTextOnce(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": strings.Repeat("SELECT 1;\n", 5000)}, "q.sql")
	send(a, "ctrl+r")
	bytes := func(f func()) float64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range 10 {
			f()
		}
		runtime.ReadMemStats(&after)
		return float64(after.TotalAlloc - before.TotalAlloc)
	}
	a.render()
	draw, title := bytes(func() { a.render() }), bytes(func() { a.tabBar(a.areas()) }) // the tabs compare the text
	if times := (draw - title) / bytes(func() { a.tab().Text() }); times > 1.5 {
		t.Errorf("a draw builds the text %.1f times for the connection", times)
	}
}

// The database can save a write that the user cancels.
func TestCancelledWriteText(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SELECT 1; INSERT INTO log " + sqliteSlowRows}, "q.sql")
	send(a, "alt+1", "enter", "alt+3") // the run needs an open connection
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	time.Sleep(200 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, run)
	shows(t, a, "2/2", "Cancelled. The statement may have changed data. Check it first.")
}

const sqliteSlowRows = "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT x FROM c"

func TestRolledBackText(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "BEGIN; INSERT INTO log " + sqliteSlowRows}, "q.sql")
	send(a, "alt+1", "enter", "alt+3")
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	time.Sleep(200 * time.Millisecond)
	send(a, "alt+x")
	finish(t, a, run)
	shows(t, a, "2/2", "Cancelled. The open transaction is rolled back.")
}

// A panic in the goroutine of a run must not stop the app.
func TestPanicInRun(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "BEGIN;\nINSERT INTO log VALUES ('a')"}, "q.sql")
	send(a, "f5")
	shows(t, a, "TX open")
	begin := func(d *db.DB, ctx context.Context) {
		r := newRun(runPlan{Conn: "local", Statements: planned("SELECT 1")})
		r.ctx, r.cancel = ctx, func() {}
		a.view().run = r
		settle(a, a.start(r, d))
	}
	begin(a.view().db, nil) // a missing context is a panic in the database code
	got := strings.Join(a.shown().resultsView(200, 10), " ")
	if !strings.Contains(got, "Internal error: cannot create context") || !strings.Contains(got, "Open transaction is lost.") {
		t.Error(got)
	}
	hides(t, a, "running", "TX open")
	a.tab().SetText("INSERT INTO log VALUES ('b')")
	send(a, "f5")
	shows(t, a, "1 row changed")
	if got := logged(t, a, "local"); got != "b" {
		t.Error(got)
	}

	begin(nil, context.Background()) // a panic before the database code
	shows(t, a, "The run stopped with an internal error")
	hides(t, a, "running")
	send(a, "f5")
	if got := logged(t, a, "local"); got != "b b" {
		t.Error(got)
	}
}
