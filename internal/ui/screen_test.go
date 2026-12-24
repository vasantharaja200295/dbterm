package ui

import (
	imagecolor "image/color"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"dbterm/internal/sqltext"
	"dbterm/internal/workspace"
)

// find returns the place of the text on the screen.
func find(t *testing.T, a *App, text string) (x, y int) {
	t.Helper()
	for y, line := range strings.Split(screen(a), "\n") {
		if before, _, ok := strings.Cut(line, text); ok {
			return widths.StringWidth(before), y
		}
	}
	t.Fatalf("no %q in\n%s", text, screen(a))
	return 0, 0
}

func clickAt(a *App, x, y int) {
	a.View()                 // the screen of the user
	a.click.at = time.Time{} // no double click
	_, cmd := a.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	settle(a, cmd)
	_, cmd = a.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	settle(a, cmd)
}

func clickOn(t *testing.T, a *App, text string) {
	t.Helper()
	x, y := find(t, a, text)
	clickAt(a, x, y)
}

func dragTo(a *App, x, y, toX, toY int) {
	a.View()
	a.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	a.Update(tea.MouseMotionMsg{X: (x + toX) / 2, Y: (y + toY) / 2, Button: tea.MouseLeft})
	a.Update(tea.MouseReleaseMsg{X: toX, Y: toY, Button: tea.MouseLeft})
}

func wheel(a *App, x, y int, down bool) {
	b := tea.MouseWheelUp
	if down {
		b = tea.MouseWheelDown
	}
	a.View()
	_, cmd := a.Update(tea.MouseWheelMsg{X: x, Y: y, Button: b})
	settle(a, cmd)
}

func exactSize(t *testing.T, a *App) {
	t.Helper()
	lines := strings.Split(screen(a), "\n")
	if len(lines) != a.height {
		t.Errorf("%d lines, want %d", len(lines), a.height)
	}
	for _, line := range lines {
		if w := widths.StringWidth(line); w != a.width {
			t.Errorf("width %d, want %d: %q", w, a.width, line)
		}
	}
}

// The mouse alone is enough to connect, see a table, open a file, change the
// tab, run it, and use a dialog.
func TestMouse(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('mouse')", "z.sql": "SELECT 'Z' || 1"})
	a.focus = resultsID
	clickOn(t, a, "Not connected")
	shows(t, a, "tables", "users")
	clickOn(t, a, "log")
	if s := a.view(); s.table.name != "log" || a.focus != schemaID {
		t.Fatal(s.table.name, a.focus, screen(a))
	}
	x, y := find(t, a, "▸ log") // the mark opens the columns
	clickAt(a, x, y)
	shows(t, a, "▾ log")
	clickOn(t, a, "tables")
	hides(t, a, "users")

	clickOn(t, a, "q.sql")
	clickOn(t, a, "z.sql")
	if len(a.tabs) != 2 || a.active != 1 || a.focus != editorID {
		t.Fatal(len(a.tabs), a.active, a.focus)
	}
	clickOn(t, a, "q.sql ✕")
	if a.active != 0 {
		t.Fatal("the tab", a.active)
	}
	clickOn(t, a, "Run file")
	if got := logged(t, a, "local"); got != "mouse" {
		t.Fatalf("%q", got)
	}
	typeText(a, "x")
	x, y = find(t, a, "q.sql ● ✕")
	clickAt(a, x+8, y)
	shows(t, a, "Unsaved text will be lost")
	clickOn(t, a, "  No  ")
	if len(a.tabs) != 2 || a.dialog != nil {
		t.Fatal("no")
	}
	clickAt(a, x+8, y)
	clickOn(t, a, "  Yes  ")
	if len(a.tabs) != 1 {
		t.Fatal("yes")
	}

	// A list, and a click beside a dialog.
	clickOn(t, a, "Connections")
	clickAt(a, 0, 5)
	if a.dialog == nil {
		t.Fatal("a click beside the dialog does something")
	}
	clickOn(t, a, " other (sqlite)")
	if a.dialog != nil || a.current() != "other" {
		t.Fatal(a.current())
	}
	clickOn(t, a, "f1 Help")
	if a.dialog == nil || a.dialog.title != "Help" {
		t.Fatal("no help")
	}
	wheel(a, 50, 15, true)
	if a.dialog.body.cursor != wheelRows {
		t.Error("the wheel", a.dialog.body.cursor)
	}
	clickOn(t, a, "esc Close")
	if a.dialog != nil {
		t.Error("close")
	}
}

