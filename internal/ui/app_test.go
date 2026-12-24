package ui

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"dbterm/internal/db"
	"dbterm/internal/workspace"
)

func keyMsg(s string) tea.KeyPressMsg {
	var k tea.Key
	for {
		if rest, ok := strings.CutPrefix(s, "ctrl+"); ok {
			k.Mod, s = k.Mod|tea.ModCtrl, rest
		} else if rest, ok := strings.CutPrefix(s, "alt+"); ok {
			k.Mod, s = k.Mod|tea.ModAlt, rest
		} else if rest, ok := strings.CutPrefix(s, "shift+"); ok {
			k.Mod, s = k.Mod|tea.ModShift, rest
		} else {
			break
		}
	}
	codes := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab,
		"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
		"space": tea.KeySpace, "delete": tea.KeyDelete, "backspace": tea.KeyBackspace, "home": tea.KeyHome, "end": tea.KeyEnd, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "f5": tea.KeyF5, "f6": tea.KeyF6, "f7": tea.KeyF7, "f8": tea.KeyF8, "f9": tea.KeyF9, "f1": tea.KeyF1}
	if code, ok := codes[s]; ok {
		k.Code = code
		if code == tea.KeySpace && k.Mod == 0 {
			k.Text = " "
		}
	} else {
		k.Code = []rune(s)[0]
		if k.Mod == 0 {
			k.Text = s
		}
	}
	return tea.KeyPressMsg(k)
}

// payload returns the message without the mark of its workspace.
func payload(m tea.Msg) tea.Msg {
	if w, ok := m.(wsMsg); ok {
		return w.msg
	}
	return m
}

// settle runs commands until none remain. It tells if the app asked to quit.
func settle(a *App, cmd tea.Cmd) (quit bool) {
	for queue := []tea.Cmd{cmd}; len(queue) > 0; queue = queue[1:] {
		if queue[0] == nil {
			continue
		}
		switch msg := queue[0]().(type) {
		case nil:
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case tea.QuitMsg:
			quit = true
		default:
			_, next := a.Update(msg)
			queue = append(queue, next)
		}
	}
	return quit
}

func send(a *App, keys ...string) (quit bool) {
	for _, k := range keys {
		_, cmd := a.Update(keyMsg(k))
		quit = settle(a, cmd) || quit
	}
	return quit
}

func screen(a *App) string { return ansi.Strip(a.View().Content) }

func start(t *testing.T, w *workspace.Workspace, openFile, sqlitePath string) *App {
	t.Helper()
	a := New(w, openFile, sqlitePath, nil)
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

func load(t *testing.T, root string) *workspace.Workspace {
	t.Helper()
	w, err := workspace.Load(root, workspace.OldFile(root))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeDB(t *testing.T, path string, statements ...string) {
	t.Helper()
	write(t, path, "")
	pool, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, s := range statements {
		if _, err := pool.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
}

const numbers = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 450)
	INSERT INTO orders SELECT i, 'customer ' || i, CASE WHEN i % 3 = 0 THEN NULL ELSE i * 1.5 END FROM n`

func ordersDB(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "app.db")
	makeDB(t, path,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, customer TEXT NOT NULL, total REAL)`,
		numbers,
		`CREATE INDEX by_customer ON orders(customer)`,
		`CREATE VIEW big AS SELECT * FROM orders WHERE total > 100`)
	return path
}

