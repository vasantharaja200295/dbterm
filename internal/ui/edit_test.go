package ui

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

// clip is the clipboard of the tests. TestMain puts it in place.
var clip struct {
	text string
	err  error
}

func fakeClipboard() {
	readClip = func() (string, error) { return clip.text, clip.err }
	writeClip = func(s string) error {
		if clip.err == nil {
			clip.text = s
		}
		return clip.err
	}
}

func value(s string) db.Cell { return db.Cell{Text: s} }

var null = db.Cell{Null: true}

func (p *pending) Changes() []db.Change {
	cs, _ := p.list()
	return cs
}

func TestPending(t *testing.T) {
	pic := db.Cell{Text: "<binary 1 B>", Binary: true, Raw: "\x00"}
	begin := func() *pending {
		return &pending{
			table: db.Table{Name: "t", Columns: []db.Column{{Name: "id", PK: 1}, {Name: "a"}, {Name: "b"}, {Name: "pic"}}},
			names: []string{"a", "id", "pic"},
			rows: [][]db.Cell{
				{value("a1"), value("1"), pic}, {null, value("2"), null}, {value(""), value("3"), null}},
		}
	}
	type cells = map[string]db.Cell
	check := func(what string, p *pending, want ...db.Change) {
		t.Helper()
		if got := p.Changes(); !reflect.DeepEqual(got, want) || p.Count() != len(want) {
			t.Errorf("%s: %d changes\n got %+v\nwant %+v", what, p.Count(), got, want)
		}
	}
	key := func(id string) cells { return cells{"id": value(id)} }

	p := begin()
	p.Set(0, 0, value("x"))
	p.Set(0, 0, value("y"))
	one := db.Change{Kind: db.Update, Key: key("1"), Old: cells{"a": value("a1")}, New: cells{"a": value("y")}}
	check("two edits", p, one)
	p.Set(0, 0, value("a1"))
	check("back to the original", p)
	p.Undo()
	check("undo", p, one)
	p.Undo()
	p.Undo()
	check("undo all", p)
	p.Undo()

	// NULL and the empty string are different.
	p.Set(1, 0, value(""))
	p.Set(2, 0, null)
	check("NULL and empty", p,
		db.Change{Kind: db.Update, Key: key("2"), Old: cells{"a": null}, New: cells{"a": value("")}},
		db.Change{Kind: db.Update, Key: key("3"), Old: cells{"a": value("")}, New: cells{"a": null}})

	// The order is deletes, updates, inserts. A changed key does not change Key.
	p = begin()
	p.Add()
	p.Set(3, 1, value("9"))
	p.Set(2, 1, value("7"))
	p.Set(0, 0, value("x"))
	p.Delete(0)
	del := db.Change{Kind: db.Delete, Key: key("1"), Old: cells{"a": value("a1"), "id": value("1")}}
	upd := db.Change{Kind: db.Update, Key: key("3"), Old: cells{"id": value("3")}, New: cells{"id": value("7")}}
	ins := db.Change{Kind: db.Insert, New: cells{"id": value("9")}}
	check("order", p, del, upd, ins)

	// A delete of a new row removes it, and the row after it moves up.
	p.Add()
	p.Add()
	p.Set(5, 0, value("last"))
	p.Delete(3)
	last := db.Change{Kind: db.Insert, New: cells{"a": value("last")}}
	check("delete new", p, del, upd, db.Change{Kind: db.Insert, New: cells{}}, last)
	p.Undo()
	check("undo delete new", p, del, upd, ins, db.Change{Kind: db.Insert, New: cells{}}, last)
	for range 4 {
		p.Undo() // the text, two rows, and the delete of the first row
	}
	check("undo delete", p, db.Change{Kind: db.Update, Key: key("1"), Old: cells{"a": value("a1")}, New: cells{"a": value("x")}}, upd, ins)

	// A binary value can only become NULL.
	p = begin()
	p.Set(0, 2, null)
	check("binary", p, db.Change{Kind: db.Update, Key: key("1"), Old: cells{"pic": pic}, New: cells{"pic": null}})
}

const ordersTable = `CREATE TABLE orders (id INTEGER PRIMARY KEY, customer TEXT, status TEXT NOT NULL DEFAULT 'open', note TEXT, pic BLOB)`

// editApp has the SQLite connections "local", "other" and "fixed", which is the
// read-only "local". The focus is in the Results panel.
func editApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"local.db", "other.db"} {
		makeDB(t, filepath.Join(root, name), ordersTable,
			`INSERT INTO orders VALUES (101, 'Asha', 'open', NULL, NULL), (102, 'Ravi', 'paid', 'two'||char(10)||'lines', X'00FF10'), (103, 'Mei', 'open', '', NULL)`,
			`CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT)`, `INSERT INTO customers VALUES (1, 'first')`,
			`CREATE TABLE nokey (v TEXT)`, `INSERT INTO nokey VALUES ('x')`,
			`CREATE VIEW big AS SELECT * FROM orders`)
	}
	toml := `default = "local"` + "\n"
	for name, rest := range map[string]string{"local": `path = "local.db"`, "other": `path = "other.db"`, "fixed": "path = \"local.db\"\nread_only = true"} {
		toml += "[[connection]]\nname = \"" + name + "\"\ndriver = \"sqlite\"\n" + rest + "\n"
	}
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), toml)
	write(t, filepath.Join(root, "q.sql"), "SELECT 1")
	a := startStore(t, root, "", "", t.TempDir())
	openTabs(a, "q.sql")
	send(a, "alt+1", "enter", "alt+4")
	return a
}

// rows shows the table of the current connection.
func rows(a *App, table string) {
	settle(a, a.openTable(a.current(), "", table))
	a.focus = resultsID
}

// execute runs the SQL in the tab.
func execute(a *App, sql string) {
	a.tab().SetText(sql)
	send(a, "alt+3", "f5", "alt+4")
}

func at(a *App, row, col int) {
	g := &a.view().grid
	g.row, g.col = row, col
}

// edit replaces the text of the cell. "" makes an empty string.
func edit(a *App, row, col int, text string) {
	at(a, row, col)
	send(a, "e", "ctrl+g")
	if text == "" {
		send(a, "x", "backspace")
	} else {
		paste(a, text)
	}
	send(a, "ctrl+s")
}