func TestMouseForm(t *testing.T) {
	a := connApp(t, "")
	send(a, "ctrl+t")
	clickOn(t, a, "a New")
	clickOn(t, a, " sqlite ")
	clickOn(t, a, "Name")
	typeText(a, "mine")
	clickOn(t, a, "Path")
	typeText(a, "x.db")
	clickOn(t, a, "enter Save")
	if c, ok := a.w.Find("mine"); !ok || c.Driver != "sqlite" || c.Path != filepath.Join(a.w.Root, "x.db") {
		t.Error(c, screen(a))
	}
}

func TestMouseText(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "SELECT one,\n\ttwo FROM t\nend"})
	x, y := find(t, a, "SELECT")
	clickAt(a, x+7, y)
	if a.tab().Offset() != 7 || a.focus != editorID {
		t.Fatal(a.tab().Offset())
	}
	clickAt(a, x+50, y+2) // after the end of a line
	if got := a.tab().Offset(); got != len(a.tab().Text()) {
		t.Error(got)
	}
	dragTo(a, x+7, y, x+5, y+1) // a tab has two columns
	if got := a.tab().Selection(); got != "one,\n\ttwo" {
		t.Errorf("%q", got)
	}
	// A double click selects the word.
	clickAt(a, x+8, y)
	a.Update(tea.MouseClickMsg{X: x + 8, Y: y, Button: tea.MouseLeft})
	if got := a.tab().Selection(); got != "one" {
		t.Errorf("%q", got)
	}
	if a.tab().Dirty() {
		t.Error("the mouse changes the text")
	}
}

func TestMouseGrid(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	x, y := find(t, a, "Ravi")
	clickAt(a, x+1, y)
	if g := &a.view().grid; g.row != 1 || g.col != 1 || a.focus != resultsID {
		t.Fatal(g.row, g.col)
	}
	a.click.at, a.click.double = time.Now(), false
	a.Update(tea.MouseClickMsg{X: x + 1, Y: y, Button: tea.MouseLeft})
	if a.dialog == nil || a.dialog.title != "customer" {
		t.Error("a double click does not show the value")
	}
	send(a, "esc")
	clickAt(a, x, y+20) // below the rows
	if g := &a.view().grid; g.row != 1 || g.col != 1 {
		t.Error("a click below the rows", g.row, g.col)
	}
}

// The wheel shows other rows and keeps the cursor. At the end of a page, the
// table loads the next one.
func TestWheel(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", ordersDB(t))
	send(a, "alt+1", "enter", "down", "enter")
	r := a.areas().grid
	wheel(a, r.x+3, r.y+3, true)
	screen(a)
	if g := &a.view().grid; g.top != wheelRows || g.row != 0 {
		t.Fatal(g.top, g.row)
	}
	for range 150 {
		wheel(a, r.x+3, r.y+3, true)
	}
	if n := len(a.view().grid.res.Rows); n != 450 {
		t.Error("rows", n)
	}
	send(a, "alt+4", "down")
	if screen(a); a.view().grid.top > 1 {
		t.Error("a key does not show the cursor", a.view().grid.top)
	}

	b, _ := editorApp(t, "q.sql", map[string]string{"q.sql": strings.Repeat("line\n", 60)})
	r = b.areas().text
	wheel(b, r.x+3, r.y+1, true)
	if line, top := b.tab().ta.Line(), b.tab().ta.ScrollYOffset(); top != wheelRows || line != wheelRows {
		t.Error("the text", line, top)
	}
	b.tab().GoTo(31)
	top := b.tab().ta.ScrollYOffset()
	wheel(b, r.x+3, r.y+1, false)
	if got := b.tab().ta.ScrollYOffset(); got != top-wheelRows {
		t.Error("up", top, got)
	}
}

