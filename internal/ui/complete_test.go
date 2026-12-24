package ui

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

func columns(names ...string) []db.Column {
	var out []db.Column
	for _, n := range names {
		out = append(out, db.Column{Name: n})
	}
	return out
}

var testTables = []db.Table{
	{Name: "orders", Columns: columns("id", "status", "order date", "Total")},
	{Name: "customers", Columns: columns("id", "name", "select")},
	{Name: "Order Items", Columns: columns("qty")},
}

var schemaTables = []db.Table{
	{Schema: "public", Name: "orders", Columns: columns("id", "status")},
	{Schema: "sales", Name: "invoices", Columns: columns("number")},
}

// at splits the text at the "|" of the cursor.
func cursorAt(s string) (string, int) {
	before, after, _ := strings.Cut(s, "|")
	return before + after, len(before)
}

// complete returns the texts that the app offers at the offset.
func complete(d sqltext.Dialect, src string, offset int, tables []db.Table) []string {
	var out []string
	for _, c := range suggest(d, src, offset, tables).items {
		out = append(out, c.text)
	}
	return out
}

func TestComplete(t *testing.T) {
	const pg, my, lite = sqltext.Postgres, sqltext.MySQL, sqltext.SQLite
	first := []struct {
		d      sqltext.Dialect
		src    string
		tables []db.Table
		want   string
	}{
		{lite, "SEL|", testTables, "SELECT"},
		{lite, "sel|", testTables, "SELECT"},
		{lite, "SELECT * FROM or|", testTables[:2], "orders"},
		{lite, "SELECT st| FROM orders", testTables, "status"},
		{lite, "SELECT 1;\n\nSELECT * FROM cust|", testTables, "customers"},
		{pg, "SELECT * FROM inv|", schemaTables, "sales.invoices"},
		{pg, "SELECT * FROM ord|", schemaTables, "orders"},
	}
	for _, c := range first {
		src, offset := cursorAt(c.src)
		if got := complete(c.d, src, offset, c.tables); len(got) == 0 || got[0] != c.want {
			t.Errorf("%q: %q, want %q first", c.src, got, c.want)
		}
	}
	all := []struct {
		d      sqltext.Dialect
		src    string
		tables []db.Table
		want   []string // the full list, in any order
	}{
		{lite, "SELECT orders.| FROM x", testTables, []string{"id", "status", `"order date"`, "Total"}},
		{pg, "SELECT orders.| FROM x", testTables, []string{"id", "status", `"order date"`, `"Total"`}},
		{my, "SELECT orders.| FROM x", testTables, []string{"id", "status", "`order date`", "Total"}},
		{lite, "SELECT o.| FROM orders AS o JOIN customers c ON 1", testTables, []string{"id", "status", `"order date"`, "Total"}},
		{lite, "SELECT c.| FROM orders o, customers c", testTables, []string{"id", "name", `"select"`}},
		{lite, "UPDATE customers SET na|", testTables, []string{"name"}},
		{pg, "SELECT * FROM sales.|", schemaTables, []string{"invoices"}},
		{pg, "SELECT * FROM public.o| ", schemaTables, []string{"orders"}},
		{pg, "SELECT sales.invoices.| FROM sales.invoices", schemaTables, []string{"number"}},
		{pg, "SELECT i.num| FROM sales.invoices i", schemaTables, []string{"number"}},
		{lite, `SELECT * FROM "Ord|`, testTables, []string{`"Order Items"`, `"orders"`}},
		{lite, "SELECT * FROM [ord|]", testTables, []string{"[orders]", "[Order Items]"}},
		// Nothing inside a string, a comment or a dollar quote.
		{lite, "SELECT 'or|", testTables, nil},
		{lite, "SELECT 'or|' FROM orders", testTables, nil},
		{lite, "SELECT 'it''|", testTables, nil},
		{lite, "SELECT 1 -- or|", testTables, nil},
		{lite, "SELECT 1 /* or| */", testTables, nil},
		{lite, "SELECT 1 /* or|", testTables, nil},
		{my, "SELECT 1 # or|", testTables, nil},
		{my, `SELECT "or|"`, testTables, nil},
		{pg, "SELECT $$ or| $$", testTables, nil},
		{pg, "SELECT $a$ or|", testTables, nil},
		{pg, "SELECT E'\\'or|", testTables, nil},
		{lite, `SELECT "orders"|`, testTables, nil},
		{lite, "SELECT zzzz|", testTables, nil},
		{lite, "SELECT x.|", testTables, nil},
	}
	for _, c := range all {
		src, offset := cursorAt(c.src)
		got := complete(c.d, src, offset, c.tables)
		// Keywords are not in this check.
		got = slices.DeleteFunc(got, func(s string) bool { return s == strings.ToUpper(s) && !strings.ContainsAny(s, "\"`[") })
		want := slices.Clone(c.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%v %q: %q, want %q", c.d, c.src, got, want)
		}
	}
	for _, c := range []struct {
		d    sqltext.Dialect
		name string
		want string
	}{
		{pg, "a b", `"a b"`}, {pg, "User", `"User"`}, {pg, "user", `"user"`}, {pg, "1a", `"1a"`},
		{pg, "a-b", `"a-b"`}, {pg, `a"b`, `"a""b"`}, {my, "a`b", "`a``b`"}, {my, "Name", "Name"},
		{lite, "ünit", "ünit"}, {my, "key", "`key`"}, {pg, "a$", `"a$"`}, {lite, "a_1", "a_1"},
	} {
		if got := quoteName(c.d, c.name); got != c.want {
			t.Errorf("%v %q: %q, want %q", c.d, c.name, got, c.want)
		}
	}
}