// inDB returns the first column of the query, with commas.
func inDB(t *testing.T, a *App, conn, query string) string {
	t.Helper()
	pool, err := sql.Open("sqlite", filepath.Join(a.w.Root, conn+".db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	found, err := pool.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer found.Close()
	var out []string
	for found.Next() {
		var s sql.NullString
		if err := found.Scan(&s); err != nil {
			t.Fatal(err)
		}
		if !s.Valid {
			s.String = "NULL"
		}
		out = append(out, s.String)
	}
	return strings.Join(out, ",")
}

const allOrders = `SELECT id||':'||coalesce(customer,'NULL')||':'||status||':'||coalesce(note,'NULL') FROM orders ORDER BY id`

var untouched = "101:Asha:open:NULL,102:Ravi:paid:two\nlines,103:Mei:open:"

func changes(a *App) int { return a.view().grid.pending.Count() }

func TestEditAndWrite(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 1, 2)
	send(a, "e")
	shows(t, a, "Edit status", "paid")
	send(a, "ctrl+g")
	typeText(a, "sent")
	send(a, "enter")
	shows(t, a, "sent *", "│ 1 change")
	if a.dialog != nil || inDB(t, a, "local", allOrders) != untouched {
		t.Fatal("the edit writes")
	}
	send(a, "p")
	shows(t, a, `UPDATE "orders" SET "status" = 'sent' WHERE "id" = `, "102")
	hides(t, a, " Yes ")
	send(a, "esc", "w")
	shows(t, a, `UPDATE "orders" SET "status" = 'sent'`, "Write 1 change?", "Connection: local", "Table: orders", " Yes ", " No ")
	send(a, "enter")
	if a.dialog != nil || inDB(t, a, "local", allOrders) != untouched || changes(a) != 1 {
		t.Fatal("the answer no writes")
	}
	send(a, "a", "d") // a new row that goes away
	send(a, "w", "y")
	if got := inDB(t, a, "local", "SELECT status FROM orders ORDER BY id"); got != "open,sent,open" {
		t.Error(got)
	}
	shows(t, a, "1 change saved", "sent", "3 rows")
	hides(t, a, "sent *")
	if g := &a.view().grid; changes(a) != 0 || g.row != 1 && g.row != 2 || g.res.Rows[1][2].Text != "sent" {
		t.Error(g.row, g.res.Rows)
	}
	send(a, "w")
	if a.dialog != nil {
		t.Error("a question without changes")
	}
	// Row edits are not in the history.
	if got, _ := a.store.History(a.w.Root, 10); len(got) != 0 {
		t.Error(got)
	}
}

func TestAddAndDelete(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 0, 1)
	send(a, "d", "a")
	if g := &a.view().grid; g.row != 3 {
		t.Error("the cursor is not on the new row:", g.row)
	}
	edit(a, 3, 1, "Zoe")
	edit(a, 1, 2, "sent")
	shows(t, a, "- 101", "+ default", "Zoe", "sent *", "3 changes")
	at(a, 0, 2)
	send(a, "e")
	if a.dialog != nil || changes(a) != 3 {
		t.Error("an edit of a deleted row")
	}
	send(a, "n", "d")
	if changes(a) != 3 {
		t.Error("a change of a deleted row")
	}
	send(a, "w", "y")
	want := "102:Ravi:sent:two\nlines,103:Mei:open:,104:Zoe:open:NULL"
	if got := inDB(t, a, "local", allOrders); got != want {
		t.Errorf("%q", got)
	}
	shows(t, a, "3 changes saved", "104")
	hides(t, a, "101")

	// u undoes one step at a time.
	send(a, "a")
	edit(a, 0, 1, "x")
	at(a, 1, 0)
	send(a, "d")
	for want := 2; want >= 0; want-- {
		send(a, "u")
		if changes(a) != want {
			t.Errorf("%d changes, want %d", changes(a), want)
		}
	}
	send(a, "u")
	if a.msg == "" || changes(a) != 0 {
		t.Error("nothing to undo", a.msg)
	}
}

func TestNullAndEmpty(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 0, 3) // NULL
	send(a, "e")
	shows(t, a, "The value is NULL")
	send(a, "enter")
	if changes(a) != 0 || a.dialog != nil {
		t.Fatal("no edit changes NULL")
	}
	send(a, "e", "x", "backspace")
	shows(t, a, "The new value is an empty string")
	hides(t, a, "is NULL")
	send(a, "ctrl+z", "ctrl+z") // back at the start
	shows(t, a, "The value is NULL")
	send(a, "x", "backspace", "enter")
	if cs := a.view().grid.pending.Changes(); len(cs) != 1 || cs[0].New["note"] != value("") {
		t.Errorf("%+v", cs)
	}
	at(a, 2, 3) // an empty string
	send(a, "e")
	shows(t, a, "The value is an empty string")
	send(a, "enter")
	if changes(a) != 1 {
		t.Error("no edit changes the empty string")
	}
	send(a, "n")
	shows(t, a, "NULL *", "2 changes")
	send(a, "n")
	send(a, "u")
	if changes(a) != 1 {
		t.Error("the second n is a step")
	}
	send(a, "n", "w", "y")
	if got := inDB(t, a, "local", "SELECT note FROM orders ORDER BY id"); got != ",two\nlines,NULL" {
		t.Errorf("%q", got)
	}

	// A new row uses the default, NULL or a text.
	send(a, "a", "right", "right", "e")
	shows(t, a, "The value is not set")
	send(a, "enter")
	if c := a.view().grid.pending.Changes()[0]; len(c.New) != 0 {
		t.Error(c)
	}
}

func TestExactText(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 1, 3)
	send(a, "e")
	shows(t, a, "two", "lines", "ctrl+s Accept")
	send(a, "enter") // a new line, not the end
	if a.dialog == nil {
		t.Fatal("enter accepts a value with two lines")
	}
	typeText(a, "x")
	send(a, "tab")
	paste(a, "p\r\n\tq'")
	send(a, "esc")
	if changes(a) != 0 || a.dialog != nil {
		t.Fatal("esc changes the cell")
	}
	send(a, "e")
	was := a.dialog.edit.tab.Text()
	paste(a, "a\tb\nc'")
	send(a, "ctrl+s", "w", "y")
	if got := inDB(t, a, "local", "SELECT note FROM orders WHERE id = 102"); got != was+"a\tb\nc'" {
		t.Errorf("%q", got)
	}

	// ctrl+v uses the clipboard, and a refused paste shows the reason.
	at(a, 0, 3)
	clip.text, clip.err = "c\td", nil
	send(a, "e", "ctrl+v")
	paste(a, "\x07")
	shows(t, a, "c⇥d", "No change: the text has a character")
	send(a, "enter")
	if c := a.view().grid.pending.Changes()[0].New["note"]; c.Text != "c\td" {
		t.Errorf("%q", c.Text)
	}

	// The editor cannot keep these values.
	bad := []string{"a\r\nb", "a⇥b", "a\x01b", "a\xffb", strings.Repeat("\n", maxLines),
		strings.Repeat("x\n", maxCellEdit/2+1), strings.Repeat("x", 16<<10+1), "a\n" + strings.Repeat("x", 16<<10+1) + "\nb"}
	res := db.Result{SQL: "SELECT 1", Columns: a.view().grid.res.Columns}
	for i, s := range bad {
		res.Rows = append(res.Rows, []db.Cell{value(fmt.Sprint(i)), value(s), value(""), null, null})
	}
	a.view().grid.SetResult(res)
	for i := range bad {
		at(a, i, 1)
		send(a, "e")
		if a.dialog != nil || !strings.HasPrefix(a.msg, "Not editable: the value has ") {
			t.Errorf("%.20q: %q", bad[i], a.msg)
			a.dialog = nil
		}
	}
}