func TestSizeAndFocus(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", "")
	got := screen(a)
	for _, want := range []string{"Files", "Schema", "Results", "No connection", "Click a file", "ctrl+q Quit"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, size := range [][2]int{{100, 30}, {80, 20}, {200, 50}} {
		a.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(screen(a), "\n")
		if len(lines) != size[1] {
			t.Errorf("%v: %d lines", size, len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) != size[0] {
				t.Errorf("%v: width %d: %q", size, ansi.StringWidth(line), line)
			}
		}
	}
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if !strings.Contains(screen(a), "Make the window larger") {
		t.Error(screen(a))
	}
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	for _, want := range []panelID{editorID, resultsID, schemaID, filesID} {
		send(a, "f6")
		if a.focus != want {
			t.Errorf("focus %d, want %d", a.focus, want)
		}
	}
	if send(a, "alt+3"); a.focus != editorID {
		t.Error("alt+3", a.focus)
	}
	if !a.View().AltScreen {
		t.Error("no alt screen")
	}
	if !send(a, "ctrl+q") {
		t.Error("ctrl+q does not quit")
	}
}

func TestBrowse(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", ordersDB(t))
	if got := screen(a); !strings.Contains(got, "press enter") || len(a.conns) != 0 {
		t.Fatal(got)
	}
	send(a, "alt+1", "enter") // connect
	for _, want := range []string{"▾ tables", "orders", "▾ views", "big", "app.db (sqlite)"} {
		if !strings.Contains(screen(a), want) {
			t.Fatalf("no %q in\n%s", want, screen(a))
		}
	}
	send(a, "down", "right") // open the structure of orders
	got := strings.Join(a.shown().schemaView(60, 20, false), "\n")
	for _, want := range []string{"id INTEGER pk", "customer TEXT not null", "by_customer (customer)"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	send(a, "down", "left") // to the parent
	if a.view().schema.cursor != 1 {
		t.Error("cursor", a.view().schema.cursor)
	}
	send(a, "enter")
	if n := len(a.view().grid.res.Rows); n != 200 || !strings.Contains(screen(a), "customer 1 ") {
		t.Fatal(n, screen(a))
	}

	// A move to the last row loads the next page, and only one.
	send(a, "alt+4")
	for range 198 {
		a.Update(keyMsg("down"))
	}
	if a.view().table.loading {
		t.Fatal("load before the last row")
	}
	_, first := a.Update(keyMsg("down"))
	_, second := a.Update(keyMsg("down"))
	if first == nil || second != nil {
		t.Fatal("want exactly one load")
	}
	settle(a, first)
	if len(a.view().grid.res.Rows) != 400 || a.view().table.done {
		t.Fatal(len(a.view().grid.res.Rows))
	}
	send(a, "ctrl+end")
	if len(a.view().grid.res.Rows) != 450 || !a.view().table.done {
		t.Fatal(len(a.view().grid.res.Rows))
	}
	if _, cmd := a.Update(keyMsg("ctrl+end")); cmd != nil {
		t.Error("load after the last page")
	}
	if !strings.Contains(screen(a), "customer 450") {
		t.Error(screen(a))
	}
	t.Log("\n" + screen(a))
}

func TestPageError(t *testing.T) {
	path := ordersDB(t)
	a := start(t, load(t, t.TempDir()), "", path)
	send(a, "alt+1", "enter", "down", "enter", "alt+4")
	makeDB2 := func(s string) {
		pool, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		if _, err := pool.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	makeDB2("ALTER TABLE orders RENAME TO gone")
	send(a, "ctrl+end")
	if len(a.view().grid.res.Rows) != 200 || a.view().table.err == "" || !strings.Contains(screen(a), "no such table") {
		t.Fatal(len(a.view().grid.res.Rows), screen(a))
	}
	makeDB2("ALTER TABLE gone RENAME TO orders")
	send(a, "enter")
	if len(a.view().grid.res.Rows) != 400 || a.view().table.err != "" {
		t.Fatal(len(a.view().grid.res.Rows), a.view().table.err)
	}
}

func TestOnlyCurrentConnection(t *testing.T) {
	root := t.TempDir()
	makeDB(t, filepath.Join(root, "data", "local.db"), `CREATE TABLE invoices (id INTEGER)`)
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), `default = "local"
[[connection]]
name = "shop"
driver = "postgres"
[[connection]]
name = "local"
driver = "sqlite"
path = "data/local.db"
read_only = true
`)
	a := start(t, load(t, root), "", "")
	panel := func() string {
		return a.shown().Name + "\n" + ansi.Strip(strings.Join(a.shown().schemaView(30, 10, false), "\n"))
	}
	if got := panel(); !strings.Contains(got, "local") || !strings.Contains(got, "press enter") {
		t.Error(got)
	}
	send(a, "alt+1", "enter")
	if got := panel(); !strings.Contains(got, "local") || !strings.Contains(got, "invoices") || strings.Contains(got, "shop") {
		t.Error(got)
	}
	if !strings.Contains(screen(a), "local (sqlite) │ READ-ONLY") {
		t.Error(screen(a))
	}
}

func TestConnectError(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".dbterm", "workspace.toml"), `default = "local"
[[connection]]
name = "local"
driver = "sqlite"
path = "late.db"
`)
	a := start(t, load(t, root), "", "")
	send(a, "alt+1", "enter")
	if !strings.Contains(a.view().schema.err, "Cannot open the file") || !strings.Contains(screen(a), "press enter to") {
		t.Fatal(screen(a))
	}
	makeDB(t, filepath.Join(root, "late.db"), `CREATE TABLE later (id INTEGER)`)
	send(a, "enter")
	if !strings.Contains(screen(a), "later") {
		t.Fatal(screen(a))
	}
}