// sqliteKeywordList has all keywords of SQLite. The test compares it with the
// engine.
const sqliteKeywordList = `ABORT ACTION ADD AFTER ALL ALTER ALWAYS ANALYZE AND AS ASC ATTACH AUTOINCREMENT BEFORE BEGIN BETWEEN BY
	CASCADE CASE CAST CHECK COLLATE COLUMN COMMIT CONFLICT CONSTRAINT CREATE CROSS CURRENT CURRENT_DATE CURRENT_TIME
	CURRENT_TIMESTAMP DATABASE DEFAULT DEFERRABLE DEFERRED DELETE DESC DETACH DISTINCT DO DROP EACH ELSE END ESCAPE EXCEPT EXCLUDE
	EXCLUSIVE EXISTS EXPLAIN FAIL FILTER FIRST FOLLOWING FOR FOREIGN FROM FULL GENERATED GLOB GROUP GROUPS HAVING IF IGNORE
	IMMEDIATE IN INDEX INDEXED INITIALLY INNER INSERT INSTEAD INTERSECT INTO IS ISNULL JOIN KEY LAST LEFT LIKE LIMIT MATCH
	MATERIALIZED NATURAL NO NOT NOTHING NOTNULL NULL NULLS OF OFFSET ON OR ORDER OTHERS OUTER OVER PARTITION PLAN PRAGMA PRECEDING
	PRIMARY QUERY RAISE RANGE RECURSIVE REFERENCES REGEXP REINDEX RELEASE RENAME REPLACE RESTRICT RETURNING RIGHT ROLLBACK ROW
	ROWS SAVEPOINT SELECT SET TABLE TEMP TEMPORARY THEN TIES TO TRANSACTION TRIGGER UNBOUNDED UNION UNIQUE UPDATE USING VACUUM
	VALUES VIEW VIRTUAL WHEN WHERE WINDOW WITH WITHOUT`

// namesWork uses each word as the name of a column and of a table.
func namesWork(t *testing.T, d *db.DB, words []string) {
	t.Helper()
	if len(words) < 100 {
		t.Fatal(len(words), "words")
	}
	run := func(sql string) string {
		r := d.Run(context.Background(), sqltext.Statement{Text: sql}, 0)
		switch {
		case r.Err != nil:
			return r.Err.Error()
		case len(r.Rows) != 1:
			return count(len(r.Rows), "row")
		}
		return r.Rows[0][0].Text
	}
	var columns, values []string
	for i, w := range words {
		columns = append(columns, quoted(nameQuote(d.Dialect()), strings.ToLower(w))+" INTEGER")
		values = append(values, strconv.Itoa(i))
	}
	run("CREATE TEMPORARY TABLE all_words (" + strings.Join(columns, ", ") + ")")
	run("INSERT INTO all_words VALUES (" + strings.Join(values, ", ") + ")")
	for i, w := range words {
		q := quoteName(d.Dialect(), strings.ToLower(w))
		for _, sql := range []string{
			"SELECT " + q + ", 1 FROM all_words WHERE " + q + " = " + values[i] + " ORDER BY " + q,
			"SELECT " + q + "." + q + ", 1 FROM all_words " + q,
			"WITH " + q + " AS (SELECT " + values[i] + " AS v) SELECT v, 1 FROM " + q,
		} {
			if got := run(sql); got != values[i] {
				t.Errorf("%s: %s", sql, got)
				break
			}
		}
	}
}