func TestBinaryCell(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 1, 4)
	send(a, "e")
	if a.dialog != nil || a.msg != "Not editable: the cell has binary data" {
		t.Error(a.msg)
	}
	send(a, "n", "w", "y")
	if got := inDB(t, a, "local", "SELECT pic FROM orders WHERE id = 102"); got != "NULL" {
		t.Error(got, screen(a))
	}
}

// The app cannot find these rows again.
func TestKeyWithoutText(t *testing.T) {
	a := editApp(t)
	execute(a, "CREATE TABLE odd (k BLOB PRIMARY KEY, v TEXT); INSERT INTO odd VALUES (X'00FF', 'a'), (NULL, 'b')")
	rows(a, "odd")
	for row, c := range a.view().grid.res.Rows {
		want := `Not editable: the key column "k" has binary data`
		if c[0].Null {
			want = `Not editable: the key column "k" is NULL`
		}
		for _, k := range []string{"e", "n", "d"} {
			at(a, row, 1)
			send(a, k)
			if a.dialog != nil || changes(a) != 0 || a.msg != want {
				t.Errorf("%s: %q, want %q", k, a.msg, want)
			}
		}
	}
	send(a, "a")
	edit(a, 2, 0, "text")
	send(a, "w", "y")
	if got := inDB(t, a, "local", "SELECT count(*) FROM odd"); got != "3" {
		t.Error(got, screen(a))
	}
}

func TestNotEditable(t *testing.T) {
	a := editApp(t)
	refused := func(want string) {
		t.Helper()
		for _, k := range []string{"e", "n", "a", "d"} {
			send(a, k)
			if a.dialog != nil || changes(a) != 0 || a.msg != "Not editable: "+want {
				t.Errorf("%s: %q, want %q", k, a.msg, want)
				a.dialog = nil
			}
		}
	}
	rows(a, "nokey")
	refused("the table has no primary key")
	rows(a, "big")
	refused(`"big" is a view`)
	for sql, want := range map[string]string{
		"SELECT status FROM orders":                                     "the result has no primary key",
		"SELECT o.id FROM orders o JOIN customers c ON c.id = o.id":     "the result is not from one table",
		"SELECT id, count(*) FROM orders":                               "the result is not from one table",
		"SELECT id, status, status FROM orders":                         `the column "status" is in the result two times`,
		"SELECT * FROM big":                                             `"big" is a view`,
		"SELECT * FROM nokey":                                           "the table has no primary key",
		`SELECT id, "nope" FROM orders`:                                 `the column "\"nope\"" is not in the table`,
		"CREATE TEMP TABLE x (id INTEGER PRIMARY KEY); SELECT * FROM x": `"x" is a temporary table`,
		"SELECT * FROM missing":                                         "the statement has an error",
		"DELETE FROM nokey":                                             "the statement has no rows",
	} {
		execute(a, sql)
		if a.view().run.at == 0 && strings.Contains(sql, ";") {
			send(a, "]")
		}
		refused(want)
	}

	// Only the last result of a script is editable.
	execute(a, "SELECT id, status FROM orders; SELECT id, name FROM customers")
	refused("run this SELECT alone")
	send(a, "]")
	edit(a, 0, 1, "new")
	shows(t, a, "new *", "1 change")

	a.picked = "fixed"
	a.choices = map[string]string{a.tab().connKey: "fixed"}
	send(a, "alt+1", "enter")
	rows(a, "orders")
	refused("the connection is read-only")
	execute(a, "SELECT * FROM orders")
	refused("the connection is read-only")
}

func TestEditRunResult(t *testing.T) {
	a := editApp(t)
	execute(a, "UPDATE customers SET name = 'x'; SELECT ID, Status FROM orders WHERE status = 'open' ORDER BY id")
	send(a, "]")
	edit(a, 1, 1, "sent")
	shows(t, a, "sent *", "1 change")
	send(a, "a")
	edit(a, 2, 1, "open")
	send(a, "w")
	shows(t, a, `UPDATE "orders" SET "status" = 'sent' WHERE "id" = `, `INSERT INTO "orders"`, "Write 2 changes?")
	at(a, 1, 1)
	send(a, "y")
	if got := inDB(t, a, "local", "SELECT id||status FROM orders ORDER BY id"); got != "101open,102paid,103sent,104open" {
		t.Error(got)
	}
	// The same SELECT ran again.
	shows(t, a, "2 changes saved", "1/1  2 rows", "104")
	hides(t, a, "103")
	if g := &a.view().grid; g.row != 1 || g.col != 1 {
		t.Error("the cursor moved to", g.row, g.col)
	}
	got, _ := a.store.History(a.w.Root, 10)
	if len(got) != 2 {
		t.Error("the app adds its SELECT to the history:", got)
	}
}

