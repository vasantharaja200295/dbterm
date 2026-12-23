package ui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"dbterm/internal/db"
	"dbterm/internal/sqltext"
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
		{"\t-- ünï 😀\n\tSELECT 'é' FROM\tcus|\tWHERE 1\n\tSELECT", "\t-- ünï 😀\n\tSELECT 'é' FROM\tcustomers|\tWHERE 1\n\tSELECT"},
		{"SELECT '世界', é FROM ord| -- 世界", "SELECT '世界', é FROM orders| -- 世界"},
	}
	a := completeApp(t, "|")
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

	// A late answer does not open or move the list of a different text.
	for name, change := range map[string]func(){
		"closed":     func() { send(a, "esc") },
		"other text": func() { send(a, "esc"); setSQL(a, "SELECT 1") },
		"new tab":    func() { send(a, "ctrl+n"); a.dialog = nil },
		"connection": func() { a.choices = map[string]string{a.tab().connKey: "other"}; a.picked = "other" },
	} {
		a.conns["local"].schema.details = nil
		a.choices, a.picked = nil, ""
		a.dialog = nil
		setSQL(a, "SELECT stat| FROM orders")
		_, cmd = a.Update(keyMsg("ctrl+space"))
		change()
		settle(a, cmd)
		if a.comp != nil {
			t.Error(name, "the list is open")
		}
	}

	// The load finds nothing.
	a.choices, a.picked = nil, ""
	a.conns["local"].schema.details = nil
	setSQL(a, "SELECT zzzz| FROM orders")
	send(a, "ctrl+space")
	if a.comp != nil || a.msg != noneText {
		t.Error(a.msg)
	}
}

func TestPopupNeedsNoConnection(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "SEL"})
	send(a, "end", "ctrl+space")
	if a.comp == nil || a.comp.items[0].text != "SELECT" || len(a.conns) != 0 {
		t.Fatal(a.msg, a.conns)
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
				if !strings.Contains(got, "Complete") || strings.Contains(a.View().Content, "\x1b[31m") {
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
	for _, panel := range []string{"alt+1", "alt+2", "alt+4"} {
		send(a, panel, "?")
		if a.dialog == nil || a.dialog.title != "Help" {
			t.Fatal(panel, "no help")
		}
		send(a, "esc")
	}
	if !strings.Contains(screen(a), "f1 help") {
		t.Error("no f1 help in the status bar")
	}

	// The keys of section 10 of the spec, and the keys that came later.
	want := strings.Fields(`alt+1 alt+2 alt+3 alt+4 f6 ctrl+s ctrl+n ctrl+pgup ctrl+pgdown alt+w ctrl+z ctrl+y
		shift+arrows ctrl+g ctrl+t ctrl+o ctrl+space alt+h alt+x f1 ? ctrl+q
		ctrl+r ctrl+l f5 ctrl+enter y i x [ ] r enter e n a d u p w ctrl+c ctrl+v esc tab shift+tab left right space`)

	// Each key that a handler reads.
	set := token.NewFileSet()
	for _, name := range []string{"app.go", "editor.go", "grid.go", "schema.go", "files.go"} {
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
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
				key, _ := strconv.Unquote(lit.Value)
				want = append(want, key)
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
			}
			return true
		})
	}
	var have []string
	for _, group := range helpKeys {
		for _, k := range group.keys {
			have = append(have, strings.Fields(k[0])...)
		}
	}
	shown := helpText()
	for _, k := range want {
		if !slices.Contains(have, k) || !strings.Contains(shown, k) {
			t.Errorf("the help does not have %q", k)
		}
	}
}