func TestReservedSQLite(t *testing.T) {
	words := strings.Fields(sqliteKeywordList)
	tls := libc.NewTLS()
	defer tls.Close()
	if n := int(sqlite3.Xsqlite3_keyword_count(tls)); n != len(words) {
		t.Errorf("SQLite has %d keywords, the list has %d", n, len(words))
	}
	for _, w := range words {
		s, err := libc.CString(w)
		if err != nil {
			t.Fatal(err)
		}
		if sqlite3.Xsqlite3_keyword_check(tls, s, int32(len(w))) == 0 {
			t.Errorf("%s is not a keyword", w)
		}
		libc.Xfree(tls, s)
	}
	path := filepath.Join(t.TempDir(), "a.db")
	makeDB(t, path)
	d, err := db.Open(context.Background(), db.Config{Driver: "sqlite", Path: path}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	namesWork(t, d, append(words, "true", "false", "rowid"))
}

func TestReservedServers(t *testing.T) {
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	for driver, port := range map[string]int{"postgres": 55432, "mysql": 53306} {
		c := db.Config{Driver: driver, Host: "127.0.0.1", Port: port, User: "dbterm", Database: "dbterm"}
		d, err := db.Open(context.Background(), c, "te st:/?#@%&=;")
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		r := d.Run(context.Background(), sqltext.Statement{Text: map[string]string{
			"postgres": "SELECT word FROM pg_get_keywords()", "mysql": "SELECT word FROM information_schema.keywords"}[driver]}, 0)
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		var words []string
		for _, row := range r.Rows {
			words = append(words, row[0].Text)
		}
		namesWork(t, d, words)
	}
}

// completeApp opens a tab on a database with the tables. "|" is the cursor.
func completeApp(t *testing.T, sql string) *App {
	t.Helper()
	a := editApp(t)
	setSQL(a, sql)
	return a
}

func setSQL(a *App, sql string) {
	text, offset := cursorAt(sql)
	a.tab().set(snapshot{text, offset})
	a.focus = editorID
}

// shownCursor returns the text of the tab with "|" at the cursor.
func shownCursor(a *App) string {
	text, offset := a.tab().Text(), a.tab().Offset()
	return text[:offset] + "|" + text[offset:]
}

func TestAccept(t *testing.T) {
	cases := []struct{ src, want string }{
		{"SELECT * FROM ord|", "SELECT * FROM orders|"},
		{"SELECT * FROM or|xx WHERE 1", "SELECT * FROM orders| WHERE 1"},
		{"SELECT * FROM |ordxx;", "SELECT * FROM big|;"},
		{`SELECT * FROM "ord|`, `SELECT * FROM "orders"|`},
		{`SELECT * FROM "ord|" x`, `SELECT * FROM "orders"| x`},
		{`SELECT * FROM "or|derz" x`, `SELECT * FROM "orders"| x`},
		// An open quote can pair with a later quote. That text stays.
		{`SELECT * FROM "ord| WHERE "a" = 1`, `SELECT * FROM "orders"| WHERE "a" = 1`},
		// The cursor in a quoted name means the full name.
		{`SELECT * FROM "Zed| old" x`, `SELECT * FROM "Zed Items"| x`},
		{`SELECT * FROM "Zed| Items"`, `SELECT * FROM "Zed Items"|`},
		{`SELECT * FROM "Zed Items|" WHERE 1`, `SELECT * FROM "Zed Items"| WHERE 1`},
		{"SELECT * FROM [Zed| old], x", "SELECT * FROM [Zed Items]|, x"},
		{"SELECT * FROM `Zed| a b`;", "SELECT * FROM `Zed Items`|;"},
		{`SELECT * FROM "a ""b| c"`, `SELECT * FROM "a ""b]"|`},
		{"SELECT * FROM [ord| WHERE [a] = 1", "SELECT * FROM [orders]| WHERE [a] = 1"},
		// SQLite cannot write "]" in a name with "[".
		{"SELECT * FROM [a |", `SELECT * FROM "a ""b]"|`},
		{"\t-- ünï 😀\n\tSELECT 'é' FROM\tcus|\tWHERE 1\n\tSELECT", "\t-- ünï 😀\n\tSELECT 'é' FROM\tcustomers|\tWHERE 1\n\tSELECT"},
		{"SELECT '世界', é FROM ord| -- 世界", "SELECT '世界', é FROM orders| -- 世界"},
	}
	a := completeApp(t, "|")
	s := &a.view().schema
	s.tables = append(s.tables, db.Table{Name: "Zed Items"}, db.Table{Name: `a "b]`})
	for _, c := range cases {
		setSQL(a, c.src)
		send(a, "ctrl+space")
		if a.comp == nil {
			t.Errorf("%q: no list, message %q", c.src, a.msg)
			continue
		}
		if strings.Contains(c.src, "|ordxx") {
			pick(t, a, "big")
		}
		send(a, "enter")
		if got := shownCursor(a); got != c.want || a.comp != nil {
			t.Errorf("%q: %q, want %q", c.src, got, c.want)
		}
		if strings.Replace(c.src, "|", "", 1) == a.tab().Text() {
			continue // no edit
		}
		send(a, "ctrl+z") // one undo step
		if got := shownCursor(a); got != c.src {
			t.Errorf("undo of %q: %q", c.src, got)
		}
	}
}

// pick moves the list to the item.
func pick(t *testing.T, a *App, text string) {
	t.Helper()
	i := slices.IndexFunc(a.comp.items, func(c candidate) bool { return c.text == text })
	if i < 0 {
		t.Fatalf("no %q in %v", text, a.comp.items)
	}
	for range i {
		send(a, "down")
	}
}

func TestAcceptKeepsCRLF(t *testing.T) {
	a, root := editorApp(t, "q.sql", map[string]string{"q.sql": "\ufeffSEL\r\n\tx\r\n"})
	send(a, "end", "ctrl+space", "tab", "ctrl+s")
	if got := disk(t, filepath.Join(root, "q.sql")); got != "\ufeffSELECT\r\n\tx\r\n" {
		t.Errorf("%q", got)
	}
}

func TestPopupKeys(t *testing.T) {
	a := completeApp(t, "SELECT * FROM |")
	if a.comp != nil {
		t.Fatal("open without ctrl+space")
	}
	typeText(a, "o")
	if a.comp != nil {
		t.Fatal("typed text opens the list")
	}
	send(a, "ctrl+space")
	if a.comp == nil || !strings.Contains(screen(a), "orders") {
		t.Fatal(screen(a))
	}
	typeText(a, "rd")
	if a.comp == nil || a.comp.items[0].text != "orders" || shownCursor(a) != "SELECT * FROM ord|" {
		t.Fatal(shownCursor(a), a.comp)
	}
	send(a, "backspace", "backspace")
	if a.comp == nil || shownCursor(a) != "SELECT * FROM o|" {
		t.Fatal("backspace closes the list", shownCursor(a))
	}
	send(a, "down", "down", "up")
	if a.comp.cursor != 1 || shownCursor(a) != "SELECT * FROM o|" {
		t.Fatal(a.comp.cursor, shownCursor(a))
	}
	send(a, "esc")
	if a.comp != nil || shownCursor(a) != "SELECT * FROM o|" {
		t.Fatal("esc", shownCursor(a))
	}

	// Each other key closes the list and does its work.
	for k, want := range map[string]string{"left": "SELECT * FROM |o", "home": "|SELECT * FROM o"} {
		setSQL(a, "SELECT * FROM o|")
		send(a, "ctrl+space", k)
		if a.comp != nil || shownCursor(a) != want {
			t.Errorf("%s: %q", k, shownCursor(a))
		}
	}
	setSQL(a, "SELECT * FROM o|")
	send(a, "ctrl+space", "space")
	if a.comp != nil || shownCursor(a) != "SELECT * FROM o |" {
		t.Error("space", shownCursor(a))
	}

	closes := map[string]func(){
		"paste":  func() { paste(a, "x") },
		"mouse":  func() { a.Update(tea.MouseClickMsg{X: 1, Y: 1}) },
		"focus":  func() { send(a, "alt+4") },
		"f6":     func() { send(a, "f6") },
		"run":    func() { send(a, "f5") },
		"help":   func() { send(a, "f1") },
		"tab":    func() { send(a, "ctrl+n") },
		"dialog": func() { a.ask("?", nil); a.Update(tea.WindowSizeMsg{Width: 100, Height: 30}) },
	}
	for name, act := range closes {
		a.dialog = nil
		setSQL(a, "SELECT * FROM o|")
		send(a, "ctrl+space")
		if a.comp == nil {
			t.Fatal(name, "no list", a.msg)
		}
		act()
		if a.comp != nil {
			t.Error(name, "does not close the list")
		}
	}
	a.dialog = nil
	setSQL(a, "SELECT zzzz|")
	send(a, "ctrl+space")
	if a.comp != nil || a.msg != noneText {
		t.Error(a.msg)
	}
	setSQL(a, "SELECT 'o|")
	send(a, "ctrl+space")
	if a.comp != nil || a.msg != noneText {
		t.Error(a.msg)
	}
}

func TestPopupLoadsColumns(t *testing.T) {
	a := completeApp(t, "SELECT stat| FROM orders")
	_, cmd := a.Update(keyMsg("ctrl+space"))
	if a.comp == nil || cmd == nil || !strings.Contains(screen(a), "Loading") {
		t.Fatal("no load", a.msg)
	}
	settle(a, cmd)
	if a.comp == nil || len(a.comp.items) == 0 || a.comp.items[0].text != "status" {
		t.Fatal(screen(a))
	}

	// The load finds nothing.
	a.conns["local"].schema.details = nil
	setSQL(a, "SELECT zzzz| FROM orders")
	send(a, "ctrl+space")
	if a.comp != nil || a.msg != noneText {
		t.Error(a.msg)
	}
}

// The columns come after a change that no key made. The list belongs to the
// old screen then, so it closes. Each case is one check of compValid. The typed
// text also matches keywords, so without the check the list stays open.
func TestPopupLateAnswer(t *testing.T) {
	cases := map[string]func(t *testing.T, a *App){
		"no change": nil,
		"closed":    func(t *testing.T, a *App) { send(a, "esc") },
		"dialog": func(t *testing.T, a *App) {
			a.Update(historyMsg{entries: []workspace.HistoryEntry{{SQL: "SELECT 1"}}, input: a.inputs})
			if a.dialog == nil {
				t.Fatal("no dialog")
			}
		},
		"tab": func(t *testing.T, a *App) {
			before := a.tab()
			a.Update(openedMsg{path: "other.sql", file: workspace.NewFile("other.sql"), input: a.inputs})
			if a.tab() == before {
				t.Fatal("the same tab")
			}
		},
		"cursor": func(t *testing.T, a *App) { // a run fails and moves the cursor
			r := newRun(runPlan{Conn: "local"})
			r.cancel, r.tab, r.text = func() {}, a.tab(), a.tab().Text()
			a.conns["local"].run = r
			r.put(0, db.Result{Line: 1, Err: errors.New("bad")})
			r.end(errors.New("bad"))
			a.Update(runMsg{r})
			if a.tab().Offset() != 0 {
				t.Fatal("the cursor did not move")
			}
		},
		"text": func(t *testing.T, a *App) {
			a.tab().set(snapshot{"SELECT s FROM customers", a.tab().Offset()})
		},
		"panel":      func(t *testing.T, a *App) { a.focus = resultsID },
		"quit":       func(t *testing.T, a *App) { a.quitting = true },
		"connection": func(t *testing.T, a *App) { a.picked = "other" },
		"state":      func(t *testing.T, a *App) { a.conns["local"] = &connState{} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			a := completeApp(t, "SELECT s| FROM orders")
			_, load := a.Update(keyMsg("ctrl+space"))
			if a.comp == nil || !a.comp.loading {
				t.Fatal("no list that loads", a.msg)
			}
			old := a.conns["local"]
			if change != nil {
				change(t, a)
			}
			settle(a, load)
			if (a.comp != nil) != (change == nil) {
				t.Error("list open:", a.comp != nil)
			}
			a.quitting, a.conns["local"] = false, old // for the end of the test
		})
	}
}