// The answer of SessionTable can be late.
func TestLateSessionTable(t *testing.T) {
	a := editApp(t)
	begin := func() tea.Cmd {
		execute(a, "SELECT id, status FROM orders; SELECT id, name FROM customers")
		send(a, "]", "right")
		_, cmd := a.Update(keyMsg("e"))
		if cmd == nil || a.dialog != nil {
			t.Fatal("no question to the session")
		}
		return cmd
	}
	for _, key := range []string{"down", "alt+2", "["} {
		cmd := begin()
		send(a, key)
		settle(a, cmd)
		if a.dialog != nil {
			t.Error(key, screen(a))
		}
	}
	// The answer does not count for an earlier result of the same table.
	execute(a, "SELECT id FROM customers; SELECT id, name FROM customers")
	send(a, "]")
	_, cmd := a.Update(keyMsg("e"))
	send(a, "[")
	settle(a, cmd)
	send(a, "e")
	if a.dialog != nil || a.msg != "Not editable: run this SELECT alone" {
		t.Error("the answer counts for an earlier result", a.msg)
	}

	// A different result.
	cmd = begin()
	rows(a, "orders")
	a.inputs = a.view().ask.input
	settle(a, cmd)
	if a.dialog != nil || a.view().grid.pending.names != nil {
		t.Error("the answer counts for the table")
	}

	// The last key counts, and the session gets one question.
	cmd = begin()
	if _, second := a.Update(keyMsg("n")); second != nil {
		t.Error("a second question")
	}
	settle(a, cmd)
	if a.dialog != nil || changes(a) != 1 {
		t.Error("n after e", changes(a), a.msg)
	}
	// The app keeps the answer.
	if _, cmd := a.Update(keyMsg("e")); cmd != nil || a.dialog == nil {
		t.Error("a new question")
	}
	send(a, "esc", "u")

	// A run does not start during the question, so that it does not fail.
	cmd = begin()
	send(a, "alt+3", "f5")
	settle(a, cmd)
	if s := a.view(); s.grid.res.Err != nil || len(s.grid.res.Rows) != 1 {
		t.Error(screen(a))
	}

	// alt+x ends a question that hangs.
	cmd = begin()
	send(a, "alt+x")
	if err := payload(cmd()).(tableMsg).err; !errors.Is(err, context.Canceled) {
		t.Error("the question goes on:", err)
	}
	a.view().ask = nil

	// The connection is gone.
	cmd = begin()
	send(a, "ctrl+t")
	a.dialog.cursor = 0
	for !strings.HasPrefix(a.dialog.items[a.dialog.cursor], "local (sqlite)") {
		a.dialog.cursor++
	}
	send(a, "d", "y")
	settle(a, cmd)
	if a.dialog != nil {
		t.Error(screen(a))
	}
}