func TestResizePanels(t *testing.T) {
	dir := t.TempDir()
	root := folder(t, map[string]string{"q.sql": "SELECT 1"})
	a := startStore(t, root, "", "", dir)
	openTabs(a, "q.sql")
	r := a.areas()
	dragTo(a, r.side.w-1, 10, 50, 10)
	if got := a.areas().side.w; got != 51 {
		t.Error("the side bar", got)
	}
	r = a.areas()
	dragTo(a, 70, r.results.y, 70, r.results.y+5)
	if got := a.areas().editor.h; got != r.editor.h+5 {
		t.Error("the editor", got, r.editor.h)
	}
	r = a.areas()
	dragTo(a, 5, r.schemaDiv, 5, r.schemaDiv-4)
	if got := a.areas().schema.h; got != r.schema.h-4 {
		t.Error("the schema", got, r.schema.h)
	}
	exactSize(t, a)

	// The keys, and each size that the mouse can ask for.
	send(a, "alt+3", "f8", "f8")
	if got := a.areas().editor.h; got != r.editor.h+2 {
		t.Error("f8", got)
	}
	want := a.layout
	send(a, "ctrl+q")
	b := startStore(t, root, "", "", dir)
	if b.layout != want {
		t.Error("the sizes are not saved", b.layout, want)
	}
	for _, size := range [][2]int{{80, 20}, {100, 30}, {220, 60}} {
		b.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for range 200 {
			b.setSide(rand.IntN(300) - 20)
			b.setEditor(rand.IntN(90) - 10)
			b.setSchema(rand.IntN(90) - 10)
			exactSize(t, b)
			if t.Failed() {
				t.Fatal(b.layout, size)
			}
		}
	}

	// ctrl+b hides the side bar, and its keys show it again.
	send(b, "ctrl+b")
	hides(t, b, "Schema")
	exactSize(t, b)
	send(b, "alt+1")
	shows(t, b, "Schema")
}

// Each click at each place, with and without dialogs: no panic, the same size.
func TestRandomMouse(t *testing.T) {
	a := editApp(t)
	rows(a, "orders")
	random := rand.New(rand.NewPCG(1, 2))
	keys := []string{"ctrl+t", "alt+h", "f1", "esc", "ctrl+o", "e", "a", "p", "w", "ctrl+n", "ctrl+space", "ctrl+pgdown", "i", "x", "d"}
	for i := range 4000 {
		if i%5 == 0 {
			send(a, keys[random.IntN(len(keys))])
		}
		if i%400 == 0 {
			a.Update(tea.WindowSizeMsg{Width: 80 + random.IntN(100), Height: 20 + random.IntN(30)})
		}
		x, y := random.IntN(a.width), random.IntN(a.height)
		if y == a.height-2 && x > a.width/2 || a.quitting { // not quit
			continue
		}
		switch random.IntN(5) {
		case 0:
			wheel(a, x, y, random.IntN(2) == 0)
		case 1:
			dragTo(a, x, y, random.IntN(a.width), random.IntN(a.height))
		default:
			clickAt(a, x, y)
		}
		exactSize(t, a)
		if t.Failed() {
			t.Fatal(i, x, y, "\n"+screen(a))
		}
	}
}

// With AutoConnect, the current connection opens without a key.
func TestAutoConnect(t *testing.T) {
	root := folder(t, map[string]string{"o.sql": "-- @conn other"})
	w := load(t, root)
	a := New(w, "", "", nil)
	a.Auto = true
	cmd := a.Init()
	_, next := a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	settle(a, tea.Batch(cmd, next))
	t.Cleanup(func() { send(a, "ctrl+q") })
	shows(t, a, "tables", "log")
	if a.conns["local"].db == nil || a.conns["other"] != nil {
		t.Fatal("the app opens each connection")
	}
	openTabs(a, "o.sql")
	if a.conns["other"] != nil || a.current() != "local" {
		t.Fatal("the file changes the connection")
	}
	send(a, "ctrl+t", "end", "enter")
	if s := a.conns["other"]; s == nil || s.db == nil || a.current() != "other" {
		t.Fatal("the pick does not connect")
	}

	// The app does not connect because of a letter in the text.
	b := New(load(t, root), "", "", nil)
	b.Auto = true
	cmd = b.Init()
	b.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	settle(b, cmd)
	t.Cleanup(func() { b.dialog = nil; send(b, "ctrl+q", "y") })
	send(b, "ctrl+n")
	typeText(b, "-- @conn other")
	if b.conns["other"] != nil {
		t.Error("the text opens a connection")
	}
}