// Autocomplete does not open a connection, also if the file has one.
func TestPopupNeedsNoConnection(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "SEL"}, "q.sql")
	if a.current() != "local" {
		t.Fatal(a.current())
	}
	send(a, "end", "ctrl+space", "backspace", "esc", "ctrl+space")
	if a.comp == nil || a.comp.items[0].text != "SELECT" || len(a.conns) != 0 {
		t.Fatal(a.msg, a.conns)
	}
	shows(t, a, "press enter")
}

// Columns that come late do not change what enter accepts.
func TestPopupKeepsItem(t *testing.T) {
	a := completeApp(t, "SELECT s| FROM orders")
	for _, downs := range []int{0, 2} {
		a.conns["local"].schema.details = nil
		setSQL(a, "SELECT s| FROM orders")
		_, load := a.Update(keyMsg("ctrl+space"))
		for range downs {
			send(a, "down")
		}
		want, n := a.comp.items[a.comp.cursor].text, len(a.comp.items)
		settle(a, load)
		if len(a.comp.items) <= n || a.comp.items[0].text != "status" {
			t.Fatal("no columns", a.comp.items)
		}
		if got := a.comp.items[a.comp.cursor].text; got != want {
			t.Errorf("%d: the cursor is on %s, not %s", downs, got, want)
		}
		send(a, "enter")
		if got := shownCursor(a); got != "SELECT "+want+"| FROM orders" {
			t.Errorf("%d: %q", downs, got)
		}
	}
	// A typed character starts at the best item again.
	setSQL(a, "SELECT s| FROM orders")
	send(a, "ctrl+space", "down", "down", "t")
	if a.comp.items[a.comp.cursor].text != "status" {
		t.Error(a.comp.items[a.comp.cursor])
	}
}