func TestLateConnectCloses(t *testing.T) {
	a := New(load(t, t.TempDir()), "", ordersDB(t), nil)
	_, cmd := a.conn(a.current())
	msg := cmd().(connMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	send(a, "ctrl+q")
	_, close := a.Update(msg)
	settle(a, close)
	if _, err := msg.db.Tables(context.Background()); err == nil {
		t.Error("the database is open")
	}
}

func TestTempNameIsUnique(t *testing.T) {
	w := &workspace.Workspace{Root: t.TempDir(), Connections: []workspace.Connection{{Name: "app.db"}}}
	a := New(w, "", filepath.Join(w.Root, "app.db"), nil)
	if a.current() != "app.db (2)" || len(w.Connections) != 1 {
		t.Error(a.current(), w.Connections)
	}
}

func TestFiles(t *testing.T) {
	root := t.TempDir()
	for i := range 30 {
		write(t, filepath.Join(root, "z"+strconv.Itoa(i)+".sql"), "")
	}
	write(t, filepath.Join(root, "reports", "monthly.sql"), "")
	write(t, filepath.Join(root, "seed.sql"), "")
	a := start(t, load(t, root), filepath.Join(root, "z9.sql"), "")
	if r := a.files.rows()[a.files.cursor]; r.path != "z9.sql" || !strings.Contains(screen(a), "z9.sql") {
		t.Error(r.path, screen(a))
	}
	send(a, "alt+2", "home")
	if !strings.Contains(screen(a), "▾ reports") || !strings.Contains(screen(a), "monthly.sql") {
		t.Error(screen(a))
	}
	send(a, "enter")
	if !strings.Contains(screen(a), "▸ reports") || strings.Contains(screen(a), "monthly.sql") {
		t.Error(screen(a))
	}
}

func TestDialog(t *testing.T) {
	a := start(t, load(t, t.TempDir()), "", "")
	ran := 0
	yes := func() tea.Cmd { ran++; return nil }
	for keys, want := range map[string]int{"enter": 0, "n": 0, "esc": 0, "ctrl+q": 0, "y": 1, "tab enter": 1} {
		ran = 0
		a.ask("Delete \x1b[2J?", yes)
		if got := screen(a); !strings.Contains(got, "Delete ␛[2J?") || !strings.Contains(got, "No") {
			t.Fatal(got)
		}
		quit := send(a, strings.Fields(keys)...)
		if ran != want || a.dialog != nil || quit {
			t.Error(keys, ran, a.dialog, quit)
		}
	}
}

func TestProgramQuits(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p := tea.NewProgram(New(load(t, t.TempDir()), "", "", nil), tea.WithContext(ctx),
		tea.WithInput(strings.NewReader("\x11")), tea.WithOutput(io.Discard),
		tea.WithWindowSize(100, 30), tea.WithoutSignals())
	if _, err := p.Run(); err != nil {
		t.Fatal(err)
	}
}

var hard = []string{"👨‍👩‍👧‍👦", "👍🏽", "⚠️", "हिन्दी", "தமிழ்", "日本語"}

// Each line has the exact width in the width method that the renderer uses.
func TestWidthModes(t *testing.T) {
	all := strings.Join(hard, "")
	root := t.TempDir()
	for _, s := range hard {
		write(t, filepath.Join(root, s+strings.Repeat(s, 8)+".sql"), "")
		write(t, filepath.Join(root, s+".sql"), "")
	}
	statements := []string{}
	columns, values := []string{}, []string{}
	for i, s := range hard {
		columns = append(columns, `"`+s+strconv.Itoa(i)+`" TEXT`)
		values = append(values, "'"+s+s+s+"'")
		statements = append(statements, `CREATE TABLE "`+s+strings.Repeat(all, i)+`" (x)`)
	}
	statements = append(statements,
		`CREATE TABLE "0" (`+strings.Join(columns, ", ")+`)`,
		`INSERT INTO "0" VALUES (`+strings.Join(values, ", ")+`)`)
	path := filepath.Join(t.TempDir(), "app.db")
	makeDB(t, path, statements...)
	a := start(t, load(t, root), "", path)
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	send(a, "alt+1", "enter", "down", "right", "enter", "alt+4")

	check := func(name string, m ansi.Method) {
		for _, k := range []string{"home", "right", "right", "right", "end"} {
			send(a, k)
			for i, line := range strings.Split(screen(a), "\n") {
				if got := m.StringWidth(line); got != 80 {
					t.Errorf("%s, key %s, line %d: width %d: %q", name, k, i, got, line)
				}
			}
		}
		send(a, "home")
	}
	report := func(v ansi.ModeSetting) {
		a.Update(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: v})
	}
	check("start", ansi.WcWidth)
	report(ansi.ModeNotRecognized)
	check("not recognized", ansi.WcWidth)
	report(ansi.ModePermanentlyReset)
	check("permanently reset", ansi.WcWidth)
	wide := a.view().grid.widths[0]
	report(ansi.ModeReset)
	check("grapheme", ansi.GraphemeWidth)
	if a.view().grid.widths[0] >= wide {
		t.Error("the columns are not measured again:", wide, a.view().grid.widths[0])
	}
}