// A connection without a stored password waits for the user, and sends nothing.
func TestAutoConnectPassword(t *testing.T) {
	s := newServer(t, secret)
	a := connApp(t, "default = \"one\"\n"+s.toml("one", "app"))
	a.Auto = true
	settle(a, a.connectAuto())
	if a.dialog != nil || s.got() != "" {
		t.Fatal("the app asks by itself", s.got())
	}
	shows(t, a, "Password needed")
	clickOn(t, a, "Password needed")
	if a.dialog == nil || !a.dialog.secret {
		t.Fatal("a click does not ask", screen(a))
	}
	typeText(a, secret)
	send(a, "enter")
	if a.view().db == nil {
		t.Error(screen(a))
	}

	// The path of a file on a different computer.
	b := New(&workspace.Workspace{Root: t.TempDir(), Default: "x", Connections: []workspace.Connection{
		{Name: "x", Driver: "sqlite", Path: `\\evil.example\share\a.db`}}}, "", "", nil)
	b.Auto = true
	if b.connectAuto() != nil {
		t.Error("the app opens a file on the network")
	}
}

// The app draws the same rows as the text area, which moves the cursor.
func TestRowsOfTextArea(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	parts := []string{"a", "word", " ", "  ", "\t", "\n", "日本", "é", "👍🏽", "SELECT", "'", "(", strings.Repeat("x", 30), "\n\n", "-- ", "👨‍👩‍👧‍👦", "e\u0301"}
	for range 600 {
		var b strings.Builder
		for range random.IntN(60) {
			b.WriteString(parts[random.IntN(len(parts))])
		}
		text := b.String()
		tb := newTab(&workspace.File{Text: text})
		if tb.Text() != text {
			continue
		}
		offset := random.IntN(len(text) + 1)
		for offset > 0 && text[offset-1] != '\n' { // the library draws a cursor in an emoji in a different way
			offset--
		}
		w := 5 + random.IntN(40)
		tb.set(snapshot{text, offset})
		tb.resize(w, 3+random.IntN(12))
		top, row := tb.ta.ScrollYOffset(), 0
		for n, line := range strings.Split(tb.ta.Value(), "\n") {
			from := 0
			for _, to := range wrapLine([]rune(line), w) {
				// The library tells which character starts each row.
				if got := tb.ta.PositionAt(0, row-top); got != (textarea.Position{Row: n, Col: min(from, len([]rune(line)))}) {
					t.Fatalf("%q in %d columns, row %d: %v, want %d %d", text, w, row, got, n, from)
				}
				from = to
				row++
			}
		}
	}
}

func TestClassify(t *testing.T) {
	const text = "SELECT count(*), \"a b\", 'it''s', 10 -- note\nFROM t WHERE d::date = $1 AND x = $$SELECT 1$$"
	classes := classify(sqltext.Postgres, text)
	at := func(part string) class { return classes[strings.Index(text, part)] }
	for part, want := range map[string]class{"SELECT count": classKeyword, "count": classFunction, "\"a b\"": className,
		"'it''s'": classString, "10": classNumber, "-- note": classComment, "FROM": classKeyword, "t WHERE": classNone,
		"date": classType, "$1": classNumber, "$$S": classString, "SELECT 1": classKeyword, "1$$": classNumber, "* ": classNone} {
		if part != "* " && at(part) != want {
			t.Errorf("%q: %d, want %d", part, at(part), want)
		}
	}
	if c := classify(sqltext.SQLite, "-- @conn shop")[0]; c != classConn {
		t.Error("@conn", c)
	}
	// Each text, also a cut one.
	for _, d := range []sqltext.Dialect{sqltext.SQLite, sqltext.Postgres, sqltext.MySQL} {
		for i := range text {
			classify(d, text[:i])
			classify(d, text[i:])
		}
	}
}