// The list shows 8 rows at most, and the selected item is one of them.
func TestPopupRows(t *testing.T) {
	a := completeApp(t, "|")
	send(a, "ctrl+space")
	if len(a.comp.items) < 20 {
		t.Fatal(len(a.comp.items), "items")
	}
	for i := range 20 {
		var rows []string
		for line := range strings.SplitSeq(screen(a), "\n") {
			if inside := strings.Split(line, "│ "); len(inside) > 1 && slices.ContainsFunc(a.comp.items, func(c candidate) bool {
				return slices.ContainsFunc(inside, func(s string) bool { return strings.HasPrefix(s, c.text+" ") && strings.Contains(s, " "+c.label()+" ") })
			}) {
				rows = append(rows, line)
			}
		}
		if len(rows) != completeRows || !strings.Contains(strings.Join(rows, "\n"), "│ "+a.comp.items[i].text+" ") {
			t.Fatalf("item %d: %d rows\n%s", i, len(rows), screen(a))
		}
		send(a, "down")
	}
}

// The text area moves over a full character, so replace must correct the text
// if a part starts or ends inside of one.
func TestReplaceInCharacter(t *testing.T) {
	for _, c := range []struct {
		text, part, put, want string
	}{
		{"e\u0301x", "\u0301x", "!", "e!|"},
		{"ae\u0301 b", "ae", "z", "z|\u0301 b"},
		{"a👨‍👩‍👧b\nc", "👩", "x", "a👨‍x|‍👧b\nc"},
	} {
		a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": c.text})
		from := strings.Index(c.text, c.part)
		if note := a.tab().replace(from, from+len(c.part), c.put); note != "" {
			t.Fatal(note)
		}
		if got := shownCursor(a); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
		send(a, "ctrl+z")
		if got := a.tab().Text(); got != c.text {
			t.Errorf("undo: %q", got)
		}
	}
}