func twoTables(t *testing.T) *App {
	path := filepath.Join(t.TempDir(), "app.db")
	makeDB(t, path,
		`CREATE TABLE alpha (a INTEGER, b INTEGER, c INTEGER)`, `INSERT INTO alpha VALUES (1, 2, 3)`,
		`CREATE TABLE beta (z TEXT)`, `INSERT INTO beta VALUES ('beta row')`)
	a := start(t, load(t, t.TempDir()), "", path)
	send(a, "alt+1", "enter")
	return a
}

func TestStalePage(t *testing.T) {
	a := twoTables(t)
	name := a.current()
	first := a.openTable(name, "", "alpha")()
	settle(a, a.openTable(name, "", "beta"))
	a.Update(first)
	if got := a.view().grid.res.Columns; len(got) != 1 || got[0] != "z" || len(a.view().grid.res.Rows) != 1 {
		t.Error("the old page is on the screen:", got, a.view().grid.res.Rows)
	}

	first = a.openTable(name, "", "alpha")()
	a.openTable(name, "", "beta")
	second := a.openTable(name, "", "alpha")
	a.Update(first)
	if len(a.view().grid.res.Columns) != 0 || !a.view().table.loading {
		t.Error("the first request of alpha is accepted:", a.view().grid.res.Columns)
	}
	settle(a, second)
	if len(a.view().grid.res.Rows) != 1 {
		t.Error("no rows", a.view().table.err)
	}
}

func TestOldTableIsCancelled(t *testing.T) {
	a := twoTables(t)
	old := a.openTable(a.current(), "", "alpha")
	a.openTable(a.current(), "", "beta")
	if err := payload(old()).(pageMsg).result.Err; !errors.Is(err, context.Canceled) {
		t.Error("the old load is not cancelled:", err)
	}
}

func TestSameTableLoadsOnce(t *testing.T) {
	a := twoTables(t)
	send(a, "down")
	_, first := a.Update(keyMsg("enter"))
	_, second := a.Update(keyMsg("enter"))
	if first == nil || second != nil {
		t.Error("want exactly one load")
	}
	settle(a, first)
}

func TestStaleTableList(t *testing.T) {
	a := twoTables(t)
	name := a.current()
	a.view().schema = schemaPanel{}
	first := a.loadTables(name)().(tablesMsg)
	first.tables = []db.Table{{Name: "old"}}
	a.view().schema = schemaPanel{}
	second := a.loadTables(name)
	a.Update(first)
	if a.view().schema.loaded || len(a.view().schema.tables) != 0 {
		t.Error("the old table list is accepted:", a.view().schema.tables)
	}
	settle(a, second)
	if len(a.view().schema.tables) != 2 {
		t.Error(a.view().schema.tables)
	}
}