func TestConflict(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	edit(a, 1, 2, "mine")
	at(a, 2, 1)
	send(a, "d")
	makeChange := func(sql string) {
		t.Helper()
		pool, err := openPool(a, "local")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if _, err := pool.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	makeChange("UPDATE orders SET status = 'theirs' WHERE id = 102")
	before := inDB(t, a, "local", allOrders)
	send(a, "ctrl+home", "w", "y")
	if a.view().grid.row != 1 || changes(a) != 3 || inDB(t, a, "local", allOrders) != before {
		t.Error(a.view().grid.row, changes(a), screen(a))
	}
	shows(t, a, "No change is saved", `The column "status" is now "theirs"`, "3 changes", "mine *")

	// A rule of the database.
	send(a, "u", "u")
	shows(t, a, "1 change")
	hides(t, a, "theirs")
	at(a, 0, 2)
	send(a, "n", "w", "y")
	shows(t, a, "No change is saved", "NOT NULL constraint")
	if changes(a) != 1 {
		t.Error(changes(a))
	}

	// The transaction starts after the edit, because the run was slow.
	a.tab().SetText("BEGIN")
	send(a, "alt+3")
	_, begin := a.Update(keyMsg("f5"))
	if a.dialog != nil {
		_, begin = a.Update(keyMsg("y"))
	}
	rows(a, "orders")
	edit(a, 0, 2, "x")
	settle(a, begin)
	send(a, "w", "y")
	shows(t, a, "TX open", "1 change", "Commit or roll back the open transaction first")
}

// The user could not write the changes, and a COMMIT would lose them.
func TestNoEditInTransaction(t *testing.T) {
	a := editApp(t)
	refused := func(want bool) {
		t.Helper()
		for _, k := range []string{"e", "n", "a", "d"} {
			at(a, 0, 1)
			send(a, k)
			got := a.msg == "Not editable: commit or roll back the open transaction first"
			if got != want || want && (a.dialog != nil || changes(a) != 0) {
				t.Errorf("%s: %q, %d changes", k, a.msg, changes(a))
			}
			send(a, "esc", "u")
		}
	}
	execute(a, "BEGIN")
	rows(a, "orders")
	refused(true)
	execute(a, "SELECT * FROM orders")
	refused(true)
	execute(a, "COMMIT")
	rows(a, "orders")
	refused(false)
	execute(a, "SELECT * FROM orders")
	refused(false)
	// The app knows the table of the result, and then a transaction starts.
	d := a.view().db
	if r := d.Run(context.Background(), sqltext.Statement{Text: "BEGIN"}, 0); r.Err != nil {
		t.Fatal(r.Err)
	}
	refused(true)
}

// An answer acts before the next key. Else that key works on the old state.
func TestAnswerIsDirect(t *testing.T) {
	a := editApp(t)
	logged := func() string { return inDB(t, a, "local", "SELECT count(*) FROM nokey") }
	yes := func() tea.Cmd {
		t.Helper()
		if a.dialog == nil {
			t.Fatal("no question", screen(a))
		}
		_, cmd := a.Update(keyMsg("y"))
		return cmd
	}

	// A second key press does not run the statement again.
	write(t, a.tab().file.Path, "INSERT INTO nokey VALUES ('once')")
	send(a, "alt+2", "r")
	first := yes()
	if !a.view().running() {
		t.Error("the run waits for a message")
	}
	send(a, "r")
	var second tea.Cmd
	if a.dialog != nil {
		_, second = a.Update(keyMsg("y"))
	}
	settle(a, first)
	settle(a, second)
	if got := logged(); got != "2" {
		t.Error("rows:", got)
	}

	// An edit does not go into a different result.
	rows(a, "orders")
	edit(a, 0, 2, "x")
	a.tab().SetText("SELECT 1")
	send(a, "alt+3", "f5")
	first = yes()
	send(a, "alt+4", "right", "right", "right")
	a.Update(keyMsg("e"))
	settle(a, first)
	if a.dialog != nil {
		send(a, "ctrl+g", "z", "ctrl+s")
	}
	a.view().grid.pending.Changes() // no index error
	if changes(a) != 0 || a.dialog != nil {
		t.Error("an edit of the old result", changes(a))
	}

	// The other questions.
	a.tab().SetText("changed")
	write(t, a.tab().file.Path, "other text")
	send(a, "ctrl+s")
	yes()
	if got := disk(t, a.tab().file.Path); got != "changed" {
		t.Errorf("save: %q", got)
	}
	a.tab().SetText("changed again")
	send(a, "alt+w")
	yes()
	if len(a.tabs) != 0 {
		t.Error("the tab is open")
	}
	send(a, "ctrl+t", "end", "d")
	name := a.dialog.question
	settle(a, yes())
	if len(a.w.Connections) != 2 {
		t.Error("not deleted:", name)
	}
	openTabs(a, "q.sql")
	a.tab().SetText("unsaved")
	send(a, "ctrl+q")
	quit := yes()
	if !a.quitting {
		t.Error("the quit waits for a message")
	}
	settle(a, quit)
}

// A result without known columns has no changes, so list has no index error.
func TestNoChangesWithoutNames(t *testing.T) {
	p := pending{rows: [][]db.Cell{{value("1")}}}
	p.Set(0, 0, value("x"))
	p.Add()
	p.Delete(0)
	if len(p.Changes()) != 0 || p.Count() != 0 {
		t.Error(p.Changes(), p.Count())
	}
}

// After a write, the app runs only the SELECT that the user saw.
func TestSavedRunsSameSelect(t *testing.T) {
	a := editApp(t)
	execute(a, "SELECT id, status FROM orders WHERE id > 101")
	edit(a, 0, 1, "mine")
	send(a, "w")
	a.view().grid.res.SQL = "INSERT INTO nokey VALUES ('bad')"
	send(a, "y")
	if got := inDB(t, a, "local", "SELECT count(*) FROM nokey"); got != "1" {
		t.Error("a different statement ran")
	}
	shows(t, a, "1 change saved", "2 rows", "mine")
}

func TestValueWithPageError(t *testing.T) {
	path := ordersDB(t)
	a := start(t, load(t, t.TempDir()), "", path)
	send(a, "alt+1", "enter")
	rows(a, "orders")
	rename := func(from, to string) {
		t.Helper()
		pool, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if _, err := pool.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("orders", "gone")
	send(a, "ctrl+end")
	shows(t, a, "no such table", "ress enter to try again")
	edit(a, 0, 1, "mine")
	shows(t, a, "no such table", moreText)
	hides(t, a, "ress enter to try again")
	send(a, "enter")
	if a.dialog == nil || a.dialog.body == nil {
		t.Fatal("no value", a.msg)
	}
	shows(t, a, "mine")
	rename("gone", "orders")
	send(a, "esc", "u", "enter")
	if n := len(a.view().grid.res.Rows); n != 400 || a.dialog != nil {
		t.Error(n, "rows")
	}
}

// A late text of the clipboard goes only into the editor that asked for it.
func TestLateClipboard(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	clip.text, clip.err = "secret", nil
	at(a, 0, 1)
	send(a, "e")
	_, late := a.Update(keyMsg("ctrl+v"))
	send(a, "esc")
	at(a, 1, 1)
	send(a, "e")
	settle(a, late)
	if got := a.dialog.edit.tab.Text(); got != "Ravi" {
		t.Errorf("%q", got)
	}
	// The reason of a refused text also stays out.
	clip.text = "bad\x07"
	_, late = a.Update(keyMsg("ctrl+v"))
	send(a, "esc", "e")
	settle(a, late)
	if got := a.dialog.edit; got.tab.Text() != "Ravi" || got.note != "" {
		t.Errorf("%q %q", got.tab.Text(), got.note)
	}
	send(a, "ctrl+s")
	if changes(a) != 0 {
		t.Error("a change of a different cell")
	}
}

func openPool(a *App, conn string) (*sql.DB, error) {
	return sql.Open("sqlite", filepath.Join(a.w.Root, conn+".db"))
}

func TestCommitUnknown(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	edit(a, 1, 2, "mine")
	send(a, "w")
	a.Update(keyMsg("y")) // the write does not run
	s := a.view()
	err := fmt.Errorf("%w (%w)", db.ErrCommitUnknown, context.Canceled)
	a.Update(appliedMsg{conn: "local", state: s, rows: []int{0, 1}, err: err})
	a.writes.Done()
	shows(t, a, "The changes may be saved", "2 changes", "mine *")
	hides(t, a, "No change is saved")
	warned := func(want bool) {
		t.Helper()
		send(a, "w")
		if a.dialog == nil || strings.Contains(screen(a), "The changes may be saved") != want {
			t.Error("want a warning:", want, screen(a))
		}
		send(a, "n")
	}
	warned(true)
	send(a, "u")
	warned(true)
	send(a, "u")
	edit(a, 0, 2, "mine")
	warned(false)
	a.view().grid.pending.unknown = true
	settle(a, a.openTable("local", "", "orders"))
	edit(a, 0, 2, "mine")
	warned(false)
}

func TestDuringWrite(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	send(a, "w")
	_, cmd := a.Update(keyMsg("y"))
	if cmd == nil || a.view().write == nil {
		t.Fatal("no write")
	}
	shows(t, a, "writing")
	for _, k := range []string{"e", "n", "a", "d", "u", "w"} {
		if _, c := a.Update(keyMsg(k)); c != nil || a.dialog != nil || changes(a) != 1 {
			t.Error(k, changes(a), screen(a))
		}
	}
	a.tab().SetText("SELECT 'other run'")
	send(a, "alt+3", "f5")
	if a.dialog != nil || !strings.Contains(a.msg, writingText) {
		t.Error("a run asks during a write", a.msg)
		a.dialog = nil
	}
	send(a, "alt+1", "home", "down", "enter")
	if a.dialog != nil || a.view().table.name != "orders" || changes(a) != 1 || a.view().run != nil {
		t.Error("a new run or table", screen(a))
	}
	send(a, "ctrl+t")
	for !strings.HasPrefix(a.dialog.items[a.dialog.cursor], "local (sqlite)") {
		a.dialog.key("down", 3, 3)
	}
	send(a, "d")
	if a.dialog != nil || !strings.Contains(a.msg, "active write") {
		t.Error("a delete of the connection", a.msg)
	}
	send(a, "ctrl+q")
	if !strings.Contains(dialogText(a), "write on local") || !strings.Contains(dialogText(a), "1 change") {
		t.Error(dialogText(a))
	}
	send(a, "n", "alt+x")
	settle(a, cmd)
	shows(t, a, "Cancelled. No change is saved", "1 change", "mine *")
	if inDB(t, a, "local", allOrders) != untouched || a.view().write != nil {
		t.Error("the cancel writes")
	}

	// The write ends while a different connection is on the screen.
	send(a, "alt+4", "w")
	_, cmd = a.Update(keyMsg("y"))
	a.tab().SetText("-- @conn other\nSELECT 1")
	settle(a, cmd)
	shows(t, a, "local: 1 change saved")
	if len(a.conns["local"].grid.res.Rows) != 3 || a.conns["local"].grid.res.Rows[0][2].Text != "mine" {
		t.Error("the rows are not loaded again")
	}
	if inDB(t, a, "other", allOrders) != untouched {
		t.Error("the wrong connection")
	}
}

// The user can edit a table while a query runs, but the write must wait.
func TestWriteDuringRun(t *testing.T) {
	a := editApp(t)
	a.tab().SetText(slow)
	a.focus = editorID
	_, cmd := a.Update(keyMsg("f5"))
	c := background(cmd)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	send(a, "w")
	if a.dialog != nil || a.msg != busyText {
		t.Error(a.msg, screen(a))
	}
	send(a, "alt+x")
	finish(t, a, c)
	if changes(a) != 1 {
		t.Error("the end of the run loses the changes")
	}
	send(a, "w", "y")
	if got := inDB(t, a, "local", "SELECT status FROM orders WHERE id = 101"); got != "mine" {
		t.Error(got)
	}
}

// The connection can go away while a question is open.
func TestAnswerWithoutConnection(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	send(a, "alt+1", "home", "down", "enter")
	if a.dialog == nil {
		t.Fatal(screen(a))
	}
	settle(a, a.deleteConn("local"))
	send(a, "y")
	if a.conns["local"] != nil || a.dialog != nil {
		t.Error(screen(a))
	}
}

// The user sees the result of a write also after a workspace switch.
func TestWriteAfterSwitch(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	send(a, "w")
	_, cmd := a.Update(keyMsg("y"))
	second, old := folder(t, nil), a.view()
	settle(a, a.switchTo(readSession(a.store, load(t, second))))
	settle(a, cmd)
	if !strings.Contains(a.msg, "local: ") || a.w.Root != load(t, second).Root {
		t.Error(a.msg)
	}
	// The new workspace has a connection with the same name.
	a.msg = ""
	send(a, "alt+1", "enter")
	rows(a, "log")
	_, cmd = a.Update(wsMsg{a.gen - 1, appliedMsg{conn: "local", state: old, rows: []int{0}}})
	if a.msg != "local: 1 change saved" || cmd != nil {
		t.Error("the write of the old workspace changes the new one:", a.msg)
	}
}

func TestLoseChangesAsks(t *testing.T) {
	a := editApp(t)
	const lost = "2 changes in orders on local will be lost."
	begin := func() {
		t.Helper()
		execute(a, "SELECT * FROM customers; SELECT * FROM orders")
		if a.dialog != nil {
			t.Fatal(screen(a))
		}
		send(a, "]")
		edit(a, 0, 2, "x")
		edit(a, 1, 2, "x")
		if changes(a) != 2 {
			t.Fatal(screen(a))
		}
	}
	pickLocal := func() {
		send(a, "ctrl+t")
		for !strings.HasPrefix(a.dialog.items[a.dialog.cursor], "local (sqlite)") {
			a.dialog.cursor = (a.dialog.cursor + 1) % len(a.dialog.items)
		}
	}
	for name, x := range map[string]struct {
		act  func()
		done func() bool
	}{
		"table": {func() {
			send(a, "alt+1", "home", "down", "enter")
		}, func() bool { return a.view().table.name == "customers" && len(a.view().grid.res.Rows) == 1 }},
		"run": {func() {
			a.tab().SetText("SELECT 'fresh'")
			send(a, "alt+3", "f5")
		}, func() bool { return a.view().grid.res.Rows[0][0].Text == "fresh" }},
		"run from Files": {func() {
			write(t, a.tab().file.Path, "SELECT 'fresh'")
			send(a, "alt+2", "r")
		}, func() bool { return a.view().grid.res.Rows[0][0].Text == "fresh" }},
		"result": {func() { send(a, "[") }, func() bool { return a.view().run.at == 0 && a.view().grid.res.Columns[1] == "name" }},
		"edit": {func() { pickLocal(); send(a, "e") }, func() bool {
			ok := a.dialog != nil && a.dialog.form != nil && a.dialog.form.old == "local" && changes(a) == 2
			send(a, "enter")
			return ok && a.dialog == nil && a.conns["local"] == nil
		}},
		"quit": {func() { send(a, "ctrl+q") }, func() bool { return a.quitting }},
	} {
		a = editApp(t)
		begin()
		x.act()
		if !strings.Contains(dialogText(a), lost) {
			t.Errorf("%s: %q", name, dialogText(a))
			continue
		}
		send(a, "enter") // the default is no
		if a.dialog != nil || changes(a) != 2 || a.quitting {
			t.Errorf("%s: the answer no loses the changes\n%s", name, screen(a))
		}
		x.act()
		send(a, "y")
		if !x.done() {
			t.Errorf("%s: not done\n%s", name, screen(a))
		}
	}

	a = editApp(t)
	begin()
	pickLocal()
	send(a, "d")
	if !strings.Contains(dialogText(a), "Delete the connection local?") || !strings.Contains(dialogText(a), lost) {
		t.Error(dialogText(a))
	}
	send(a, "y")
	if _, ok := a.w.Find("local"); ok || a.conns["local"] != nil {
		t.Error("not deleted")
	}

	// A workspace switch.
	a = editApp(t)
	begin()
	second := folder(t, nil)
	if err := a.store.Visit(second); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Visit(a.w.Root); err != nil {
		t.Fatal(err)
	}
	first := a.w.Root
	send(a, "ctrl+o", "enter")
	if !strings.Contains(dialogText(a), "Switch to") || !strings.Contains(dialogText(a), lost) {
		t.Fatal(dialogText(a), a.msg)
	}
	send(a, "n")
	if a.w.Root != first || changes(a) != 2 {
		t.Error("the answer no switches")
	}
	send(a, "ctrl+o", "enter", "y")
	if a.w.Root == first {
		t.Error("no switch")
	}
}

// A question of the run and the lost changes come in one question.
func TestOneQuestionForRun(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "x")
	a.tab().SetText("DELETE FROM customers\nWHERE id = 5")
	a.tab().GoTo(1)
	send(a, "alt+3", "ctrl+l")
	if q := dialogText(a); !strings.Contains(q, lineQuestion) || !strings.Contains(q, "1 change in orders on local will be lost.") {
		t.Error(q)
	}
	_, cmd := a.Update(keyMsg("y"))
	// The run took the place of the table, so no change can be lost now.
	a.focus = resultsID
	send(a, "e", "n", "a", "d")
	if a.dialog != nil || changes(a) != 0 || !a.view().running() {
		t.Error("an edit after the answer", screen(a))
	}
	settle(a, cmd)
}

// The changes belong to the connection. A tab close or another connection does
// not lose them.
func TestChangesStay(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "mine")
	a.tab().SetText("-- @conn other\nSELECT 1")
	hides(t, a, "1 change")
	send(a, "f5")
	if a.dialog != nil {
		t.Fatal("a run on a different connection asks", screen(a))
	}
	a.dialog = nil
	send(a, "alt+w", "y")
	if len(a.tabs) != 0 {
		t.Fatal(screen(a))
	}
	shows(t, a, "mine *", "1 change")
	if a.dialog != nil {
		t.Error("the tab close asks")
	}
}