func TestPopupView(t *testing.T) {
	old := widths
	defer func() { widths = old }()
	a := completeApp(t, "|")
	long := strings.Repeat("x", 100) + "\x1b[31m世界"
	a.view().schema.tables = append(a.view().schema.tables, db.Table{Name: long})
	for _, size := range [][2]int{{80, 20}, {100, 30}, {160, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, grapheme := range []bool{false, true} {
			widths = old
			if grapheme {
				widths = 1 - old
			}
			for _, sql := range []string{"|", "SELECT '世界👨‍👩‍👧', 1, x|", strings.Repeat("\n", 40) + strings.Repeat("y", 200) + " x|", "SELECT 1 FROM orders WHERE 世界世界世界世界世界世界世界世界世界世界世界世界 = |"} {
				setSQL(a, sql)
				send(a, "ctrl+space")
				if a.comp == nil {
					t.Fatal(sql, a.msg)
				}
				got := screen(a)
				lines := strings.Split(got, "\n")
				if len(lines) != size[1] {
					t.Errorf("%v %v: %d lines", size, grapheme, len(lines))
				}
				for _, line := range lines {
					if w := widths.StringWidth(line); w != size[0] {
						t.Errorf("%v %v: width %d: %q", size, grapheme, w, line)
					}
				}
				if !strings.Contains(got, "tab/enter") || strings.Contains(a.View().Content, "\x1b[31m") {
					t.Errorf("%v %v: no list, or a code from a name:\n%s", size, grapheme, got)
				}
				send(a, "esc")
			}
		}
	}
	widths = old
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	setSQL(a, "SELECT * FROM orders o\nWHERE o.|")
	send(a, "ctrl+space")
	t.Log("\n" + screen(a))
}

func TestHelp(t *testing.T) {
	a := completeApp(t, "|")
	send(a, "?")
	if a.dialog != nil || a.tab().Text() != "?" {
		t.Fatal("? in the editor does not type")
	}
	send(a, "f1")
	if a.dialog == nil || a.dialog.title != "Help" {
		t.Fatal("no help")
	}
	t.Log("\n" + screen(a))
	send(a, "pgdown", "esc")
	for _, panel := range []string{"alt+2", "alt+1", "alt+4"} {
		send(a, panel, "?")
		if a.dialog == nil || a.dialog.title != "Help" {
			t.Fatal(panel, "no help")
		}
		send(a, "esc")
	}
	if !strings.Contains(screen(a), "f1 Help") {
		t.Error("no f1 help in the status bar")
	}

	has := func(k string, groups ...string) {
		t.Helper()
		for _, g := range helpKeys {
			for _, entry := range g.keys {
				if slices.Contains(groups, g.group) && slices.Contains(strings.Fields(entry[0]), k) {
					return
				}
			}
		}
		t.Errorf("the help does not have %q in %q", k, groups)
	}

	// Each key that the text area reads.
	bindings := reflect.ValueOf(a.tab().ta.KeyMap)
	for i := range bindings.NumField() {
		if b := bindings.Field(i).Interface().(key.Binding); b.Enabled() {
			for _, k := range b.Keys() {
				has(k, "Editor", "All panels") // the app reads ctrl+n first
			}
		}
	}

	// Each key that a handler reads, and the groups of the help that show it.
	groups := map[string][]string{
		"app.go":       {"Files", "All panels", "Editor", "Workspace list"},
		"complete.go":  {"Autocomplete list"},
		"connect.go":   {"Connection list"},
		"dialog.go":    {"Dialogs", "Connection list"},
		"edit.go":      {"Results", "Cell editor"},
		"editor.go":    {"Editor"},
		"files.go":     {"Files"},
		"form.go":      {"Connection form"},
		"grid.go":      {"Results", "Result of the MongoDB shell"},
		"runner.go":    {"Editor"},
		"schema.go":    {"Schema", "MongoDB, in all panels except the editor"},
		"mongo.go":     {"MongoDB, in all panels except the editor"},
		"docview.go":   {"Result of the MongoDB shell", "Results"},
		"coll.go":      {"Collection tab", "Query bar", "Documents", "Saved queries", "MongoDB, in all panels except the editor"},
		"agg.go":       {"Collection tab", "Aggregations"},
		"collparts.go": {"Collection tab", "Schema part", "Indexes part", "Validation part"},
		"perf.go":      {"Performance tab"},
		"overview.go":  {"Databases tab"},
		"sheet.go":     {"Forms of MongoDB"},
		"docform.go":   {"Form of a document"},
		"home.go":      {"Home screen"},
		"er.go":        {"Diagram tab"},
		"pane.go":      {"Query bar"},
	}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		isKey := func(e ast.Expr) bool {
			if id, ok := e.(*ast.Ident); ok {
				return id.Name == "k"
			}
			call, ok := e.(*ast.CallExpr)
			if !ok {
				return false
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			return ok && sel.Sel.Name == "String"
		}
		add := func(e ast.Expr) {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				k, _ := strconv.Unquote(lit.Value)
				has(k, groups[name]...)
				found++
			}
		}
		addKeys := func(e ast.Expr) {
			if lit, ok := e.(*ast.CompositeLit); ok {
				for _, e := range lit.Elts {
					add(e.(*ast.KeyValueExpr).Key)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SwitchStmt:
				if n.Tag != nil && isKey(n.Tag) {
					for _, c := range n.Body.List {
						for _, e := range c.(*ast.CaseClause).List {
							add(e)
						}
					}
				}
			case *ast.BinaryExpr:
				if (n.Op == token.EQL || n.Op == token.NEQ) && isKey(n.X) {
					add(n.Y)
				}
			case *ast.IndexExpr: // map[string]int{"right": 1}[k]
				if isKey(n.Index) {
					addKeys(n.X)
				}
			case *ast.AssignStmt: // d.keys = map[string]func{...}
				if sel, ok := n.Lhs[0].(*ast.SelectorExpr); ok && sel.Sel.Name == "keys" {
					addKeys(n.Rhs[0])
				}
			}
			return true
		})
		if (found > 0) != (groups[name] != nil) {
			t.Errorf("%s: %d keys, but its groups are %q", name, found, groups[name])
		}
	}
}