func TestStaleDetail(t *testing.T) {
	a := twoTables(t)
	key := a.view().schema.rows()[1].key
	first := a.loadDetail(a.current(), key, "", "alpha")().(detailMsg)
	a.view().schema.details = nil // a new tree asks again
	second := a.loadDetail(a.current(), key, "", "alpha")
	a.Update(first)
	if !a.view().schema.details[key].loading {
		t.Error("the old columns are accepted")
	}
	settle(a, second)
	if d := a.view().schema.details[key]; d.loading || len(d.table.Columns) != 3 {
		t.Error("no columns")
	}
}

func TestCursorStaysOnNode(t *testing.T) {
	a := twoTables(t)
	send(a, "down")
	_, columns := a.Update(keyMsg("right")) // alpha; the columns are not there yet
	send(a, "down", "down")                 // beta
	node := func() string { return a.view().schema.rows()[a.view().schema.cursor].text }
	if node() != "beta" {
		t.Fatal(node())
	}
	settle(a, columns)
	if node() != "beta" {
		t.Error("the cursor moved to", node())
	}
}

// f5 loads the panel again. The cursor and the open nodes stay.
func TestReload(t *testing.T) {
	a := runApp(t, map[string]string{"b/x.sql": "", "c/y.sql": "", "m.sql": "", "z.sql": ""})
	item := func() string { return a.files.rows()[a.files.cursor].path }
	send(a, "alt+2", "home", "enter", "end", "up") // close b
	if item() != "m.sql" {
		t.Fatal(item())
	}
	write(t, filepath.Join(a.w.Root, "a.sql"), "")
	write(t, filepath.Join(a.w.Root, "b", "new.sql"), "")
	if err := os.Remove(filepath.Join(a.w.Root, "z.sql")); err != nil {
		t.Fatal(err)
	}
	send(a, "f5")
	shows(t, a, "a.sql", "▸ b", "▾ c", "y.sql")
	hides(t, a, "z.sql", "new.sql", "x.sql")
	if item() != "m.sql" {
		t.Error("the cursor moved to", item())
	}

	// No connection opens.
	send(a, "alt+1", "f5")
	shows(t, a, "The connection is not open")
	if len(a.conns) != 0 {
		t.Error("f5 opens the connection")
	}
	send(a, "enter", "end", "right") // the columns of users
	send(a, "down", "down")
	node := func() string { return a.view().schema.rows()[a.view().schema.cursor].text }
	if node() != "name TEXT" {
		t.Fatal(node())
	}
	pool, err := openPool(a, "local")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, sql := range []string{"CREATE TABLE added (x)", "ALTER TABLE users ADD COLUMN late TEXT"} {
		if _, err := pool.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	hides(t, a, "added", "late TEXT")
	send(a, "f5")
	shows(t, a, "added", "late TEXT", "▾ users")
	if node() != "name TEXT" {
		t.Error("the cursor moved to", node())
	}
	// One load at a time.
	_, first := a.Update(keyMsg("f5"))
	_, second := a.Update(keyMsg("f5"))
	if first == nil || second != nil {
		t.Error("want exactly one load")
	}
	settle(a, first)
	if a.view().schema.loading {
		t.Error("the tree still loads")
	}
}

// The run keys work only in the editor. In a different panel they say so.
func TestRunKeysOutsideEditor(t *testing.T) {
	a := runApp(t, map[string]string{"q.sql": "INSERT INTO log VALUES ('x')"}, "q.sql")
	for panel, keys := range map[string][]string{
		"alt+2": {"ctrl+r", "ctrl+l", "ctrl+enter"}, "alt+1": {"ctrl+r", "ctrl+l", "ctrl+enter"},
		"alt+4": {"ctrl+r", "ctrl+l", "ctrl+enter", "f5"},
	} {
		for _, k := range keys {
			send(a, panel, k)
			if a.msg != "Go to the editor first (alt+3)" {
				t.Errorf("%s %s: %q", panel, k, a.msg)
			}
		}
	}
	if got := logged(t, a, "local"); got != "" || len(a.conns) != 0 {
		t.Error("a key ran the SQL", got)
	}
}