// The pictures do not move the borders.
func TestIcons(t *testing.T) {
	old := icons
	icons = nerdIcons
	defer func() { icons = old }()
	a := editApp(t)
	rows(a, "orders")
	send(a, "alt+1", "home", "down", "right")
	exactSize(t, a)
	if got := screen(a); !strings.Contains(got, nerdIcons.table) || !strings.Contains(got, nerdIcons.key) {
		t.Error(got)
	}
	send(a, "ctrl+t")
	exactSize(t, a)
}

// The files of programs are not in the list, and a long list starts closed.
func TestManyFiles(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "AppData", "Local", "Temp", "q.sql"), "")
	write(t, filepath.Join(root, "go", "pkg", "mod", "x.sql"), "")
	for i := range maxOpenFiles + 1 {
		write(t, filepath.Join(root, "deep", "more", strings.Repeat("a", i+1)+".sql"), "")
	}
	a := start(t, load(t, root), "", "")
	shows(t, a, "▸ deep")
	hides(t, a, "AppData", "go", "aaa", "more")
}

// ctrl+o can open a folder that the app does not know.
func TestOpenFolder(t *testing.T) {
	a := startStore(t, folder(t, nil), "", "", t.TempDir())
	other := folder(t, map[string]string{"new.sql": ""})
	send(a, "ctrl+o", "o")
	paste(a, `"`+other+`"`)
	send(a, "enter")
	if !workspace.SameRoot(a.w.Root, other) {
		t.Fatal(a.w.Root, a.msg)
	}
	shows(t, a, "new.sql")
	send(a, "ctrl+o", "o")
	typeText(a, filepath.Join(other, "gone"))
	send(a, "enter")
	if !strings.HasPrefix(a.msg, "Cannot switch") || !workspace.SameRoot(a.w.Root, other) {
		t.Error(a.msg)
	}
}

// The New button has all that the user can add.
func TestNewMenu(t *testing.T) {
	a := startStore(t, folder(t, nil), "", "", t.TempDir())
	for i, title := range []string{"-", "", "Open a folder"} {
		clickOn(t, a, "New")
		shows(t, a, "SQL file", "Connection", "Workspace")
		x, y := find(t, a, "SQL file")
		clickAt(a, x, y+i)
		if title == "-" {
			if a.dialog != nil || !a.tab().temp {
				t.Fatal("no temporary tab")
			}
			continue
		}
		if a.dialog == nil || a.dialog.title != title || (a.dialog.form != nil) != (title == "") {
			t.Fatal(i, screen(a))
		}
		send(a, "esc")
	}
}

func TestDisconnect(t *testing.T) {
	root := folder(t, map[string]string{"q.sql": "BEGIN; INSERT INTO log VALUES ('x')", "z.sql": "SELECT 1"})
	a := New(load(t, root), "", "", nil)
	a.Auto = true
	settle(a, a.Init())
	_, cmd := a.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	settle(a, cmd)
	t.Cleanup(func() { a.dialog = nil; send(a, "ctrl+q") })
	shows(t, a, "log")
	first := a.view().db
	send(a, "f9")
	shows(t, a, "Choose a connection", "Disconnected from local")
	send(a, "esc")
	shows(t, a, "Not connected")
	if _, err := first.Tables(t.Context()); err == nil {
		t.Error("the database is open")
	}
	send(a, "f9")
	shows(t, a, "The connection is not open")
	openTabs(a, "z.sql") // a new tab does not connect again
	if a.conns["local"] != nil {
		t.Fatal("the app connects again by itself")
	}

	// An open transaction asks.
	openTabs(a, "q.sql")
	send(a, "f5")
	db := a.view().db
	send(a, "ctrl+t", "x")
	if got := dialogText(a); got != "Disconnect from local? The open transaction will roll back." {
		t.Fatal(got)
	}
	send(a, "n")
	if a.view().db != db || !db.TxOpen() {
		t.Fatal("no disconnects")
	}
	send(a, "f9", "y")
	if a.conns["local"] != nil || logged(t, a, "local") != "" {
		t.Error("yes")
	}
	send(a, "enter") // the welcome page connects again
	shows(t, a, "log")

	// The button in the panel.
	x, y := find(t, a, "Schema")
	clickAt(a, x+a.areas().side.w-5, y)
	if a.conns["local"] != nil {
		t.Error("the button", screen(a))
	}
}