func TestNoPageWithChanges(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", ordersDB(t))
	send(a, "alt+1", "enter")
	rows(a, "orders")
	edit(a, 0, 1, "x")
	send(a, "ctrl+end")
	if a.msg != "Write or undo the changes to load more rows" || len(a.view().grid.res.Rows) != 200 {
		t.Fatal(a.msg, len(a.view().grid.res.Rows))
	}
	send(a, "ctrl+home")
	edit(a, 0, 1, "customer 1") // the original text
	send(a, "ctrl+end")
	if len(a.view().grid.res.Rows) != 400 || changes(a) != 0 {
		t.Fatal(len(a.view().grid.res.Rows), changes(a))
	}
	send(a, "u")
	if changes(a) != 0 {
		t.Error("an undo of a step from before the page")
	}

	// No edit during a load: the new rows would move.
	_, page := a.Update(keyMsg("ctrl+end"))
	for _, k := range []string{"e", "n", "a", "d"} {
		send(a, k)
		if a.dialog != nil || changes(a) != 0 || a.msg == "" {
			t.Error(k, "during a load")
		}
	}
	settle(a, page)
	send(a, "ctrl+end", "a")
	edit(a, 450, 1, "new")
	edit(a, 449, 1, "changed")

	// The same number of rows loads again, and the cursor stays.
	at(a, 300, 1)
	send(a, "w", "y")
	if g := &a.view().grid; len(g.res.Rows) != 450 || g.row != 300 || g.col != 1 || g.res.Rows[449][1].Text != "changed" {
		t.Error(len(g.res.Rows), g.row, g.col)
	}
	send(a, "ctrl+end", "ctrl+end")
	if g := &a.view().grid; len(g.res.Rows) != 451 || !a.view().table.done {
		t.Error(len(g.res.Rows))
	}
}