// The list opens while the user types, as in a code editor.
func TestAutoComplete(t *testing.T) {
	a := completeApp(t, "|")
	send(a, "S")
	if a.comp != nil {
		t.Error("one letter opens the list")
	}
	send(a, "E")
	if a.comp == nil || a.comp.items[0].text != "SELECT" {
		t.Fatal("two letters do not open the list")
	}
	shows(t, a, "tab/enter", "SELECT")
	send(a, "tab")
	if got := a.tab().Text(); got != "SELECT" {
		t.Fatal(got)
	}
	typeText(a, " * FROM ord")
	if a.comp == nil || a.comp.items[0].text != "orders" {
		t.Fatal("no table", screen(a))
	}
	send(a, "tab", "space")

	// enter accepts the first item, and makes no new line.
	before := a.tab().Text()
	typeText(a, "wh")
	if a.comp == nil {
		t.Fatal("no list")
	}
	send(a, "enter")
	if got := a.tab().Text(); got != before+"WHERE" || a.comp != nil {
		t.Fatalf("%q", got)
	}
	// After a full name, enter makes a new line, also if a longer name exists.
	before += "WHERE in"
	typeText(a, " in")
	if a.comp == nil || len(a.comp.items) < 2 {
		t.Fatal("no longer names", screen(a))
	}
	send(a, "enter")
	if got := a.tab().Text(); got != before+"\n" || a.comp != nil {
		t.Fatalf("%q", got)
	}
	// After an arrow, enter accepts the selected item.
	typeText(a, "WHERE orders.")
	if a.comp == nil || !strings.HasSuffix(a.tab().Text(), "orders.") {
		t.Fatal("no columns after the dot", screen(a))
	}
	want := a.comp.items[1].text
	send(a, "down", "enter")
	if got := a.tab().Text(); !strings.HasSuffix(got, "orders."+want) {
		t.Fatalf("%q", got)
	}

	// esc closes the list for this word.
	typeText(a, " an")
	send(a, "esc")
	typeText(a, "d")
	if a.comp != nil {
		t.Error("the list opens again in the same word")
	}
	typeText(a, " se")
	if a.comp == nil {
		t.Error("the list does not open in the next word")
	}
	send(a, "esc")

	// A full word, a number, a string and a comment have no list and no message.
	for _, text := range []string{"\nselect", "\n1234", "\n'sel", "\n-- sel"} {
		a.tab().SetText("")
		typeText(a, strings.TrimPrefix(text, "\n"))
		if a.comp != nil || a.msg != "" {
			t.Errorf("%q: %v %q", text, a.comp, a.msg)
		}
	}
}