// A disconnect saves the files and shows the welcome page.
func TestDisconnectSaves(t *testing.T) {
	root := folder(t, map[string]string{"a.sql": "1", "b.sql": "2", "c.sql": "3"})
	a := New(load(t, root), "", "", nil)
	a.Auto = true
	settle(a, a.Init())
	_, cmd := a.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	settle(a, cmd)
	t.Cleanup(func() { a.dialog = nil; send(a, "ctrl+q") })
	path := func(name string) string { return filepath.Join(root, name) }
	openTabs(a, "a.sql", "b.sql", "c.sql")
	tab := func(name string) *tab { return a.tabs[a.findTab(path(name))] }
	tab("a.sql").SetText("SELECT 1")
	tab("b.sql").SetText("SELECT 2")
	write(t, path("b.sql"), "other") // a different program changes it
	send(a, "ctrl+n")
	a.tab().SetText("SELECT 4")
	n := len(a.tabs)
	send(a, "f9")
	shows(t, a, "Choose a connection", "Disconnected from local", "b.sql is not saved")
	if disk(t, path("a.sql")) != "SELECT 1" || disk(t, path("b.sql")) != "other" || disk(t, path("c.sql")) != "3" {
		t.Error("the files are wrong")
	}
	send(a, "enter")
	if a.home != nil || a.view().db == nil || len(a.tabs) != n || tab("b.sql").Text() != "SELECT 2" || a.tab().Text() != "SELECT 4" {
		t.Error("the tabs are wrong", screen(a))
	}
	a.tab().SetText("") // the quit asks nothing now
	tab("b.sql").SetText("2")
}

func TestDisconnectBusy(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log " + sqliteSlowRows}, "q.sql")
	send(a, "alt+1", "enter", "alt+3")
	_, cmd := a.Update(keyMsg("f5"))
	run := background(cmd)
	send(a, "f9")
	if !strings.Contains(a.msg, "is busy") || a.conns["local"] == nil {
		t.Error(a.msg)
	}
	send(a, "alt+x")
	a.Update(<-run)
}

// With an open transaction, an empty tree tells why.
func TestTablesInTransaction(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "q.sql"), "")
	makeDB(t, filepath.Join(root, "e.db"), "CREATE TABLE x(i)", "DROP TABLE x")
	a := start(t, load(t, root), "", filepath.Join(root, "e.db"))
	openTabs(a, "q.sql")
	send(a, "alt+1", "enter")
	shows(t, a, "No tables")
	hides(t, a, "Commit")
	execute(a, "BEGIN; CREATE TABLE made (i)")
	shows(t, a, "A transaction is open", "Roll back")
	clickOn(t, a, "Commit")
	shows(t, a, "made")
	hides(t, a, "TX open", "Roll back")
	execute(a, "BEGIN; CREATE TABLE other (i)")
	clickOn(t, a, "Roll back")
	hides(t, a, "TX open")
	if n := len(a.view().schema.tables); n != 1 {
		t.Error(n, "tables")
	}
	send(a, "alt+r")
	shows(t, a, "No transaction is open")
}