// What the user saw is what the app writes.
func TestWriteIsFixed(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 0, 2, "seen")
	send(a, "w")
	a.view().grid.pending.Set(1, 2, value("not seen"))
	a.tab().SetText("-- @conn other\nSELECT 1")
	send(a, "y")
	if got := inDB(t, a, "local", "SELECT status FROM orders ORDER BY id"); got != "seen,paid,open" {
		t.Error(got)
	}
	if inDB(t, a, "other", allOrders) != untouched {
		t.Error("the wrong connection")
	}
}

func TestCopyCell(t *testing.T) {
	a := editApp(t)
	clip.err = nil
	copied := func(row, col int, want string) {
		t.Helper()
		clip.text = "before"
		at(a, row, col)
		send(a, "y")
		if clip.text != want {
			t.Errorf("%d %d: %q, want %q", row, col, clip.text, want)
		}
	}
	execute(a, "SELECT id, note, pic, 'a'||char(9)||char(27)||'b' FROM orders ORDER BY id")
	copied(1, 1, "two\nlines")
	copied(1, 2, "0x00FF10")
	copied(1, 3, "a\t\x1bb")
	copied(2, 1, "")
	copied(0, 1, "before")
	if !strings.Contains(a.msg, "NULL") {
		t.Error(a.msg)
	}
	rows(a, "orders")
	edit(a, 0, 1, "mine")
	copied(0, 1, "mine")

	// The terminal gets the text if the clipboard does not work.
	clip.err = errors.New("no clipboard")
	_, cmd := a.Update(keyMsg("y"))
	if got, want := cmd(), tea.SetClipboard("mine")(); got != want {
		t.Errorf("%#v", got)
	}
	clip.err = nil

	// The editors copy real tabs.
	a.tab().SetText("a\tb")
	clip.text = "before"
	send(a, "alt+3", "ctrl+c")
	if clip.text != "a\tb\n" {
		t.Error("a copy without a selection takes the line")
	}
	send(a, "ctrl+g", "ctrl+c")
	if clip.text != "a\tb" || a.tab().Text() != "a\tb" {
		t.Errorf("%q", clip.text)
	}
	send(a, "alt+4", "e")
	paste(a, "\tx")
	send(a, "ctrl+g", "ctrl+c", "esc")
	if clip.text != "mine\tx" {
		t.Errorf("%q", clip.text)
	}
}

func TestValueView(t *testing.T) {
	a := editApp(t)
	execute(a, `SELECT 'two'||char(10)||'li'||char(27)||'[2Jnes' AS v, NULL AS n, '' AS e, 'NULL' AS t, X'00FF' AS b,
		(WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 100) SELECT group_concat('line '||x||'.', char(10)) FROM c) AS long`)
	open := func(col int) string {
		t.Helper()
		at(a, 0, col)
		send(a, "enter")
		if a.dialog == nil {
			t.Fatal("no view")
		}
		return screen(a)
	}
	got := open(0)
	if !strings.Contains(got, "│ two ") || !strings.Contains(got, "│ li␛[2Jnes ") {
		t.Error(got)
	}
	send(a, "esc")
	for col, want := range map[int]string{1: "NULL", 2: "Empty string", 3: "4 characters", 4: "0x00FF"} {
		if got := open(col); !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
		send(a, "enter")
		if a.dialog != nil {
			t.Fatal("enter does not close")
		}
	}
	open(5)
	shows(t, a, "line 1.")
	hides(t, a, "line 100.")
	send(a, "end")
	shows(t, a, "line 100.")
	send(a, "up")
	hides(t, a, "line 100.")
	send(a, "home", "pgdown")
	hides(t, a, "line 1.")
	send(a, "ctrl+q")
	if a.dialog != nil || a.quitting {
		t.Error("ctrl+q")
	}
}