// The list opens for lower case, upper case and mixed letters, and also has
// types and functions.
func TestAutoCompleteCase(t *testing.T) {
	for typed, want := range map[string]string{"se": "SELECT", "wh": "WHERE", "in": "INSERT", "te": "text", "cou": "count", "orde": "orders"} {
		for _, text := range []string{typed, strings.ToUpper(typed), strings.ToUpper(typed[:1]) + typed[1:]} {
			a := completeApp(t, "|")
			typeText(a, text)
			if a.comp == nil {
				t.Errorf("%s: no list", text)
			} else if !slices.ContainsFunc(a.comp.items, func(c candidate) bool { return c.text == want }) {
				t.Errorf("%s: no %s", text, want)
			}
		}
	}
	for d, names := range map[sqltext.Dialect]string{sqltext.Postgres: "uuid timestamptz jsonb now gen_random_uuid varchar", sqltext.MySQL: "datetime tinyint now", sqltext.SQLite: "integer strftime"} {
		for _, name := range strings.Fields(names) {
			if items := suggest(d, name[:3], 3, nil).items; !slices.ContainsFunc(items, func(c candidate) bool { return c.text == name }) {
				t.Errorf("no %s", name)
			}
		}
	}
}

// esc closes the list for one word only.
func TestAutoCompleteAfterEsc(t *testing.T) {
	for _, keys := range [][]string{{"esc", "enter"}, {"esc", "backspace", "backspace"}, {"esc", "home"}} {
		a := completeApp(t, "|")
		typeText(a, "se")
		send(a, keys...)
		if a.comp != nil {
			t.Error("esc does not close the list", keys)
		}
		if keys[1] == "home" {
			typeText(a, "x ")
			send(a, "home")
		}
		typeText(a, "fr")
		if a.comp == nil {
			t.Error("the list stays closed after", keys)
		}
	}
}