// The user can run SQL without a file, and give it a name later.
func TestTempTab(t *testing.T) {
	root, dir := folder(t, map[string]string{"q.sql": "SELECT 1"}), t.TempDir()
	open := func() *App {
		a := New(load(t, root), "", "", workspace.OpenStore(dir))
		a.Auto = true
		cmd := a.Init()
		_, next := a.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
		settle(a, tea.Batch(cmd, next))
		return a
	}
	a := open()
	if a.tab() == nil || !a.tab().temp || a.focus != editorID {
		t.Fatal("no place to type", screen(a))
	}
	typeText(a, "INSERT INTO log VALUES ('temp')")
	send(a, "esc", "f5")
	if got := logged(t, a, "local"); got != "temp" {
		t.Fatalf("%q", got)
	}
	send(a, "ctrl+n")
	typeText(a, "SELECT 'zwei'")
	send(a, "left", "esc")
	want := a.tab().Text()
	if !send(a, "ctrl+q") {
		t.Fatal("the app asks about text that it keeps", screen(a))
	}

	// The next start has both tabs.
	a = open()
	if len(a.tabs) != 2 || a.active != 1 || a.tab().Text() != want || a.tab().Offset() != len(want)-1 || !a.tab().temp {
		t.Fatal(len(a.tabs), a.active, screen(a))
	}
	send(a, "ctrl+s")
	typeText(a, "zwei")
	send(a, "enter")
	if disk(t, filepath.Join(root, "zwei.sql")) != want || a.tab().temp || a.tab().Dirty() {
		t.Fatal(screen(a))
	}
	// A close with text asks. Without a store, a quit asks too.
	send(a, "ctrl+pgup", "alt+w")
	shows(t, a, "Unsaved text will be lost")
	send(a, "y")
	if len(a.tabs) != 1 {
		t.Error(len(a.tabs))
	}
	send(a, "ctrl+q")

	b := startStore(t, root, "", "", t.TempDir())
	b.store = nil
	send(b, "ctrl+n")
	typeText(b, "x")
	if send(b, "ctrl+q"); b.dialog == nil {
		t.Error("the text is lost")
	}

	// An empty temporary tab goes away if the user opens a file.
	c := open()
	c.closeTab(c.tab())
	c.firstTab()
	openTabs(c, "q.sql")
	if len(c.tabs) != 1 || c.tab().temp {
		t.Error("the empty tab stays", len(c.tabs))
	}
	send(c, "ctrl+q")
}

func TestCutCopyPaste(t *testing.T) {
	a, _ := editorApp(t, "q.sql", map[string]string{"q.sql": "one\n\ttwo\nthree"})
	clip := func() string { s, _ := readClip(); return s }
	send(a, "ctrl+a", "ctrl+c")
	if clip() != "one\n\ttwo\nthree" || a.tab().Dirty() {
		t.Fatalf("%q", clip())
	}
	send(a, "ctrl+home", "shift+right", "shift+right", "ctrl+x")
	if clip() != "on" || a.tab().Text() != "e\n\ttwo\nthree" {
		t.Fatalf("%q %q", clip(), a.tab().Text())
	}
	send(a, "ctrl+v", "ctrl+z", "ctrl+y")
	if got := a.tab().Text(); got != "one\n\ttwo\nthree" {
		t.Fatalf("%q", got)
	}
	// Without a selection: the line.
	send(a, "down", "ctrl+c")
	if clip() != "\ttwo\n" {
		t.Errorf("%q", clip())
	}
	send(a, "ctrl+x")
	if got := a.tab().Text(); clip() != "\ttwo\n" || got != "one\nthree" {
		t.Errorf("%q %q", clip(), got)
	}
	send(a, "ctrl+x", "ctrl+x", "ctrl+x") // the last one has no text
	if got := a.tab().Text(); got != "" {
		t.Errorf("%q", got)
	}
	send(a, "ctrl+z", "ctrl+z")
	if got := a.tab().Text(); got != "one\nthree" {
		t.Errorf("%q", got)
	}
	// Windows adds zero characters to a paste.
	send(a, "ctrl+a")
	paste(a, "\x00S\x00ELECT\r\x00\n1")
	if got := a.tab().Text(); got != "SELECT\n1" {
		t.Errorf("%q", got)
	}
}

// The screen has the colors of One Dark, also behind the text without a style.
func TestOneDark(t *testing.T) {
	a := completeApp(t, "SELECT 1;\n|")
	v := a.View()
	for c, want := range map[imagecolor.Color]uint32{v.BackgroundColor: 0x282c34, v.ForegroundColor: 0xabb2bf} {
		r, g, b, _ := c.RGBA()
		if got := r>>8<<16 | g>>8<<8 | b>>8; got != want {
			t.Errorf("%06x, want %06x", got, want)
		}
	}
	typeText(a, "te")
	shows(t, a, "text", "type")
	exactSize(t, a)
	send(a, "esc")
	// The color of the current line goes to the end of the text, and not into the border.
	r := a.areas().text
	line := strings.Split(a.View().Content, "\n")[r.y+1]
	if !strings.Contains(line, th.current) || !strings.HasSuffix(line, " "+reset+th.accent+"│"+reset) {
		t.Errorf("%q", line)
	}
}