// All dialogs of the row editor fit on the smallest screen.
func TestEditDialogSize(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	long := strings.Repeat("👨‍👩‍👧‍👦日本 long ", 200)
	edit(a, 0, 1, long+"\n"+long)
	send(a, "a")
	at(a, 1, 1)
	send(a, "d")
	for _, size := range [][2]int{{80, 20}, {100, 30}, {200, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		at(a, 0, 1)
		for _, line := range strings.Split(screen(a), "\n") {
			if widths.StringWidth(line) != size[0] {
				t.Errorf("%v: %q", size, line)
			}
		}
		for _, k := range []string{"e", "enter", "p", "w"} {
			send(a, k)
			a.view().grid.pending.unknown = true
			lines := strings.Split(screen(a), "\n")
			if a.dialog == nil || len(lines) > size[1] {
				t.Errorf("%v %s: %d lines", size, k, len(lines))
			}
			for _, line := range lines {
				if got := widths.StringWidth(line); got != size[0] {
					t.Errorf("%v %s: width %d: %q", size, k, got, line)
				}
			}
			send(a, "esc")
			if a.dialog != nil {
				t.Fatal(k)
			}
		}
	}
	// A new size during an edit.
	send(a, "e")
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	if n := len(strings.Split(screen(a), "\n")); n > 20 {
		t.Error(n)
	}
	send(a, "esc")
}

func TestStatusMarks(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	edit(a, 1, 2, "sent")
	send(a, "a")
	edit(a, 3, 1, "Zoe")
	at(a, 2, 0)
	send(a, "d")
	shows(t, a, "3 changes", "sent *", "- 103", "+ default")
	t.Log("\n" + screen(a))
	send(a, "w")
	t.Log("\n" + screen(a))
	send(a, "n")
	g := &a.view().grid
	before := fmt.Sprint(g.widths)
	if g.measureAll(); fmt.Sprint(g.widths) != before {
		t.Error("a new width method loses the room for the marks", before, g.widths)
	}
	// The last column is only in part on the screen.
	g.row, g.col, g.left = 1, 0, 0
	for w := 5; w < 60; w++ {
		for _, line := range strings.Split(g.View(w, 6), "\n") {
			if widths.StringWidth(line) != w {
				t.Errorf("w=%d: %q", w, line)
			}
		}
	}
}

// The servers of compose.yaml.
func TestServerEdits(t *testing.T) {
	if os.Getenv("DBTERM_TEST_DOCKER") != "1" {
		t.Skip("DBTERM_TEST_DOCKER is not 1")
	}
	for driver, port := range map[string]int{"postgres": 55432, "mysql": 53306} {
		t.Run(driver, func(t *testing.T) {
			const password = "te st:/?#@%&=;"
			c := workspace.Connection{Name: "shop", Driver: driver, Host: "127.0.0.1", Port: port, User: "dbterm", Database: "dbterm"}
			root := t.TempDir()
			write(t, filepath.Join(root, "q.sql"), "")
			w := load(t, root)
			w.Default, w.Connections = "shop", []workspace.Connection{c}
			a := start(t, w, filepath.Join(root, "q.sql"), "")
			a.passwords[secretKey(a.config(c))] = password
			second, err := db.Open(context.Background(), a.config(c), password)
			if err != nil {
				t.Fatal(err)
			}
			exec := func(sql string) string {
				t.Helper()
				r := second.Run(context.Background(), sqltext.Statement{Text: sql}, 0)
				if r.Err != nil {
					t.Fatal(r.Err)
				}
				var out []string
				for _, row := range r.Rows {
					for _, c := range row {
						out = append(out, map[bool]string{false: c.Text, true: "NULL"}[c.Null])
					}
				}
				return strings.Join(out, " ")
			}
			exec("DROP TABLE IF EXISTS ui_edit")
			exec("CREATE TABLE ui_edit (id INT PRIMARY KEY, name VARCHAR(50), total DECIMAL(8,2) DEFAULT 5)")
			t.Cleanup(func() { exec("DROP TABLE ui_edit"); second.Close() })
			send(a, "alt+1", "enter")
			const all = "SELECT * FROM ui_edit ORDER BY id"
			schema := map[string]string{"postgres": "public"}[driver]
			for what, show := range map[string]func(){
				"table":  func() { settle(a, a.openTable("shop", schema, "ui_edit")); a.focus = resultsID },
				"result": func() { execute(a, "SELECT ID, Name, total FROM ui_edit ORDER BY id") },
			} {
				exec("DELETE FROM ui_edit")
				exec("INSERT INTO ui_edit VALUES (1, 'Asha', 42), (2, 'Ravi', 18.5), (3, 'Mei', NULL)")
				show()
				edit(a, 0, 1, "O'Brien\n\\n\t")
				edit(a, 2, 2, "7.25")
				at(a, 1, 0)
				send(a, "d", "a")
				edit(a, 3, 0, "9")
				edit(a, 3, 1, "")
				shows(t, a, "4 changes")
				send(a, "w")
				shows(t, a, "Write 4 changes?", "shop ("+driver+")", "ui_edit", "DELETE FROM", "UPDATE", "INSERT INTO")
				send(a, "y")
				shows(t, a, "4 changes saved")
				want := "1 O'Brien\n\\n\t 42.00 3 Mei 7.25 9  5.00"
				if got := exec(all); got != want {
					t.Errorf("%s: %q, want %q\n%s", what, got, want, screen(a))
				}
				if g := &a.view().grid; len(g.res.Rows) != 3 || g.res.Rows[2][2].Text != "5.00" {
					t.Errorf("%s: %+v", what, g.res.Rows)
				}

				// The second connection makes a conflict.
				edit(a, 0, 1, "mine")
				edit(a, 1, 1, "mine")
				exec("UPDATE ui_edit SET name = 'theirs' WHERE id = 3")
				send(a, "ctrl+home", "w", "y")
				shows(t, a, "No change is saved", `The column "name" is now "theirs"`, "2 changes")
				if g := &a.view().grid; g.row != 1 {
					t.Error("the cursor is on row", g.row)
				}
				if got := exec("SELECT name FROM ui_edit WHERE id = 1"); got != "O'Brien\n\\n\t" {
					t.Errorf("%s: %q", what, got)
				}
				send(a, "u", "u")
			}
		})
	}
}

func TestCellEditCursorAtEnd(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	at(a, 1, 3) // two lines
	send(a, "e", "!")
	if got := a.dialog.edit.tab.Text(); got != "two\nlines!" {
		t.Fatalf("%q", got)
	}
}
